# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch: for Claude Code, what pi-envoy and pi-legion are for Oh My Pi.
It puts the session's Envoy messages into its conversation, makes a person's Dispatch message their own turn, puts the `dispatch` command on the Bash tool's `PATH`, and runs the Legion phase worker in a pane `legion claude-bridge` launched.
The Codex CLI plugin, `@sjawhar/codex-envoy` (`codex/`, `src/codex/`), is built from this source.
`AGENTS.md` has the rules, and `README.md` how each part behaves.

## Parts

- The MCP stdio server: the session's Envoy ingress and the `envoy_*` tools, and in a Legion pane the claim and the `legion` tool, on the Legion modules pi-legion runs (`packages/pi-shared/ARCHITECTURE.md`).

- The mod (`hooks/mod.ts`): a Claude Code mod the server reaches over a socket of the session's own, the only way a message reaches a terminal session's model.
  In a Legion pane, `legion claude-bridge` takes the deliveries instead.

- The build makes each role's Claude Code plugin from the sources an Oh My Pi role uses: pi-shared's role skill table, pi-legion's `agents/` and the pinned community skill releases.

- The Codex plugin is a package of its own: Codex's validator refuses a manifest naming its hooks file, so its hooks sit where Claude Code reads its own, and an npm install takes a package's root.

## Invariants

- As in pi-envoy, inbound renders only through `renderInbound`, a person's turn comes only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.

- The session advertises the delivery modes `sessionCapabilities` computes from what it can take now, never a constant, so Dispatch refuses a message nothing can show rather than report it delivered.

- Every message into a terminal session goes through the mod's `session.message`.

- A live view's row names a sender only from a record of who put the row in, never from its words, its shape or by elimination.
  The records are the plugin's own record of each inbox line it writes, under an id only it holds; the bridge's report of the uuid Claude Code keeps for each input it puts in; the mod's stamp on a person's Send; and, in Codex, the version-7 client id the plugin gives each line it queues with `thread/queue/add`, and its record of each hook context it writes, bound to the byte the rollout ended at when the hook wrote it.
  Each record names only the first row it fits, so a later row that copies a recorded line's id or words is not named by it.
  A row no record names shows a stated unknown that lists every possible sender.

- The live view's state of work, the status and end of a result whose call started work, and when a call with no result reads incomplete are derived in pi-shared alone (`AgentWork`, the publisher's `turnEnded`, `packages/pi-shared/ARCHITECTURE.md`): each runtime's adapter here only maps its records to the start, run, end or link of a subagent or a background job, to the end of the session's process and to the places where a turn ended, and keeps no rule of its own for any of them, an earlier process's work included.
  Which record means which event is each adapter's choice, made where it reads its runtime's records.
  A turn ends only at a record the runtime writes where it ends, never at a prompt or another row a person or a program puts in, since such a row can come while a call runs.

- A Claude Code call starts at the time of the row that holds its own `tool_use` block, and its result ends at the time of its own row, on every surface, live, after a reload, on a page, in a session taken up later and on a subagent's page and card (`ClaudeSessionRecords.resultEndedAt`).
  Claude Code writes each block of a response as a row of its own and runs a call once its block is written, so the response's first row and its step's first snapshot stand earlier, by the thinking and by the calls written before it.
  A call read from a transcript carries that start on its part (`ClaudeStreamPart.startedAt`), since the table of kinds reads a call from its part, not its row; a call whose step's snapshot is drawn live, before Claude Code writes that row, takes its start from the session's records once the row is read.

- The bridge's report crosses its inbox socket (`packages/daemon/internal/claudebridge/inbox.go`), a wire between the daemon and the plugin, which deploy apart.
  An older plugin never asks for the report and works as before, and a plugin beside a bridge that sends none names no pane row from it.

- Every registry write goes through the session's one `serialized` chain: the listener merges topics and never removes one, so a write out of order restores what was removed.
  Nothing in the chain waits without a bound, since shutdown's deregistration queues behind it.
  A registration reaches the chain only through the session's `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`), which joins the registrations asked for while one waits into one and sends it inside the chain, so no step inside the chain asks the lane for a registration: it would wait for itself.
  Ending a visit at its DELETE invalidates its registration even before the shared identity changes, and a retry waiting in the chain must still be owed when it sends.

- The Codex server and its standby have one stop, `beginStop` (`src/codex/codex-process-reads.ts`): stdin's end, each signal, a throw and each way out begin it, and it kills each `ps` they started in the background before the rest of their teardown runs.
  From then on `psLater` starts no `ps`, and its answer, `the process is stopping`, is no process gone.
  `bin/envoy-channel.ts` installs the signal handlers once, for the Codex modes alone, before the server's or the standby's first read, and they stay until the process exits: a signal once the stop has begun ends the process by that signal as soon as those `ps` have exited.
  The stop holds for the rest of the process's life, so a process runs one server or one standby.

- The mod's socket lives only in a directory its user alone can create in, never `TMPDIR` or `/tmp`: whoever binds the path first can read the conversation and prompt as the person.
  Claude Code 2.1.339 and later also refuse a socket whose link count is not 1, and neither Claude Code nor the mod says so.
  A file system that reports two links for every socket, as gVisor's 9p does, then leaves the session with no mod: no live view, no `btw`, and outside a Legion pane no message reaches the model.
  The remedy is a private local `XDG_RUNTIME_DIR` (mode 0700), the first base the socket is looked for in.
  In Legion this would hit an issue-pod role set to `claude` once the pods' Claude Code pin reaches 2.1.339: its socket goes under its `CLAUDE_CONFIG_DIR` on the issue volume, which is 9p under gVisor (`claudeConfigDir` in `packages/daemon/internal/runtime/sandbox/manifest.go`).

- No hook process trades this machine's device login: one detached reader per session does (`hooks/detached-reader.ts`), started so that it is no process of the hook's tree, group or session, and it exits only once the login's lock is let go.
  A host ends a hook at its timeout or on a cancel, and a trade may be refreshing the login, which spends its refresh token: an end before the new one is saved ends the login at the next refresh made more than five minutes later.

## Decisions

- The MCP server serves no Dispatch tool: the model reaches Dispatch only through the `dispatch` command, built from the same `@legion/envoy-client` CLI as pi-envoy's.

- No permission relay: no reply path here authenticates its sender, so one would let an unauthenticated Envoy payload approve tool use.

- `.omp-plugin/plugin.json` declares an empty `mcpServers`, so Oh My Pi starts no server from this plugin: the server needs Claude Code's session identity, and Oh My Pi gets Envoy from pi-envoy.

- A Codex plugin server copies its build's `dist/` and `package.json` out of Codex's plugin cache into the plugin's state directory and runs its children from the copy (`src/codex/codex-runtime.ts`): Codex deletes an old version's directory when it installs a new one, also under running servers.
  The copy is per build, not per version, since a local marketplace installs different builds under one version.
  Each process that runs from a copy records itself in it, and a copy goes only when none of the processes it records still runs and it was last touched three days ago or more; a deleting server moves the copy away whole first, and when a starting server touched it meanwhile, puts it back, or leaves it where it moved it when the path was made again, since that server may work in it.
  Codex's hook check reads the version's own directory, so nothing in the plugin keeps a running session's hooks after that deletion.

## Build and deploy

Claude Code installs a plugin without `node_modules` or an install script, so the package declares no runtime dependency: each executable is a Bun bundle inlining everything, the workspace packages among it.
Nothing commits `dist/` or `legion/`: `scripts/verify-build.sh` builds them twice on the pinned Bun and fails when the builds differ, in pull-request CI and in the release, which packs both packages at one version, publishes them to npm and tags `claude-envoy-v<version>` (`.github/workflows/release.yaml`).
The check that `scripts/build-inputs.txt` names every file the build reads (`tests/build-inputs.test.ts`) runs no build: it reads the record of the build's reads that `scripts/build.ts --out` writes to the file `--reads` names, in CI the record of `//packages/claude-envoy:built`, so how long a build takes plays no part in its result.
Claude Code installs from `.claude-plugin/marketplace.json`, Codex from `.agents/plugins/marketplace.json`, and the worker image carries a build (`README.md`, "The bundle" and "Updates").

## Where to start

- `src/envoy-channel-server.ts`

- `hooks/mod.ts`

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
