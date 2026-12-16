package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// resolveWorkspace makes a workspace with symlinks in it:
//
//	src/a.go
//	src/in   -> a.go             (stays inside)
//	src/out  -> <outside>/secret (leaves)
//	src/up   -> ..               (a directory link that stays inside)
//	src/far  -> <outside>        (a directory link that leaves)
func resolveWorkspace(t *testing.T) (ws, outside string) {
	t.Helper()
	ws, outside = t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(ws, "src"), 0o755))
	must(os.WriteFile(filepath.Join(ws, "src", "a.go"), []byte("package a\n"), 0o644))
	must(os.WriteFile(filepath.Join(outside, "secret"), []byte("s\n"), 0o644))
	must(os.Symlink("a.go", filepath.Join(ws, "src", "in")))
	must(os.Symlink(filepath.Join(outside, "secret"), filepath.Join(ws, "src", "out")))
	must(os.Symlink("..", filepath.Join(ws, "src", "up")))
	must(os.Symlink(outside, filepath.Join(ws, "src", "far")))
	// A link followed by "..": the kernel goes to the target's parent, not
	// back to src. lib/sub exists, so src/deep/.. is lib.
	must(os.MkdirAll(filepath.Join(ws, "lib", "sub"), 0o755))
	must(os.Symlink(filepath.Join("..", "lib", "sub"), filepath.Join(ws, "src", "deep")))
	must(os.MkdirAll(filepath.Join(outside, "sub"), 0o755))
	must(os.Symlink(filepath.Join(outside, "sub"), filepath.Join(ws, "src", "farsub")))
	// Dangling links: a write through one creates the target.
	must(os.Symlink(filepath.Join(outside, "new"), filepath.Join(ws, "src", "dangle")))
	must(os.Symlink("missing.go", filepath.Join(ws, "src", "dangle2")))
	must(os.Symlink("dangle", filepath.Join(ws, "src", "dangle3")))
	must(os.Symlink("loop", filepath.Join(ws, "src", "loop")))
	return ws, outside
}

// checkResolve runs the cases every executor must get right. outside is how
// the executor sees the outside directory (the container has its own paths).
func checkResolve(t *testing.T, ex Executor, outside string) {
	for _, tc := range []struct{ path, want string }{
		{"src/a.go", "src/a.go"},
		{"./src//a.go", "src/a.go"},
		{"src/in", "src/a.go"},
		{"src/up/src/a.go", "src/a.go"},
		{"src/new.go", "src/new.go"},               // doesn't exist yet
		{"src/newdir/x/y.go", "src/newdir/x/y.go"}, // nor do its directories
		{".", "."},
		{"src/deep/../new.go", "lib/new.go"},
		{"src/deep/../../x", "x"},
		{"src/farsub/../new.txt", outside + "/new.txt"},
		{"src/out", outside + "/secret"},
		{"src/dangle", outside + "/new"},
		{"src/dangle3", outside + "/new"},
		{"src/dangle2", "src/missing.go"},
		{"src/far/new.txt", outside + "/new.txt"},
		{"src/newdir/../../..", ""}, // leaves the workspace: an absolute path
	} {
		got, err := ex.Resolve(context.Background(), tc.path)
		if err != nil {
			t.Errorf("Resolve(%q): %v", tc.path, err)
			continue
		}
		if tc.want == "" {
			if !filepath.IsAbs(got) && got[0] != '/' {
				t.Errorf("Resolve(%q) = %q, want an absolute path", tc.path, got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("Resolve(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestLocalResolveLoop(t *testing.T) {
	ws, _ := resolveWorkspace(t)
	if got, err := (&Local{Root: ws}).Resolve(context.Background(), "src/loop"); err == nil {
		t.Errorf("Resolve(src/loop) = %q, want an error", got)
	}
}

func TestLocalResolve(t *testing.T) {
	ws, outside := resolveWorkspace(t)
	real, err := filepath.EvalSymlinks(outside) // macOS: /var -> /private/var
	if err != nil {
		t.Fatal(err)
	}
	checkResolve(t, &Local{Root: ws}, filepath.ToSlash(real))
	// The workspace itself may be reached through a symlink.
	link := filepath.Join(t.TempDir(), "ws")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	if got, err := (&Local{Root: link}).Resolve(context.Background(), "src/in"); err != nil || got != "src/a.go" {
		t.Errorf("through a linked root: %q, %v", got, err)
	}
}

func TestDockerResolve(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a container; skipped with -short")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker not available")
	}
	ws, _ := resolveWorkspace(t)
	d, err := NewDocker(context.Background(), "alpine:3.20", ws, "", false)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// In the container only the workspace is mounted, so the links that
	// leave it point at host paths, which the container sees as plain
	// absolute paths: still outside /workspace.
	for _, tc := range []struct{ path, want string }{
		{"src/a.go", "src/a.go"},
		{"src/in", "src/a.go"},
		{"src/up/src/a.go", "src/a.go"},
		{"src/newdir/x/y.go", "src/newdir/x/y.go"},
		{"/workspace/src/in", "src/a.go"},
		{"src/deep/../new.go", "lib/new.go"},
		{"/workspace/src/deep/../new.go", "lib/new.go"},
		{"/etc/passwd", "/etc/passwd"},
		{"src/dangle2", "src/missing.go"},
	} {
		got, err := d.Resolve(context.Background(), tc.path)
		if err != nil || got != tc.want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", tc.path, got, err, tc.want)
		}
	}
	for _, p := range []string{"src/out", "src/far/new.txt", "src/newdir/../../..", "src/farsub/../new.txt", "src/dangle", "src/dangle3"} {
		got, err := d.Resolve(context.Background(), p)
		if err != nil || got == "" || got[0] != '/' {
			t.Errorf("Resolve(%q) = %q, %v; want an absolute path", p, got, err)
		}
	}
}

// With an empty Root, every Local method works in the current directory:
// the files the tools touch are the ones Resolve reports.
func TestLocalEmptyRoot(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	l := &Local{}
	ctx := context.Background()
	if err := l.WriteFile(ctx, "notes.txt", []byte("hi\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatalf("notes.txt not written to the current directory: %v", err)
	}
	if b, err := l.ReadFile(ctx, "notes.txt"); err != nil || string(b) != "hi\n" {
		t.Fatalf("ReadFile = %q, %v", b, err)
	}
	if got, err := l.Resolve(ctx, "notes.txt"); err != nil || got != "notes.txt" {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
	if out, _, err := l.Run(ctx, "cat notes.txt"); err != nil || out != "hi\n" {
		t.Fatalf("Run = %q, %v", out, err)
	}
}
