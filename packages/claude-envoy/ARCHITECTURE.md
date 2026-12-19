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

- The live view's state of work is derived in pi-shared alone (`AgentWork`, `packages/pi-shared/ARCHITECTURE.md`): each runtime's adapter here only maps its records to the start, run, end or link of a subagent or a background job, and to the end of the session's process.
  Which record means which event is the adapter's choice: for Claude Code, a background subagent ends only with Claude Code's task notification, read by its status and its summary's words, a foreground one with its call's result, and a job with its task notification, a `TaskStop` call that names its task, or its subagent's end, where a stop, Claude Code's or a call's, ends work as incomplete; a `SendMessage` result whose record names a subagent this session started (`resumedAgentId`) resumes it as that call's work, and only that record reads the subagent's rows past its end (`src/claude-session-records.ts`, `src/claude-subagents.ts`).
  Codex's adapter (`src/codex/codex-subagents.ts`) only maps rollout records to `AgentWork` events.
  An earlier process's end is `processGone` at the start of the process that now writes the records, less a millisecond: the Claude Code process the server runs under (`processStartedAt`), and for Codex the time this server began to follow the session (`since`), so neither adapter keeps a rule of its own for that process's work.

- The bridge's report crosses its inbox socket (`packages/daemon/internal/claudebridge/inbox.go`), a wire between the daemon and the plugin, which deploy apart.
  An older plugin never asks for the report and works as before, and a plugin beside a bridge that sends none names no pane row from it.

- Every registry write goes through the session's one `serialized` chain: the listener merges topics and never removes one, so a write out of order restores what was removed.
  Nothing in the chain waits without a bound, since shutdown's deregistration queues behind it.

- The mod's socket lives only in a directory its user alone can create in, never `TMPDIR` or `/tmp`: whoever binds the path first can read the conversation and prompt as the person.

## Decisions

- The MCP server serves no Dispatch tool: the model reaches Dispatch only through the `dispatch` command, built from the same `@legion/envoy-client` CLI as pi-envoy's.

- No permission relay: no reply path here authenticates its sender, so one would let an unauthenticated Envoy payload approve tool use.

- `.omp-plugin/plugin.json` declares an empty `mcpServers`, so Oh My Pi starts no server from this plugin: the server needs Claude Code's session identity, and Oh My Pi gets Envoy from pi-envoy.

## Build and deploy

Claude Code installs a plugin without `node_modules` or an install script, so the package declares no runtime dependency: each executable is a Bun bundle inlining everything, the workspace packages among it.
Nothing commits `dist/` or `legion/`: `scripts/verify-build.sh` builds them twice on the pinned Bun and fails when the builds differ, in pull-request CI and in the release, which packs both packages at one version, publishes them to npm and tags `claude-envoy-v<version>` (`.github/workflows/release.yaml`).
Claude Code installs from `.claude-plugin/marketplace.json`, Codex from `.agents/plugins/marketplace.json`, and the worker image carries a build (`README.md`, "The bundle" and "Updates").

## Where to start

- `src/envoy-channel-server.ts`

- `hooks/mod.ts`

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
