package main

import (
	"context"
	"strings"

	"github.com/juharin/ultrared/internal/executor"
)

// sandboxDescription is where the sandbox image lists what it has installed
// (see sandbox/Dockerfile). Other images may not have it.
const sandboxDescription = "/etc/ultrared/sandbox.md"

// describeEnvironment tells the model where its tools run, for the system
// prompt (Agent.Environment), so it doesn't spend steps finding out. In a
// container it reads the image's own description through the executor.
func describeEnvironment(ctx context.Context, ex executor.Executor, sandboxed, online bool) string {
	if !sandboxed {
		return "Your tools run directly on the user's machine, with the user's own permissions and network access. " +
			"Nothing is sandboxed, so be careful with commands that change anything outside the workspace."
	}
	lines := []string{
		"Your tools run in a Docker container. The workspace is mounted at /workspace, and only files there " +
			"outlast the session. You run as an unprivileged user with no capabilities, so you cannot install " +
			"system packages (no apt-get, no sudo).",
	}
	if online {
		lines = append(lines, "The network is on, so you can download dependencies (npm install, go mod download).")
	} else {
		lines = append(lines, "The network is off: DNS fails, so downloads and installs (npm install, go mod download, "+
			"curl) cannot work. Don't try them. If the task needs them, say so: the user can restart the session "+
			"with network access (the -net flag).")
	}
	if b, err := ex.ReadFile(ctx, sandboxDescription); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		lines = append(lines, "Installed in the image:\n"+strings.TrimSpace(string(b)))
	}
	return strings.Join(lines, "\n")
}
