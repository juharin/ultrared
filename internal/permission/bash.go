package permission

import (
	"regexp"
	"strings"
)

// word is one shell word: its value after quotes and escapes are removed, and
// its raw text, for the checks that care how it was written.
type word struct {
	value, raw string
	redirect   bool // has an unquoted < or >
}

// splitCommand splits a shell command into simple commands, each a list of
// words, the way sh would split it at ;, &, &&, ||, | and newlines, honoring
// quotes and backslashes. It doesn't expand anything. problem names the
// first thing in the command that rules can't vet (see the package comment);
// the parts are still returned, so deny rules can be checked against them.
func splitCommand(cmd string) (parts [][]string, problem string) {
	var (
		cur   word
		inCur bool // cur has started, even if empty ("" is a word)
		words []word
	)
	flag := func(p string) {
		if problem == "" {
			problem = p
		}
	}
	endWord := func() {
		if inCur {
			words = append(words, cur)
		}
		cur, inCur = word{}, false
	}
	endPart := func() {
		endWord()
		if p := finishPart(words, flag); len(p) > 0 {
			parts = append(parts, p)
		}
		words = nil
	}
	add := func(raw string, value string) {
		cur.raw += raw
		cur.value += value
		inCur = true
	}

	rs := []rune(cmd)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		next := rune(0)
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		switch c {
		case ' ', '\t', '\r':
			endWord()
		case '\n', ';', '|':
			endPart()
		case '&':
			if strings.HasSuffix(cur.raw, ">") || next == '>' { // 2>&1, &>/dev/null
				add("&", "&")
			} else {
				endPart()
			}
		case '\\':
			if next != 0 {
				add(string(c)+string(next), string(next))
				i++
			}
		case '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j == len(rs) {
				flag("an unclosed quote")
			}
			add(string(rs[i:min(j+1, len(rs))]), string(rs[i+1:j]))
			i = j
		case '"':
			raw, value := []rune{'"'}, []rune{}
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				switch {
				case rs[j] == '\\' && j+1 < len(rs) && strings.ContainsRune("$`\"\\\n", rs[j+1]):
					raw, value = append(raw, rs[j], rs[j+1]), append(value, rs[j+1])
					j++
					continue
				case rs[j] == '`', rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(':
					flag("command substitution")
				}
				raw, value = append(raw, rs[j]), append(value, rs[j])
			}
			if j == len(rs) {
				flag("an unclosed quote")
			} else {
				raw = append(raw, '"')
			}
			add(string(raw), string(value))
			i = j
		case '`':
			flag("command substitution")
			add("`", "`")
		case '$':
			if next == '(' {
				flag("command substitution")
			}
			add("$", "$")
		case '(', ')':
			if !strings.HasSuffix(cur.raw, "$") && !strings.HasSuffix(cur.raw, "<") {
				flag("a subshell")
			}
			add(string(c), string(c))
		case '<', '>':
			cur.redirect = true
			add(string(c), string(c))
		default:
			add(string(c), string(c))
		}
	}
	endPart()
	return parts, problem
}

var (
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// Redirects that can't change files: between output streams, or to /dev/null.
	harmlessRedirect = regexp.MustCompile(`^([0-9]*>&[0-9]+|(&|[0-9]*)>>?/dev/null)$`)
	redirectOnly     = regexp.MustCompile(`^(&|[0-9]*)>>?$`)
)

// finishPart checks one simple command's words, drops harmless redirects and
// returns the values of the rest.
func finishPart(words []word, flag func(string)) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w.redirect {
			switch {
			case harmlessRedirect.MatchString(w.raw):
				continue
			case redirectOnly.MatchString(w.raw) && i+1 < len(words) && words[i+1].raw == "/dev/null":
				i++
				continue
			}
			flag("a redirect")
		}
		if len(out) == 0 {
			if assignment.MatchString(w.raw) {
				flag("a variable assignment")
			}
			if strings.Contains(w.raw, "$") {
				flag("a variable as the command")
			}
		}
		out = append(out, w.value)
	}
	return out
}
