# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch: for Claude Code, what pi-envoy and pi-legion are for Oh My Pi.
It puts the session's Envoy messages into its conversation, makes a person's Dispatch post their own turn, puts the `dispatch` command on the Bash tool's `PATH`, and runs the Legion phase worker in a pane `legion claude-bridge` launched.
The Codex CLI plugin, `@sjawhar/codex-envoy` (`codex/`, `src/codex/`), is built from this source.
`AGENTS.md` has the rules, and `README.md` how each part behaves.

## Parts

- The MCP stdio server: the session's Envoy ingress and the `envoy_*` tools, and in a Legion pane the claim and the `legion` tool, on the Legion modules pi-legion runs (`packages/pi-shared/ARCHITECTURE.md`).

- The mod (`hooks/mod.ts`): a Claude Code mod the server reaches over a socket of the session's own, the only way a message reaches a terminal session's model.
  In a Legion pane, `legion claude-bridge` takes the deliveries instead.

- The build makes each role's Claude Code plugin from the sources an Oh My Pi role uses: pi-shared's role skill table, pi-legion's `agents/` and the pinned community skill releases.
  `LEGION_HOOKS` and `writeLegionHooks` in `scripts/build.ts` write the Legion hooks to `legion/roles/<role>/legion/hooks/hooks.json`.
  The shared `hooks/hooks.json` is for hooks that can run on a plain install, where there is no `legion` server.

- The Codex plugin is a package of its own: Codex's validator refuses a manifest naming its hooks file, so its hooks sit where Claude Code reads its own, and an npm install takes a package's root.

- An opt-in native Codex implementer runs a separate `legion` MCP server bundled with the worker's Claude Envoy build.
  Codex Envoy owns its thread's Envoy registration and Dispatch identity, and attaches the worker's role to that registration from a receipt containing the thread and role IDs.

## Invariants

- As in pi-envoy, inbound renders only through `renderInbound`, a person's turn comes only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.
  Claude Code holds a message that waits for the running turn in memory, a person's prompt and a row of the mod alike, so its frame stays open until a request of the model carried it or Claude Code says that the conversation kept it, and the transcript holds it, or until a Stop withdraws it.
  Of the cards of other agents, the newest eight wait so, and an older one closes at once.
  For a person's message `turns/<session>.json` keeps the text that `acceptUserTurn` returned until then.
  `src/mod-session.ts` decides from the mod's events when a request carried it, the frame then waits until the transcript holds its row, for a person's message at most 30 seconds, and the frame of a session that ended or was switched away from goes back to Envoy.
  A repeat of that open frame takes its turn from the kept text, since Dispatch accepts an attempt once.
  A message that comes again is written only where the conversation in the transcript does not hold it: Claude Code can save a waiting row as it exits, and a row of a turn that it took back can stand in the file outside the conversation.

- A person's direct post that Dispatch accepted with a write receipt pending is reported written only once the session's own record holds its user row: Codex's rollout, as the rollout follower reads it, or the conversation in Claude Code's transcript.
  A take, a queue run or a hook's take is no receipt, since the host can hold a post it never writes.
  Each router asks for a receipt with the same test that picks its command branch, so a post whose body starts with `/` runs as a command, asks for no receipt and is written nowhere.
  `src/write-receipts.ts` keeps each promise under `turns/<session>.promised/` from the accept until Dispatch has the receipt or refuses it for good, so a restart sends the receipt of a row written while the session was down.
  Only the four refusals that end an attempt's receipt drop a promise; any other failure keeps it and sends it again on its own, and only the session being served sends its own receipts.
  An accept answered without a write receipt, as a Dispatch older than receipts answers, keeps no promise.
  The host reads every promise it kept, of every session, before it reports one row, so no replay can outrun them and a session the host moves to needs no second read; the rows no promise names are bounded.
  The thread's end sends what it can under one deadline, and the idle after it waits no longer than one send may take, so a stuck send, transcript read or file operation holds up no shutdown.

- The Codex bridge registers and readies the daemon claim with the thread ID and transcript path returned by the native app server before accepting the first task.
  The role server compares Codex's per-call `_meta.threadId` with the bridge marker and binds the daemon's claim to that thread, boot token and launch generation.
  The role process keeps the issued secret in the bridge's private temporary directory before requesting readiness.
  The worker's Unix account defines the file access boundary.
  The role process publishes its receipt after the daemon accepts readiness, and Codex Envoy waits for the receipt and claims its role under one deadline while its ordinary tools remain available.
  The role server prepares a working copy through the runtime's Legion executable using the branch of the authenticated claim's active task and the runtime's issue workspace.
  The fixed command and its subprocesses run under the native filesystem restrictions that protect the worker's claim and model credentials.
  Handoff snapshots the authenticated task's working copy and checks the pushed commit through the same launcher.
  Update readiness uses that launcher to read the pushed head with Jujutsu's `--ignore-working-copy` option.
  Remote Git operations use the authorized repository from the launch and a private, read-only configuration.
  Local working copies use the retained checkout.

- The role records a wait declaration in the private native thread journal before calling the daemon.
  If the reply is lost, the lifecycle can reconcile an exact standing wait from the daemon.
  Receipts remain pending when the standing wait cannot identify their declaration.
  A PostToolUse take reserves its inbox receipt before moving the item.
  The relay acknowledges the take after the native app server reports successful hook context for the parent turn and the lifecycle matches its digest with the protected receipt.
  Failed writes return items to the inbox, and startup preserves unresolved handoffs owned by the same parent across Envoy and lifecycle restarts.
  Before accepting a person's managed message, Envoy retains the exact keyed Dispatch request and any known wait target in the private parent-thread journal.
  After restart, the same authenticated session can use Dispatch's retained response, after checking the accepted message, attempt, and session.
  If Dispatch answers that request only with "already accepted", the message comes as a card, once.
  Nobody was shown it, and more tries would end in a notice with its summary.
  A kept handoff serves only the event that it was made for.
  So a Retry of a taken message, which Dispatch refuses, comes as a card of its own.
  Before inbox staging, Envoy transfers the accepted body and its wait target to one native client ID, which a server take keeps across fallback and restart.
  Receipt setup finishes before the queue attempt becomes durable.
  Envoy opens the journal on several connections from one thread, so a write transaction there never gives up the thread before it ends: a second one would block the thread that has to commit the first.
  A queue attempt gives up the thread once before each try for the journal's lock and then checks the queue, so a queue that closed before the last check stops the attempt.
  From the last check to the add nothing gives up the thread: a close after the commit would leave an attempt that nothing sends again.
  The inbox sweep can retry the same ID after Codex refuses the input before insertion or reports that its 100-slot queue is full.
  If the worker dies between recording the attempt and recording its reply, submission stays uncertain until Codex supplies evidence.
  The queue reply settles admission, and only exact parent consumption or confirmed hook completion settles a managed take.
  A delivery key exists only for an authenticated Envoy envelope and is independent of the native message ID.
  When the reminder adopts an authenticated daemon owed response, it records the observed wait in the protected thread directory for the active launch generation.
  The bridge writes a private consumption receipt after the native app server reports the exact parent input, preserving the declaration sequence and update acknowledgment version.
  When the sequence is zero, it also copies the same-generation observed wait.
  The lifecycle prefers the sealed target and then the declaration sequence.
  Recovery can use the exact observed wait in a zero-sequence receipt, so a later owed response cannot retarget the input.
  Queue acceptance or removal does not confirm consumption.

- A step that meets a locked journal runs again from its start until the lock is gone, so everything it does before it has the lock must be safe to repeat.
  A step that also places a file or uses the one request of an acceptance does that once: it commits nothing, or it begins with `BEGIN EXCLUSIVE`, after which its commit cannot meet a lock.
  `retryLockedUntil` ends the repeat: with the program's input or its stop, and for a `declare_wait` that Codex cancelled, until the daemon has the wait.
  From then on only the Legion tool's stop ends it, because the daemon's answer must be recorded.
  After its last lock, a `declare_wait` gives up the thread once and then checks for a cancel or a stop, because neither is seen while SQLite holds the thread.
  The end of the Legion tool's input ends its waits for the journal only: a completion under way still reaches the daemon.
  The tool hook does not repeat: Codex stops a hook after 10 seconds and shows nobody what it took, so at a lock the messages go back to the inbox.

- Nothing opens the journal's file beside SQLite once the file exists.
  On Linux, a close drops every lock that the process holds on the file, so another program could write inside an open transaction, whose commit then fails.

- The session advertises the delivery modes `sessionCapabilities` computes from what it can take now, never a constant, so Dispatch records a post nothing can show as a failed delivery rather than report it delivered.

- Every message into a terminal session goes through the mod's `session.message`.

- Every registry write goes through the session's one `serialized` chain: the listener merges topics and never removes one, so a write out of order restores what was removed.
  Nothing in the chain waits without a bound, since shutdown's deregistration queues behind it.
  A registration reaches the chain only through the session's `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`), which joins the registrations asked for while one waits into one and sends it inside the chain, so no step inside the chain asks the lane for a registration: it would wait for itself.
  Ending a visit at its DELETE invalidates its registration even before the shared identity changes, and a retry waiting in the chain must still be owed when it sends.

- A session's stop waits for an answer that is being posted to Dispatch and for its record, because an answer without its record is a message that the session seems not to have taken.
  It waits at most 3 s from its start, because a post can take 60 s: the worker shim kills its program 5 s after SIGTERM, and in a Claude Code pane the bridge kills Claude Code 3 s after SIGTERM.
  The wait comes after the deregistration, so a process that is killed in it loses only that answer or its record.
  It does not wait for a command or a side question that still runs.
  A side question that is still queued at the stop is refused, and the stop waits at most 250 ms for the post of that refusal.
  In Claude Code the stop first closes the mod link, which ends a run that the mod has not answered yet with an error, so there it waits, within the same 3 s, for the post that says so.
  An answer that comes after the stop is still posted and recorded while the process lives, as when one thread of a shared Codex server ends: without its record, the thread that opens again would not know the message.

- Subscribe to the session's relay subject before registering its ID.
  In Claude Code, read the ID from the shared `SessionIdentity` at each use, since `/clear` opens a new session ID.
  Pass the original NATS `Msg` to the relay's consumer because an object spread drops its `data`, `headers` and `reply` getters.

- In a Codex pod, Envoy registration, NATS subjects and Dispatch use the pod's recorded session because Cipher trades only for that session.
  The launcher names the Codex process that may register, including when Codex runs its app server in that process instead of using a shared daemon.
  A second Codex can use Dispatch without taking over message delivery.
  A shared app server gives the registration to one loaded thread at a time, preferring its previously registered thread on owner takeover.
  The inbox, transcript and Codex queue still use the recipient thread's Codex id.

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

- A Codex plugin server copies its installed version out of Codex's plugin cache into the plugin's state directory and runs its children from the copy (`src/codex/codex-runtime.ts`): Codex deletes an old version's directory when it installs a new one, also under running servers.
  The copy is per build, not per version, since a local marketplace installs different builds under one version.
  Each process that runs from a copy records itself in it, and a copy goes only when none of the processes it records still runs and it was last touched three days ago or more; a deleting server moves the copy away whole first, and when a starting server touched it meanwhile, puts it back, or leaves it where it moved it when the path was made again, since that server may work in it.
  Codex runs a turn's hooks from the directory of the version the turn started on and checks them against its files, so the server puts a deleted version back there, whole, while a newer version is installed.
  It puts nothing back otherwise: Codex starts new sessions on the greatest version installed, so a version put back after a rollback would undo the rollback, and one put back after a removal would undo the removal.

## Build and deploy

Claude Code installs a plugin without `node_modules` or an install script, so the package declares no runtime dependency: each executable is a Bun bundle inlining everything, the workspace packages among it.
Nothing commits `dist/` or `legion/`: `scripts/verify-build.sh` builds them twice on the pinned Bun and fails when the builds differ, in pull-request CI and in the release, which packs both packages at one version, publishes them to npm and tags `claude-envoy-v<version>` (`.github/workflows/release.yaml`).
Bazel keys each test that reads the archive of `//packages/claude-envoy:built` by the archive's bytes, so two builds of the same sources must give the same bytes on any machine, or those tests run again.
Claude Code installs from `.claude-plugin/marketplace.json`, Codex from `.agents/plugins/marketplace.json`, and the worker image carries a build (`README.md`, "The bundle" and "Updates").

## Where to start

- `src/envoy-channel-server.ts`

- `hooks/mod.ts`

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
