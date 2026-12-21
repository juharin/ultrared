package permission

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// word is one shell word: its value after quotes and escapes are removed, and
// its raw text, for the checks that care how it was written.
type word struct {
	value, raw string
	redirect   bool // has an unquoted < or >
	wild       bool // the shell expands it: $..., a glob or a brace, so it may become any words
	brace      bool // has an unquoted {, which may start a brace expansion
	subshell   bool // is a (...) subshell, whose commands are parts of their own
}

// shellWord is a word of a split command: its text, and whether the shell
// will expand it into something else.
type shellWord struct {
	value string
	wild  bool
}

// expansionStart reports whether r, after a $, starts an expansion: $x,
// ${x}, $1, $@ and the like. A $ before anything else is just a character.
func expansionStart(r rune) bool {
	return r == '_' || r == '{' || unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("@*#?$!-", r)
}

// splitCommand splits a shell command into simple commands, each a list of
// words, the way sh would split it at ;, &, &&, ||, | and newlines, honoring
// quotes and backslashes. It doesn't expand anything. The commands inside
// substitutions ($(...), backticks, <(...)) and subshells are split out as
// parts of their own, so rules see them. problem names the first thing in
// the command that rules can't vet (see the package comment); the parts are
// still returned, so deny rules can be checked against them.
func splitCommand(cmd string) (parts [][]shellWord, problems []string) {
	var (
		cur   word
		inCur bool // cur has started, even if empty ("" is a word)
		words []word
	)
	flag := func(p string) {
		if !slices.Contains(problems, p) {
			problems = append(problems, p)
		}
	}
	endWord := func() {
		if cur.brace && strings.Contains(cur.raw, "}") && (strings.Contains(cur.raw, ",") || strings.Contains(cur.raw, "..")) {
			cur.wild = true // {a,b} or {1..3}
		}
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
	// nested splits the commands inside rs[from:end], e.g. the text of a
	// $(...), into parts of their own, so rules see them too. end is the
	// closing character's index, len(rs) if there is none. It returns
	// rs[start:end+1], the text as written.
	nested := func(start, from, end int) []rune {
		if end >= len(rs) {
			flag("an unclosed substitution or subshell")
		}
		inner, innerProblems := splitCommand(string(rs[from:min(end, len(rs))]))
		for _, p := range innerProblems {
			flag(p)
		}
		parts = append(parts, inner...)
		return rs[start:min(end+1, len(rs))]
	}
	substitution := func(start, from, end int) []rune {
		flag("command substitution")
		return nested(start, from, end)
	}
	// arithmetic handles $((...)) starting at rs[start] and closed at
	// rs[end]. It yields a number, so the word doesn't become other words,
	// unless a command substitution inside it runs something; that is split
	// out like any other.
	arithmetic := func(start, end int) string {
		flag("arithmetic expansion")
		inner := string(rs[min(start+3, len(rs)):max(min(end-1, len(rs)), min(start+3, len(rs)))])
		if strings.Contains(inner, "$(") || strings.Contains(inner, "`") {
			cur.wild = true
			sub, subProblems := splitCommand("echo " + inner)
			for _, p := range subProblems {
				flag(p)
			}
			parts = append(parts, sub...)
		}
		if end >= len(rs) {
			flag("an unclosed substitution or subshell")
		}
		return string(rs[start:min(end+1, len(rs))])
	}

	// Here-documents whose bodies start after the current line.
	type hereDoc struct {
		delim         string
		quoted, strip bool // quoted: no expansion in the body; strip: <<- drops leading tabs
	}
	var docs []hereDoc
	// bodies skips the bodies of docs, which start at rs[from]. An unquoted
	// body is input with $(...) and backticks expanded, so the commands in
	// those are parts too; the rest is not commands. It returns the index of
	// the last character read.
	bodies := func(from int) int {
		i := from
		for _, d := range docs {
			start, end := i, len(rs)
			for line := i; line < len(rs); {
				eol := line
				for eol < len(rs) && rs[eol] != '\n' {
					eol++
				}
				text := string(rs[line:eol])
				if d.strip {
					text = strings.TrimLeft(text, "\t")
				}
				if text == d.delim {
					end, i = line, eol+1
					break
				}
				line = eol + 1
			}
			if end == len(rs) {
				flag("an unclosed here-document")
				i = len(rs)
			}
			if d.quoted {
				continue
			}
			for k := start; k < end; k++ {
				switch {
				case rs[k] == '\\':
					k++
				case rs[k] == '$' && k+1 < end && rs[k+1] == '(':
					close := closing(rs, k+1)
					substitution(k, k+2, close)
					k = close
				case rs[k] == '`':
					close := closingBacktick(rs, k)
					substitution(k, k+1, close)
					k = close
				}
			}
		}
		docs = nil
		return i - 1
	}

	for i := 0; i < len(rs); i++ {
		c := rs[i]
		next := rune(0)
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		switch c {
		case '#':
			if inCur { // mid-word, # is a letter: a#b
				add("#", "#")
				break
			}
			// A comment, to the end of the line, as in the shell. The
			// newline still ends the part (and starts here-document bodies).
			for i+1 < len(rs) && rs[i+1] != '\n' {
				i++
			}
		case ' ', '\t', '\r':
			endWord()
		case '\n':
			endPart()
			if len(docs) > 0 {
				i = bodies(i + 1)
			}
		case ';', '|':
			endPart()
		case '&':
			if strings.HasSuffix(cur.raw, ">") || next == '>' { // 2>&1, &>/dev/null
				add("&", "&")
			} else {
				endPart()
			}
		case '\\':
			switch next {
			case 0:
			case '\n': // a line continuation: the shell removes both
				i++
			default:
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
				case rs[j] == '\\' && j+1 < len(rs) && rs[j+1] == '\n': // a line continuation
					j++
					continue
				case rs[j] == '\\' && j+1 < len(rs) && strings.ContainsRune("$`\"\\", rs[j+1]):
					raw, value = append(raw, rs[j], rs[j+1]), append(value, rs[j+1])
					j++
					continue
				case rs[j] == '`':
					end := closingBacktick(rs, j)
					text := substitution(j, j+1, end)
					raw, value = append(raw, text...), append(value, text...)
					cur.wild = true
					j = min(end, len(rs)-1)
					continue
				case rs[j] == '$' && j+2 < len(rs) && rs[j+1] == '(' && rs[j+2] == '(':
					end := closing(rs, j+1)
					text := []rune(arithmetic(j, end))
					raw, value = append(raw, text...), append(value, text...)
					j = min(end, len(rs)-1)
					continue
				case rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(':
					end := closing(rs, j+1)
					text := substitution(j, j+2, end)
					raw, value = append(raw, text...), append(value, text...)
					cur.wild = true
					j = min(end, len(rs)-1)
					continue
				case rs[j] == '$' && j+1 < len(rs) && expansionStart(rs[j+1]):
					flag("a variable expansion")
					cur.wild = true
				}
				raw, value = append(raw, rs[j]), append(value, rs[j])
			}
			if j >= len(rs) {
				flag("an unclosed quote")
			} else {
				raw = append(raw, '"')
			}
			add(string(raw), string(value))
			i = j
		case '`':
			end := closingBacktick(rs, i)
			text := string(substitution(i, i+1, end))
			add(text, text)
			cur.wild = true
			i = end
		case '$':
			switch {
			case next == '(' && i+2 < len(rs) && rs[i+2] == '(':
				end := closing(rs, i+1)
				text := arithmetic(i, end)
				add(text, text)
				i = end
			case next == '(':
				end := closing(rs, i+1)
				text := string(substitution(i, i+2, end))
				add(text, text)
				cur.wild = true
				i = end
			case next == '\'':
				end, value, wild := ansiC(rs, i+1)
				if end == len(rs) {
					flag("an unclosed quote")
				}
				if wild {
					flag("an ANSI-C escape")
					cur.wild = true
				}
				add(string(rs[i+1:min(end+1, len(rs))]), value) // raw without $: no expansion
				i = end
			case next == '"':
				// $"..." is "..." translated to the locale: the " comes next.
			case expansionStart(next):
				flag("a variable expansion")
				add("$", "$")
				cur.wild = true
			default:
				add("$", "$")
			}
		case '(':
			flag("a subshell")
			end := closing(rs, i)
			text := string(nested(i, i+1, end)) // its commands are checked as parts
			cur.subshell = !inCur
			add(text, text)
			i = end
		case '*', '?', '[': // globs: expanded, but harmless in arguments
			add(string(c), string(c))
			cur.wild = true
		case '{':
			add("{", "{")
			cur.brace = true
		case ')':
			flag("a subshell")
			add(")", ")")
		case '<', '>':
			if c == '<' && next == '<' && (i+2 >= len(rs) || rs[i+2] != '<') {
				// A here-document: <<WORD, <<-WORD, <<'WORD'. Its body
				// follows the line, read by bodies at the newline.
				flag("a here-document")
				if strings.Trim(cur.raw, "0123456789") == "" {
					cur, inCur = word{}, false // an fd: 0<<EOF
				} else {
					endWord()
				}
				j := i + 2
				d := hereDoc{strip: j < len(rs) && rs[j] == '-'}
				if d.strip {
					j++
				}
				for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
					j++
				}
				// The delimiter is one shell word, and quotes may hold
				// spaces: <<'END DOC' ends at a line "END DOC".
				var delim []rune
			word:
				for ; j < len(rs); j++ {
					switch r := rs[j]; {
					case r == '\'' || r == '"':
						d.quoted = true
						for j++; j < len(rs) && rs[j] != r; j++ {
							if r == '"' && rs[j] == '\\' && j+1 < len(rs) && strings.ContainsRune("$`\"\\", rs[j+1]) {
								j++
							}
							delim = append(delim, rs[j])
						}
						if j == len(rs) {
							flag("an unclosed quote")
						}
					case r == '\\':
						d.quoted = true
						if j+1 < len(rs) {
							j++
							delim = append(delim, rs[j])
						}
					case strings.ContainsRune(" \t\n;&|<>()", r):
						break word
					default:
						delim = append(delim, r)
					}
				}
				d.delim = string(delim)
				docs = append(docs, d)
				i = j - 1
				break
			}
			cur.redirect = true
			if next != '(' {
				add(string(c), string(c))
				break
			}
			flag("process substitution")
			end := closing(rs, i+1)
			text := string(nested(i, i+2, end))
			add(text, text)
			cur.wild = true
			i = end
		default:
			add(string(c), string(c))
		}
	}
	endPart()
	return parts, problems
}

// ansiC reads the $'...' quote whose ' is at rs[open], returning the index
// of the closing ' (or len(rs)) and the quoted text with its escapes
// decoded. Escapes that build a character from a code (\x70, \160, \u0070,
// \cA) aren't decoded: wild is then true, as the text may be anything.
func ansiC(rs []rune, open int) (end int, value string, wild bool) {
	simple := map[rune]rune{'a': '\a', 'b': '\b', 'e': 0x1b, 'E': 0x1b, 'f': '\f', 'n': '\n',
		'r': '\r', 't': '\t', 'v': '\v', '\\': '\\', '\'': '\'', '"': '"', '?': '?'}
	var out []rune
	j := open + 1
	for ; j < len(rs) && rs[j] != '\''; j++ {
		if rs[j] != '\\' || j+1 >= len(rs) {
			out = append(out, rs[j])
			continue
		}
		j++
		if r, ok := simple[rs[j]]; ok {
			out = append(out, r)
		} else {
			out = append(out, '\\', rs[j])
			wild = true
		}
	}
	return j, string(out), wild
}

// closing returns the index of the ) that closes the ( at rs[open], skipping
// quoted text, escapes, backticks and comments, or len(rs) if nothing closes
// it.
func closing(rs []rune, open int) int {
	depth := 0
	for j := open; j < len(rs); j++ {
		switch rs[j] {
		case '\\':
			j++
		case '\'':
			ansiC := j > 0 && rs[j-1] == '$' // $'...' has escapes, like \'
			for j++; j < len(rs) && rs[j] != '\''; j++ {
				if ansiC && rs[j] == '\\' {
					j++
				}
			}
		case '"', '`':
			q := rs[j]
			for j++; j < len(rs) && rs[j] != q; j++ {
				if rs[j] == '\\' {
					j++
				}
			}
		case '#':
			// A comment, as in the shell: at the start of a word it runs to
			// the end of the line, and a ) in it doesn't close anything.
			if j > open+1 && !strings.ContainsRune(" \t\n;&|()<>", rs[j-1]) {
				break
			}
			for j+1 < len(rs) && rs[j+1] != '\n' {
				j++
			}
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return j
			}
		}
	}
	return len(rs)
}

// closingBacktick returns the index of the backtick that closes the one at
// rs[open], or len(rs).
func closingBacktick(rs []rune, open int) int {
	for j := open + 1; j < len(rs); j++ {
		switch rs[j] {
		case '\\':
			j++
		case '`':
			return j
		}
	}
	return len(rs)
}

var (
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// Redirects that can't change files: between output streams, or to /dev/null.
	harmlessRedirect = regexp.MustCompile(`^([0-9]*>&[0-9]+|(&|[0-9]*)>>?/dev/null)$`)
	redirectOnly     = regexp.MustCompile(`^(&|[0-9]*)>>?$`)
)

// keywords are shell words that may come before a command without being
// it: compound-command keywords, and prefixes that just run the command
// after them. finishPart drops them, so rules see that command.
var keywords = map[string]bool{
	"if": true, "then": true, "elif": true, "else": true, "fi": true,
	"while": true, "until": true, "do": true, "done": true,
	"!": true, "{": true, "}": true, "esac": true,
	"time": true, "coproc": true, "exec": true, "command": true, "builtin": true, "nohup": true,
}

// prefixes are the keywords that run the command after them and take
// options of their own (time -p, exec -a NAME, nohup --).
var prefixes = map[string]bool{"time": true, "exec": true, "command": true, "builtin": true, "nohup": true}

// dropOptions drops a prefix's options from the front of words: words that
// start with "-", up to and including "--", and the NAME after exec's -a.
func dropOptions(prefix string, words []word) []word {
	for len(words) > 0 && words[0].raw == words[0].value && strings.HasPrefix(words[0].value, "-") {
		opt := words[0].value
		words = words[1:]
		if opt == "--" {
			break
		}
		if prefix == "exec" && !strings.HasPrefix(opt, "--") && strings.Contains(opt, "a") && len(words) > 0 {
			words = words[1:]
		}
	}
	return words
}

// leading reports whether w is a keyword or an assignment that may stand in
// front of a command, flagging an assignment.
func leading(w word, flag func(string)) bool {
	switch {
	case w.raw == w.value && keywords[w.value]:
		return true
	case assignment.MatchString(w.raw):
		flag("a variable assignment")
		return true
	}
	return false
}

// finishPart checks one simple command's words, drops harmless redirects and
// leading shell keywords, and returns the rest.
func finishPart(words []word, flag func(string)) []shellWord {
	var kept []word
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
		if w.subshell {
			continue // its commands are parts already
		}
		kept = append(kept, w)
	}
	// Keywords and assignments (FOO=1 git push) in front of the command go,
	// so rules see the command. A keyword counts only as written plainly:
	// "if" quoted is a command. An assignment still asks: it changes what
	// the command does in ways rules can't see.
	for len(kept) > 0 && leading(kept[0], flag) {
		w := kept[0]
		kept = kept[1:]
		if prefixes[w.value] && w.raw == w.value {
			kept = dropOptions(w.value, kept)
		}
	}
	if len(kept) > 0 && kept[0].raw == kept[0].value {
		switch kept[0].value {
		case "for", "select":
			// A loop header runs nothing itself; any $(...) in it is
			// already a part of its own, and the body follows "do".
			return nil
		case "case":
			// Its patterns and commands share parts in ways this split
			// doesn't follow. A single expanding word stands for any
			// command, so deny rules make it ask, even with -yolo.
			flag("a case statement")
			return []shellWord{{value: "case", wild: true}}
		}
	}
	var out []shellWord
	for _, w := range kept {
		if len(out) == 0 {
			if strings.Contains(w.raw, "$") {
				flag("a variable as the command")
			}
		}
		out = append(out, shellWord{w.value, w.wild})
	}
	return out
}
