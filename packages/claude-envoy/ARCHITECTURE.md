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

- The session advertises the delivery modes `sessionCapabilities` computes from what it can take now, never a constant, so Dispatch refuses a message nothing can show rather than report it delivered.

- Every message into a terminal session goes through the mod's `session.message`.

- Every registry write goes through the session's one `serialized` chain: the listener merges topics and never removes one, so a write out of order restores what was removed.
  Nothing in the chain waits without a bound, since shutdown's deregistration queues behind it.
  A registration reaches the chain only through the session's `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`), which joins the registrations asked for while one waits into one and sends it inside the chain, so no step inside the chain asks the lane for a registration: it would wait for itself.
  Ending a visit at its DELETE invalidates its registration even before the shared identity changes, and a retry waiting in the chain must still be owed when it sends.
  A removal refused as `interest_order_superseded` follows again only the topics, and the canonical topics of the short registry keys, that the refused call sent and that no newer removal or follow of this process holds, so a heartbeat's or an older unsubscribe's refusal never undoes a newer unsubscribe still waiting in the chain, and never adds a spelling beside a newer follow.
  A newer removal or follow holds a topic by the listener's identity of the interest, so one spelling of a Dispatch issue topic holds its legacy twin as well.
  Each removal settles its answer, accepted, refused or failed, in one place, with the topics and short registry keys it sent, and clears only the removal owed for what no newer removal holds.
  A short registry key is held by its exact spelling, since the listener keeps each short key as a record of its own; a public topic is held by the listener's identity of the interest.
  A refused removal owes nothing for the topics it held: the listener keeps them, and the session follows them again or a newer follow of the interest stands in for them.
  The heartbeat and a restart compare the registry with the session's follows by the listener's identity too, so neither releases nor adopts a spelling whose twin the session follows: a release of either spelling removes both at the listener, and an adopted twin would stay registered after an unsubscribe of the spelling the session follows.
  A role's topic, which an unsubscribe removes only in the session, stays removed when the listener refuses the topics sent beside it, and the answer names it as removed.
  Until a removal is settled, the relay keeps the follow time of each topic it followed when the removal began, so a refusal restores the topic's original follow and a message stored during it is still shown.
  Where a newer follow holds the interest under the twin's spelling, the refusal gives that original time to the twin for its mail.
  A follow is saved before its registration is sent, and the time it was followed is the earliest at which a Dispatch removal can end it, also while an older removal of the topic waits and after a restart.
  An accepted removal ends the original follow, so a topic followed again while the removal waited takes the time it was followed again.
  A removal that waits in the chain while a handoff changes the identity sends nothing: the session that asked for it keeps it owed, and the adopted session's interests stay as they were.
  A removal sent before a stop records its answer while the stop waits for the registry writes, and nothing writes the session's delivery state after that wait: an owner the registration is kept for reads that state when it starts.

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

- The SessionStart hook of each host keeps, in `<transcript>.envoy-sources.ndjson` beside the transcript, which Envoy sessions wrote it and which ones it comes from (`src/transcript-sources.ts`), and the server reads that file for every registration and agent stream answer.
  It lies beside the transcript and not in the plugin's data directory, since a session can be resumed or forked under another install of the plugin, such as a Legion role's.
  Its name does not end in `.jsonl`, because Claude Code takes each such file there for a transcript.
  It names Envoy sessions, so a transcript that is served under another id later, as `ENVOY_SESSION_ID` and a Codex pod allow, still names the session that wrote it first.
  It holds one line for each start that says something new, and the hook never writes the file again: two hooks can run on one transcript at one moment, and each would drop the other's session.
  The list is all of its lines together, and it is whole only where each of them is.
  So a line that an earlier start with the same id left can name a session too many, and can never hide one.
  A successful source-entry write waits for `datasync` before the hook returns and the host can write later transcript words; the launcher's retained transcript relies on that ordering, and a failed recording keeps the hook's warning-only behavior.

- Words that the host itself carries over make a source, and words that somebody writes anew are a message.
  A fork, a branch, an import, a pulled cloud session, a resume with a history and a plan that is approved into a new session go on with the text of another session as it stood.
  The first prompt that another thread's agent writes with Codex's `create_thread`, an Envoy message, text that a person pastes, a file that the agent reads, and what an extension or a client puts into a session that it opens can reach a running session at any time, so no list of sources could be complete for them.
  The host's memory is neither: it is a store that a session searches or is given notes from, as it reads a file or an issue, and what a store may give to whom belongs to the store.
  Claude Code has one that is on by default (auto memory, in `projects/<project>/memory/` of its config folder), and Codex has one that is off by default (`memories`).

- What a transcript comes from is `incomplete` until a proof makes it `none` or `sessions`, and one function for each host knows the proofs: `claudeSources` in `src/claude-transcript-sources.ts` and `codexSources` in `src/codex/codex-transcript-sources.ts`.
  Each is given the list that an earlier start left and judges a later start too, and `keepTranscriptSources` only adds what it says to that list.
  A wrong `none` shows somebody a conversation that is hidden from them, and nobody can take it back; an `incomplete` too many costs a reader one session.
  So a sign that is missing proves nothing, and neither does an option or a source that nobody has judged.
  A parent's own list counts only as far as that parent proved it, and a start that proves less than the whole keeps the list from being whole for good.
  So a session from before the plugin kept the file, and every fork of one, stays `incomplete`, and a reader must not take that for `none`.
  Only the sources `resume` and `compact` go on with a transcript, so only they can rest on a whole list; every other start is judged as a first one, whatever list an earlier start with its id left.

- The places where each host starts a session are the rows of `CLAUDE_PLACES` in `tests/transcript-sources.test.ts` and of `CODEX_PLACES` in `tests/transcript-sources-codex.test.ts`, each with where the host does it, and a new version of the host needs this list read again.

- A Codex thread began in its own session where the hook's source is `startup` and the rollout proves the rest: its first line can be read, has the thread's own id, comes from a release from 0.155.0 on and has no `forked_from_id`, and nothing but settings stands before the first turn.
  Before 0.155.0 a fork, and a thread that a client resumes with a history of its own, start as `startup` too.
  A pre-release proves nothing, whatever its number: the places are read in releases alone.
  In every release a client can put items into a new thread before its first turn (`thread/inject_items`), and the rollout does not show whether they are its own or another thread's.
  It can do so in a running thread as well, and no hook sees that, so such words count as the thread's own, and a later start with `resume` or `compact` keeps a whole list whole.
  A thread that Codex imported from another agent has the header of a new one, and only its source, `resume`, tells them apart.
  A fork names its parent in `forked_from_id`, passes the same checks, and that parent's list has to be whole.
  Its `history_base` has to name the parent too: a fork that copies rows has none, and one that goes on from another rollout, as after `thread/revert`, holds words that the list beside the parent's first rollout does not cover.

- A Codex pod serves every thread as one Envoy session, so it speaks for the rollout that its live view follows, and it sends its state before the first row of the next one, for a viewer who keeps watching.
  A switch clears the previous transcript's to-do list and subagents under its own source statement before stating the next transcript's sources, and a read owned by the previous transcript cannot publish into the next one.

- A Claude Code session began in itself where the hook's source is `startup`, the process has served no other session, the transcript has no row yet, and each option of its command line is one that is known to open no conversation (`src/claude-launch.ts`, from the `--help` of 2.1.311 and 2.1.358).
  `--continue`, `--resume`, `--fork-session`, `--from-pr` and `--teleport` are missing there because they open a conversation, `--cloud`, `--environment`, `--desktop` and `--background` because they hand it to another process, and `--input-format` because a client can then write another agent's answers.
  An option of a later release makes the session `incomplete` until somebody adds it there.
  A command line speaks for the first session of its process alone.
  Each later start of its transcript is judged by the same options, with `--resume`, `--continue` and `--fork-session` beside them: these go on with a list that already says where the transcript comes from, and a compaction shows the arguments that its process was launched with.
  `--resume` with a file goes on under the id that the file's rows name, and the model then answers from the words of the file, which the transcript of that id does not show, so it proves nothing.
  A machine without `/proc` shows the command line only through `ps`, without its quotes: such a line can prove that nothing in it opens a conversation, but never which session a fork copies.
  A word of the prompt looks like an option there, so for a later start a line that names a `.jsonl` file proves nothing, whatever else it holds.
  Linux before 4.2 gives no more than 4096 bytes of a command line, so a line of that length can be cut off and proves nothing.

- The parent of a Claude Code session is what 2.1.311 and 2.1.358 show of it at SessionStart, and its list has to be whole.
  `/branch` stamps `forkedFrom.sessionId` on each row that it copied.
  A fork by `--resume <id> --fork-session` shows its parent only in the process's arguments, since Claude Code writes the copy after the hook.
  That copy keeps the `forkedFrom` of an older `/branch`, which then names a grandparent, so the mark counts only while the hook sees the copy already written.
  After `/clear` it is the session that the process served before, which the hook's handoff names: a plan that a person accepts with a cleared context starts a session with the source `clear` as well, and that begins with what the session before it wrote.
  A `clear` whose transcript has a row already is no cleared session.

- The Claude Code hook reads the handoff of its process, writes its own session there, and only then reads transcripts, so a hook that is cut off while it reads leaves no older session for a later `/clear` to name.
  Where it cannot write the handoff it removes it.
  A process without a handoff counts as one that has served no session, so after such a hook a later `startup`, or a fork that has no row yet, in the same process is judged by the arguments of its launch.
  No release is known to open a later session with the source `startup`.
  A hook that never starts leaves the session before it in the handoff, and a `/clear` after that names the wrong one.
  The hook of each host reads transcripts for four seconds at most, and Codex's for less where less is left, since it has twenty for all its work, and what it has not read by then proves nothing.
  Claude Code can start the server before its hook has run, so the first statements of a session can be `incomplete`; the hook touches the handoff once the list stands, which makes the server register again, and the next watch has the state sent again.

- `/teleport` in a running Claude Code session loads a cloud session's rows after the hook, or with no hook at all, and marks each of them with `remoteSourced`.
  So no list can say it, and the server looks for that mark in a transcript whose list is whole, as does the hook in the transcript of a parent.
  A mark that the server found counts for as long as it serves the session, also where the transcript is lost, and a file that took the transcript's place is read from its start.
  The server reads only what the transcript gained since its last statement, for 50 milliseconds at a time, and says `incomplete` until it has read to the end.
  While somebody watches, the live view asks for the statement of its held transcript before each row or work list that it shows, whichever way it comes, and sends its state first where the statement changed.
  It asks for no update of an answer that is still being written.

- The server keeps the place of a list only once the transcript is written there: a list can stand alone where an earlier start with the same id was left before its first prompt, and the transcript then comes in another folder.
  Until then it searches every project's folder again, but once for all the frames of one turn of the event loop.
  Two places prove nothing, since only one of them is served.

- These sessions stay `incomplete`, and so does every fork of one:

  - A Claude Code fork by `--continue --fork-session`, with the session picker or with a session's title.

  - The background copy that `/fork` makes in Claude Code 2.1.358, whose process shows no session.

  - A Claude Code session with `--input-format stream-json`, which a program drives, as the Agent SDK and a Legion pane do: that input also takes answers of an assistant.

  - A Claude Code session into which `/teleport` pulled a cloud session.

  - A Claude Code session that the daemon restored in a new pod: the launcher's session store keeps the transcript and not the file beside it (`packages/daemon/internal/launcher/claude.go`).

  - A Codex thread of a release before 0.155.0 or of a pre-release, one that a client resumes with a history of its own, one that `thread/revert` cut back, and one that starts with the source `clear`.
    One Codex process serves several threads, so nothing shows which of them a cleared one follows.

  - A Codex fork of a thread in the old form, which copies the rows, and one at a turn that its parent inherited from another thread.

  Once such a session is resumed, the list also has the ids that its rows name (`requestSessionId`, which Claude Code 2.1.311 does not write).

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
