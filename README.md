# ultrared: a coding-agent harness in Go, built to learn

This started as a small chat loop (the workshop's `main.go`). It is now a working coding agent:
- the model calls tools, the harness runs them, feeds the results back, and repeats
- tools can run on the host, or inside a locked-down Docker container

`docs/` holds the research behind it.

> **Read `CONTEXT.md` next.** It records where the project stands, the decisions made and why, and what to do next.

---

## Quick start (macOS)

Prerequisites: Go ≥ 1.24, Docker Desktop (or OrbStack / colima), and [Task](https://taskfile.dev) (`brew install go-task`).

```sh
task check                         # format check, vet, fast tests against a fake API; no key needed
cp .env.example .env               # then put your ANTHROPIC_API_KEY in .env
task run                           # agent with tools in the sandbox container, on a scratch workspace
task run DIR=$HOME/src/some-repo   # ... on a real repo
task run -- -yolo                  # pass CLI flags after --
task sessions                      # list saved sessions, newest first
task resume ID=3f9a1c0b2d4e        # continue one (pass the same DIR it used)
task serve APP=workout-timer       # run an app the agent built; open http://localhost:5173
```

`task` on its own lists every task. The everyday ones:

| Task | Does |
|---|---|
| `task check` | gofmt check, `go vet`, `go test -race -short`. Run before every push; CI runs it too |
| `task test-all` | All tests, including the Docker executor test |
| `task run` / `task run:host` | Run the agent with tools in the sandbox container / directly on your Mac (no sandbox!) |
| `task sessions` / `task resume ID=…` | List saved sessions / continue one where it stopped |
| `task serve APP=dir` | Run an app from the workspace in the sandbox image and publish its port (`PORT=5173`; `CMD="…"` for other than `npm run dev`). Like the agent's container, the app runs with `--network=none` and the same limits; the port reaches it through a Unix socket, forwarded by a second container that never sees the workspace. One serve per port. Run apps this way, not with `npm install` on your Mac in the workspace: `node_modules` holds Linux binaries the agent's container needs, and macOS ones would replace them |
| `task sandbox` | Build the sandbox image (`sandbox/Dockerfile`). `task run` does this when needed |
| `task build` | Build `bin/ultrared` |
| `task vuln` | `govulncheck` on code and dependencies |
| `task fmt` | Format all Go code |

**How `task run` works:**
- It loads `.env`, builds the `ultrared-sandbox` image if it's missing or `sandbox/Dockerfile` changed, and runs `go run ./cmd/ultrared -docker ultrared-sandbox`.
- The model's replies stream: text appears as it is generated. Tool calls show once the whole response has arrived, so a long `write_file` still shows nothing until the file is written in full.
- After each turn the CLI prints a dim line with the turn's token usage: how many model requests, input tokens (and how many came from or went into the prompt cache) and output tokens. Each response's usage is also in the session log, as a `model_response` event.
- The default workspace is `.tmp/workspace`, and each session's event log goes to `.tmp/sessions/<id>.jsonl` (one JSON event per line). The `text_delta` events that stream the text are not logged; the full text follows as `assistant_text`. `.tmp/` is gitignored, and Go tooling skips it because its name starts with a dot, so agent-written code never mixes with the project's.
- The sandbox image has Go, Node.js (the current LTS, with npm), git and ripgrep. The container has no network unless you pass `-net`, so `npm install`, or `go test` in a workspace whose modules aren't downloaded yet, needs `task run -- -net` (or `task resume ID=… -- -net`).
- `task sandbox` pulls the newest base images when it builds, but it only rebuilds when `sandbox/Dockerfile` changes. `task sandbox --force` rebuilds it, e.g. to move to a newer Node LTS or Go patch release.
- The model is told where its tools run: in a container or on the host, whether the network is on, and what the image has installed. The image lists that in `/etc/ultrared/sandbox.md`, written when it is built; other images may leave it out.
- Ctrl-C stops the running turn, as without Task. Pressing it three times quickly makes Task itself exit.

Without Task, the CLI runs directly:

```sh
go run ./cmd/ultrared -dir ~/src/some-repo -docker ultrared-sandbox   # after `task sandbox`, or any image with your toolchain
go install ./cmd/ultrared                                             # install the binary as `ultrared`
```

| Flag | Default | Meaning |
|---|---|---|
| `-dir` | `.` | Workspace the agent works on (bind-mounted at `/workspace` in Docker mode) |
| `-docker IMAGE` | (none) | Run tools in a container from IMAGE. Use an image that has your toolchain |
| `-net` | off | Give the container network access |
| `-runtime` | (none) | Container runtime, e.g. `runsc` (gVisor). **Linux hosts only; not available on macOS** |
| `-permissions FILE` | see below | Permission rules file. Without it, `<user config dir>/ultrared/permissions.json` is used if it exists |
| `-yolo` | off | Run tool calls without asking, unless a deny rule refuses them. With deny rules, a bash command still asks unless rules match all of it (see below) |
| `-model` | Sonnet 5.5 | Model id, e.g. `claude-opus-5-5` (see `internal/agent/config.go`) |
| `-sessions DIR` | (none) | Keep each session's event log in DIR as `<id>.jsonl`, one JSON event per line (see `internal/session/`) |
| `-resume ID` | (none) | Continue session ID from its log in `-sessions DIR`: the conversation is rebuilt from the events, and new events are appended to the same log |

## Permission rules

Rules decide which tool calls run without asking, which ask first, and which are refused. Without a rules file, `read_file` inside the workspace runs and everything else asks. Start from the example:

```sh
mkdir -p ~/Library/Application\ Support/ultrared        # macOS; ~/.config/ultrared on Linux
cp permissions.example.json ~/Library/Application\ Support/ultrared/permissions.json
```

```json
{
  "allow": ["bash(go test *)", "bash(ls *)", "edit_file(src/**)"],
  "ask":   ["bash(go test -exec *)"],
  "deny":  ["bash(git push *)"]
}
```

- A rule is a tool name (every call) or `tool(pattern)`. For `bash` the pattern is matched word by word: `*` inside a word matches any characters, and a last word `*` matches any further words, so `go test *` matches `go test ./...`, but `git status` matches only `git status`. For the file tools it's a path glob: `*` stays in one directory, `**` spans many, and a relative pattern never matches a path outside the workspace. A path with `\` or `:` (which Windows may read as absolute) matches no pattern, so it asks. A path is also checked where it really leads, with symlinks followed in the container (or on the host), so `src/link` pointing outside the workspace asks even under `edit_file(src/**)`.
- Deny beats ask, and ask beats allow. A refused call doesn't run; the model gets an error naming the rule. When a call asks, the prompt says why (the rule, "no rule matches", or what couldn't be checked).
- When an allow rule could cover the call, the prompt also offers `a`: always allow it for the rest of the session. The rule it adds is shown first: `bash(ls *)` for a command that only reads (`ls`, `cat`, `head`, `grep` …; not `cd`, which changes where the next commands run), `bash(go test *)` for a command with a subcommand, the exact command otherwise (`rm -rf build` doesn't become `rm *`), and the directory for a file (`edit_file(src/**)`). Session rules are kept in the session log, so `-resume` brings them back, but never written to the rules file. Deny and ask rules still beat them, and nothing is offered for what rules can't check (`$x`, assignments, a path leaving the workspace).
- A bash command is split at `;`, `&&`, `||`, `|`, `&` and newlines, and runs without asking only if every part is allowed. The commands inside `$(…)`, backticks, `<(…)` and subshells are parts too, and keywords and assignments in front of a command (`if`, `then`, `while`, `do`, `!`, `time`, `exec`, `FOO=1` …) are looked through, so deny rules see them. A here-document's body is input, not commands, except for the `$(…)` and backticks an unquoted one (`<<EOF`, not `<<'EOF'`) expands. A `case` statement isn't followed. Command substitution, variable expansion (`$x`, `${x}`), redirects (other than to `/dev/null` or `2>&1`), here-documents, subshells and variable assignments always ask, unless a bare `bash` rule allows everything. A command that could match a deny rule once the shell expands it (`git $x origin`, `git pu* origin`, `git {push,} origin`) asks even with `-yolo`.
- Deny rules match commands as written, so a wrapper (`sh -c '…'`, `eval`, `env`, `xargs`, `node -e`) gets past them. Without `-yolo` such a command asks anyway, as no allow rule matches it. With `-yolo` and at least one deny rule, the same holds: a bash command runs without asking only if allow or ask rules match every part and no part sets a variable in front of its command (`GIT_EXTERNAL_DIFF=… git diff` can run anything), and nothing is left unclosed (a quote, `$(`, a here-document), which the shell may read differently. Without deny rules, `-yolo` runs everything.
- So deny holds as far as your allow rules are narrow. `bash(git *)` also allows `git -C . push`, and `npm test` runs whatever `package.json` says; prefer `git status *`, `git diff *` and the like.
- Rules reduce prompts; they are not the security boundary. `go test` and `npm test` run code the agent wrote, and allowing an interpreter (`sh *`, `node *`, `xargs *`) allows anything. The sandbox is what limits the damage.
- The rules file may not be inside the workspace, where the agent could rewrite it. With tools on the host (no `-docker`), nothing stops the agent from editing the file elsewhere.

**macOS notes:**
- Docker Desktop runs containers inside a Linux VM, so bind-mounted file I/O and `docker exec` are slower than on Linux. That is fine for learning.
- File ownership mapping (`--user uid:gid`) is handled by Docker Desktop.
- gVisor needs a Linux host. To try it, use a Linux VM or a cloud box.

## Layout

```
cmd/ultrared/          the CLI: flags, approval prompt, terminal rendering
  interrupt.go         Ctrl-C cancels only the running turn (per-turn context)
internal/agent/        the loop ("brain"): infer → run tools → feed results back → until no tool calls
  config.go            default model
  agent_test.go        end-to-end tests with an httptest fake of the Anthropic API
internal/tools/        bash, read_file, write_file, edit_file (+ GenerateSchema with Required)
internal/executor/     Executor interface ("hands"): Local, Docker
internal/session/      session events (the only way the loop talks to clients) and the per-session event log
internal/permission/   permission rules: allow / ask / deny a tool call, bash command splitting
sandbox/Dockerfile     the image tools run in (Go, Node.js LTS, git, ripgrep)
permissions.example.json  an example rules file to copy to your config dir
Taskfile.yml           dev tasks (`task` lists them)
.env.example           settings for `task run`; copy to .env
.github/               CI and Codex review workflows, Dependabot
AGENTS.md              instructions for coding agents working on this repo (incl. this one)
CONTEXT.md             project state, decisions, roadmap: start here when resuming
docs/                  research reports (read in order; see below)
experiments/wasm/      wazero WASI sandbox experiment (separate Go module)
```

## CI

GitHub Actions (`.github/workflows/ci.yml`) runs on every pull request and on pushes to `main`:
- `task check`, `task test-all` (the Docker test runs on GitHub's Ubuntu runners) and `task wasm:check`
- `task vuln`, as a separate job

CI uses the latest stable Go. Dependabot opens weekly grouped updates for Go modules, GitHub Actions and the sandbox base image.

**Codex review** (`.github/workflows/codex-review.yml`) runs on every push to a pull request, and posts its findings as a PR comment. Draft PRs are skipped until they are marked ready for review, which triggers a review:
- It reviews the PR's merge commit with OpenAI Codex in a read-only sandbox without network. What it looks for is in the "Reviewing pull requests" section of `AGENTS.md`, which Codex reads.
- The comment opens with a verdict: 🔴 Changes recommended (at least one `must_fix` finding), 🟡 Changes to consider (only `consider` findings), or 🟢 Approval recommended (none). Codex returns JSON that matches a schema in the workflow, and the workflow derives the verdict from the severities.
- It needs the `OPENAI_API_KEY` repository secret. It skips PRs from forks and runs triggered by Dependabot, since neither can read that secret.
- A newer push cancels a review still running for the same PR.
- It is not a required check, so a failed review does not block merging.

## Learning path: the docs

| # | Doc | What you learn |
|---|---|---|
| 01 | `docs/01-landscape-report.md` | The field: Claude Code, Codex, OpenCode, Pi; how to classify them; where they're heading; benchmark evidence (Terminal-Bench 4.1, Databricks) |
| 02 | `docs/02-how-harnesses-work.md` | Anatomy (7 subsystems), concrete differences between the big four, and a step-by-step build path |
| 03 | `docs/03-architecture-client-server.md` | Local vs. client–server; Anthropic's "brain / hands / session" split; sandbox options; why Go; what changed in your code |
| 04 | `docs/04-wasm-evaluation.md` | Honest evaluation of WASM as the execution sandbox (verdict: not as the main executor; yes for code mode and plugins) |

**Primary sources worth reading in full:**
- Barbaste et al., *Harness Engineering* (source-code study of 11 harnesses), arXiv:2609.00006, https://arxiv.org/html/2609.00006v1. §16 is a practitioner's guide.
- Anthropic Engineering, *Scaling Managed Agents: Decoupling the brain from the hands*, https://www.anthropic.com/engineering/managed-agents
- Mario Zechner, *What I learned building an opinionated and minimal coding agent* (Pi), https://mariozechner.at/posts/2025-11-30-pi-coding-agent/
- Databricks, *Benchmarking Coding Agents on Databricks' Multi-Million Line Codebase*, https://www.databricks.com/blog/benchmarking-coding-agents-databricks-multi-million-line-codebase

**Code to read:**
- mini-swe-agent: the ~100-line floor
- Pi: the minimal production harness
- **Crush** (`charmbracelet/crush`): a production coding agent in Go

## Status
- **Tested:**
  - `go test ./...` against a fake API: loop, tool results, edit errors, Ctrl-C handling, and the Docker executor. Passes on Linux and macOS
  - the WASM experiment
- **Not yet tested:**
  - the real Anthropic API (first thing to try on your Mac)
  - gVisor
