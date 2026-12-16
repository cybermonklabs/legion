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

- A prompt moves the phase reminder's record and the update-answered marker only once the transcript row whose `promptId` is the hook's `prompt_id` confirms Claude Code saved it (`src/legion-phase-hook.ts`, `createClaudePromptFrames` in `src/claude-transcript.ts`): no rule tells prompts apart by their text.

- A Claude Code Send's native write is saved, and its write receipt posted, only once its transcript row is durable (`claudeTranscriptRowSync` and `NativeRowSync` in `src/claude-transcript.ts`): the sync reads the transcript on to the row and fsyncs the file, and its directory the first time it sees the file.
  Each transcript has one syncer: where the bridge takes receipts it is the bridge, whose take the receipt waits for, and the plugin makes no fsync (`UserTurnState.leaveRowSyncToBridge`); elsewhere the plugin keeps one handle to the file open from its first sync until the session ends, and the session closes it then.
  This rests on Claude Code never fsyncing its transcript.
  A failed fsync of the file holds unknown for good each Send whose row starts below the file's size after the failure (`sync_failed`), and a Send whose row starts at or past it gets a later fsync of its own; a failed fsync of the directory holds every Send of the file.
  The turn state saves each failure (`row_sync_failures`, by the file's device and inode) before the Send's answer and hands it to every sync (`RowSyncFailures`), so a restarted plugin holds the same Sends.

- A line to the Legion bridge carries `take_receipts` only where the bridge names its own inbox in `LEGION_CLAUDE_INBOX_RECEIPTS` (`createInboxNotifier` in `src/legion-inbox.ts`).
  A delivery the bridge answers `undecided`, `take_unrecorded` or, for an agent's message, `frame_unrecorded` stays held rather than refused, and only the bridge's settled and refused lines of it decide it: while any is held, the plugin keeps a receipts connection to the bridge open, and the session's turn state keeps the held deliveries (`inbox_holds` in `src/user-turn-state.ts`), so a restarted plugin opens it again.
  A person's Send the bridge answers `transcript_unread` is watched the same way, with no hold of the frame: its write receipt is posted at the bridge's later settled line, after the cannot-tell reply, and its refusal on a refused line.
  With such a bridge, a Send's write receipt waits for both its transcript row and the bridge's durable take.
  A settled line gives both, since the bridge sends it only once a read of the transcript found the Send's row and an fsync covered it: the write receipt posts once at that line, with or without the mod's event of the row, for the hold of a frame (`inject` in `src/user-turn-router.ts`), a hold a restarted plugin restored (`settledHold`) and a watched Send (`settledWatch`).
  The bridge also sends a settled line of each take of a Send's line it answers taken, so a Send answered taken is watched the same way, with no hold of the frame, and its write receipt posts at its own row or at that line, whichever comes first (`deliver` in `src/legion-inbox.ts`, `settledHold`): the mod reports the row only over its link, which may be down.
  A line that hands a person's Send to such a bridge also carries `rehand_uuid`: the bridge may hand it over again under a row id of its own, where Claude Code read the line once and then dropped it for good (at a Stop's cancel, at a prompt check, or by a `UserPromptSubmit` hook), since Claude Code skips a uuid it has read, and announces that id on a `rehand` receipts line before it writes the line under it.
  The plugin saves the id in the turn state (`row_uuids`, `UserTurnState.saveRowUuid`) and only then acknowledges the line, and keeps a receipts connection open while such a line waits for its answer, since the bridge can announce only there.
  The bridge holds the line, and every frame behind it, until that acknowledgement: it answers the line `undecided` once 5 s pass without one, and announces the id again on each receipts connection that opens until one acknowledges it.
  A line that comes back while Claude Code may still run the one it read (a redelivery after a read of the transcript found no row of it, for one) is held `undecided` under no new id until its own evidence or the bridge's next start decides it.
  A line without the mark, an agent's message here or any line of a release that marks none, goes again under a row id of the bridge's own with no announcement, since its client acknowledges none (`announceRehand` in `packages/daemon/internal/claudebridge/receipts.go`).
  The line's take, its taken answer or its settled line, names the id again as `row_uuid`; a row under that id is the line's own (`lineOf` in `src/user-turn-router.ts`), tagged with its message where the live view first draws it.
  A Send whose write is recorded while its receipt waits for that take, with no hold of its line, is handed to the bridge once more after a restart, and when a frame of it comes back, marked `row_seen` and with no content (`rowSeen` in `src/legion-inbox.ts`, `handSeenAgain` in `src/user-turn-router.ts`): the bridge never hands such a line to Claude Code, and a bridge that predates the mark refuses it as malformed.
  A recovery pass asks Dispatch to recover such a Send at most `TAKE_WAIT_RECOVERS` times in one process.

- Where the bridge's last answer of a person's Send's line, its answer not taken or the refused line of its hold, names Claude Code's lasting drop of it (`drop`: `InboxDropError`, `InboxGiveUpError.drop` in `src/legion-inbox.ts`), and the frame is given up, the channel server posts the Send's error reply on Dispatch before the failure notice (`reportFailed` in `src/envoy-channel-server.ts`, `answerGivenUp` and `GIVEN_UP_REPLIES` in `src/user-turn-router.ts`), and records the attempt settled.
  The reply never goes through the session's inbox, whose hook can drop the notice too, so the frame is answered `done` once Dispatch holds the reply; an answer with no `drop`, as an older bridge's, posts nothing.
  A reply whose post fails past the reply route's retries is saved owed (`given_up` in `src/user-turn-state.ts`), and each recovery pass posts it where Dispatch answers the attempt accepted and unsettled (`recoverGivenUpReplies` in `src/user-turn-router.ts`), as the cannot-tell reply is posted; any answer that settles the attempt drops it.
  A Send this session keeps as its card, handled with no reservation (`keptAsCard` in `src/user-turn-router.ts`), gets the same reply only where Dispatch's thread of the message shows the attempt with no `accepted_at` and unanswered (`answerCard`): an error reply would fail an attempt some process of this session accepted.
  A card the bridge answers `transcript_unread` or holds back `legacy_unknown`, never writing it, gets the cannot-tell reply on the same terms, and its frame is answered `done` once Dispatch holds it (`answerCardCannotTell` in `src/user-turn-router.ts`, the card path of `createChannelDelivery` in `src/envoy-channel-server.ts`).
  A card's reply whose read or post fails is saved owed (`card_replies` in `src/user-turn-state.ts`), and each recovery pass reads the thread again and posts it on the same terms, with no recover or accept call (`recoverCardReplies` in `src/user-turn-router.ts`).

- A line that hands a person's Send to the Legion bridge gives the time of its frame's envelope as `published_at`, as the frame's card writes it (`ChannelNotification.publishedAt`, `inject` in `src/user-turn-router.ts`).
  After a run of a bridge that kept no journal, the bridge's first-start rule takes the Send's line on a restored row of its words that Claude Code wrote under an id of its own no earlier than 2 s before that time, as an earlier bridge that passed Claude Code no row id leaves the row; an older bridge ignores the member.

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
