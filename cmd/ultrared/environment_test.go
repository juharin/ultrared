package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// imageExecutor is an Executor whose only file is the sandbox description,
// if it has one.
type imageExecutor struct{ sandboxMD string }

func (e imageExecutor) Run(context.Context, string) (string, int, error) { return "", 0, nil }
func (e imageExecutor) ReadFile(_ context.Context, p string) ([]byte, error) {
	if p == sandboxDescription && e.sandboxMD != "" {
		return []byte(e.sandboxMD), nil
	}
	return nil, errors.New("cat: " + p + ": No such file or directory")
}
func (e imageExecutor) WriteFile(context.Context, string, []byte) error     { return nil }
func (e imageExecutor) Resolve(_ context.Context, p string) (string, error) { return p, nil }
func (e imageExecutor) Close() error                                        { return nil }

func TestDescribeEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name              string
		ex                imageExecutor
		sandboxed, online bool
		want, dontWant    []string
	}{
		{"sandbox offline", imageExecutor{"- Go 1.27.5\n- Node.js v26.15.0\n"}, true, false,
			[]string{"Docker container", "cannot install system packages", "network is off", "-net",
				"Installed in the image:\n- Go 1.27.5\n- Node.js v26.15.0"},
			[]string{"network is on", "\n\n\n"}},
		{"sandbox online, unknown image", imageExecutor{}, true, true,
			[]string{"Docker container", "network is on"},
			[]string{"network is off", "Installed in the image"}},
		{"host", imageExecutor{"- Go"}, false, false,
			[]string{"directly on the user's machine"},
			[]string{"Docker", "network is off", "Installed in the image"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := describeEnvironment(context.Background(), tc.ex, tc.sandboxed, tc.online)
			for _, s := range tc.want {
				if !strings.Contains(got, s) {
					t.Errorf("lacks %q:\n%s", s, got)
				}
			}
			for _, s := range tc.dontWant {
				if strings.Contains(got, s) {
					t.Errorf("has %q:\n%s", s, got)
				}
			}
		})
	}
}
