// Package permission decides, from rules written as data, whether a tool call
// may run without asking, must be approved first, or is refused.
//
// A rules file lists rules under "allow", "ask" and "deny":
//
//	{
//	  "allow": ["bash(go test *)", "bash(ls *)", "edit_file(src/**)"],
//	  "ask":   ["bash(go test -exec *)"],
//	  "deny":  ["bash(git push *)"]
//	}
//
// A rule is a tool name, alone (every call of that tool) or with a pattern:
//   - bash: the pattern is a command, matched word by word. `*` inside a word
//     matches any characters; a last word of `*` matches any further words.
//     So "go test *" matches "go test" and "go test -run X ./...", and
//     "git status" matches only "git status".
//   - Tools with a path (read_file, write_file, edit_file): the pattern is a
//     path glob. `*` stays within one directory, `**` spans any number of
//     them. Relative patterns match only paths inside the workspace, so a
//     path with ".." that leaves it, or an absolute one, never matches
//     "src/**"; an absolute pattern like "/tmp/**" matches absolute paths.
//     A path with a backslash or a colon matches no pattern (on Windows it
//     could be absolute or leave the workspace), so it asks. With
//     Policy.Resolve set, a path is also decided by where it really leads
//     (symlinks followed), and the stricter answer wins.
//
// Deny beats ask, and ask beats allow. A call no rule matches is asked
// about. One rule is always there: read_file inside the workspace is allowed.
//
// A bash command is split at ;, &, &&, ||, | and newlines, and it is allowed
// only if every part is. Things rules can't vet keep it from being allowed:
// command substitution, variable expansion ($x, ${x}, $1), redirects other
// than to /dev/null or between output streams, here-documents, subshells,
// variable assignments and a variable as the command. A here-document's
// body is input, not commands, but the $(...) and backticks an unquoted
// one expands are split out like any others. A word the shell expands ($x,
// a glob, a brace) may become any words; if the command could then match a
// deny rule, it asks, and -yolo doesn't turn that ask into an allow.
// The commands inside $(...), backticks, <(...) and subshells are split out
// as parts too, and shell keywords and assignments in front of a command
// (if, then, while, do, !, time, exec, FOO=1, ...) are dropped, so deny
// rules see them. A case statement isn't followed.
//
// Deny rules match commands as written, so a wrapper (sh -c '...', env,
// xargs, node -e) gets past them. That is why -yolo is stricter when there
// are deny rules: it then skips asking for a bash command only if allow or
// ask rules match every part, nothing in front assigns a variable
// (GIT_EXTERNAL_DIFF=... can make an allowed git diff run anything) and
// nothing is left unclosed (the shell may read such a command differently). Deny
// then holds as far as the allow rules are narrow: git * allows
// git -C . push, and npm test runs whatever package.json says. Rules are a
// guard rail; the sandbox is the boundary.
package permission

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type Action string

const (
	Allow Action = "allow" // run without asking
	Ask   Action = "ask"   // a client must approve it first
	Deny  Action = "deny"  // refuse it; the model is told why
)

// Decision is what Decide concluded, and why, in words a person and the model
// can read: the rule that decided, or what kept the call from being allowed.
type Decision struct {
	Action Action
	Reason string
	// Suggest, on an ask, is the allow rules that would let the call run,
	// e.g. "bash(go test *)", for a client to offer as "always allow". Empty
	// when no allow rule can: an ask rule matched, or something rules can't
	// check (an expansion, an assignment, a path that leaves the workspace).
	Suggest []string
	firm    bool // an ask that -yolo must not turn into an allow
}

type Rule struct {
	Action  Action
	Tool    string
	Pattern string // empty: every call of the tool
	text    string
}

func (r Rule) String() string { return string(r.Action) + " " + r.text }

// Policy is a parsed set of rules. Decide and Allow are safe for concurrent
// use, as long as nothing else changes the fields meanwhile.
type Policy struct {
	mu    sync.RWMutex
	tools []string // the known tool names, if Parse was given them
	Rules []Rule
	// Yolo turns every ask into an allow. Deny rules still apply.
	Yolo bool
	// Resolve, if set, tells where a tool's path really leads, following
	// symlinks: relative to the workspace if it stays inside, absolute if
	// not. A path call is then decided on both the path as written and the
	// real one, and the stricter answer wins, so a symlink can't lead an
	// allowed path somewhere rules don't allow.
	Resolve func(path string) (string, error)
}

// builtIn is always part of a policy, after the file's rules.
var builtIn = Rule{Action: Allow, Tool: "read_file", Pattern: "**", text: "read_file(**) (built in)"}

// Default is the policy without a rules file: only the built-in rule.
func Default() *Policy { return &Policy{Rules: []Rule{builtIn}} }

// Parse reads a rules file. Rules must name one of tools, so a typo is an
// error rather than a rule that silently never matches.
func Parse(data []byte, tools []string) (*Policy, error) {
	var f struct {
		Allow []string `json:"allow"`
		Ask   []string `json:"ask"`
		Deny  []string `json:"deny"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("permission rules: invalid JSON: %w", err)
	}
	// Decode reads one value. Anything after it, such as a second object
	// holding the deny rules, would be ignored without a word.
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("permission rules: unexpected data after the rules object")
	}
	p := &Policy{tools: tools}
	for _, list := range []struct {
		action Action
		rules  []string
	}{{Deny, f.Deny}, {Ask, f.Ask}, {Allow, f.Allow}} {
		for _, s := range list.rules {
			r, err := parseRule(list.action, s, tools)
			if err != nil {
				return nil, fmt.Errorf("permission rules: %s rule %q: %w", list.action, s, err)
			}
			p.Rules = append(p.Rules, r)
		}
	}
	p.Rules = append(p.Rules, builtIn)
	return p, nil
}

func parseRule(action Action, s string, tools []string) (Rule, error) {
	s = strings.TrimSpace(s)
	r := Rule{Action: action, Tool: s, text: s}
	if i := strings.IndexByte(s, '('); i >= 0 {
		if !strings.HasSuffix(s, ")") {
			return r, fmt.Errorf("want tool or tool(pattern)")
		}
		r.Tool, r.Pattern = s[:i], strings.TrimSpace(s[i+1:len(s)-1])
		if r.Pattern == "" {
			return r, fmt.Errorf("empty pattern; write just %q for every call", r.Tool)
		}
	}
	if tools != nil && !slices.Contains(tools, r.Tool) {
		return r, fmt.Errorf("unknown tool %q (known: %s)", r.Tool, strings.Join(tools, ", "))
	}
	if r.Pattern != "" && r.Tool != "bash" {
		for _, seg := range strings.Split(r.Pattern, "/") {
			if _, err := path.Match(seg, ""); err != nil {
				return r, fmt.Errorf("bad path pattern: %w", err)
			}
		}
	}
	return r, nil
}

// Decide applies the rules to one tool call.
func (p *Policy) Decide(tool string, input json.RawMessage) Decision {
	p.mu.RLock()
	defer p.mu.RUnlock()
	d := p.decide(tool, input)
	if d.Action == Ask && p.Yolo && !d.firm {
		return Decision{Action: Allow, Reason: d.Reason + "; allowed by -yolo"}
	}
	if d.Action == Ask {
		d.Suggest = p.suggest(tool, input)
	}
	return d
}

// Allow adds an allow rule, such as one Decide suggested, for as long as
// the policy lives: the session. Like any allow rule, deny and ask rules
// still beat it.
func (p *Policy) Allow(rule string) error {
	r, err := parseRule(Allow, rule, p.tools)
	if err != nil {
		return fmt.Errorf("session rule %q: %w", rule, err)
	}
	r.text += " (this session)"
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Rules = append(p.Rules, r)
	return nil
}

// suggest returns allow rules that would let the call run, or nil. The
// candidates are checked: with them added, the call must be allowed.
func (p *Policy) suggest(tool string, input json.RawMessage) []string {
	cands := p.candidates(tool, input)
	if len(cands) == 0 {
		return nil
	}
	q := &Policy{Rules: slices.Clone(p.Rules), Resolve: p.Resolve}
	for _, c := range cands {
		r, err := parseRule(Allow, c, nil)
		if err != nil {
			return nil
		}
		q.Rules = append(q.Rules, r)
	}
	if q.decide(tool, input).Action != Allow {
		return nil
	}
	return cands
}

// candidates proposes allow rules for a call: for a bash command, one per
// part no rule matches; for a path, its directory (or the file, at the top).
func (p *Policy) candidates(tool string, input json.RawMessage) []string {
	var in struct {
		Command *string `json:"command"`
		Path    *string `json:"path"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	switch {
	case tool == "bash" && in.Command != nil:
		parts, problems := splitCommand(*in.Command)
		if len(problems) > 0 {
			return nil
		}
		var out []string
		for _, words := range parts {
			values := make([]string, len(words))
			for i, w := range words {
				values[i] = w.value
			}
			if _, ok := p.first("bash", func(r Rule) bool { return matchWords(strings.Fields(r.Pattern), values) }); ok {
				continue
			}
			c := commandPattern(values)
			if c == "" {
				return nil
			}
			if c = "bash(" + c + ")"; !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
		return out
	case in.Path != nil:
		p := *in.Path
		if p == "" || strings.ContainsAny(p, "*?[]{}()\\:") || strings.HasPrefix(p, "/") {
			return nil
		}
		p = path.Clean(p)
		if p == "." || p == ".." || strings.HasPrefix(p, "../") {
			return nil
		}
		if dir := path.Dir(p); dir != "." {
			p = dir + "/**"
		}
		return []string{tool + "(" + p + ")"}
	}
	return nil
}

// commandPattern is the bash pattern to suggest for a command's words.
// A command that only reads, whatever its arguments, gets "ls *". Others
// get the command and its subcommand followed by *, like "go test *", when
// the second word is a plain subcommand, and the exact words otherwise, so
// that "rm -rf build" doesn't become "rm *". "" if a word can't be written
// in a pattern (it has a space, a quote or a glob character).
func commandPattern(values []string) string {
	if readOnly[values[0]] {
		return values[0] + " *"
	}
	for _, w := range values {
		if w == "" || strings.ContainsAny(w, "*?[]{}()\\\"' \t\n") {
			return ""
		}
	}
	if len(values) >= 2 && subcommand.MatchString(values[1]) {
		return values[0] + " " + values[1] + " *"
	}
	return strings.Join(values, " ")
}

// readOnly are commands that only read and print, with any arguments, so
// "always allow" may cover all their uses. Left out on purpose: sort and
// uniq (-o and a second file write), find (-delete, -exec), sed (-i), awk
// (system()), rg (--pre runs a program), date (-s), file (-C writes),
// tree (-o writes), env and xargs (they run commands), and cd, which
// changes where the commands after it run.
var readOnly = map[string]bool{
	"pwd": true, "ls": true, "cat": true, "head": true, "tail": true,
	"wc": true, "grep": true, "egrep": true, "fgrep": true, "echo": true,
	"printf": true, "which": true, "stat": true, "du": true, "df": true,
	"diff": true, "basename": true, "dirname": true, "realpath": true,
	"readlink": true, "true": true, "false": true, "whoami": true, "id": true,
	"uname": true,
}

var subcommand = regexp.MustCompile(`^[a-z][a-z0-9_:-]*$`)

func (p *Policy) decide(tool string, input json.RawMessage) Decision {
	var in struct {
		Command *string `json:"command"`
		Path    *string `json:"path"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return Decision{Action: Ask, Reason: "the tool input is not valid JSON"}
	}
	switch {
	case tool == "bash" && in.Command != nil:
		return p.decideBash(*in.Command)
	case in.Path != nil:
		return p.decidePath(tool, *in.Path)
	default:
		return p.decideMatch(tool, func(Rule) bool { return false })
	}
}

func (p *Policy) decidePath(tool, written string) Decision {
	d := p.decideMatch(tool, func(r Rule) bool { return matchPath(r.Pattern, written) })
	if p.Resolve == nil || d.Action == Deny {
		return d
	}
	real, err := p.Resolve(written)
	if err != nil {
		// It may lead anywhere, so -yolo must not run it unasked.
		d = stricter(d, Decision{Action: Ask, Reason: "can't tell where " + written + " leads: " + err.Error()})
		d.firm = d.Action == Ask
		return d
	}
	if real == written {
		return d
	}
	r := p.decideMatch(tool, func(r Rule) bool { return matchPath(r.Pattern, real) })
	r.Reason = written + " leads to " + real + ": " + r.Reason
	return stricter(d, r)
}

// hasDeny reports whether any rule denies anything.
func (p *Policy) hasDeny() bool {
	return slices.ContainsFunc(p.Rules, func(r Rule) bool { return r.Action == Deny })
}

// stricter returns b if it is stricter than a (deny > ask > allow), else a.
func stricter(a, b Decision) Decision {
	rank := map[Action]int{Allow: 0, Ask: 1, Deny: 2}
	if rank[b.Action] > rank[a.Action] {
		return b
	}
	return a
}

// decideMatch returns the first rule, in precedence order, that is for tool
// and either has no pattern or whose pattern matches.
func (p *Policy) decideMatch(tool string, match func(Rule) bool) Decision {
	if r, ok := p.first(tool, match); ok {
		return Decision{Action: r.Action, Reason: r.String()}
	}
	return Decision{Action: Ask, Reason: "no rule matches"}
}

func (p *Policy) first(tool string, match func(Rule) bool) (Rule, bool) {
	for _, action := range []Action{Deny, Ask, Allow} {
		for _, r := range p.Rules {
			if r.Action == action && r.Tool == tool && (r.Pattern == "" || match(r)) {
				return r, true
			}
		}
	}
	return Rule{}, false
}

func (p *Policy) decideBash(command string) Decision {
	// A rule without a pattern covers every part of every command, and an
	// allow without a pattern also covers what rules can't check.
	bare, hasBare := p.first("bash", func(Rule) bool { return false })
	if hasBare && bare.Action == Deny {
		return Decision{Action: Deny, Reason: bare.String()}
	}
	parts, problems := splitCommand(command)
	problem := ""
	if len(problems) > 0 {
		problem = problems[0]
	}
	// With deny rules, -yolo may only skip asking when rules know every
	// part: an unknown command (sh -c, env, node -e) could run a denied one,
	// and an assignment can make a known command run anything
	// (GIT_EXTERNAL_DIFF=... git diff).
	// So can something left unclosed (a quote, a substitution, a
	// here-document): the shell may then read the command differently, and
	// a part the splitter missed could be a denied one.
	firm := p.hasDeny() && slices.ContainsFunc(problems, func(s string) bool {
		return s == "a variable assignment" || strings.HasPrefix(s, "an unclosed")
	})
	var allowedBy []string
	ask, maybeDenied := "", ""
	for _, words := range parts {
		values := make([]string, len(words))
		for i, w := range words {
			values[i] = w.value
		}
		r, ok := p.first("bash", func(r Rule) bool { return matchWords(strings.Fields(r.Pattern), values) })
		if !ok || r.Action != Deny {
			// Expanded, could it be denied? Then nothing may allow it.
			if d, could := p.first("bash", func(r Rule) bool {
				return r.Action == Deny && r.Pattern != "" && matchExpanded(strings.Fields(r.Pattern), words)
			}); could && d.Action == Deny {
				maybeDenied = cmp(maybeDenied, strings.Join(values, " ")+" could expand to match "+d.String())
			}
		}
		switch {
		case !ok:
			ask = cmp(ask, "no rule matches "+strings.Join(values, " "))
			firm = firm || p.hasDeny()
		case r.Action == Deny:
			return Decision{Action: Deny, Reason: r.String()}
		case r.Action == Ask:
			ask = cmp(ask, r.String())
		default:
			if !slices.Contains(allowedBy, r.String()) {
				allowedBy = append(allowedBy, r.String())
			}
		}
	}
	switch {
	case maybeDenied != "":
		return Decision{Action: Ask, Reason: maybeDenied, firm: true}
	case problem != "" && ask == "" && hasBare && bare.Action == Allow:
		return Decision{Action: Allow, Reason: bare.String()}
	case problem != "":
		return Decision{Action: Ask, Reason: strings.Join(problems, ", ") + ", which rules can't check", firm: firm}
	case ask != "":
		return Decision{Action: Ask, Reason: ask, firm: firm}
	case len(allowedBy) == 0:
		return Decision{Action: Ask, Reason: "empty command"}
	}
	return Decision{Action: Allow, Reason: strings.Join(allowedBy, ", ")}
}

// cmp keeps the first reason.
func cmp(have, next string) string {
	if have != "" {
		return have
	}
	return next
}

// matchWords matches a command's words against a pattern's: word by word,
// with `*` inside a word matching any characters, and a last pattern word of
// `*` matching any number of further words.
func matchWords(pattern, words []string) bool {
	for i, p := range pattern {
		if p == "*" && i == len(pattern)-1 {
			return true
		}
		if i >= len(words) || !globWord(p, words[i]) {
			return false
		}
	}
	return len(words) == len(pattern)
}

// matchExpanded is matchWords for deny rules: it asks whether the command
// could match once the shell has expanded it. A word the shell expands ($x,
// a glob, a brace) may become no words or several, so it stands for any
// number of pattern words.
func matchExpanded(pattern []string, words []shellWord) bool {
	if len(pattern) == 1 && pattern[0] == "*" {
		return true
	}
	if len(words) == 0 {
		return len(pattern) == 0
	}
	if words[0].wild {
		for k := 0; k <= len(pattern); k++ {
			if matchExpanded(pattern[k:], words[1:]) {
				return true
			}
		}
		return false
	}
	return len(pattern) > 0 && globWord(pattern[0], words[0].value) && matchExpanded(pattern[1:], words[1:])
}

// globWord matches s against p, where `*` matches any run of characters.
func globWord(p, s string) bool {
	parts := strings.Split(p, "*")
	if len(parts) == 1 {
		return p == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// matchPath matches a tool's path against a path pattern (see the package
// comment). A relative path that leaves the workspace never matches.
func matchPath(pattern, p string) bool {
	// On Windows, \ separates directories and C: names a drive, so such a
	// path may be absolute or leave the workspace even though it looks
	// relative here. It matches no pattern, so it asks, on every OS.
	if p == "" || strings.ContainsAny(p, `\:`) {
		return false
	}
	p = path.Clean(p)
	if path.IsAbs(pattern) != path.IsAbs(p) {
		return false
	}
	if p == ".." || strings.HasPrefix(p, "../") {
		return false
	}
	return matchSegments(strings.Split(strings.TrimPrefix(pattern, "/"), "/"), strings.Split(strings.TrimPrefix(p, "/"), "/"))
}

func matchSegments(pattern, segs []string) bool {
	if len(pattern) == 0 {
		return len(segs) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if matchSegments(pattern[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, _ := path.Match(pattern[0], segs[0])
	return ok && matchSegments(pattern[1:], segs[1:])
}
