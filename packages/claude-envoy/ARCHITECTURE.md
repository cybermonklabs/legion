# Claude Envoy architecture

`@sjawhar/claude-envoy` is the Claude Code plugin for Envoy and Dispatch;
`codex/` and `src/codex/` are the Codex CLI plugin, `@sjawhar/codex-envoy`, built from this source.
`AGENTS.md` says how to work in it, and `README.md`, "Architecture", says how each part behaves.

## Components

- `src/envoy-channel-server.ts`: the MCP stdio server, the session's Envoy ingress, which serves the `envoy_*` tools.

- `hooks/mod.ts`: the mod, which writes into a terminal session; `hooks/mod-writer.ts` decides whether a message becomes a prompt or a row.

- `bin/dispatch`: puts the `dispatch` command on the Bash tool's `PATH`.

- `src/legion-*.ts`: the Legion phase worker, which the server runs in a pane `legion claude-bridge` launched.

- `scripts/build.ts`: builds the bundles and each role's plugin row under `legion/roles/<role>/`.
  Each row uses pi-legion's canonical `agents/` definitions.

## Dependencies

- The package declares no runtime dependency: its executables ship as single-file Bun bundles that inline every dependency, the workspace packages `@legion/envoy-client`, `@legion/pi-shared`, `@legion/contracts` and `@legion/cipher-client` among them (`README.md`, "The bundle").

- The Legion modules the server runs, the daemon client, the claim boot, the `legion` tool's phase ops and the phase reminder among them, come from `@legion/pi-shared`, which pi-legion runs too (`packages/pi-shared/ARCHITECTURE.md`).

## Interfaces

- Render inbound messages only through `renderInbound` (`@legion/envoy-client/delivery`).

- Register the capabilities `sessionCapabilities` computes, never a constant, and read role records through `roleHeldBy` and `mayActOnRoleRecord` (`@legion/envoy-client/transport`), which pi-envoy shares.

- No Dispatch call goes through the MCP server, and no permission relay is carried: no reply path here authenticates its sender.

- Every message into a terminal session goes through the mod's `session.message`.

- Every registry write goes through the session's one `serialized` chain, and nothing in it waits without a bound, since shutdown's deregistration queues behind it.

- A prompt moves the phase reminder's record and the update-answered marker only once the transcript row whose `promptId` is the hook's `prompt_id` confirms Claude Code saved it (`src/legion-phase-hook.ts`, `createClaudePromptFrames` in `src/claude-transcript.ts`): no rule tells prompts apart by their text.

- A Claude Code Send's native write is saved, and its write receipt posted, only once its transcript row is durable (`claudeTranscriptRowSync` and `NativeRowSync` in `src/claude-transcript.ts`): the sync reads the transcript on to the row and fsyncs the file, and its directory the first time it sees the file.
  Each transcript has one syncer: where the bridge takes receipts it is the bridge, whose take the receipt waits for, and the plugin makes no fsync (`UserTurnState.leaveRowSyncToBridge`); elsewhere the plugin keeps one handle to the file open from its first sync until the session ends, and the session closes it then. This rests on Claude Code never fsyncing its transcript.
  A failed fsync of the file holds unknown for good each Send whose row starts below the file's size after the failure (`sync_failed`), and a Send whose row starts at or past it gets a later fsync of its own; a failed fsync of the directory holds every Send of the file.
  The turn state saves each failure (`row_sync_failures`, by the file's device and inode) before the Send's answer and hands it to every sync (`RowSyncFailures`), so a restarted plugin holds the same Sends.

- A line to the Legion bridge carries `take_receipts` only where the bridge names its own inbox in `LEGION_CLAUDE_INBOX_RECEIPTS` (`createInboxNotifier` in `src/legion-inbox.ts`).
  A delivery the bridge answers `undecided`, `take_unrecorded` or, for an agent's message, `frame_unrecorded` stays held rather than refused, and only the bridge's settled and refused lines of it decide it: while any is held, the plugin keeps a receipts connection to the bridge open, and the session's turn state keeps the held deliveries (`inbox_holds` in `src/user-turn-state.ts`), so a restarted plugin opens it again.
  A person's Send the bridge answers `transcript_unread` is watched the same way, with no hold of the frame: its write receipt is posted at the bridge's later settled line, after the cannot-tell reply, and its refusal on a refused line.
  With such a bridge, a Send's write receipt waits for both its transcript row and the bridge's durable take.
  A settled line gives both, since the bridge sends it only once a read of the transcript found the Send's row and an fsync covered it: the write receipt posts once at that line, with or without the mod's event of the row, for the hold of a frame (`inject` in `src/user-turn-router.ts`), a hold a restarted plugin restored (`settledHold`) and a watched Send (`settledWatch`).
  A line that hands a person's Send to such a bridge also carries `rehand_uuid`: the bridge may hand it over again under a row id of its own, where Claude Code read the line once and then dropped it for good (at a Stop's cancel, at a prompt check, or by a `UserPromptSubmit` hook), since Claude Code skips a uuid it has read, and announces that id on a `rehand` receipts line before it writes the line under it.
  The plugin saves the id in the turn state (`row_uuids`, `UserTurnState.saveRowUuid`) and only then acknowledges the line, and keeps a receipts connection open while such a line waits for its answer, since the bridge can announce only there.
  The bridge holds the line, and every frame behind it, until that acknowledgement: it answers the line `undecided` once 5 s pass without one, and announces the id again on each receipts connection that opens until one acknowledges it. A line that comes back while Claude Code may still run the one it read (a redelivery after a read of the transcript found no row of it, for one) is held `undecided` under no new id until its own evidence or the bridge's next start decides it, and a line without the mark is held undecided until the bridge's next start, whose Claude Code has read no uuid (`announceRehand` in `packages/daemon/internal/claudebridge/receipts.go`).
  The line's take, its taken answer or its settled line, names the id again as `row_uuid`; a row under that id is the line's own (`lineOf` in `src/user-turn-router.ts`), tagged with its message where the live view first draws it.
  A Send whose write is recorded while its receipt waits for that take, with no hold of its line, is handed to the bridge once more after a restart, and when a frame of it comes back, marked `row_seen` and with no content (`rowSeen` in `src/legion-inbox.ts`, `handSeenAgain` in `src/user-turn-router.ts`): the bridge never hands such a line to Claude Code, and a bridge that predates the mark refuses it as malformed.
  A recovery pass asks Dispatch to recover such a Send at most `TAKE_WAIT_RECOVERS` times in one process.

- Where the bridge's last answer of a person's Send's line, its answer not taken or the refused line of its hold, names Claude Code's lasting drop of it (`drop`: `InboxDropError`, `InboxGiveUpError.drop` in `src/legion-inbox.ts`), and the frame is given up, the channel server posts the Send's error reply on Dispatch before the failure notice (`reportFailed` in `src/envoy-channel-server.ts`, `answerGivenUp` and `GIVEN_UP_REPLIES` in `src/user-turn-router.ts`), and records the attempt settled.
  The reply never goes through the session's inbox, whose hook can drop the notice too, so the frame is answered `done` once Dispatch holds the reply; an answer with no `drop`, as an older bridge's, posts nothing.
  A reply whose post fails past the reply route's retries is saved owed (`given_up` in `src/user-turn-state.ts`), and each recovery pass posts it where Dispatch answers the attempt accepted and unsettled (`recoverGivenUpReplies` in `src/user-turn-router.ts`), as the cannot-tell reply is posted; any answer that settles the attempt drops it.
  A Send this session keeps as its card, handled with no reservation (`keptAsCard` in `src/user-turn-router.ts`), gets the same reply only where Dispatch's thread of the message shows the attempt with no `accepted_at` and unsettled (`answerCardGivenUp`): an error reply would fail an attempt some process of this session accepted.
  A card's reply whose read or post fails is saved owed (`card_given_up` in `src/user-turn-state.ts`), and each recovery pass reads the thread again and posts it on the same terms, with no recover or accept call (`recoverCardGivenUpReplies` in `src/user-turn-router.ts`).

- A line that hands a person's Send to the Legion bridge gives the time of its frame's envelope as `published_at`, as the frame's card writes it (`ChannelNotification.publishedAt`, `inject` in `src/user-turn-router.ts`).
  A bridge that found no journal of the session takes the Send's line on a restored row of its words that Claude Code wrote under an id of its own no earlier than 2 s before that time, as an earlier bridge that passed Claude Code no row id leaves the row; an older bridge ignores the member.

## Component notes

- `.dispatch/architecture/claude-envoy-bridge.md` at the repository root: the Claude Code plugin.
