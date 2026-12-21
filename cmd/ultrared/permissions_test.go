package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/juharin/ultrared/internal/permission"
	"github.com/juharin/ultrared/internal/tools"
)

func writeRules(t *testing.T, path, rules string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPolicy(t *testing.T) {
	ls := json.RawMessage(`{"command":"ls"}`)
	tools := []string{"bash", "read_file"}

	t.Run("no file: the default", func(t *testing.T) {
		p, desc, err := loadPolicy("", t.TempDir(), t.TempDir(), tools)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Decide("bash", ls).Action; got != permission.Ask {
			t.Errorf("bash ls: %s, want ask", got)
		}
		if !strings.Contains(desc, "no rules file") {
			t.Errorf("description %q", desc)
		}
	})

	t.Run("the file in the config dir", func(t *testing.T) {
		config := t.TempDir()
		writeRules(t, filepath.Join(config, "ultrared", "permissions.json"), `{"allow": ["bash(ls *)"]}`)
		p, desc, err := loadPolicy("", config, t.TempDir(), tools)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Decide("bash", ls).Action; got != permission.Allow {
			t.Errorf("bash ls: %s, want allow", got)
		}
		if !strings.Contains(desc, "permissions.json") || !strings.Contains(desc, "1 rule") {
			t.Errorf("description %q", desc)
		}
	})

	t.Run("a named file must exist", func(t *testing.T) {
		_, _, err := loadPolicy(filepath.Join(t.TempDir(), "nope.json"), t.TempDir(), t.TempDir(), tools)
		if err == nil {
			t.Fatal("missing -permissions file was accepted")
		}
	})

	t.Run("bad rules are an error", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "p.json")
		writeRules(t, f, `{"allow": ["bsh(ls)"]}`)
		if _, _, err := loadPolicy(f, t.TempDir(), t.TempDir(), tools); err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a workspace that doesn't exist yet", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "p.json")
		writeRules(t, f, `{"allow": ["bash"]}`)
		if _, _, err := loadPolicy(f, t.TempDir(), filepath.Join(t.TempDir(), "new"), tools); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("not inside the workspace", func(t *testing.T) {
		ws := t.TempDir()
		f := filepath.Join(ws, ".ultrared", "permissions.json")
		writeRules(t, f, `{"allow": ["bash"]}`)
		_, _, err := loadPolicy(f, t.TempDir(), ws, tools)
		if err == nil || !strings.Contains(err.Error(), "workspace") {
			t.Fatalf("rules inside the workspace: err = %v", err)
		}
		// Also when the workspace is reached through a symlink.
		link := filepath.Join(t.TempDir(), "ws")
		if err := os.Symlink(ws, link); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadPolicy(f, t.TempDir(), link, tools); err == nil {
			t.Fatal("rules inside a symlinked workspace were accepted")
		}
	})
}

// The example in the repository must stay a valid rules file.
func TestExampleRules(t *testing.T) {
	data, err := os.ReadFile("../../permissions.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.All() {
		names = append(names, tool.Name)
	}
	p, err := permission.Parse(data, names)
	if err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string]permission.Action{
		"go test ./... 2>&1 | tail -20": permission.Allow,
		"npm test --prefix web":         permission.Allow,
		"cd web && npm test":            permission.Ask, // cd would let the next command run anywhere
		"git push":                      permission.Deny,
		"rm -rf node_modules":           permission.Ask,
	} {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		if got := p.Decide("bash", in); got.Action != want {
			t.Errorf("%s: %s (%s), want %s", cmd, got.Action, got.Reason, want)
		}
	}
}
