package permission

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

var knownTools = []string{"bash", "read_file", "write_file", "edit_file"}

func mustParse(t *testing.T, file string) *Policy {
	t.Helper()
	p, err := Parse([]byte(file), knownTools)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func bash(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return b
}

func file(path string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"path": path, "content": "x"})
	return b
}

const rules = `{
  "allow": ["bash(ls *)", "bash(cat *)", "bash(go test *)", "bash(git status)", "bash(cd *)",
            "edit_file(src/**)", "write_file(*.md)", "write_file(/tmp/**)"],
  "ask":   ["bash(go test -exec *)"],
  "deny":  ["bash(git push *)", "bash(rm -rf *)", "edit_file(src/secret/**)"]
}`

func TestDecide(t *testing.T) {
	p := mustParse(t, rules)
	for _, tc := range []struct {
		tool  string
		input json.RawMessage
		want  Action
	}{
		// Plain matches, and the default when nothing matches.
		{"bash", bash("ls"), Allow},
		{"bash", bash("ls -la src"), Allow},
		{"bash", bash("go test ./..."), Allow},
		{"bash", bash("go test"), Allow},
		{"bash", bash("git status"), Allow},
		{"bash", bash("git status --short"), Ask}, // no trailing *: exact words only
		{"bash", bash("gofmt -l ."), Ask},
		{"bash", bash("lsof"), Ask}, // words, not string prefixes
		{"bash", bash("  ls   -l  "), Allow},

		// Precedence: deny > ask > allow.
		{"bash", bash("git push origin main"), Deny},
		{"bash", bash("go test -exec sudo ./..."), Ask},
		{"bash", bash("rm -rf /"), Deny},

		// Compound commands: allowed only if every part is.
		{"bash", bash("cd src && go test ./..."), Allow},
		{"bash", bash("ls; cat a.txt | cat"), Allow},
		{"bash", bash("ls && gofmt -w ."), Ask},
		{"bash", bash("ls; rm -rf /"), Deny},
		{"bash", bash("ls || git push"), Deny},
		{"bash", bash("ls\nrm -rf x"), Deny},
		{"bash", bash("ls & rm -rf x"), Deny},
		{"bash", bash("go test ./... 2>&1 | cat"), Allow},
		{"bash", bash("ls 2>/dev/null"), Allow},
		{"bash", bash("ls;rm -rf x"), Deny},
		{"bash", bash("ls&&rm -rf x"), Deny},
		{"bash", bash("ls|rm -rf x"), Deny},
		{"bash", bash("ls >/dev/null 2>&1"), Allow},
		{"bash", bash("ls > /dev/null"), Allow},
		{"bash", bash("ls >&2"), Allow},
		{"bash", bash("ls >/dev/nullx"), Ask},
		{"bash", bash("ls >&/tmp/x"), Ask},
		{"bash", bash("ls 2>&1>out"), Ask},
		{"bash", bash("{ ls; }"), Allow}, // a group: the ls inside is what runs
		{"bash", bash(`cat "a"'b'c`), Allow},
		{"bash", bash(""), Ask},

		// Quotes: operators inside them are plain text.
		{"bash", bash(`cat "a;b.txt"`), Allow},
		{"bash", bash(`cat 'a && rm -rf x'`), Allow},
		{"bash", bash(`cat "a\" ; rm -rf x"`), Allow},
		{"bash", bash(`cat a\;rm`), Allow},
		{"bash", bash(`cat "unclosed`), Ask},

		// Things a rule can't vet never auto-allow, but deny still applies.
		{"bash", bash("ls $(rm -rf x)"), Deny}, // substitutions are split too, for deny rules
		{"bash", bash("ls `rm -rf x`"), Deny},
		{"bash", bash("ls $(pwd)"), Ask},
		{"bash", bash("ls `pwd`"), Ask},
		{"bash", bash(`cat "$(whoami)"`), Ask},
		{"bash", bash("cat <(ls)"), Ask},
		{"bash", bash("ls > out.txt"), Ask},
		{"bash", bash("cat < in.txt"), Ask},
		{"bash", bash("cat <<EOF\nx\nEOF"), Ask},
		{"bash", bash("$X ls"), Ask},
		{"bash", bash("FOO=1 ls"), Ask},
		{"bash", bash("(ls)"), Ask},
		{"bash", bash("ls $(pwd); git push"), Deny},
		{"bash", bash("cat '$(not a substitution)'"), Allow},

		// File tools match the path.
		{"edit_file", file("src/a.go"), Allow},
		{"edit_file", file("./src/pkg/b.go"), Allow},
		{"edit_file", file("src/secret/key.go"), Deny},
		{"edit_file", file("main.go"), Ask},
		{"edit_file", file("src/../main.go"), Ask},
		{"edit_file", file("../outside/src/a.go"), Ask},
		{"edit_file", file("/workspace/src/a.go"), Ask},
		{"write_file", file("README.md"), Allow},
		{"write_file", file("docs/README.md"), Ask}, // * stays within one directory
		{"write_file", file("/tmp/x/y"), Allow},     // absolute patterns match absolute paths

		// Paths that Windows reads as absolute or as leaving the workspace
		// (backslashes, drive letters, UNC) never match a pattern, on any OS.
		{"write_file", file(`C:\Users\me\README.md`), Ask},
		{"write_file", file(`C:/Users/me/README.md`), Ask},
		{"write_file", file(`C:README.md`), Ask},
		{"write_file", file(`..\outside\x.md`), Ask},
		{"write_file", file(`\\server\share\x.md`), Ask},
		{"write_file", file(`\x.md`), Ask},
		{"edit_file", file(`src\a.go`), Ask},
		{"read_file", file(`C:\secrets.txt`), Ask},
		{"read_file", file(`..\..\secrets.txt`), Ask},

		// Defaults: read_file inside the workspace is allowed, the rest asks.
		{"read_file", file("go.mod"), Allow},
		{"read_file", file("deep/er/x.go"), Allow},
		{"read_file", file("../x"), Ask},
		{"read_file", file("/etc/passwd"), Ask},
		{"write_file", file("a.txt"), Ask},
		{"unknown_tool", json.RawMessage(`{}`), Ask},
		{"bash", json.RawMessage(`not json`), Ask},
	} {
		got := p.Decide(tc.tool, tc.input)
		if got.Action != tc.want {
			t.Errorf("%s %s: %s (%s), want %s", tc.tool, tc.input, got.Action, got.Reason, tc.want)
		}
		if got.Reason == "" {
			t.Errorf("%s %s: no reason given", tc.tool, tc.input)
		}
	}
}

func TestDecideReasons(t *testing.T) {
	p := mustParse(t, rules)
	for _, tc := range []struct {
		input json.RawMessage
		want  string
	}{
		{bash("git push"), "deny bash(git push *)"},
		{bash("ls"), "allow bash(ls *)"},
		{bash("gofmt -l ."), "no rule"},
		{bash("ls $(pwd)"), "command substitution"},
		{bash("ls > x"), "redirect"},
	} {
		if got := p.Decide("bash", tc.input); !strings.Contains(got.Reason, tc.want) {
			t.Errorf("%s: reason %q, want it to mention %q", tc.input, got.Reason, tc.want)
		}
	}
}

func TestBareToolRules(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash"], "deny": ["write_file", "bash(git push *)"]}`)
	for _, tc := range []struct {
		tool  string
		input json.RawMessage
		want  Action
	}{
		{"bash", bash("anything $(at all) > x"), Allow},
		{"bash", bash("ls && git push"), Deny}, // deny patterns still beat a bare allow
		{"write_file", file("a.md"), Deny},
		{"edit_file", file("a.md"), Ask},
	} {
		if got := p.Decide(tc.tool, tc.input); got.Action != tc.want {
			t.Errorf("%s %s: %s (%s), want %s", tc.tool, tc.input, got.Action, got.Reason, tc.want)
		}
	}
}

func TestYolo(t *testing.T) {
	p := mustParse(t, rules)
	p.Yolo = true
	for _, tc := range []struct {
		input json.RawMessage
		want  Action
	}{
		// With deny rules, a command no rule matches still asks.
		{bash("gofmt -w ."), Ask},
		{bash("ls $(pwd)"), Ask},
		{bash("go test -exec x ./..."), Allow},
		{bash("git push"), Deny},
		// Deny rules see inside substitutions and subshells, so -yolo can't
		// be used to run a denied command through one.
		{bash("echo $(git push origin main)"), Deny},
		{bash("echo `git push origin main`"), Deny},
		{bash(`echo "$(git push origin main)"`), Deny},
		{bash("echo \"`git push`\""), Deny},
		{bash("echo $(echo $(git push))"), Deny},
		{bash(`echo $(echo ")" ; git push)`), Deny},
		{bash("cat <(git push)"), Deny},
		{bash("cat >(git push)"), Deny},
		{bash("(git push)"), Deny},
		{bash("( cd x && git push origin )"), Deny},
		{bash("echo $(git push"), Deny}, // unclosed: the rest is still read
		{bash("echo '$(git push)'"), Ask},
		{bash("echo $((1 + 2))"), Ask},
		{bash("ls $((1 + 2))"), Allow},
		{bash("ls '$(git push)'"), Allow},
	} {
		if got := p.Decide("bash", tc.input); got.Action != tc.want {
			t.Errorf("yolo %s: %s, want %s", tc.input, got.Action, tc.want)
		}
	}
}

func TestDefaultPolicy(t *testing.T) {
	p := Default()
	if got := p.Decide("read_file", file("a.go")).Action; got != Allow {
		t.Errorf("read_file: %s", got)
	}
	if got := p.Decide("bash", bash("ls")).Action; got != Ask {
		t.Errorf("bash: %s", got)
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{`{"allow": ["bash(ls"]}`, "bash(ls"},
		{`{"allow": ["bsh(ls *)"]}`, "unknown tool"},
		{`{"allow": ["bash()"]}`, "empty pattern"},
		{`{"allow": ["bash(ls *) x"]}`, "bash(ls *) x"},
		{`{"alow": ["bash"]}`, "alow"},
		{`{"allow": ["edit_file(src/[)"]}`, "pattern"},
		{`not json`, "invalid"},
		{"{\"allow\": [\"bash\"]}\n{\"deny\": [\"bash(git push *)\"]}", "after the rules"},
		{`{"allow": ["bash"]} x`, "after the rules"},
		{`{"allow": ["bash"]}]`, "after the rules"},
		{``, "invalid"},
	} {
		_, err := Parse([]byte(tc.file), knownTools)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse(%s) error = %v, want one mentioning %q", tc.file, err, tc.want)
		}
	}
}

// With Resolve set, a path call is decided on the path as written and on
// where it really leads, and the stricter answer wins, so a symlink can't
// turn an ask or a deny into an allow.
func TestDecideResolvesPaths(t *testing.T) {
	p := mustParse(t, rules)
	links := map[string]string{
		"src/out":     "/home/me/.ssh/id_rsa", // leads outside the workspace
		"src/secret2": "src/secret/key.go",    // leads to a denied path
		"src/fine":    "src/real.go",          // stays allowed
		"notes.md":    "src/x.md",             // written path asks, real one allowed: asks
		"x.md":        "/tmp/x",               // both the written and the real path are allowed
		"src/broken":  "",                     // can't be resolved
		"src/winlike": `C:\Users\me\x`,        // real path matches nothing
	}
	p.Resolve = func(path string) (string, error) {
		if real, ok := links[path]; ok {
			if real == "" {
				return "", errors.New("permission denied")
			}
			return real, nil
		}
		return path, nil
	}
	for _, tc := range []struct {
		tool, path string
		want       Action
		reason     string
	}{
		{"edit_file", "src/a.go", Allow, "allow edit_file(src/**)"},
		{"edit_file", "src/out", Ask, "/home/me/.ssh/id_rsa"},
		{"read_file", "src/out", Ask, "/home/me/.ssh/id_rsa"},
		{"edit_file", "src/secret2", Deny, "deny edit_file(src/secret/**)"},
		{"edit_file", "src/fine", Allow, "allow edit_file(src/**)"},
		{"edit_file", "notes.md", Ask, "no rule"},
		{"write_file", "x.md", Allow, "allow write_file(*.md)"},
		{"edit_file", "src/broken", Ask, "permission denied"},
		{"edit_file", "src/winlike", Ask, `C:\Users\me\x`},
	} {
		got := p.Decide(tc.tool, file(tc.path))
		if got.Action != tc.want || !strings.Contains(got.Reason, tc.reason) {
			t.Errorf("%s %s: %s (%s), want %s mentioning %q", tc.tool, tc.path, got.Action, got.Reason, tc.want, tc.reason)
		}
	}
	// Bash commands aren't resolved; their paths are the sandbox's business.
	if got := p.Decide("bash", bash("cat src/out")); got.Action != Allow {
		t.Errorf("bash cat: %s (%s)", got.Action, got.Reason)
	}
}

// Words the shell expands can turn into anything. A $ expansion always
// asks. And a command that could match a deny rule once expanded (a $
// expansion, a glob or a brace standing for any words) asks even under
// -yolo, so expansions can't slip a denied command through.
func TestExpansions(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(git *)", "bash(ls *)", "bash(cat *)", "bash(echo *)"], "deny": ["bash(git push *)"]}`)
	for _, tc := range []struct {
		cmd        string
		want, yolo Action
	}{
		{"git ${x:=push} origin main", Ask, Ask},
		{"git $x origin main", Ask, Ask},
		{`git "$x" origin`, Ask, Ask},
		{"x=push; git $x origin", Ask, Ask},
		{"$X origin", Ask, Ask}, // X could be "git push"
		{"git pu* origin", Ask, Ask},
		{"git pu?h origin", Ask, Ask},
		{"git pu[s]h origin", Ask, Ask},
		{"git {push,} origin", Ask, Ask},
		{"git $(echo push) origin", Ask, Ask},
		{"git status $x", Ask, Allow}, // can't become push: an ordinary ask
		{"ls $HOME", Ask, Allow},
		{`ls "$HOME"`, Ask, Allow},
		{"ls ${HOME}/src", Ask, Allow},
		{"ls $1", Ask, Allow},
		{"ls $@", Ask, Allow},
		{"echo $((1 + 2))", Ask, Allow},
		{"{ ls; }", Allow, Allow},
		{"(ls)", Ask, Allow},
		{"ls '$HOME'", Allow, Allow},
		{`ls \$HOME`, Allow, Allow},
		{"cat a$", Allow, Allow},  // a lone $ is just a character
		{"ls *.go", Allow, Allow}, // globs in arguments are fine for allow rules
		{"ls {a,b}.go", Allow, Allow},
		{"git add *.go", Allow, Allow},
		{"git status", Allow, Allow},
		{"git push", Deny, Deny},
		{"git push $x", Deny, Deny},
	} {
		p.Yolo = false
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.want)
		}
		p.Yolo = true
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.yolo {
			t.Errorf("yolo %s: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.yolo)
		}
	}
}

// Shell keywords in front of a command don't hide it: the command behind
// them is what rules see.
func TestShellKeywords(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(git *)", "bash(ls *)", "bash(cat *)"], "deny": ["bash(git push *)"]}`)
	for _, tc := range []struct {
		cmd        string
		want, yolo Action
	}{
		{"if true; then git push origin main; fi", Deny, Deny},
		{"if git push; then ls; fi", Deny, Deny},
		{"if ! git push; then ls; fi", Deny, Deny},
		{"if ls; then ls; elif ls; then git push; else ls; fi", Deny, Deny},
		{"while true; do git push; done", Deny, Deny},
		{"until false; do git push; done", Deny, Deny},
		{"for i in 1 2; do git push; done", Deny, Deny},
		{"for i in $(git push); do ls; done", Deny, Deny},
		{"select x in a; do git push; done", Deny, Deny},
		{"! git push", Deny, Deny},
		{"{ git push; }", Deny, Deny},
		{"time git push", Deny, Deny},
		{"coproc git push", Deny, Deny},
		{"exec git push", Deny, Deny},
		{"command git push", Deny, Deny},
		{"nohup git push", Deny, Deny},
		{"case x in *) git push;; esac", Ask, Ask}, // not followed: asks, even with -yolo
		{"if git status; then ls; fi", Allow, Allow},
		{"for f in a b; do cat $f; done", Ask, Allow},
		{"while ls; do git status; done", Allow, Allow},
		{"if x=1; then ls; fi", Ask, Ask}, // the assignment behind if is still seen
		// Assignments in front of a command are dropped too, and still ask.
		{"GIT_CONFIG_NOSYSTEM=1 git push origin main", Deny, Deny},
		{"A=1 B='x y' git push", Deny, Deny},
		{"if A=1 git push; then ls; fi", Deny, Deny},
		{"A=1 time B=2 git push", Deny, Deny},
		{"FOO=1 ls", Ask, Ask}, // with deny rules, assignments ask even with -yolo
		{"FOO=1 git status", Ask, Ask},
		{"FOO=1", Ask, Ask},
		{"'A=1' git push", Ask, Ask}, // quoted: a command named A=1, which no rule knows
		// Prefixes' own options go with them.
		{"time -p git push origin main", Deny, Deny},
		{"command -p git push", Deny, Deny},
		{"exec -c git push", Deny, Deny},
		{"exec -l git push", Deny, Deny},
		{"exec -a name git push", Deny, Deny},
		{"exec -cl -a name git push", Deny, Deny},
		{"nohup -- git push", Deny, Deny},
		{"time -p ls", Allow, Allow},
		{"command -v git", Allow, Allow}, // checked as git: harmless, it only prints a path
		// ANSI-C ($'...') and locale ($"...") quoting are quotes too.
		{"$'git' push origin main", Deny, Deny},
		{"git $'push'", Deny, Deny},
		{"git $'pu'sh", Deny, Deny},
		{"git $\"push\"", Deny, Deny},
		{"git $'it\\'s' push", Allow, Allow}, // \' doesn't end the quote: one word, "it's"
		{"git $'\\x70ush'", Ask, Ask},        // \x70 is p: could be push, asks even with -yolo
		{"git $'pu\\nsh'", Allow, Allow},     // a newline inside: not push
		{"echo $(echo $'a\\')'; git push)", Deny, Deny},
		{"ls $'a b'", Allow, Allow},
		// A backslash-newline is a line continuation: the shell removes it.
		{"git \\\npush origin main", Deny, Deny},
		{"gi\\\nt push", Deny, Deny},
		{"git pu\\\nsh", Deny, Deny},
		{"git \"pu\\\nsh\"", Deny, Deny},
		{"ls \\\n  -la", Allow, Allow},
		{"git 'pu\\\nsh'", Allow, Allow}, // in single quotes it stays, so it isn't push
	} {
		p.Yolo = false
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.want)
		}
		p.Yolo = true
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.yolo {
			t.Errorf("yolo %s: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.yolo)
		}
	}
}

// With deny rules, -yolo runs a bash command unasked only if rules match
// every part of it: a command no rule knows could be a denied one in
// disguise (sh -c, env, node -e).
func TestStrictYolo(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(git status *)", "bash(ls *)", "bash(cat *)", "bash(echo *)"], "ask": ["bash(rm *)"], "deny": ["bash(git push *)"]}`)
	for _, tc := range []struct {
		cmd        string
		want, yolo Action
	}{
		{"sh -c 'git push'", Ask, Ask},
		{"env git push", Ask, Ask},
		{"echo origin | xargs git push", Ask, Ask},
		{"node -e 'require(\"child_process\").execSync(\"git push\")'", Ask, Ask},
		{"ls; make deploy", Ask, Ask},
		{"echo $(sh -c x)", Ask, Ask},
		{"GIT_EXTERNAL_DIFF=x git status", Ask, Ask}, // an assignment can make an allowed command run anything
		{"echo $(FOO=1 ls)", Ask, Ask},
		{"ls $HOME", Ask, Allow},
		{"git status > out.txt", Ask, Allow},
		{"echo $(git status)", Ask, Allow},
		{"rm x", Ask, Allow}, // an ask rule knows the command
		{"ls && cat a", Allow, Allow},
		{"git push", Deny, Deny},
	} {
		p.Yolo = false
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.want)
		}
		p.Yolo = true
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.yolo {
			t.Errorf("yolo %s: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.yolo)
		}
	}

	// Any deny rule makes it strict: bash could read the file read_file may not.
	p = mustParse(t, `{"allow": ["bash(ls *)"], "deny": ["read_file(.env)"]}`)
	p.Yolo = true
	if got := p.Decide("bash", bash("cat .env")); got.Action != Ask {
		t.Errorf("cat .env with a read_file deny: %s (%s), want ask", got.Action, got.Reason)
	}
	if got := p.Decide("write_file", json.RawMessage(`{"path": "a.txt", "content": ""}`)); got.Action != Allow {
		t.Errorf("write_file under -yolo: %s (%s), want allow", got.Action, got.Reason)
	}

	// Without deny rules, -yolo runs everything.
	p = mustParse(t, `{"allow": ["bash(ls *)"]}`)
	p.Yolo = true
	for _, cmd := range []string{"sh -c 'git push'", "FOO=1 make", "rm -rf build"} {
		if got := p.Decide("bash", bash(cmd)); got.Action != Allow {
			t.Errorf("no deny rules, yolo %s: %s (%s), want allow", cmd, got.Action, got.Reason)
		}
	}
}

// A path that can't be resolved may lead anywhere: it asks, even with
// -yolo, where an allowed write through a dangling link could otherwise
// land outside the workspace.
func TestUnresolvedPathAsksUnderYolo(t *testing.T) {
	p := mustParse(t, `{"allow": ["write_file(src/**)"]}`)
	p.Yolo = true
	p.Resolve = func(path string) (string, error) {
		if path == "src/out" {
			return "", errors.New("too many links")
		}
		return path, nil
	}
	in := json.RawMessage(`{"path": "src/out", "content": ""}`)
	if got := p.Decide("write_file", in); got.Action != Ask {
		t.Errorf("unresolved src/out under -yolo: %s (%s), want ask", got.Action, got.Reason)
	}
	in = json.RawMessage(`{"path": "src/a.go", "content": ""}`)
	if got := p.Decide("write_file", in); got.Action != Allow {
		t.Errorf("src/a.go under -yolo: %s (%s), want allow", got.Action, got.Reason)
	}
}

// An ask suggests the rules that would allow the call, so a client can offer
// "always allow"; only rules that really would allow it.
func TestSuggest(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(ls *)", "bash(git status *)"], "ask": ["bash(rm *)"],
		"deny": ["bash(git push *)", "write_file(src/secret/**)"]}`)
	for _, tc := range []struct {
		tool  string
		input json.RawMessage
		want  []string
	}{
		{"bash", bash("go test ./..."), []string{"bash(go test *)"}},
		{"bash", bash("ls; make deploy"), []string{"bash(make deploy *)"}},
		{"bash", bash("npm install && npm test"), []string{"bash(npm install *)", "bash(npm test *)"}},
		{"bash", bash("python3 x.py"), []string{"bash(python3 x.py)"}},
		{"bash", bash("./run.sh --fast"), []string{"bash(./run.sh --fast)"}},
		{"bash", bash("make"), []string{"bash(make)"}},
		{"bash", bash("rm -rf build"), nil},                    // an ask rule: an allow can't override it
		{"bash", bash("ls $HOME"), nil},                        // expansion: rules can't allow it
		{"bash", bash("FOO=1 make"), nil},                      // an assignment
		{"bash", bash("git $x origin"), nil},                   // could be a denied command
		{"bash", bash("echo 'a b'"), []string{"bash(echo *)"}}, // read-only: any arguments
		{"bash", bash("make 'a b'"), nil},                      // a word with a space: no rule says it
		{"bash", bash("sh -c 'git push'"), nil},                // the same
		{"bash", bash("grep -r '*.go' ."), []string{"bash(grep *)"}},
		{"bash", bash("make '*.go'"), nil}, // a * in a word would be a glob
		{"bash", bash("git push"), nil},    // denied
		{"bash", bash("ls"), nil},          // allowed already
		{"write_file", file("docs/a.md"), []string{"write_file(docs/**)"}},
		{"write_file", file("docs/sub/a.md"), []string{"write_file(docs/sub/**)"}},
		{"write_file", file("notes.md"), []string{"write_file(notes.md)"}},
		{"write_file", file("./notes.md"), []string{"write_file(notes.md)"}},
		{"write_file", file("src/secret/k"), nil}, // denied
		{"write_file", file("/etc/x"), nil},       // outside the workspace
		{"write_file", file("../x"), nil},
		{"write_file", file("a*b.md"), nil},
	} {
		d := p.Decide(tc.tool, tc.input)
		if !slices.Equal(d.Suggest, tc.want) {
			t.Errorf("%s %s: suggest %q, want %q (%s: %s)", tc.tool, tc.input, d.Suggest, tc.want, d.Action, d.Reason)
		}
	}

	// A path that leads outside the workspace gets no suggestion.
	p.Resolve = func(path string) (string, error) {
		if path == "src/out" {
			return "/etc/passwd", nil
		}
		return path, nil
	}
	if d := p.Decide("write_file", file("src/out")); d.Suggest != nil {
		t.Errorf("src/out leading outside: suggest %q, want none", d.Suggest)
	}
}

// Commands that only read get "cmd *": an exact rule like "ls -la" would
// hardly ever match again, and their arguments are paths, not subcommands.
// Session f71ed7d73a3e asked for ls, cd, head and wc again and again.
func TestSuggestReadOnly(t *testing.T) {
	p := mustParse(t, `{"deny": ["bash(git push *)"]}`)
	for _, tc := range []struct {
		cmd  string
		want []string
	}{
		{"ls -la", []string{"bash(ls *)"}},
		{"ls kanban devsite", []string{"bash(ls *)"}}, // not a subcommand
		// cd changes where the commands after it run, so cd * would let
		// an allowed command run anywhere: it stays exact.
		{"cd /workspace", []string{"bash(cd /workspace)"}},
		{"cd /workspace/kanban && ls node_modules | wc -l", []string{"bash(cd /workspace/kanban)", "bash(ls *)", "bash(wc *)"}},
		{"head -30 src/App.test.jsx", []string{"bash(head *)"}},
		{"cat kanban/package.json", []string{"bash(cat *)"}},
		{"pwd", []string{"bash(pwd *)"}},
		// Not read-only: kept exact, or command and subcommand.
		{"rm -rf build", []string{"bash(rm -rf build)"}},
		{"sort -o out.txt in.txt", []string{"bash(sort -o out.txt in.txt)"}}, // sort -o writes
		{"find . -delete", []string{"bash(find . -delete)"}},
		{"sed -i x a.txt", []string{"bash(sed -i x a.txt)"}},
		{"rg --pre ./x foo", []string{"bash(rg --pre ./x foo)"}}, // --pre runs a program
		{"go test ./...", []string{"bash(go test *)"}},
	} {
		d := p.Decide("bash", bash(tc.cmd))
		if !slices.Equal(d.Suggest, tc.want) {
			t.Errorf("%s: suggest %q, want %q (%s: %s)", tc.cmd, d.Suggest, tc.want, d.Action, d.Reason)
		}
	}
}

// Session rules added with Allow work like allow rules from the file:
// deny and ask rules still beat them.
func TestAllow(t *testing.T) {
	p := mustParse(t, `{"ask": ["bash(rm *)"], "deny": ["bash(git push *)"]}`)
	p.Yolo = true // with a deny rule, unknown commands ask even so
	if d := p.Decide("bash", bash("go test ./...")); d.Action != Ask {
		t.Fatalf("before: %s (%s), want ask", d.Action, d.Reason)
	}
	for _, r := range []string{"bash(go test *)", "bash(git *)", "bash(rm *)", "write_file(docs/**)"} {
		if err := p.Allow(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		tool  string
		input json.RawMessage
		want  Action
	}{
		{"bash", bash("go test ./..."), Allow},
		{"bash", bash("git status"), Allow},
		{"bash", bash("git push"), Deny}, // deny beats the session allow
		{"write_file", file("docs/a.md"), Allow},
	} {
		if d := p.Decide(tc.tool, tc.input); d.Action != tc.want {
			t.Errorf("%s %s: %s (%s), want %s", tc.tool, tc.input, d.Action, d.Reason, tc.want)
		}
	}
	p.Yolo = false
	if d := p.Decide("bash", bash("rm x")); d.Action != Ask {
		t.Errorf("rm x: %s (%s), want ask: the ask rule beats the session allow", d.Action, d.Reason)
	}
	if d := p.Decide("bash", bash("go test ./...")); !strings.Contains(d.Reason, "go test *") {
		t.Errorf("reason %q, want it to name the session rule", d.Reason)
	}
	for _, bad := range []string{"bash(", "nope(x)", "bash()", "write_file([)"} {
		if err := p.Allow(bad); err == nil {
			t.Errorf("Allow(%q) succeeded", bad)
		}
	}
}

// When parsing hits something unclosed, the shell may read the command
// differently from the splitter, so with deny rules it asks even under
// -yolo.
func TestUnclosedAsksUnderYolo(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(cat *)"], "deny": ["bash(git push *)"]}`)
	p.Yolo = true
	for _, cmd := range []string{"cat 'abc\ngit push", "cat \"abc\ngit push", "cat $(ls", "cat <<EOF\nx"} {
		if got := p.Decide("bash", bash(cmd)); got.Action != Ask {
			t.Errorf("yolo %q: %s (%s), want ask", cmd, got.Action, got.Reason)
		}
	}
	p = mustParse(t, `{"allow": ["bash(cat *)"]}`) // no deny rules: -yolo runs it
	p.Yolo = true
	if got := p.Decide("bash", bash("cat 'abc")); got.Action != Allow {
		t.Errorf("yolo without deny rules: %s (%s), want allow", got.Action, got.Reason)
	}
}

// A here-document's body is input, not commands: rules don't read it as
// commands, but what it can run (an unquoted body's $(...) and backticks)
// still counts. Session f71ed7d73a3e's cat > src/sound.js <<'EOF' got the
// reason "/* storage unavailable could expand to match deny ...".
func TestHereDocuments(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(cat *)", "bash(ls *)"], "deny": ["bash(git push *)"]}`)
	for _, tc := range []struct {
		cmd        string
		want, yolo Action
		reason     string // in the reason without -yolo, if set
	}{
		{"cat > src/a.js <<'EOF'\n/* storage unavailable */\nconst x = 1;\nEOF", Ask, Allow, "redirect"},
		{"cat <<'EOF'\ngit push origin main\nEOF", Ask, Allow, "here-document"},
		{"cat <<EOF\ngit push\nEOF", Ask, Allow, "here-document"},
		{"cat <<-EOF\n\tgit push\n\tEOF", Ask, Allow, "here-document"}, // <<- strips tabs, also before EOF
		{"cat <<\"EOF\"\ngit push\nEOF", Ask, Allow, ""},
		{"cat <<E\\OF\ngit push\nEOF", Ask, Allow, ""},
		{"cat <<EOF\nEOF\ngit push", Deny, Deny, ""},                // after the body, commands again
		{"cat <<EOF | ls\nbody\nEOF\nls; git push", Deny, Deny, ""}, // body after the whole line
		{"cat <<A <<B\na\nA\ngit push\nB\nls", Ask, Allow, ""},      // two bodies, in order
		{"cat <<EOF\n$(git push)\nEOF", Deny, Deny, ""},             // unquoted: $(...) runs
		{"cat <<EOF\n`git push`\nEOF", Deny, Deny, ""},
		{"cat <<'EOF'\n$(git push)\nEOF", Ask, Allow, ""},         // quoted: plain text
		{"cat <<EOF\n\\$(git push)\nEOF", Ask, Allow, ""},         // \$ is a plain $, as in sh
		{"cat <<EOF\n\\\\$(git push)\nEOF", Deny, Deny, ""},       // \\ is a plain \, then $(...) runs
		{"cat <<EOF\n\\\\\\$(git push)\nEOF", Ask, Allow, ""},     // \\ then \$
		{"cat <<EOF\nno end", Ask, Ask, "unclosed here-document"}, // parsing failed: asks even with -yolo
		// A quoted delimiter may hold spaces: the body ends at the whole of it.
		{"cat <<'END DOC'\ntext\nEND DOC\ngit push origin main", Deny, Deny, ""},
		{"cat <<\"A B\"\nx\nA B\ngit push", Deny, Deny, ""},
		{"cat <<A\\ B\nx\nA B\ngit push", Deny, Deny, ""},
		{"cat <<'A'B\"C\"\nx\nABC\ngit push", Deny, Deny, ""},
		{"cat <<'END DOC'\nEND\ngit push\nEND DOC", Ask, Allow, ""}, // END alone doesn't end it
		{"cat 0<<EOF\nx\nEOF", Ask, Allow, ""},                      // an fd before <<
		{"cat <<< 'git push'", Ask, Allow, ""},                      // a here-string, not a here-document
		{"git push <<EOF\nx\nEOF", Deny, Deny, ""},
	} {
		p.Yolo = false
		got := p.Decide("bash", bash(tc.cmd))
		if got.Action != tc.want || !strings.Contains(got.Reason, tc.reason) {
			t.Errorf("%q: %s (%s), want %s mentioning %q", tc.cmd, got.Action, got.Reason, tc.want, tc.reason)
		}
		p.Yolo = true
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.yolo {
			t.Errorf("yolo %q: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.yolo)
		}
	}
}

// A # at the start of a word starts a comment, up to the end of the line,
// as in the shell. Codex review: cat # <<EOF took the comment's <<EOF for
// a here-document and skipped the git push on the next line.
func TestComments(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(cat *)", "bash(ls *)"], "deny": ["bash(git push *)"]}`)
	for _, tc := range []struct {
		cmd        string
		want, yolo Action
	}{
		{"cat # <<EOF\ngit push origin main\nEOF", Deny, Deny},
		{"ls #comment\ngit push", Deny, Deny},
		{"#!/bin/sh\ngit push", Deny, Deny},
		{"git push # pushes", Deny, Deny},
		{"cat <<EOF # a comment after the marker\nbody\nEOF\ngit push", Deny, Deny},
		{"ls # ; git push", Allow, Allow},   // all comment: the shell runs only ls
		{"ls # $(git push)", Allow, Allow},  // the same
		{"ls a#b", Allow, Allow},            // mid-word, # is a letter
		{"echo '#' ; git push", Deny, Deny}, // quoted, # is a letter
		{"ls \\# ; git push", Deny, Deny},   // escaped too
		{"ls ${#x}", Ask, Allow},            // ${#x} is a length, not a comment
	} {
		p.Yolo = false
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.want {
			t.Errorf("%q: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.want)
		}
		p.Yolo = true
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.yolo {
			t.Errorf("yolo %q: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.yolo)
		}
	}
}

// In an unquoted here-document body, only the $(...) parts are commands, so
// the scan must end a substitution where the shell does: text after an end
// found too early is skipped as body. Codex review: a ) in a comment.
func TestHereDocumentSubstitutionEnd(t *testing.T) {
	p := mustParse(t, `{"allow": ["bash(cat *)", "bash(echo *)"], "deny": ["bash(git push *)"]}`)
	for _, tc := range []struct {
		cmd        string
		want, yolo Action
	}{
		{"cat <<EOF\n$(echo # )\ngit push origin main)\nEOF", Deny, Deny},
		{"echo $(echo # )\ngit push origin main)", Deny, Deny},
		{"cat <<EOF\n$(echo a#b) (note)\nEOF", Ask, Allow}, // mid-word # is a letter
		{"cat <<EOF\n$(echo ${#x})\nEOF", Ask, Allow},      // ${#x} is a length
		// A case pattern's ) and a ) in a nested here-document don't end
		// the substitution either; the scan doesn't follow those, so they ask.
		{"cat <<EOF\n$(case x in x) git push;; esac)\nEOF", Ask, Ask},
		{"cat <<EOF\n$(case echo in echo) git push;; esac)\nEOF", Ask, Ask},
		{"cat <<EOF\n$(cat <<X\n)\nX\ngit push)\nEOF", Ask, Ask},
		{"cat <<EOF\n$(echo hi) (casework)\nEOF", Ask, Allow}, // not the word case
	} {
		p.Yolo = false
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.want {
			t.Errorf("%q: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.want)
		}
		p.Yolo = true
		if got := p.Decide("bash", bash(tc.cmd)); got.Action != tc.yolo {
			t.Errorf("yolo %q: %s (%s), want %s", tc.cmd, got.Action, got.Reason, tc.yolo)
		}
	}
}
