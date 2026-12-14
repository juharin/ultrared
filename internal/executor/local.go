package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Local runs directly on the host. No isolation at all.
type Local struct{ Root string }

func (l *Local) Run(ctx context.Context, command string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	cmd.Dir = l.Root
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode(), nil
	}
	return string(out), 0, err
}

// abs puts a relative path under Root without cleaning it: like the kernel,
// and like the Docker executor, "link/.." goes to the link target's parent.
// So the file used is the one Resolve reports.
func (l *Local) abs(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	root := l.Root
	if root == "" { // the current directory, as for Run and Resolve
		root = "."
	}
	return root + string(filepath.Separator) + p
}

func (l *Local) ReadFile(_ context.Context, p string) ([]byte, error) {
	return os.ReadFile(l.abs(p))
}

func (l *Local) WriteFile(_ context.Context, p string, data []byte) error {
	full := l.abs(p)
	// The parent as text, not filepath.Dir, which would clean "link/..".
	dir := full[:strings.LastIndexAny(full, string(filepath.Separator)+"/")+1]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, data, 0o644)
}

func (l *Local) Close() error { return nil }
