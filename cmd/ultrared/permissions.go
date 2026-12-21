package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/juharin/ultrared/internal/permission"
)

// loadPolicy reads the permission rules: the file given with -permissions, or
// else <configDir>/ultrared/permissions.json if it exists, or else none (the
// default policy). It also returns a line describing what it loaded.
//
// The file must not be inside the workspace: the agent can write there, and
// could otherwise allow itself anything from the next session on.
func loadPolicy(file, configDir, workspace string, tools []string) (*permission.Policy, string, error) {
	if file == "" {
		file = filepath.Join(configDir, "ultrared", "permissions.json")
		if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
			return permission.Default(), "no rules file (" + file + "): read_file inside the workspace runs, everything else asks. To start, copy permissions.example.json there", nil
		}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, "", err
	}
	if inside, err := within(file, workspace); err != nil {
		return nil, "", err
	} else if inside {
		return nil, "", fmt.Errorf("permission rules %s are inside the workspace %s, where the agent could change them; keep them elsewhere", file, workspace)
	}
	p, err := permission.Parse(data, tools)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", file, err)
	}
	n := len(p.Rules) - 1 // without the built-in rule
	return p, fmt.Sprintf("%s (%d rule%s)", file, n, map[bool]string{true: "", false: "s"}[n == 1]), nil
}

// within reports whether file is inside dir, after resolving symlinks.
func within(file, dir string) (bool, error) {
	f, err := realPath(file)
	if err != nil {
		return false, err
	}
	d, err := realPath(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // not created yet (Docker creates it), so nothing is in it
	} else if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(d, f)
	if err != nil {
		return false, nil
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

func realPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
