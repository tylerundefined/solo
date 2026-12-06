# Solo — architecture (draft v0.1)

A desktop app with one screen: your todos and a chat with one long-running **orchestrator** (Solo) on
the left, and a board of **cards** on the right. Each card is one task and one Claude agent (its
builder), working in its own git worktree; you and Solo both talk to it directly.

## Decisions

| Area | Decision |
|---|---|
| UI | Go + [jamb](https://github.com/tyler-builds/jamb). Windows is the primary target; Linux (Wayland) is experimental and has no IME; macOS waits on jamb. |
| Claude | The user's own Claude Code, run by **`claudesdk`**: a minimal Go port of the open-source Claude Agent SDK for Python (MIT), in Solo's own process. It speaks the CLI's stream-json control protocol directly; there is no sidecar. |
| Orchestrator | One **global** session, resumed across restarts. Knowledge of live state comes from tools, not its transcript. |
| Repos | Settings hold a list of folders; every git repo found under them is known to the orchestrator. A folder there that isn't in git (and holds no repo) is listed too and takes threads the way t3code does: the thread works directly in the folder (`Part.InPlace`), with no worktree, branch, diff or merge, alone (not with other repos), and Done or Discard never touch the folder. So does a repo with no commits on any branch (`git.HasCommits`; commits under other refs, such as t3code's checkpoints, don't count), which has nothing to start a worktree from. A board card there still has a diff: see Board. Settings or Solo's `init_repo` tool can put the folder in git instead: `git init` on main, a default `.gitignore` if it has none, and a first commit. |
| Workers | One git worktree + branch per thread, `bypassPermissions`, no sandbox. |
| Landing | **You** click Open PR (GitHub via `gh`, GitLab via `glab`), then Merge once checks pass, or the forge auto-merges. Repos without a remote merge locally ("Merge locally"): `git merge-tree` builds the merge without touching a checkout, so it works with uncommitted changes or another branch checked out; a checkout on the base branch then fast-forwards, keeping your edits. A conflict goes back to the thread to resolve ("Resolving conflicts"), and the branch merges when it finishes (at most twice). Work that lands outside these buttons counts too (`internal/core/landed.go`): a PR the thread opens itself (`gh pr create`/`glab mr create` in its Bash output, also found in the saved transcript after a restart) or one opened from a branch it pushed (`gh pr list --head`, only PRs opened since the thread started) is linked and followed like Solo's own; and a clean worktree whose changes are already in `main` or a freshly fetched `origin/main`, by ancestry or by content (`git merge-tree` of the branch into the base changes nothing, so squash merges, rebases and cherry-picks count), is marked merged, ready for Done. A thread started from an open PR's branch (`spawn_thread` with `base`) to add to it is the exception: once its work is in origin's copy of that branch, that PR becomes the thread's (found with `gh pr list --head <base>`; never for the default branch), its later commits are pushed there (no force), and it is merged when the PR merges. These checks run when a turn ends, on load, and every 5 minutes for waiting threads. |
| Layout | Title bar (search, settings) · on the left, the todos over Solo's chat with the usage limits at its foot · on the right, the board's three columns (resizable divider between them). A card opens in place of the columns beside its own. A compact window shows one at a time: Solo's chat or the board (a switch in its bar), or the open card. |
| Persistence | SQLite (`modernc.org/sqlite`, no cgo), owned by Go. Claude's own transcripts are used only for `resume`. |

## Process model

```
┌──────────────────────── solo (Go) ─────────────────────────┐
│ jamb UI ── signals ── core                                  │
│                       ├─ OrchestratorManager                │
│                       ├─ ThreadManager (worker lifecycle)   │
│                       ├─ RepoIndex (scan folders, git info) │
│                       ├─ Worktrees (git worktree add/rm)    │
│                       ├─ Store (SQLite)                     │
│                       └─ agent.Direct (sessions)            │
│                            └─ claudesdk.Client per session  │
│                               normalizer: messages → events │
│                               in-process MCP tools, hooks   │
└──────────────┬──────────────────────────────────────────────┘
               │ stream-json + control protocol over stdio
               │ one `claude` child process per session, in its own process group
```

- Each session is one `claude` process. If it exits, the session's next message starts it again with
  `resume`; the context survives.
- Go is the source of truth for threads and state. Claude's own transcripts are used only for `resume`.

## Sessions (`agent.Direct`, `claudesdk`)

Core calls `agent.Direct`: `Open {sessionId, resume?, cwd, model, effort, systemAppend,
additionalDirectories, permissionMode, tools, mcpTools, …}`, `SendUUID {uuid, text, images, steer}`,
`Interrupt`, `StopTask`, `SetModel`, `Close`, plus `Probe` (models, account) and `Complete` (one-shot
small-model calls). Sessions report through callbacks: `OnEvent` with `init`, `turn_start`,
`text_delta`, `thinking_delta`, `assistant`, `tool_result`, `task`, `background`, `compact`, `state`,
`api_retry`, `rate_limit`, `turn_end {status, reason, usage, costUsd, steered}` and `exited`;
`OnToolCall` for the app's in-process MCP tools (Solo's, the secret tools, a card's tools); `OnAsk` for
AskUserQuestion; and `OnGuard`, the secrets guard's PreToolUse hook. `agent/normalize.go` turns the
CLI's raw messages into those events.

With `SOLO_DEBUG`, every session's raw messages are appended to `logs/<session>.jsonl` in the data
folder, with a `$exit` marker when its process ends, for debugging and replay tests.

## Claude SDK correctness rules (ported from t3code `ClaudeAdapterV2`)

1. **Streaming input, one process per session.** Follow-up turns are sent into the same live process
   (`claudesdk.Client.Send`), not a new one.
2. **Identity.** New session: pre-allocate a uuid and pass `sessionId`. Existing session: `resume`.
   Never reuse a fresh id with `sessionId` (a metadata-only transcript may already exist).
3. **Turn gating by prompt uuid.** Each user message carries a uuid. Frames are attributed to a
   turn only after the uuid echoes back; earlier root frames are held, which prevents background
   wakes from bleeding into the wrong turn. `result` closes the turn.
4. **Result interpretation.** `subtype: "success"` can still be a failure (`is_error`,
   `api_error_status` 429/529, `terminal_reason` such as `prompt_too_long` or `blocking_limit`).
   `terminal_reason: aborted_tools|aborted_streaming` means interrupted. Map these to explicit
   statuses.
5. **Options.** Claude Code's system prompt with Solo's appended (`--append-system-prompt`),
   partial messages, adaptive thinking with summarized display, setting sources user, project and
   local, `cwd` + `--add-dir`, and the claude Settings names.
6. **Process hygiene.** `claude` runs in its own process group on POSIX, so the whole tree (its MCP
   servers, shells) is killed with it when it exits or is closed (stdin closed, then SIGKILL after a few
   seconds). A stderr tail is kept **only before the first message** (startup errors), and later stderr
   stays out of the UI.
7. **Interrupt.** `interrupt()`, then wait for the turn's `result`. To restart a wedged session:
   `close()`, and the next turn reopens with `resume`.
   **Steer** (t3code's `steerTurn`): move the turn's foreground subagents to the background (the
   `background_tasks` control request, `claudesdk.Client.BackgroundTasks`, 5 s cap), then send the
   message at `priority: "now"`. Claude ends the running segment with an `aborted_*` result and carries
   on in a new segment that answers the steer; Direct marks that result `steered`, so the app keeps the
   turn going. Only a message to a
   working **worker** steers. The user's message to Solo while it works never reaches Claude mid-turn:
   Go queues it (see Orchestrator › Queued messages), because a message offered without `priority` can
   still be folded into the running turn, which ran two separate requests together.
8. **In-process MCP tools** are served by Solo over the control protocol (`mcp_message`), declared to
   the CLI as `{"type":"sdk"}` servers in `--mcp-config`, and marked `anthropic/alwaysLoad`.
9. **Probe** capabilities (models, account) by starting the CLI and reading its answer to
   `initialize`, instead of hard-coding the model list.
10. **Process environment** (t3code's `mergeClaudeProcessEnvironment`, `agent/entrypoint.go`).
   Every `claude` gets `CLAUDE_CODE_ENTRYPOINT=solo`, unless the user's or managed Claude settings
   set one in `env`, and none of the variables a parent Claude Code session exports (`CLAUDECODE`,
   `CLAUDE_CODE_SESSION_ID`, its messaging socket and token, …). Left unset, claudesdk reports `sdk-go`,
   and Claude Code then leaves out tools it keeps off in SDK sessions, the Artifact tools among
   them. That is undocumented, so a session meant to have Artifact that starts without it logs a
   warning.

### Verified live (claude 2.1.319 with the TypeScript SDK, again on 2.1.332 with claudesdk)

- Turns bind by uuid: `result.user_message_uuids` and the first stamped frame carry the send's uuid.
- Interrupt ends the turn with `terminal_reason: aborted_streaming` → `interrupted`.
- A SIGKILLed CLI mid-turn: the stream just ends with no result. Direct closes the turn as
  `failed/process_exited`, emits `exited`, and the next send reopens with `resume`; context survives.
  The raw log gets a `{"type":"$exit"}` marker so replays can reproduce this.
- Under `bypassPermissions`, **AskUserQuestion is still routed to the permission callback**
  (`can_use_tool`), so worker questions reach the app.
- A steer while a foreground subagent runs: the subagent moves to the background, the turn ends
  steered, and Claude answers the steer (`TestLiveSteerBackgroundsSubagent`).
- In-process MCP tools are marked `alwaysLoad`; otherwise Claude spends a ToolSearch round trip first.
- The CLI also emits `command_lifecycle` (queued/started/completed per send uuid). Solo's queued
  messages don't use it: Go holds them itself until Solo's turn ends (Orchestrator › Queued messages).
- Claude binary: Solo runs the user's own Claude Code, as t3code does, so it shares their install,
  sign-in and updates. `agent.FindClaude` tries the Settings path, then `claude` on PATH, then the
  installers' default locations (a desktop launcher's PATH often lacks `~/.local/bin`). Solo bundles
  no CLI, so it refuses to open a session without one. Settings shows the version and account found
  (`core.CheckClaude`: `--version`, then a probe).

## Orchestrator

- **Session:** `cwd` = app data dir, `additionalDirectories` = configured repo folders. Tools are
  Read, Grep, Glob, Bash, WebFetch, WebSearch, AskUserQuestion and the `solo` MCP tools, under the
  `allow` tool policy: Bash runs any command (compound commands, `cd`, builds, scripts, git writes).
  Edit and Write aren't offered. By process, not permission, code changes to repositories go to worker
  threads so they get a branch, diff and review.
- **MCP tools:** `list_repos`, `list_threads(include_closed?, limit?, days?, repo?)` (open cards,
  never capped; with `include_closed`, closed ones (merged, discarded, marked done) newest first,
  capped at the 20 newest from the last 30 days unless `limit` (max 100) or `days` asks for more, with a
  line counting those left out), `get_thread(id)` (status, its board column and why, its steps, last
  summary, files changed, pending question; for a done card, what reopening it brings back),
  `read_thread(id, tail)`, `spawn_thread(repo, title, prompt, model?, base?, scratch?)` (makes a card),
  `message_thread(id, text)` (the card shows it as Solo's), `interrupt_thread(id)`, `get_diff(id)`,
  `answer_question(id, answer)`, `reopen_thread(id)` (Restore from History when the user asks: its kept
  branch, or a new one from the base branch's head when its work landed, it had none, or it was
  discarded), `set_scratch(id, on)`, and the tools a card's buttons use, for when the user asks:
  `review_card(id, model?)`, `stop_card(id)`, `open_pr(id, draft?)`, `merge(id)`, `close_card(id, done|discard)`
  and `rename_card(id, title)`. Solo also has the secret tools every card has (see Secrets).
- **No updates from cards:** Solo hears nothing when a card finishes, asks or fails: the board shows
  it, and Solo reads a card (`get_thread`) when the user asks about it. Its chat holds only the
  conversation with the user. (The machinery that delivered `[thread update]` messages remains for
  what an older version saved, and has no producers.)
- **Queued messages:** the user's message to Solo while it works (a turn running, or a message just sent
  whose turn hasn't started) doesn't steer. `core.send` keeps it on the thread (`thread.queue`, shown as
  `ThreadView.Queued`, saved under the `state.queue.orchestrator` setting) instead of sending it, and so
  does a message sent while others wait, to keep their order. When Solo's turn ends, however it ends
  (Stop included: stopping moves on to what waits), `sendQueued` hands Solo the oldest as an ordinary
  message, which then joins the transcript; the end of that turn hands over the next, so each queued
  message is a turn of its own, in the order sent. A user message to Solo takes its hidden context (a
  recap after a fresh session) when it is handed over (`SetSoloContext`), not when it queued. A
  restart keeps the queue; `ResumeInterrupted` sends it after Solo's own carrying on (or at once, if Solo
  wasn't carried on, unless it still waits on a question). While Solo waits on its own question
  (AskUserQuestion), a message isn't queued by Go: it goes to Claude, and the question is answered in its
  card. Sessions rotate only between turns, so a queued message goes to whichever session is current
  when it is handed over.
- **To-do list:** `add_todo`, `update_todo`, `remove_todo`, `list_todos` (core/todos.go). Solo judges
  what's a todo; most have no thread. A todo linked to threads is ticked off when their work lands
  (a pull request opened or merged, a merge, or the thread marked done). The user can tick todos off,
  or Start one as a card.
- **Sessions rotate; the chat doesn't:** once a turn ends with its context at 120k tokens (Settings:
  60k, 120k, 250k or never), or the user returns after 3 hours with 15k or more, Go starts Solo on a fresh Claude session (between turns
  only) rather than letting the SDK compact. The next message carries a recap built in Go: open
  threads, open todos, the last dozen messages. It goes as hidden context, not in the transcript, and
  is saved so a restart doesn't lose it. Cost runs on across sessions (`cost_base`).
- **Memory:** `remember(text, keywords, repo?, replaces?)`, `recall(queries[])`, `forget(id)` over a
  SQLite FTS5 table (BM25, Porter stemming; store/memory.go). Each memory is one fact of at most 400
  characters; replacing one keeps the old row, marked superseded. The newest memories, up to about
  1.5k tokens, load into the system prompt at session open, so most need no search. `recall` merges
  several phrasings by reciprocal rank across memories, Solo's own earlier messages and worker
  threads' title, task and summary, returning a few one-line results. It is capped at two calls a
  turn. Deferred: per-message auto-injection, model-distilled memories, embeddings, a memory UI.

## Worker threads

- Worktrees start from the latest default branch: Solo fetches `origin/<default>` (origin's HEAD, else
  main or master) and runs `git worktree add <data>/worktrees/<repo>/<title>-<id> -b <branch>
  origin/<default>`. Without a remote, the local main or master.
- Branch names: `solo/<title>-<id>`, unless Settings has naming rules (global, or per repository).
  Then a small model (`complete` RPC: one turn, no tools, no session) names it; an unusable answer
  falls back to the default name, and a taken name gets a numeric suffix.
- Commit messages: threads write their own commits. Settings' commit rules, when set, go in every
  thread's instructions (its system prompt, so resumed sessions get the current ones) in place of the
  Conventional Commits default. Solo's own commits don't follow them: the fallback commit of what a
  thread left uncommitted (`chore: uncommitted work from <title>`, which the PR text skips), the
  local merge commit (`Merge <branch>: <title>`) and the first commit of a folder put in git. A squash
  merge on the forge takes its message from the PR title, which has its own rules.
- Settings (laid out as t3code's: a page list on the left, rows in cards, changes saved as they're made)
  has a page each for General, Repositories, Models (Solo and threads), Branches and commits (naming
  rules and their model, commit message rules), Pull requests (title and description rules, their
  model, merging) and History. The worktree is removed after merge
  or discard; the branch is kept until merged.
- Session: `cwd` = worktree, `permissionMode: "bypassPermissions"`,
  `allowDangerouslySkipPermissions: true`, default model configurable.
- AskUserQuestion goes to Go → shows in the card and pinned above Solo's composer. You or the
  orchestrator (`answer_question`) can reply.
- Status machine: `queued → starting → running ⇄ waiting → idle | failed | interrupted → merged |
  discarded | archived`, plus `running ⇄ background`. No concurrency cap. After each turn Solo counts
  the files the branch changes: an idle thread with changes is "Ready to merge"; one without shows
  "No changes".
- **Background work** (verified live, claude 2.1.321, SDK 0.3.319): a turn can end while a command run
  with `run_in_background` or a background subagent still runs. The CLI sends
  `background_tasks_changed` with every live background task (replace semantics; ambient tasks are
  left out), which Direct reports as a `background` event. A turn that completes with any left
  ends `background`, not `idle`: shown at work (its card in Working, an hourglass, the pinned line
  says what and for how long), landing disabled in the header and the
  merge card alike, and the orchestrator told it isn't finished. When a task
  finishes by itself (`task_notification` completed or failed) the list empties and the CLI starts a
  turn of its own to read it, so the thread stays `background` until that turn ends (30 s fallback if
  none comes). A task stopped (`stopTask`, or Claude's TaskStop) wakes no turn: the thread settles at
  once. Stop stops background work too (`session.stopTask`); an effort change waits for it; the
  process exiting kills it (the thread is stopped), and a restart resumes the thread with a note
  naming what was stopped.
- **Restart:** like t3code, Solo carries on what a restart cut short. On load, a thread that was starting
  or running is marked interrupted and its unfinished steps end (tool calls without a result, running
  tasks); the commands and subagents among them are noted. `ResumeInterrupted`, called once the
  orchestrator is set up, resumes each session with a note that Solo restarted, what that stopped, and to
  check a step took effect before repeating it; a worker that never reached Claude starts over. A thread
  carried on 3 times within 5 minutes stays stopped (loop guard, logged in the `resume-log` setting), and
  Settings › General can turn this off. A thread waiting on a question stays waiting: the question is
  pending again, and its answer reaches the thread as a message. Threads the user stopped stay stopped.
- Cards stay on the board until the user marks them **Done**, offered for any thread that isn't working,
  landed or not. Done sets `done_at`, removes its worktree, and moves the thread to Settings › History;
  a thread whose work landed (or had none) loses its branch too. One with changes that haven't landed
  (`Unlanded`) asks first, and keeps its branch with its uncommitted edits committed, so nothing is
  lost; **Discard** is what deletes work. Discarding marks it done too. **Restore** recreates the
  worktree at the same path (on the branch if it survived, else a new one from the base branch's head),
  so the Claude session resumes. A surviving branch whose work already landed (its PR merged, or its changes are in the base branch) starts again where it landed (`Part.Landed`, or its head), so what merged doesn't count as changes, nor close it as merged again. A merged or closed PR it lets go of is kept in the part's `PastPRs`,
  and PR discovery never links it again, though its branch has the same name. The user's message to a thread or card that is done (merged,
  discarded or marked done) restores it the same way first (`reopenForMessage`), so its composer stays
  open, and a card then moves to the column its work puts it in.
- **Scratch threads** (`threads.scratch`, `core.Core.SetScratch`): a thread the user started only to
  try or test something (a benchmark, a spike) and doesn't mean to land. Solo starts one with
  `spawn_thread(..., scratch: true)` or turns the mode on or off with `set_scratch(id, on)`, only
  when the user says so; the user does it from the thread's More menu ("Mark as scratch", "Not
  scratch"), and a "scratch" label shows in its header, beside where "not in git" would. Nothing
  about landing asks for attention: it doesn't count toward "needs you" (the bar's count, next-thread),
  failed checks on a PR it already has raise no notification, and an idle one reads as Finished, as
  an in-place thread does. A question or a failure still needs the user. Thread updates, `get_thread`
  and `list_threads` tell Solo it is a scratch thread with nothing to land, and the user turning the
  mode on or off is noted for Solo's next message. It is not another way of working: it keeps its
  worktree and branch, its worker may commit, Done and Discard do what they do for any thread (Done
  keeps an unlanded branch, but doesn't ask first), and the header's Open PR / Merge stays, as a
  secondary button, so the user can still land it.
- Pull requests (`internal/forge`): the forge comes from origin's host, or `git config solo.forge
  github|gitlab` for self-hosted ones. Open PR commits leftovers, pushes the branch and opens the PR
  against the base branch. The PR text model (Settings › Models; Haiku by default) writes the title and
  description from the commits, changed files and summary, following Settings › Pull requests' title
  and description rules (one call); the description can be turned off. Settings › Pull requests also
  picks Claude Code skills (`prSkills`). With one chosen, the text comes instead from a one-off Claude
  Code session (`Core.runJob`: a session opened with `Ephemeral`, no transcript) in the
  branch's worktree, with the PR text model, the chosen skills only (`skills`), and the tools Skill,
  Bash, Read, Glob and Grep, so skills load natively and run their bundled scripts. It answers in the
  same TITLE:/DESCRIPTION: format within 5 minutes. Empty title/description rules add no defaults, so
  the skill alone sets the format. It is told not to change the worktree; if HEAD, the branch or
  `git status` differ after, Solo resets and cleans it back and posts a notice. A skill that is gone
  is skipped with a notice. If the model or agent fails, the title is the worker's one commit (else
  the thread title) and the body its summary. Open PR is a split button whose menu opens a draft; a draft gets
  Ready for review, and auto-merge turns on only once it's ready.
  With Settings › Git › Auto-merge, Solo also runs `gh pr merge --auto` (`glab mr merge --auto-merge`).
  A watcher polls open PRs every 30 s: failed checks (sent to Solo to have the thread fix them, or just
  shown, per the setting), passed checks, closed, merged (the thread closes and its worktree goes).
  New commits a thread makes are pushed to its PR at the end of each turn. A thread with a merge card
  then gets it posted anew, with the same summary, at the end of Solo's chat (the old one goes), so it
  isn't left far up the conversation. The card waits until Solo is between turns with no thread
  update on its way, which puts it after Solo's answer to the turn that made the commits. The card is
  also posted anew when checks that failed pass again. Nothing is re-posted when nothing was pushed,
  the thread has no card, none of its PRs is still open, or it is a scratch thread.
- **Merge pill** (`gui/mergepill.go`): a pill at the top right of Solo's chat (not a thread's) counts the
  merge cards still waiting on the user ("3 to land") with a dot per card in its checks' color, so they
  stay one glance away however far the chat has moved past them. A card waits while its thread hasn't
  merged, been discarded or been marked done (`cardLive`), newest first; with none, there is no pill.
  It covers nothing until clicked; then it lists the cards over the chat, a row each, with every action
  the card has: the landing button (the header's and the card's, from one description, `gui/land.go`'s
  `landSpec`, so it acts and shows busy the same way), the PR link(s) with their checks, Review changes,
  and "…" for Request changes, Show card in chat (scrolls to the card and its summary), Done and Discard.
  A narrow list gives each row's title a line of its own. Escape, a press outside and its close button
  close it. Since the pill keeps merge cards in view, the chat's "needs you" jump control counts only
  unanswered questions.
- Multi-repository threads: one task across repositories (client, API, database) is one thread with
  a part per repository (`core.Part`: worktree, branch, base, PR; stored as JSON in `threads.parts`,
  the first mirrored into the single-repository columns). Every repository gets a worktree on the same
  branch in `<data>/worktrees/threads/<title>-<id>/<repo>/` (the title it had when they were made; a
  later rename keeps the folder), and the session runs in that folder.
  Changes and the diff prefix paths with the repository. Open PRs opens one per changed repository,
  each description listing the others; the split button's menu opens or merges one repository on its
  own. Auto-merge is each forge's own. The thread is merged once every changed repository has landed.
- Discarding a thread deletes its message images and files (the user's and its agent's), except ones
  another thread's history still shows, such as a screenshot Solo showed the user again or a file Solo
  passed on.
- **Screenshots of UI changes:** both prompts ask for them. A worker whose work changes what a user
  sees (in any repository) puts screenshots of each changed view in its summary, before and after (the
  base commit rendered from before its changes or a temporary checkout) or after alone for a new view,
  saved outside the repository; when it can't take them it says why. Solo asks for them when it gives
  a thread such a task, shows them when it reports, and sends the thread back when they're missing
  without a reason. Both are told how to embed an image (below).

## Secrets

An agent can ask the user for a secret (an API key, token or password) and use it without seeing it
(`internal/secrets`, `core/secrets.go`). The shape follows t3code's `request_secret` (a masked card in the
conversation; the agent hears only saved or declined), but where t3code keeps the value in a 0600 file
and hands the agent its path to `cat`, Solo keeps it in the OS keyring and puts it only in the
environment of one command that Solo, not the agent, runs.

- **Tools** (`core.SecretToolSpecs`, served by core for Solo and every thread, as `mcp__solo__<name>`):
  `request_secret(name, reason, replace?)` asks the user and waits; it is pinned and answered like a
  thread's question (a `QuestionData` whose question carries `agent.SecretRequest`), with a masked field,
  Save securely and Decline. `list_secrets` lists names. `run_with_secrets(command, secrets[], cwd?,
  timeout_seconds?)` runs the command with bash (Git Bash on Windows; else sh or cmd) and the named
  secrets set as environment variables, and returns its exit code and output.
- **Storage:** global, by name: one list for every repository, as Solo is, since a token such as
  `CLOUDFLARE_API_TOKEN` or `NPM_TOKEN` is the user's across repositories and names are environment
  variable names. Values are in the keyring under the service `solo-secrets` (go-keyring: the Secret
  Service on Linux, Credential Manager on Windows, the Keychain on macOS) and never fall back to a file;
  without a keyring, `request_secret` says so. The list (names, when saved and last used, by which
  thread) is the `secrets.index` setting. Settings › Secrets adds, replaces and deletes them; no value is
  ever shown, there or anywhere.
- **Use:** Solo reads the values from the keyring and runs the command in a shell of its own, in the
  thread's folder (a thread's `cwd` must be inside it), with a temporary folder of its own (removed
  after), stdin closed, and the secrets in its environment and nowhere else. When it ends, its process
  group is killed (POSIX), so nothing it left running keeps the values.
- **Values** need at least 8 characters (`core.MinSecretLength`): every value is taken out of what Solo
  stores wherever it appears, and a shorter one ("1234", "admin") would take ordinary text with it. The
  card and Settings say so and won't save one.
- **Redaction** (`secrets.Redactor`): every kept value, not only the ones given, is replaced with
  `[secret NAME]` in the output, as is its hex, base64 (both alphabets, padded, and at each alignment it
  can have inside longer encoded text), URL, JSON and Go escaping, the value reversed, and any run of 8
  or more of its characters (a prefix, a half). For a URL-shaped value (`postgres://app:pw@host:5432/db`)
  that last rule covers only its password and query values, so the host, port and path don't take
  ordinary words out of the output; the URL itself, and the password alone, are still taken out. As a
  net under all that, every transcript item, thread summary and memory Solo stores, and every message to
  an agent (a secret the user pastes anyway), has the values and their full encodings taken out.
- **Files** (`secrets/files.go`): no file is left worse than it was. Before the command runs, Solo reads
  the agent's own folder (a thread's worktree, Solo's working folder), the user's common credential
  files (`.npmrc`, `gh`'s `hosts.yml`, `.aws/credentials`, …) and the git config of the command's folder.
  Afterwards, a file that held a value before is left alone; a credential file or git config the command
  made hold one is put back as it was (or removed, if the command made it), never given a placeholder;
  and a file in the agent's own folder the command wrote a value into gets the placeholder, or, in a
  binary file, as many `*`, so nothing in it moves. No other folder is looked through or changed: Solo's
  own commands may run in the user's checkout, and a file they write there keeps what they wrote. A folder
  too large to read in 5 seconds is reported as not fully checked.
- **Guard:** an agent's own Bash, PowerShell, Read, Grep and Glob calls go through a PreToolUse hook on
  every session (`agent/direct.go`; hooks run under `bypassPermissions` too), which asks core
  (`Callbacks.OnGuard`, `secrets.Guard`); commands for `run_with_secrets` are checked the same way. It refuses
  only what reads Solo's secrets: a keyring reader (`secret-tool lookup`, the Secret Service over D-Bus,
  `security find-generic-password`, `cmdkey`, Python's `keyring`, …) in a command that names
  `solo-secrets`, and `/proc/<pid>/environ` or `mem` of a process in the group of a command running with
  secrets (`/proc/*/…`, a variable in place of the PID, or `ps e` only while one runs). Searching code
  for these words, and reading an unrelated process's environment, go through. Linux has no way to make
  the command's environment unreadable to the same user (a process can only make itself undumpable, and
  `execve` undoes it), so this is a check on what the agent asks for, not a wall.
- **Remote:** a secret is typed only at the desktop. A paired device shows the request and can decline
  it; `api.Secrets` is the desktop backend's alone, and `core.Answer` refuses a text answer to a request,
  from a device or from Solo's `answer_question`. The relay never carries a value.
- **Limits.** An agent runs as the user with a shell. Solo keeps the value out of every path it controls
  (tool results, transcripts, the agents' environments and prompts, the relay, its database and logs)
  and closes the obvious deliberate ways around that, but it can't stop an agent set on defeating it:
  a command can transform the value beyond what redaction recognizes (`fold -w 7`, adding to each
  character), send it over the network, or write it outside the agent's own folder; a program the agent
  writes can read the keyring, or the command's environment while it runs, without matching the guard,
  and a Bash call started alongside `run_with_secrets` is checked before that command exists. Redaction
  is a safeguard for honest agents, not a sandbox.

## Go SDK (`claudesdk/`)

A minimal, unofficial Go client for Claude Code, ported from the open-source Python Agent SDK. It runs
the user's `claude` in stream-json mode and speaks its control protocol: initialize, interrupt,
set_model, set_permission_mode, stop_task, permission requests (can_use_tool), hooks (hook_callback) and
in-process MCP tool servers (mcp_message). `Complete` makes one-shot small-model calls (no tools, MCP
servers or settings: about 2k tokens of prompt). It imports nothing of Solo's, so it can move to a module
of its own. `go test -tags live ./claudesdk` runs it against the real CLI.

`agent.Direct` runs every Solo session on it (see Sessions). Its normalizer was ported from the
TypeScript one of the sidecar Solo had before, and checked against that one's output for a recorded
session (`agent/testdata`, `TestNormalizerMatchesRecordedEvents`). Tests run a fake claude
(`agent/agenttest`): the test binary, started with the CLI's flags, speaks the same protocol with
scripted behavior.

## Board (`gui/board.go`, `gui/cardview.go`, `core/card.go`, `core/cardconflicts.go`, `core/route.go`)

Every worker is a card: one task and one builder session, which the user (in the card) and Solo
(`message_thread`) both talk to. Its state is `CardState`, kept as JSON on the thread (`threads.card`).

**Columns.** A card is in one of four columns, each whose move it is: Working (the builder or a review
is at it), Your turn (it finished, asked something, failed, was stopped, or its pull request conflicts
or failed its checks), Waiting (a pull request is open, until it merges; passing checks don't move it)
and Done (merged, marked done or discarded). The board shows three: Working, Your turn, and Landing,
which holds the Waiting cards and under them, a line each, the Done ones of the last three days, less
what the user cleared (`Settings.BoardClearedAt`, `BoardClearedCards`; History keeps them all). The column is stored on the
card (`CardState.Column`) with why and when it last moved (`Moved`), and changes only when the thread
does: `notify` runs `syncCardLocked` on each thread change before anyone hears of it, which sets the
column `cardColumnLocked` gives for the thread's state and marks the change with `Change.CardTo`. The
GUI only reads it (`gui.boardColumn`). A card coming to Your turn is an OS notification, saying why.

**Steps.** A card shows what it did, oldest first (`CardState.Steps`), with its newest coloured: blue
while it works, amber when it asks, red when it failed. They come from the builder's own todo list
(TodoWrite, or Claude Code's TaskCreate and TaskUpdate, read as the calls stream in:
`cardTodosLocked`): finished todos join the steps, once, and the one in progress is `CardState.Now`.
A turn that finished with no new step adds the first line of its report (`cardTurnEndLocked`), and Solo
adds its own for what it sees happen: a review and its findings, a stop, repositories added or removed, a
pull request opened, failed checks, conflicts, a merge. No model summarizes a card. The builder's
instructions ask it to keep a todo list for every task (`cardRules`). The board card shows the last four
steps with "+N earlier"; a collapsed card (`Settings.BoardCollapsed`) is one line with its newest step.

**Making a card.** Solo makes cards (`spawn_thread`), and a todo's Start does (`CreateWorker` with
`FromUser`), which shows at the top of Working while Solo picks its folders. A card without a folder
goes where `routeCard` reads its task to be about: the folders it @-mentions; else the small model
(`Settings.SummaryModel`) reading the task against each folder's name, path, README and latest cards;
else the folders the task names, or the folder of the latest work. Either way the worktrees are made at
once. A card whose folders Solo only guessed (`CardState.Picked`) is told so before its task
(`pickedNote`), with the other folders Solo knows.

**Folders.** Claude keys a session by its folder, so a card's session never moves (`CardState.Dir`). A
card whose folders Solo guessed, or that has several, runs in a folder of its own,
`threads/<title>-<id>`, with its worktrees inside it, so any of its repositories can go, the wrong guess
too. A card in one repository the user or Solo named runs in that worktree, where Claude finds the
repository's own instructions, settings and skills from the start. The builder changes its folders
itself as it learns where the work belongs (`cardfolders.go`, as `mcp__solo__add_repo` and
`remove_repo`): an added repository gets a worktree on the card's branch from the latest commit of its
default branch, in the card's `threadDir`; a removed one loses its worktree, its uncommitted edits
committed first, and its branch unless that has commits (`CardState.Kept`, so adding it back picks the
branch up again). The folder the session runs in, a repository with an open pull request and the card's
only one stay. Changes made outside the builder's turn reach it before its next message
(`CardState.Folders`). A card's layout is fixed when its worktrees are first made (`pinLayoutLocked`);
Restore remakes them where they were (`Part.Home`).

**Review.** A review runs only when the user presses Review (or asks Solo, `review_card`):
`ReviewCard` makes a fresh, read-only session (`KindLead`, role `reviewer`, on `Settings.CardReviewModel`
or a model picked for this review from the button's menu) in the card's folder, with Read, Grep, Glob,
Bash and the web, and the card tool `review`. It is told the task, what the user and Solo said to the
card since (`CardState.Replies`), the builder's last report, the commands the builder ran after its last
edit with the end of their output (`builderRuns`), and the git commands that show the diff. It never sees
the builder's transcript. Its prompt is `Settings.CardReviewPrompt` (default
`DefaultCardReviewerPrompt`). It ends with its findings, each with a severity (`must`, `should`, `nit`),
a file and line, and what to do. They are saved in the builder's transcript (`ItemReview`, shown as a
review block) and sent to the builder (`reviewMessage`, which the GUI doesn't show again), which replies
to each; a review with nothing to fix sends nothing. The card stays in Working from the press until the
builder's reply ends. The reviewer's session closes when it is done; its cost counts toward the card on
the Usage page.

**Stop** (`StopCard`) stops a running review, and the builder's turn and background work. Marking a card
done, discarding it or landing it stops a review first (`endCardWork`).

**Pull request trouble.** When a card's pull request comes to conflict with its base or fails its checks
(and Settings › On failed checks isn't "Just notify me"), its builder is asked to merge the base in and
resolve the conflicts, or to fix the checks; Solo pushes its commits when its turn ends. A card at work
is asked when its turn ends. It is asked once per trouble (`CardState.Conflicts`), so a builder that
couldn't fix it leaves the card in Your turn.

**In place.** A card in a folder worked in directly (`Part.InPlace`) has no branch. Solo snapshots the
folder before the builder starts (`snapshotInPlace`, as `Part.Snapshot`) and again for a review, in a
bare repository of its own for each folder (`git.Snapshots`, under `snapshots/` in the data folder, with
the folder as its work tree), so nothing is written to the folder or its own `.git`. Changes and Diff show
the changes since the first snapshot, and Done or Discard deletes the card's snapshot refs.

**Cards from before.** On load, a worker without a card gets one, keeping its session; a card from the
old model (a briefer and a reviewer, `CardState.Lead`) gets a fresh builder session on today's builder
model in its existing worktrees, told the task and the old builder's last report before the user's next
message (`CardState.Carry`, `migrateCardLocked`).

**The open card** (`gui/cardview.go`) takes the place of the board's columns right of the one the card
was in when it opened (from Landing, the last, those left of it), and stays there while the card moves;
the columns still shown narrow, down to their least, so it is at least `cardPanelMin` wide. It is the card's
builder's conversation (`threadPanel`), with its changes a tab away, Review (a split button) or Stop while
it works in its header beside the landing buttons, and one composer to the builder. Escape closes it.

## UI (jamb)

- **Center:** orchestrator chat. Markdown via `jamb/markdown`; tool calls as collapsed chips;
  status chips; Merge and Question cards inline.
- **Code blocks in messages** (every message `App.md` draws: Solo's, the threads' and the user's) have
  a copy button in the top right corner (jamb's `markdown.View.CopyCode`), which copies the block's
  code alone, without the fence or language; its icon turns into a check for a moment. It always shows,
  so a tap reaches it in the web client, sits on the block's background without moving the block or
  its text, and leaves selecting, sideways scrolling and the right-click menu as they were. Inline
  code has none.
- **Board:** the cards in three columns beside Solo's chat (see Board).
- **Open card:** in place of the columns beside its own: its transcript, a diff (`codeedit`, read-only), an
  input to message it, Review or Stop, and the landing buttons.
- **Composer button** (as in t3code): send; while the thread works, a red stop button, which turns into
  Steer once there is a message. A message sent then steers the turn and is tagged "Steered". Solo's
  composer has no Steer: while Solo works the button is Stop with an empty box and plain Send (Enter)
  once there is a message, whose tooltip says Solo reads it when it finishes. The message shows at the
  foot of Solo's chat, after its streaming text and working line, tagged "Queued", until Solo is handed
  it (Orchestrator › Queued messages). The web client draws the same views from the same `ThreadView`.
- **"/" and "@" in a message box** (`gui/mention.go`, after t3code's composer): "/" at the start of a
  word lists the skills and commands the conversation can run, as `core.Skills` finds them where Claude
  Code does (`~/.claude/skills` and `commands`, the organization's synced skills as
  `anthropic-skills:<name>`, plugins as `<plugin>:<name>` from `plugins/synced` and
  `installed_plugins.json`, and the project's `.claude/skills` and `commands`). "@" lists Solo's
  repositories and folders in Solo's conversation, and a thread's files and folders in a thread's
  (`core.SearchPaths`: `git ls-files`, so ignored files are left out; fuzzy, 50 at most). Picking types
  in `/name ` or `@path ` (quoted when it has a space); Claude Code runs the skill, and reads the file or
  lists the folder, itself. The list opens over the caret. jamb doesn't say where a text area's caret
  is, so the composer works it out from each edit, closes the list when a key or click moves the caret,
  and places the caret after what it types in with the field's Move to end action. Up and Down in an
  empty box bring back the messages sent there. A dropped file or folder that isn't an image is
  mentioned as `@path`.
- **Images:** paste, drop or attach images in any message box. They're copied into
  `<data>/attachments` (scaled to at most 2000 px and 3.5 MB) and sent as image blocks before the text.
  Messages to Solo also list the saved paths, so Solo can pass them on with `spawn_thread` or
  `message_thread`'s `images`.
- **Files:** the paperclip in any message box ("Attach files") takes any file. An image (PNG, JPEG, GIF
  or WebP by name, that Claude takes) is attached as above; any other file, or an image too large or
  not readable as one, is copied onto the machine that runs Solo beside the images, as
  `<data>/attachments/<uuid>-<name>` (`core.ImportFile` from a path, `SaveFile` from contents,
  `BeginFile` from parts; at most `core.MaxFileSize`, 64 MB, and 20 a message). The name says which
  kind an attachment is (`core.FileName`: an image is `<uuid>.<ext>`), so the API's `Send` still takes
  one list of attachments and the original name travels with the path. A name from another device is
  untrusted: `core.SafeFileName` keeps its last element only, drops control and invisible formatting
  characters (a right-to-left override can't disguise an extension), replaces the characters Windows
  refuses and trims the dots and spaces Windows drops, and the file is created new (`O_EXCL`) with mode
  0600, never executable. The guard on what is read stays the images': a message names only files
  directly in the attachments folder (`isAttachment`), a file must also be a regular file there, not a
  link (`isFileAttachment`, checked again when a queued message goes), and `ReadImage` and image blocks
  never read a file attachment. A file arriving in parts waits in `<data>/uploads`, which nothing reads
  and which is emptied when Solo starts, and becomes an attachment only once its size and SHA-256
  check out. The composer shows a file as a chip with its name and size (`gui/attach.go`):
  a spinner while it is copied, the share that has arrived while a page uploads it, and why when it
  fails, with Try again; × removes it, stopping an upload. Send stays disabled, and Enter only says
  why, while any file is on its way or failed, so a message never names a half-written file. The sent
  message, and a queued one, show the files as chips (`UserData.Files`, `QueuedMessage.Files`: path,
  name and size). Claude reads a file with its own tools: after the text, the message it is sent ends
  with `[Attached files, copied to this machine. Read them with your tools:` and a line for each,
  `- name (size): path` (`core.filesNote`), which the transcript leaves out. Solo's adds that it passes
  them on in `files`: `spawn_thread` and `message_thread` take `files` beside `images`, rather than a
  wider `images`, because the two reach the thread differently (pixels it sees, paths it reads) and an
  image is sometimes wanted as a file to process. A dropped file that isn't an image is still
  mentioned as `@path` on the desktop; a page gets no drops from jamb, so there files come through the
  paperclip.
- **Images in agents' messages:** an agent (a worker or Solo) shows an image by writing
  `![caption](path)`, with an absolute path or one relative to its working directory. Before the
  message is applied (`core.embedImages`), each local image it names is imported as the user's are
  (`ImportImage`: PNG, JPEG, GIF or WebP by content, at most 16 MB and 50 MP, scaled to the limits
  above, 20 a message), and the text is rewritten to point at the copy; the turn's result, which is the
  thread's summary, the same way. Web addresses, network paths, folders, pipes and files that aren't
  images stay as written. `TextData.Images` lists the attachments a message shows (`core.ImagesIn`),
  and the UI draws only those: a line of nothing but images becomes a row of previews with their
  captions (`agentText`), an image among text is drawn by the markdown view from a small preview, and
  a click opens either in the lightbox. Any other image a message names shows a placeholder, and
  nothing else is read.
- **Image viewer (lightbox, `internal/gui/lightbox.go`):** a click on any image in a conversation opens
  it among every image of that transcript (Solo's chat or the thread's), in the order they show: the
  user's attachments, those agents' messages show, then queued messages' (`conversationImages`); an
  image the composer holds opens among the composer's. The arrows under it and Left/Right step through
  them, stopping at either end ("3 of 7"; no arrows for one image). The wheel or a pinch zooms around
  the pointer, from fitting the window up to 800% (Ctrl+wheel still zooms the window), a drag pans the
  zoomed image, a double-click goes between fit and 100%, and the buttons, `+`/`=`, `-` and `0` zoom in,
  out and back to fit; moving to another image fits it again. The full-size image is shown (fetched
  for the lightbox with `RemoteImages`). A click on the image keeps it open; one on the backdrop or
  Escape closes it. A right click on the image there, or on an image in a message, offers **Copy
  image**, which puts the pixels on the clipboard (jamb's `SetClipboardImage`: a PNG on Wayland, a
  DIB and PNG on Windows, the browser's clipboard in a page), and on the desktop **Save image as…**. A screenshot outlives the worktree and its original file, and Solo reads a
  thread's (the paths are in `get_thread`, `read_thread` and the "finished its turn" update, listed
  after the text when clipping cuts them off) and shows it again with the same path.
- **Charts in agents' messages:** a fenced code block with the info string `chart` holds a small JSON
  spec (`internal/chartspec`: line, area, bar, scatter, pie or donut; a title, axis labels and series
  of `[x, y]` points), and `agentText` draws it where it stands with `jamb/charts`: hover shows
  values, the arrow keys walk the points, the legend toggles a series. Both prompts teach it
  (`core.ChartRules`). Nothing is stored beyond the message text, so charts replay as the text does,
  and the web client draws them with the same code. A block still open (streaming), nested in another,
  or whose spec is invalid, of an unknown kind or over the limits (64 KB, 12 series, 5,000 points,
  24 slices, 20 charts a message) shows as code. Excerpts (card steps, notifications) leave charts out.
- **Usage** (`gui/usage.go`, `gui/usagepage.go`, `core/usage_history.go`): the foot of Solo's chat shows each
  usage limit Claude reports (`rate_limit`), and a click on it (or "Usage" in Ctrl+K) opens the Usage
  page: each limit larger, a line of what was left of one over the past day (5-hour) or week, and each
  thread's share of what Solo's turns cost since the weekly window began. Solo keeps every reading that
  changed and each turn's cost (the growth of its session's `costUsd`; a card's leads count toward its
  thread) in SQLite for 35 days. Claude Code sends a reading only during a turn, rounded to 1%, so the
  line is straight between Solo's turns, and use on other machines or claude.ai can't be told apart from
  Solo's: the page counts Solo's own turns only. One-shot helper calls (titles, briefs, PR text) aren't
  counted. Machines in the same network (Settings › Remote › Network; REMOTE.md, Networks) share
  usage: the page then merges their readings into the line and lists what each machine's Solo used.
- **Search:** Ctrl+K (the title bar's
  Search) lists threads, including merged ones and History, and, from three letters, messages (yours,
  Solo's and the threads'), found with `core.SearchMessages`.
- **Model and effort per thread:** the thread's message box shows them; a new model applies at once,
  a new effort restarts the session (with resume) between turns.
- **Folders:** each thread's header opens its folder (the worktree, or the multi-repository folder) in
  an editor or a terminal (`internal/launch`: detected, or Settings' commands); a right click on a
  thread copies its paths and branch.
- **Notifications:** desktop notifications (jamb's `app.Notify`) while Solo isn't in front, when a
  thread asks, fails or finishes, a PR's checks fail or it merges, and when Solo replies. A click
  opens the thread. Solo is a single instance; on Windows its AppID is the installer's identity.
- Text deltas are coalesced (~30 ms) before signals update, to keep re-renders cheap.
- **First run** (`gui/onboarding.go`, `gui/onboarding_steps.go`, `gui/hints.go`): a new user gets a six-step
  setup in place of the main view. Welcome says what Solo is, with a picture of the loop drawn with the app's
  own pieces. Claude Code is `CheckClaude`, with what to run when it is missing or signed out, and the path
  setting. Models picks the model and effort for Solo and for threads, from the list Settings › Models
  offers (Claude Code's models, with its words for each; its family names on cards, every version in a
  menu). Repositories has the folder picker, `api.Setup.SuggestFolders`' usual project folders that hold
  repositories (offered, never added by themselves), and what the search found in each. Pull requests is
  `api.Setup.CheckForges` (`gh`/`glab` installed and signed in, per forge the repositories push to) and,
  where a forge is in play, the merge method, auto-merge and what happens when checks fail. Preferences has
  notifications, costs, and the editor and terminal a thread's folder opens in. The rest (branch, commit
  and PR text rules, PR skills, the helper models, scan depth, session size) stays in Settings. The setup
  has a larger scale than the app's views (`design.go`): its content grows with the window to 1,080 px,
  sits in the middle of the space between the steps and the buttons, and puts a step's two kinds of
  content side by side from 880 px. Every choice is saved as Settings saves it (`UpdateSettings`, in
  order; typed text once the typing stops), so Settings shows it, skipping keeps the defaults, and running
  the setup again shows the current values. A problem is checked again when the window comes back to the
  front. Where it stands is `Settings.Setup` (a step to resume at, or `done`); anyone with folders, threads
  or a conversation with Solo counts as set up, so updating shows nothing. Skip setup is always there, and
  Settings › General runs it again. After it, Solo's empty chat offers three tasks written about the
  user's repositories (a click fills the message box), and one-time hints, one at a time above the message
  box, explain the first thread, the first pinned question and the first merge card, and suggest pairing a
  phone once work has landed (`Settings.Hints`). A web page's backend isn't an `api.Setup`: it shows the
  starter tasks, not the setup or the hints.
- **Compact windows:** under 700 px wide, as on a phone, there is room for one thing
  (`isCompact`, `compactCenter`): Solo's chat with the todos, the board, or the open card. One bar tops
  the window (`compactBar`): a Solo | Board switch, with a count of the cards that need you, search and
  Settings; with a card open, its title and the button that closes it. A thread puts its model under its message box, Settings lists its pages across the
  top, and diffs are unified. The desktop window can be made that narrow too.
- **Touch:** an entry point sets `App.Touch` where the UI is used with fingers (a web page whose
  pointer is coarse). The UI is then drawn 1.2 times larger, so text is about 16 px, Enter in a
  message makes a new line and the button sends, and the hints of keyboard shortcuts are left out.

## Web build

The UI also builds for a web page (`GOOS=js GOARCH=wasm`, jamb's web target), so that Solo can be used
from a browser, on a phone too. `internal/gui` reaches Solo only through `api.Backend` (`internal/api`,
which `gui.Backend` names); the desktop's backend, `gui.Live`, is in `backend_live.go`, which a page
leaves out.

A page shares the desktop's types, not its code. In `core`, `store`, `git`, `forge`, `agent` and
`launch`, the files that run git, Claude, the database or the user's apps are marked
`//go:build !js`, and the types a client sees are in files that build everywhere:

- `core/view.go` (threads, parts, todos, settings, changes) and `core/items.go` (the transcript)
- `forge/pr.go`, `git/change.go`, `store/thread.go`, `agent/protocol.go`
- `launch/launch_js.go`: a page opens no editor or terminal, so its calls answer with an error

Keep code that touches the machine out of those files. `TestBuildsForWeb` (`internal/gui`) builds the
UI for the web and fails when it reaches something a page does not have.

A page cannot open an editor or a terminal (`launch.Available` is false there), so the UI leaves those
buttons out.

`cmd/solo-web` is the web client's entry point, and `scripts/web.sh` builds it with TinyGo into
`dist/web` (see [REMOTE.md](REMOTE.md)). It runs `internal/webclient`, which pairs with a machine and
shows its UI. With `?sample=1` it runs over `internal/sample` instead: generated threads and transcripts
as large as a busy real database, one of them streaming, which is what the UI is measured against.

Attachments work without a file system: a file picked in a page is stored by its contents
(`SaveImageData` for an image, `SaveFile` for any other file, which a page's backend sends to the
machine in parts; see REMOTE.md), and the UI reads every image through the backend (`ReadImage`), which
reads only the attachments folder, and never a file attachment: a file is shown by the name and size the
message keeps, not read back. With `App.RemoteImages` the UI fetches them off the UI thread and asks for previews
scaled down; the lightbox fetches the image at full size and keeps its file for Copy image, which a
browser lets a page write only while it handles the click. A page has no files, so it doesn't offer
Save image as….

What a remote device may change is checked at the machine. `api.SettingsPatch` is a change to the
settings field by field; its `CheckRemote` refuses the settings that name programs Solo runs (Claude's
path, the editor and terminal commands), which are set at the machine only. A thread runs one landing
action at a time (`core.ErrBusy`), so two devices can't both merge it.

`internal/remote/rpc` has the page's backend, `rpc.Client`, and the machine's side, `rpc.Host`
(see [REMOTE.md](REMOTE.md)). The UI tells such a backend which conversations are on screen
(`api.Watcher`), and loads fewer transcript items when `App.ItemLimit` says so.

## Repo layout

```
cmd/solo/            main
cmd/solo-web/        the web client's main, and its page (TinyGo; scripts/web.sh)
internal/api/        the interface between the UI and the engine; the settings patch
internal/remote/     remote access: secure (keys, handshakes), wire (records), rpc (requests and
                     state), host (the machine's side), device (a device's side), relaytest
internal/cloudflare/ deploys the relay and the web client to the user's Cloudflare account
internal/webclient/  the web client's shell: pairing and connecting, around the app's UI
internal/webhost/    the browser, as the web client reaches it through its host script
cmd/solo-localrelay/ the relay and the web client on this machine, for development
relay/               the relay: a Cloudflare Worker and a Durable Object (TypeScript)
e2e/                 remote access end to end in a real browser (scripts/e2e.sh)
internal/core/       orchestrator, threads, notifications
internal/secrets/    agents' secrets: the keyring, running a command with them, redaction
internal/store/      SQLite schema + queries
internal/git/        repo scan, worktrees, diff, merge
internal/agent/      sessions on claudesdk (Direct), the normalizer, event types; agenttest: a fake claude
internal/gui/        jamb views; builds for the desktop and for a web page
claudesdk/           the Go client for Claude Code (ported from the Python Agent SDK)
docs/
```

## Build phases

1. **SDK layer:** sessions on Claude Code + a headless Go harness running one worker end to end
   (`cmd/solo-harness`). Replay-fixture tests for turn gating, result mapping, interrupt, crash/resume.
   (First a Bun sidecar around the TypeScript Agent SDK; since replaced by `claudesdk`.)
2. **Core:** store, repo index, worktrees, ThreadManager.
3. **Orchestrator:** session, MCP tools, proactive updates.
4. **UI:** jamb views.
5. **Packaging:** `scripts/appimage.sh` (Linux) and `scripts/windows.sh` (Windows, built from Linux in
   CI). The app is one program; Claude Code is the user's own.

## Open defaults (change if you disagree)

- Orchestrator model: Opus; workers: Sonnet. Both configurable per thread.
- Auth: the user's existing Claude Code login or `ANTHROPIC_API_KEY`.
- App name: **Solo**.
