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
// quotes and backslashes. It doesn't expand anything. The commands inside
// substitutions ($(...), backticks, <(...)) and subshells are split out as
// parts of their own, so rules see them. problem names the first thing in
// the command that rules can't vet (see the package comment); the parts are
// still returned, so deny rules can be checked against them.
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
	// nested splits the commands inside rs[from:end], e.g. the text of a
	// $(...), into parts of their own, so rules see them too. end is the
	// closing character's index, len(rs) if there is none. It returns
	// rs[start:end+1], the text as written.
	nested := func(start, from, end int) []rune {
		if end >= len(rs) {
			flag("an unclosed substitution or subshell")
		}
		inner, _ := splitCommand(string(rs[from:min(end, len(rs))]))
		parts = append(parts, inner...)
		return rs[start:min(end+1, len(rs))]
	}
	substitution := func(start, from, end int) []rune {
		flag("command substitution")
		return nested(start, from, end)
	}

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
				case rs[j] == '`':
					end := closingBacktick(rs, j)
					text := substitution(j, j+1, end)
					raw, value = append(raw, text...), append(value, text...)
					j = min(end, len(rs)-1)
					continue
				case rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(':
					end := closing(rs, j+1)
					text := substitution(j, j+2, end)
					raw, value = append(raw, text...), append(value, text...)
					j = min(end, len(rs)-1)
					continue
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
			i = end
		case '$':
			if next != '(' {
				add("$", "$")
				break
			}
			end := closing(rs, i+1)
			text := string(substitution(i, i+2, end))
			add(text, text)
			i = end
		case '(':
			flag("a subshell")
			end := closing(rs, i)
			text := string(nested(i, i+1, end))
			add(text, text)
			i = end
		case ')':
			flag("a subshell")
			add(")", ")")
		case '<', '>':
			cur.redirect = true
			if next != '(' {
				add(string(c), string(c))
				break
			}
			flag("process substitution")
			end := closing(rs, i+1)
			text := string(nested(i, i+2, end))
			add(text, text)
			i = end
		default:
			add(string(c), string(c))
		}
	}
	endPart()
	return parts, problem
}

// closing returns the index of the ) that closes the ( at rs[open], skipping
// quoted text, escapes and backticks, or len(rs) if nothing closes it.
func closing(rs []rune, open int) int {
	depth := 0
	for j := open; j < len(rs); j++ {
		switch rs[j] {
		case '\\':
			j++
		case '\'':
			for j++; j < len(rs) && rs[j] != '\''; j++ {
			}
		case '"', '`':
			q := rs[j]
			for j++; j < len(rs) && rs[j] != q; j++ {
				if rs[j] == '\\' {
					j++
				}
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
