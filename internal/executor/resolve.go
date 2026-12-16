package executor

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Resolve follows symlinks on the host (see Executor.Resolve).
func (l *Local) Resolve(_ context.Context, p string) (string, error) {
	root, err := filepath.Abs(l.Root)
	if err != nil {
		return "", err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return "", err
	}
	full := p
	if !filepath.IsAbs(p) {
		// Not filepath.Join: it would clean "link/.." away before the link
		// is followed, and the kernel follows it first.
		full = root + string(filepath.Separator) + p
	}
	real, err := resolveLocal(full, p, 0)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(real), nil
	}
	return filepath.ToSlash(rel), nil
}

// resolveLocal returns the absolute path full leads to on this machine.
// links counts the dangling links followed so far, to stop at a loop.
func resolveLocal(full, p string, links int) (string, error) {
	sep := string(filepath.Separator)
	// The longest part that exists is resolved; the rest is kept as written.
	// Parts are cut off as text: filepath.Dir would clean "link/.." away,
	// and the kernel follows the link before it applies "..".
	existing, rest := full, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		i := strings.LastIndexAny(existing, sep+"/")
		if i < 0 {
			return "", fmt.Errorf("resolve %s: nothing in it exists", p)
		}
		parent := existing[:i]
		if parent == "" || strings.HasSuffix(parent, ":") { // the root: / or C:\
			parent += sep
		}
		if parent == existing {
			return "", fmt.Errorf("resolve %s: nothing in it exists", p)
		}
		rest = existing[i+1:] + sep + rest
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		// existing exists, so only its last part can be a link to nothing.
		// A write through it creates the target, so follow it by hand.
		target, lerr := os.Readlink(existing)
		if lerr != nil || links >= 40 {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = existing[:strings.LastIndexAny(existing, sep+"/")+1] + target
		}
		if rest != "" {
			target += sep + rest
		}
		return resolveLocal(target, p, links+1)
	}
	// The parts that don't exist yet are directories mkdir will make, so
	// ".." among them is plain text.
	return filepath.Clean(real + sep + rest), nil
}

// resolveScript prints the workspace root and where $1 really leads, both
// with symlinks followed, in the container. Like Local.Resolve, it resolves
// the longest part that exists and keeps the rest as written.
const resolveScript = `root=$(pwd -P) || exit 1
p=$1
case $p in /*) ;; *) p=$root/$p ;; esac
rest=
n=0
while :; do
  while [ ! -e "$p" ] && [ ! -L "$p" ]; do
    rest=/${p##*/}$rest
    p=${p%/*}
    [ -n "$p" ] || p=/
  done
  # A link to something that doesn't exist (here: often a host path) is
  # followed by hand; readlink -f gives up on it in busybox.
  [ -L "$p" ] && [ ! -e "$p" ] || break
  n=$((n+1)); [ $n -le 40 ] || exit 1
  t=$(readlink -- "$p") || exit 1
  case $t in /*) p=$t ;; *) p=${p%/*}/$t ;; esac
done
real=$(readlink -f -- "$p") || exit 1
printf '%s\n%s\n' "$root" "$real$rest"`

// Resolve follows symlinks inside the container (see Executor.Resolve).
func (d *Docker) Resolve(ctx context.Context, p string) (string, error) {
	out, code, err := d.exec(ctx, nil, "sh", "-c", resolveScript, "sh", p)
	if err == nil && code != 0 {
		err = fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", p, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 2 {
		return "", fmt.Errorf("resolve %s: unexpected output %q", p, out)
	}
	root, real := path.Clean(lines[0]), path.Clean(lines[1])
	switch {
	case real == root:
		return ".", nil
	case strings.HasPrefix(real, root+"/"):
		return real[len(root)+1:], nil
	}
	return real, nil
}
