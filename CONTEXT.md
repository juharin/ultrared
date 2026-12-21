# CONTEXT: project state and handover notes

*This file started as a snapshot of the research and coding session on 12 Nov 2026, so the work can be resumed by you or by an AI assistant. Last updated 25 Nov 2026. Update it as you go.*

## Goal
Learn how AI coding harnesses (Claude Code, Codex, OpenCode, Pi, …) work by building one in Go. The long-term target architecture is **client–server**:
- thin clients on several devices
- a Go server that runs agent loops
- tool execution in per-session containers

## What has been done
1. **Research** (docs/01–04). Key takeaways:
   - Every harness is a ReAct loop plus seven subsystems: loop, LLM integration, tools, context, safety, orchestration, extensibility. A ~100-line harness is competitive on benchmarks. Most production code goes to safety, UX and platform features (doc 02).
   - Results depend mostly on the model. The harness mostly affects **cost and context efficiency**: Databricks measured >2× cost differences with the same model, at equal quality (doc 01).
   - No production harness uses an agent framework or embedding search. They use plain loops plus ripgrep, glob and Markdown context files.
   - **Architecture decision:** separate the *session* (durable event log), the *brain* (stateless loop) and the *hands* (sandbox), following Anthropic's Managed Agents post (doc 03).
   - **WASM decision:** not the main executor, because it can't run real toolchains. Candidate for "code mode" and plugins via wazero (doc 04).
2. **Code**, evolved from the original `main.go`. Fixes:
   - tools never executed
   - `ReadFileDefinition` was unregistered
   - the schema lacked `Required`
   - `panic` on bad input
   - `MaxTokens` 1024 was too small
   
   Additions:
   - inner tool loop
   - bash, write and edit tools
   - **`Executor` interface** with Local and Docker implementations
   - approvals, JSONL log, AGENTS.md loading
   - Ctrl-C cancels the running turn only (`interrupt.go`); at the prompt it prints a hint, and ctrl-d quits so cleanup runs
   - tests
   
   As of 20 Nov 2026, `go test ./...` passes on macOS too, including the Docker executor test.

   The code lives in the module `github.com/juharin/ultrared`: the CLI in `cmd/ultrared/`, and the loop, tools and executors in `internal/agent/`, `internal/tools/` and `internal/executor/`.
3. **Experiment.** `experiments/wasm`: wazero ran a Go-built WASI guest with a read-only mount. Instantiation took ~10 ms; the host filesystem was invisible to the guest.
4. **Published** to `github.com/juharin/ultrared` as `origin`, with `main` as the default branch. The upstream workshop repo (`ghuntley/how-to-build-a-coding-agent`) is not configured as a remote. The local `harness` branch points at the same commit as `main` and was never pushed; delete it or keep it, it holds nothing extra.

## Key design decisions (and why)
| Decision | Why | Revisit if… |
|---|---|---|
| Go | Concurrency plus context cancellation, single binary, the container/gVisor ecosystem, the user's preference. Speed is *not* the reason: the LLM dominates latency | — |
| Anthropic SDK directly, no framework | The field consensus; easier to debug | You want multi-provider support. Then add a small provider interface; consider Crush's `fantasy` library for ideas |
| Exact-unique `edit_file` | The Claude Code/Pi contract for frontier models | You use weaker or open models. Then add a fuzzy fallback (doc 02, §3 Step 2) |
| `Executor` seam ("hands") | Lets execution move to container, remote or local runner without touching the loop | — |
| Docker hardened (cap-drop, no-new-privs, no network, limits, host UID) | Good enough for a single user on their own repos | Untrusted or multi-tenant code. Then use gVisor or Firecracker/Kata (Linux) |
| The sandbox image carries the toolchains (Go, Node.js LTS from the official `node` image), and the system prompt tells the model where its tools run: container or host, network on or off, and what the image has (`/etc/ultrared/sandbox.md`, written at build time) | Session `b216080f8cac` (10 Dec 2026) asked for a React app: the image had no Node and the network was off, and the model spent three steps finding that out. Nobody can install packages at run time (no root, no capabilities), so the image must have them. The note is fixed for a session, so it doesn't break the prompt cache | More languages are needed. Then per-language images, or a setup phase with network before the agent runs offline (doc 03, the Codex Cloud model) |
| Loop outside the container | Anthropic's lessons: debuggability, lazy provisioning, credentials kept out of the sandbox | — |
| Target clients: a desktop app, maybe mobile; the CLI is the first client | The user's goal (20 Nov 2026). A phone can't run the loop or Docker, so the server must be reachable over the network, with auth from day one. The desktop app either starts the server locally or connects to a remote one | — |
| Clients talk to the loop only through typed, serializable events (with session id and sequence number), and approvals are asynchronous events | Desktop and mobile clients will be in other languages. Events give replay, resume and multi-device for free. `internal/agent` never does terminal I/O | — |
| A session's state is its append-only event log, one JSONL file per session; resume rebuilds the conversation from it, with no separate conversation store | One source of truth for rendering, replay and resume (doc 03: the session as a durable event log). JSONL is easy to read, diff and recover: a torn last line is dropped, and cut from the file before the session continues | Many sessions on a server, or queries across sessions. Then move the same events into SQLite |
| Prompt caching on every request with the top-level `cache_control`, which marks the request's last block; usage is recorded per model response as a `model_response` event | One line gives an agent loop incremental caching: each step reads the previous step's prefix from the cache. Nothing in the tools or system prompt may change between requests, or the cache misses. Recording usage in the log shows cost and cache hits per session, and compaction will need the counts | Sessions stay idle longer than the 5-minute cache lifetime between steps (e.g. waiting for approval from a phone). Then try the 1-hour TTL |
| Streamed text is reported as ephemeral `text_delta` events: unnumbered, not logged; the complete text still comes as `assistant_text` | The log stays the session's record at the same size and shape as before, and seq stays gapless for reconnecting clients. A client that misses deltas (reconnects, or never asked for them) loses nothing, it just sees the text later | A client needs to resume mid-response. Then number the deltas within their step |
| Permission rules as data (allow/ask/deny, deny beats ask beats allow), kept outside the workspace; a bash command is allowed only if every part is, and what rules can't vet (substitution, redirects, subshells) always asks | Fewer approval prompts without giving up the prompt for anything unusual, the Claude Code model of rules. Rules are a convenience, not the boundary: allowed test commands run code the agent wrote, so the sandbox still does the containing. A rules file the agent can write would let it allow itself anything | Rules need to differ per project. Then add project rules that can only narrow (ask/deny), never allow |
| Wire contract in `api/` (OpenAPI + event JSON schema), written once the server exists; clients generate code from it | Language-neutral; the OpenCode precedent (doc 02) | You prefer typed RPC (e.g. Connect/protobuf) |
| Task (`Taskfile.yml`) as the task runner, installed with Homebrew locally and `go-task/setup-task` in CI; not pinned in `go.mod` | Reads `.env` natively, includes sub-Taskfiles (for `apps/` later), skips up-to-date work, lists tasks with descriptions, works on Windows. Keeping it out of `go.mod` keeps the module's dependencies at two | The extra install becomes a problem for contributors |
| Scratch workspaces and logs in `.tmp/`, not `tmp/` | Go tooling and the gofmt check skip dot-directories, so agent-written Go code never becomes part of this module | — |
| CI on the latest stable Go, not the `go.mod` minimum | Matches local development; govulncheck would flag stdlib issues in an old patch release | You need to prove compatibility with older Go versions |
| Layout: `cmd/` + `internal/` packages along the brain / hands / client boundaries, one binary with subcommands later (`ultrared chat`, `ultrared serve`) | `internal/` keeps APIs free to change; the server becomes a second client of the same packages. UI clients go in `apps/` in the same repo, so protocol and client changes land together | The UI needs its own release cadence |

## Known limitations / TODO (rough priority)
- [x] Publish to your own GitHub repo with `main` as the default branch (see "What has been done", item 4).
- [x] Project layout: `cmd/` + `internal/`, module `github.com/juharin/ultrared`.
- [x] **Dev loop:** `Taskfile.yml` (`check`, `test-all`, `build`, `run`, `sandbox`, …), the sandbox image `sandbox/Dockerfile` (Go, Node.js LTS, git, ripgrep), `.env.example`, and a gitignored `.tmp/` for scratch workspaces and logs. The Docker test skips under `-short`.
- [x] **CI:** `.github/workflows/ci.yml` runs `task check`, `task test-all` (with Docker), `task wasm:check` and `task vuln` on PRs and pushes to `main`. Dependabot covers Go modules, Actions and the sandbox image.
- [x] **Branch protection** on `main` (a GitHub setting, turned on 24 Nov 2026): the "Check and test" CI job must pass before merging. Not required: the vulnerability check (a new advisory would otherwise block unrelated PRs), reviews (single maintainer), an up-to-date branch. Admins can bypass. Force pushes and deleting `main` are blocked.
- [x] **Codex PR review** (25 Nov 2026): `.github/workflows/codex-review.yml` reviews every push to a non-draft PR (and a draft when marked ready) with `openai/codex-action` (read-only, no network) and posts a comment that opens with a verdict (changes recommended / to consider / approval recommended), derived from the severities in Codex's schema-checked JSON output. Review guidance lives in `AGENTS.md`, which Codex loads. Needs the `OPENAI_API_KEY` secret; skips forks and Dependabot. Not a required check.
- [ ] Live-API smoke test: a manually triggered workflow with the API key as a secret, behind a `live` build tag.
- [x] **Run against the real API on the Mac** (9 Dec 2026, session `889ba4ee509f`): a small Go task with 4 model responses and 5 approved tool calls, including three parallel `write_file` calls in one response, worked end to end. It showed that the log had no token usage, so each model response is now a `model_response` event with its stop reason and usage, the CLI prints a token line per turn and warns when a reply hits `max_tokens`, and prompt caching is on. Still to watch on longer tasks: very long outputs and `max_tokens` cut-offs.
- [x] **Event seam:** `internal/session` defines typed, numbered events (`user_message`, `text_delta` (ephemeral, unnumbered), `model_response`, `assistant_text`, `tool_call`, `approval_requested`, `approval_resolved`, `tool_result`, `turn_done`). The agent emits them through `Agent.Emit`, and approvals are asynchronous: the loop waits until any client calls `Agent.Resolve`, or the turn is cancelled. The CLI renders events, answers approvals from the keyboard, and `-sessions` keeps them as a JSONL log per session.
- [x] **Resume:** each session's events are kept in `<dir>/<id>.jsonl` (`-sessions DIR`; `task run` uses `.tmp/sessions`). `-resume ID` (`task resume ID=…`) reads the log, `Agent.Restore` rebuilds the conversation, and the session continues in the same log with the next seq and step. Events carry a `step` (which model response they belong to) so messages are rebuilt exactly; a tool call without a recorded result gets an error result that says whether the tool never ran (it was waiting for approval) or may have run, so the model checks before repeating a side effect. Not recorded yet: the workspace and executor a session used, so you pass the same `DIR` yourself.
- [ ] Context management: no compaction yet. Token counts are recorded (`model_response` events); add threshold compaction on top of them (doc 02, Rec. 7).
- [x] **Streaming** (13 Dec 2026): every request streams (`client.Messages.NewStreaming`, accumulated into the full message with `Message.Accumulate`). Text arrives as `text_delta` events, which are ephemeral: no seq, not logged, skipped by `Restore`, because the same text follows as `assistant_text` once the response is complete. A stream that ends before `message_stop` fails the turn, and the half response is dropped. Not streamed yet: tool inputs, so a large `write_file` still appears only when complete (a `tool_call` preview with the tool name would help, and `eager_input_streaming` if inputs should stream too).
- [ ] `grep`/`glob` tools (ripgrep), and maybe a `list_files`.
- [x] **Permission rules** (14 Dec 2026): `internal/permission` reads allow/ask/deny rules from a JSON file outside the workspace (`-permissions`, default `<user config dir>/ultrared/permissions.json`; example in `permissions.example.json`). `Agent.Permit` replaces `NeedsApproval`: deny refuses with an error that names the rule, ask emits `approval_requested` with a `reason`, allow runs. Bash commands are split into parts that must all be allowed, including the commands inside substitutions and subshells; substitution, redirects and the like always ask. `-yolo` turns ask into allow, and deny rules still apply. Deny rules match commands as written, so wrappers like `sh -c` would get past them; so with any deny rule, `-yolo` skips asking for a bash command only if rules match every part, no variable is assigned and nothing is left unclosed (decided 16 Dec 2026, after a run of Codex findings that each hid a denied command some new way). A command that could match a deny rule once expanded (`$x`, globs, braces) asks even under `-yolo`. Path rules are checked on the path as written and on where it really leads (`Executor.Resolve` follows symlinks in the container or on the host); the stricter answer wins. Next: rules per project.
- [x] **Always allow** (16 Dec 2026): an ask suggests the allow rules that would let the call run (`Decision.Suggest`: `bash(ls *)` for a command that only reads (not `cd`: it moves where the next commands run, so it stays exact), `bash(go test *)` for a command with a plain subcommand, the exact words otherwise, `edit_file(src/**)` for a path), checked by deciding again with them added. They travel in `approval_requested.rules`; `Agent.ResolveAlways` approves and adds them through `Agent.Grant` (`Policy.Allow` in the CLI, `a` at the prompt), and `approval_resolved.rules` records them, so `Restore` adds them again on `-resume`. Session rules live only in the policy and the log, never in the rules file; deny and ask rules still beat them. The system prompt asks the model to write files with write_file and edit_file rather than heredocs or `sed -i`, which rules can't allow (session f71ed7d73a3e asked for each), and to give paths rather than `cd`. Not yet: saving a session rule to the rules file.
- [ ] Persistent in-container executor process, to avoid ~85 ms of `docker exec` per call.
- [ ] Server split: HTTP API + SSE event stream + auth; approvals as events; the CLI becomes a client (doc 03 §7). Then write `api/openapi.yaml` and build a first desktop prototype in `apps/desktop/`.
- [ ] Mobile: when the app is in the background, approvals need push notifications (iOS drops live connections).
- [ ] **Your checkout vs the agent's workspace** (open design question, 21 Dec 2026). The workspace is bind-mounted into the sandbox, so you and the agent share one directory. Source files are fine to share; installed dependencies are not, because they hold native binaries for one platform (`node_modules` has linux-arm64 esbuild and rollup from the sandbox; `npm install` on macOS replaces them, and the agent's tests break). For now `task serve` runs an app in the sandbox image with its port published, so the agent's install is the only one. The real fix keeps the two apart. Options to weigh: (a) the agent works on its own copy (a git worktree or clone) and hands back a branch or diff, which you check out and install for yourself, as cloud agents do; (b) keep the bind mount but put dependency directories on container-only volumes, which needs to know where they are (`node_modules`, `.venv`, `target`); (c) run everything, the app included, in the sandbox, with a port-publishing flag on the agent's container. (a) fits real repos and parallel sessions best, and is where the next item goes.
- [ ] Sandbox lifecycle: clone the repo inside the container, return a branch or diff, TTL reaper, lazy provisioning.
- [ ] Measurement: 10–20 tasks from your own merged PRs; compare pass rate and tokens against Pi with the same model.
- [ ] Optional: code mode via QuickJS-in-wazero (doc 04 §3.1).

## Open questions
- Desktop UI technology: a web UI in Tauri 2 (one codebase for desktop and mobile), Wails (Go, desktop only), or native SwiftUI? Decide once the server API exists.
- Where will the server run? On a Linux box, gVisor becomes available. Mobile needs it reachable over the network; for personal use a private network such as Tailscale is the simplest.
- Single user only, or multi-user later? This decides the isolation tier and auth design.

## Caveats on the research
- Many facts date from mid-to-late 2026 and change weekly: versions, tool counts, benchmark rows.
- The main architectural source is a non-peer-reviewed preprint (arXiv:2609.00006), and its Claude Code analysis uses an unofficial source snapshot.
- Each doc ends with a "Confidence & gaps" section. Read it before relying on a claim.
