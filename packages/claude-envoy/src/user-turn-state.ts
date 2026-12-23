// What this session did with the direct messages Dispatch sent it, in one file per session id
// under `CLAUDE_PLUGIN_DATA` (INFRA-1026), beside the `replay-*.json` files and the `roles/`
// records.
//
// The Oh My Pi plugin keeps both of these in its host's transcript
// (`@legion/pi-shared/dispatch-user-turn`, `HANDLED_ATTEMPT_ENTRY`); Claude Code gives this server
// no transcript to write, so they live here:
//
//   - the attempts this session has already handled, as a card or as a turn. The accept route may
//     be asked for an attempt once, so the record goes in before Dispatch is asked, and a frame
//     naming a recorded attempt normally becomes a card with no accept call - a replay, or one
//     forged inside the accept's minute. The record has to outlive the process, because a restart
//     must not accept an attempt the process before it already spent.
//   - the attempts a release before write receipts handled (`handledBeforeReceipts`). Such a
//     release saves no reservation, so a frame of one may be of a Send it accepted and never
//     handed over, which only Dispatch's acceptance can show (`handledTurn` in
//     `@legion/pi-shared/accept-user-turn`). An attempt a release with write receipts handled is
//     one only where Dispatch answered it with such a release's acceptance naming a reply
//     (`recordBeforeReceipts`), as Dispatch answers a new pod's first accept of a Send the old
//     pod's release accepted; a frame of any other asks Dispatch nothing.
//   - receipts for Dispatch-confirmed slash commands, without their text. A returned command
//     must not become a card or run again, even if the process stopped before handing it off.
//   - the Dispatch message each delivered row of the conversation is, which is what tags the row
//     on the live view's frames so a person's own message shows once rather than twice
//     (`packages/dispatch/web/src/features/agent-view/conversation.ts`). A row is recorded only
//     once it exists, which is the point of the write order the router keeps. Only a row tied to
//     its message by identity shows that the message reached Claude Code (`deliveredRowLink`):
//     its own id, where the Legion bridge wrote it, or else its writer's word, which the file
//     keeps as the row's mark (`exact`). A row linked by its words alone may be another input
//     that said the same, so whether the message reached Claude Code cannot be told.
//   - each row a router holds while Sends of its words write, in a terminal session or in a pane
//     whose released bridge names lines by their message, linked by its words to each such
//     Send's attempt (`linkRow`) until the hold ends, so a restart meanwhile finds the link in the
//     attempt's record and reads each as a Send whose arrival cannot be told rather than hand it
//     over again (`decide`). Such a link tags no row and is no take.
//   - in a session that keeps records (`RecordTurnState`), one record per reserved attempt
//     (`attempts`, `./attempt-record`): what it came to, and the row it rests on, each state saved
//     before the step it allows, and the guarantee its save gave (`rv`), so a restore tells a
//     record an earlier release saved from one this release did, record by record. What a session
//     whose Legion bridge takes receipts reads of them (`receipt_states`, `unknown_writes`,
//     `given_up`, `take_confirmed`, `held_links`) is derived from these records at each save, and
//     this session reads none of it back but the receipt states of a file that holds no records
//     (`restoredRecords`) and the confirmed entries of `take_confirmed`: a confirmed record keeps
//     no other sign that its Send ran, which its restore needs to record a take a process ended
//     before recording (`confirmedWrites`).
//   - native-write evidence for reservations whose receipt still needs confirmation. It is
//     separate from the bounded row history, so pruning rows cannot force another host handoff.
//     A restored plain reservation also counts as written where Claude Code's transcript, or a
//     live row after the restore, holds the user row a guarded Legion bridge wrote for its own
//     attempt (`inboxAttemptUUID`): a person's Send, or a card of that same attempt. Beside a
//     bridge that takes receipts (`ReceiptTurnState`), a row an earlier release, or a bridge
//     without the guard, wrote names the message alone (`inboxUserUUID`), and can be any
//     attempt's, a later attempt's card included; so can such a bridge's answer `taken`. Neither
//     counts an attempt as written: each reserved attempt of the message with no row of its own
//     stays unknown (`legacyUnknown`) until Dispatch's thread of the message shows it holds that
//     one attempt. A guarded bridge's hold of an attempt's line for such a row or line
//     (`legacyConflict`) leaves the attempt unknown too, and is no write whatever the thread
//     holds. This evidence stays in memory and is never saved as an attempt's own write. Claude
//     Code has each restored Send it counts written, and each Send a guarded bridge held back
//     that a row and the thread then prove written; no answer of the bridge is sure to have
//     recorded the take of either, so the router records that Send's take once
//     (`newWrittenEvidence`). A take marker is written once (`recordTakenMessage` ignores one
//     already there), so where a bridge's answer recorded the take too, that costs nothing.
//   - the reserved attempts a Stop left unknown beside another attempt of the same message
//     (`stopLeftUnknown`): the bridge withdrew a line, but the Stop cannot tell whose it was.
//     The saved mark keeps them unknown across a restart, even if a later transcript read finds
//     no row of their own; a row of their own settles them and drops the mark. The mark is no
//     evidence of a write: with no row or answer under the message's tag, Dispatch's thread of
//     the message cannot make it one, and recovery answers the attempt with its error.
//   - the attempts whose write a Stop withdrew before Claude Code took it, each with the
//     bridge's reason, or "" for a withdrawal the Stop recorded itself, also while the Send's
//     accept was still open, and when it was recorded, beside them (`withdrawn_recorded_at`). A
//     frame of one redelivered after a restart answers the same withdrawal again rather than
//     writing the Send after its Stop (`./user-turn-router`, `prepare`), and a Stop's own
//     withdrawal is owed its answer until Dispatch holds the attempt's outcome: at once where no
//     answer of the Stop names it, and otherwise once Dispatch can no longer record the Stop's
//     answer, timed from when it was recorded, also across a restart (`stopAnswerDue`). A
//     withdrawal of an attempt whose native write is recorded, before the withdrawal or after
//     it, a terminal row the mod's note withdrew among them, owes its answer apart from that
//     receipt (`withdrawn_after_write`), until Dispatch is seen holding the withdrawal or a
//     reply, or this session posts the Stop's error reply (`confirmRefusal`).
//   - the deliveries the Legion bridge holds for this session whose `settled` or `refused` line a
//     receipts connection still waits for (`InboxHold`, `./legion-inbox`), so a restarted server
//     opens that connection again by itself; and the lines among them the bridge holds unanswered,
//     with since when one has been held without a break (`inbox_held`), so a restarted server's
//     late accept of a frame that waited that whole span still says so
//     (`InboxReceipts.heldThrough`).
//   - the reason each reservation's first accept stated for coming late (`lateAccept`): that
//     accept can fail without committing, and the accept a retry makes, also after a restart,
//     states the same reason, so Dispatch takes it past its minute as it would the first.
//   - the reservations Dispatch answered with their handoff pending (`handoffOwed`): such a
//     Dispatch serves the handoff record, so a 404 NO_ROUTE for that record can come from a
//     replica of an older build, also where the bridge asks for it after a restart, before any
//     answer of the attempt says so again, and the Send waits for the record, up to a bound
//     (`./user-turn-router`).
//   - beside a Legion bridge that takes receipts (`ReceiptTurnState`), the person's wait start of
//     each reservation this process handed over (`handed_since`), so a restarted server still has
//     it while the reservation stays reserved, as a session that keeps records has it in the
//     handed record (`AttemptRecord.since`).
//   - the reservations accepted on a Legion bridge that takes receipts, or restored beside one
//     (`leaveRowSyncToBridge`), whose bridge has not yet
//     reported its durable take of their line (`take_pending`): their native write is recorded as
//     any other, and only its receipt waits for that take, also across a restart. A refusal or a
//     withdrawal of the line leaves the take pending, so the receipt never posts on the write
//     alone; the holds above tell a line the bridge still holds from one it refused. One whose
//     write is recorded and whose line no hold names, after a restart or when a frame of it comes
//     back, the router hands the bridge once more marked `row_seen`: the bridge answers it from
//     its journal or a read of the transcript and never hands it to Claude Code, and its take
//     posts the receipt (`./user-turn-router`, `handSeenAgain`).
//   - beside a Legion bridge that takes receipts (`ReceiptTurnState`), the person's Sends whose
//     line the bridge answered `transcript_unread`, or named in its `transcript_unread` receipts
//     line, which the router watches for the Send's own row and the bridge's later `settled` line
//     (`LateWrite`), with whether each has come, so a restarted server posts the write receipt once
//     that settled line has, before the restart or after it. A session that keeps records makes
//     no watch, and its restore of a file of receipt states keeps only a watch whose take came, as
//     its attempt's record (`restoredRecords`).
//   - the row id the Legion bridge handed an attempt's line over again under (`row_uuids`,
//     `saveRowUuid`), after Claude Code dropped the line at a Stop's cancel: Claude Code's row of
//     that Send carries this id and not the line's own, so a restarted server finds the row by it.
//   - the reservations whose transcript row a failed fsync may have dropped (`sync_failed`,
//     `NativeRowSync`): their write stays unknown and their receipt unposted, also across a
//     restart, since a later fsync can succeed though the row's pages were dropped.
//   - the transcript files whose fsync failed (`row_sync_failures`, `RowSyncFailure`): a
//     restarted server holds by them the rows such a failure may have dropped that no sync had
//     asked for yet, also beside a Legion bridge that syncs the rows, whose own handle cannot see
//     that failure.
//
// Settled records are bounded (`rememberBounded` and `rememberBoundedEntry` in `./bounded-set`).
// An unresolved reservation stays until positive evidence settles it, even after later Sends:
// dropping it would prevent recovery when its session resumes. A withdrawal stays while its
// attempt's reservation is held, while the session has neither a reservation of the attempt nor
// has handled it (a Stop withdrew its frame before prepare), or while its answer is owed apart
// from that receipt, for the same reason: a frame of that attempt can still come back, or its
// answer is still owed.
import { lstat, readdir, rm } from "node:fs/promises"
import { join } from "node:path"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type { LateAcceptReason, StopAnswerDue } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey, parseAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import type { ModRecordState } from "../hooks/mod-protocol"
import {
  ATTEMPT_STATES,
  type AttemptRecord,
  CANNOT_TELL_CAUSES,
  type CannotTellCause,
  type DecideInput,
  owedUnknownMark,
  ownRowDecides,
  type ReceiptFacts,
  ROW_NAMINGS,
  type RowNaming,
  supersedesCannotTell,
  type Withdrawal,
  WRITE_HISTORIES,
} from "./attempt-record"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import type { NativeRowSync, RowSyncFailure, RowSyncFailures } from "./claude-transcript"
import { type InboxTakenReport, InboxTakenReportSchema } from "./inbox-taken-report"
import { ATTEMPT_MAX, attemptOfInboxRow, inboxAttemptUUID, inboxUserUUID } from "./inbox-uuid"
import type { InboxDrop, InboxHeldLines, InboxHold } from "./legion-inbox"
import { replayStateFile } from "./replay-state"
import { roleStateFile } from "./session-identity"
import {
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeDurableStateFile,
  writeDurableStateFileSync,
  writtenLongAgo,
} from "./session-state"
import { readStateFile } from "./state-file"
import { QUEUED_SUFFIX, TAKEN_SUFFIX } from "./taken-messages"

const TURNS_DIRECTORY = "turns"
/** The suffix of a session's file under `TURNS_DIRECTORY` (`userTurnStateFile`). */
const TURNS_FILE_SUFFIX = ".json"
/** Every suffix a session's entry under `TURNS_DIRECTORY` ends in: its file, and its take and
 *  queued-take directories (`./taken-messages`). */
const SESSION_ENTRY_SUFFIXES = [TURNS_FILE_SUFFIX, TAKEN_SUFFIX, QUEUED_SUFFIX] as const

/** The most handled attempts one session's file keeps, oldest dropped first. A person sends far
 *  fewer than this to one session, and an attempt this old can no longer be accepted: Dispatch
 *  accepts only an attempt a person asked for within the last minute. */
export const HANDLED_ATTEMPTS_MAX = 1_000

/** The most delivered rows one session's file keeps. A read of the transcript reaches rows older
 *  than these, and takes the Dispatch message of such a row from the identity the live view kept
 *  beside the transcript when it drew the row (`./agent-stream-claude`, `ClaudeRowIdentity`'s
 *  `dispatchMessageId`). */
const DELIVERED_ROWS_MAX = 1_000

/** How long from the person's wait start (`AttemptRecord.since`, the `wait_start` its line
 *  carries) a Stop's unknown mark of a handed Send waits for its cannot-tell reply, where no
 *  bridge's answer at its own bound can come: the bound the Legion bridge holds such a Send to
 *  (`unreadBound`, `packages/daemon/internal/claudebridge/config.go`), so the reply never comes
 *  while the bridge may still start the line. */
export const UNKNOWN_SEND_BOUND_MS = 30_000

/** A delivered row as the file holds it: `exact` marks a row its writer tied to the message by
 *  identity where the row's own id cannot show that (`RowLink`), and `attempt` the attempt key such
 *  a writer named. The plugin writes `attempt` beside `attempts` for an earlier release to read
 *  (`identityRowOf` there), and reads a row's attempt from its record when the file holds
 *  `attempts`. The plugin writes `exact` only as `true`, and reads `false` as no mark rather than
 *  refusing the whole file. */
const DeliveredRowSchema = z.object({
  row: z.string(),
  message_id: z.string(),
  exact: z.boolean().optional(),
  attempt: z.string().optional(),
})
/** A Stop's withdrawal as a record holds it (`Withdrawal`, `./attempt-record`). Its reason and its
 *  time go in `withdrawn` and `withdrawn_recorded_at` too, which an earlier release reads. */
const SavedWithdrawalSchema = z.object({
  reason: z.string(),
  recorded_at: z.number().optional(),
  unnamed: z.literal(true).optional(),
  after_write: z.literal(true).optional(),
})
/** The guarantee this release saves each record under (`rv`): the record's handed save, as every
 *  save of it, was durable before the write it permits (`writeDurableStateFile`), so a reserved
 *  record saved under it has had no write its record does not show (`AttemptRecord.wrote`). A
 *  later guarantee raises it. An earlier release saves none (`AttemptRecord.earlierRelease`). */
const RECORD_RV = 1
/** One attempt's record (`./attempt-record`) as the file holds it. A naming or a cause this
 *  release no longer gives, as an unreleased build saved them, reads as words and as a row gone
 *  missing (`recordOf`), so the file still restores; so does a write history this release does not
 *  know, which reads as `failed`, the history no later write or refusal takes back. */
const AttemptRecordSchema = z.object({
  key: z.string(),
  state: z.enum(ATTEMPT_STATES),
  row: z.string().optional(),
  named: z.enum(ROW_NAMINGS).catch("words").optional(),
  links: z.array(z.string()).optional(),
  posted: z.boolean().optional(),
  cause: z.enum(CANNOT_TELL_CAUSES).catch("missing").optional(),
  withdrawal: SavedWithdrawalSchema.optional(),
  receipt: z.enum(["written", "confirmed"]).optional(),
  drop: z.enum(["hook", "prompt_check"]).optional(),
  since: z.number().optional(),
  wrote: z.enum(WRITE_HISTORIES).catch("failed").optional(),
  mod_record: z.enum(["saved", "unsaved"]).catch("unsaved").optional(),
  taken: z.object({ report: InboxTakenReportSchema, posted: z.boolean() }).optional(),
  words_digest: z.string().optional(),
  event_id: z.string().optional(),
  rv: z.number().optional(),
})
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])
type CommandReceipt = z.infer<typeof CommandReceiptSchema> | "interrupted"
const ReceiptLifecycleSchema = z.enum(["reserved", "written", "confirmed"])
type ReceiptLifecycle = z.infer<typeof ReceiptLifecycleSchema>

/**
 * A session's file. The lists are oldest first, and a reader of a file written by another
 * release takes what it knows: an unknown key is left alone, and a missing one is empty. A
 * release before write receipts knows only `handled`, `commands` and `rows`, so its next save
 * drops every other list.
 * `withdrawn_recorded_at` gives the time of each withdrawal in `withdrawn` whose Stop's answer
 * names it. The plugin writes it wherever it writes `withdrawn`, empty or not: a withdrawal it
 * gives no time is one no answer of its Stop names. `withdrawn_after_write` names the
 * withdrawals whose Stop answer is owed apart from the attempt's receipt. `take_pending` names the
 * reservations whose receipt waits for the Legion bridge's take; `take_confirmed` keeps a saved
 * take until that receipt is confirmed, so a restart needs no second settled line. A session that
 * keeps records writes it beside each record it saves with its receipt `written`, whose row its
 * own sync made durable, so a session restored from that file beside a bridge that takes receipts
 * posts the receipt with no take of the bridge's (`leaveRowSyncToBridge`), and keeps a record
 * there once it is confirmed, withdrawn or not, where its write ran then, so its own restore still
 * reads that write as proved; a file without it reads as no proof. A session whose bridge takes
 * receipts keeps none of a confirmed receipt.
 * A reader of an earlier release ignores `take_confirmed` and waits for the bridge's take again.
 * `late_writes` names the watched Sends answered `transcript_unread`, which only a session whose
 * bridge takes receipts writes; a reader of an earlier release ignores it and writes none, so
 * after a rollback those Sends keep their cannot-tell reply.
 * `cannot_tell_own_row` names the attempts whose receipt the cannot-tell reply confirmed, in a
 * session whose bridge takes receipts, while the Send's own row can still supersede that reply
 * (`ReceiptTurnState.confirmCannotTell`), and `take_pending` keeps the bridge's take each still
 * waits for; a reader of an earlier release ignores it and writes none, so after a rollback such a
 * reply stands.
 * `given_up` names the reservations whose give-up error reply is owed (`oweGivenUpReply`); a
 * reader of an earlier release ignores it and writes none, so after a rollback those Sends wait
 * as a release before write receipts has them wait. `card_replies` names the cards, attempts this
 * session handled and holds no reservation of, whose error reply is owed, its give-up's or its
 * cannot-tell reply (`oweCardReply`); a reader of an earlier release ignores it and writes none,
 * so after a rollback those Sends read sent on Dispatch, as a release before write receipts shows
 * them.
 * `row_uuids` names the row id the bridge handed an attempt's line over again under; a reader of an
 * earlier release ignores it and writes none, so after a rollback a restart finds no such row, and
 * only a row recorded in `rows` keeps its tag.
 * A row of `rows` marked `exact` is one its writer tied to the message by identity where the row's
 * own id cannot show that; a reader of an earlier release drops the mark, so after a rollback and
 * an upgrade back such a row reads as linked by its words alone (`deliveredRowLink`).
 * `held_links` names each row a router holds while Sends of its words write, once for each such
 * Send's attempt it is linked to by its words (`linkRow`). It is no row of `rows`, which a reader
 * of every release takes as the message's take. The plugin writes it beside `attempts` for an
 * earlier release, which reads it in place of `attempts`, and reads it only from a file that
 * holds no `attempts`.
 * `handled_before_receipts` names the attempts a release before write receipts recorded handled,
 * and those this plugin found accepted by such a release (`recordBeforeReceipts`).
 * The plugin writes it wherever it writes a handled attempt, empty or not: a file with handled
 * attempts and no `handled_before_receipts` is such a release's, which saves no reservation, and
 * each attempt it holds handled is that release's. A reader of an earlier release ignores it and
 * writes none, so after a rollback and an upgrade back each attempt the file holds handled reads
 * as one a release before write receipts handled.
 * `inbox_held` names the lines among `inbox_holds` the bridge holds unanswered and since when one
 * has been; a reader of an earlier release ignores it and writes none, so after a rollback and an
 * upgrade back no saved line counts as held, and a frame's late accept states no hold until the
 * bridge holds a line again and a new span covers that frame's wait.
 * `handed_since` names the wait start of each reservation a session whose bridge takes receipts
 * handed over; a reader of an earlier release ignores it and writes none, so after a rollback and
 * an upgrade back a restored reservation has no wait start.
 * A record's `rv` and `wrote` are left out by a reader of an earlier release, whose next save drops
 * them, so after a rollback and an upgrade back each record reads as an earlier release's
 * (`AttemptRecord.earlierRelease`), which says nothing of its writes.
 * `late_accepts` names the reason each reservation's first accept stated for coming late, and
 * `handoff_pending` the reservations Dispatch answered with their handoff pending; a reader of an
 * earlier release ignores both and writes neither.
 */
export const UserTurnStateSchema = z.object({
  handled: z.array(z.string()).default([]),
  /** The attempts a release before write receipts recorded handled
   *  (`UserTurnState.handledBeforeReceipts`). */
  handled_before_receipts: z.array(z.string()).optional(),
  commands: z.array(z.tuple([z.string(), CommandReceiptSchema])).default([]),
  rows: z.array(DeliveredRowSchema).default([]),
  receipt_states: z.array(z.tuple([z.string(), ReceiptLifecycleSchema])).optional(),
  host_queued: z.array(z.string()).optional(),
  withdrawn: z.array(z.tuple([z.string(), z.string()])).optional(),
  withdrawn_recorded_at: z.array(z.tuple([z.string(), z.number()])).optional(),
  /** Reserved attempts a Stop left unknown, saved so a restart keeps them unknown. */
  unknown_writes: z.array(z.string()).optional(),
  /** The wait start of each attempt in `unknown_writes` that a Stop left unknown from a handed
   *  Send (`UserTurnState.stopCovered`), from which its cannot-tell reply waits for its bound. */
  unknown_since: z.array(z.tuple([z.string(), z.number()])).optional(),
  /** The handed Sends a Stop named nothing of while a write of this process held them, each with
   *  its wait start (`UserTurnState.stopCovered`): a restart reads each still handed as left
   *  unknown by that Stop. */
  stop_covered: z.array(z.tuple([z.string(), z.number()])).optional(),
  /** The digest of the words (`AttemptRecord.wordsDigest`) of each Send in `stop_covered` that
   *  awaits a row of its words, which the mark the cover becomes keeps. */
  stop_covered_words: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Withdrawals of an attempt whose native write is recorded, before the withdrawal or after it,
   *  whose Stop's answer is still owed apart from that receipt (`Withdrawal.afterWrite`). */
  withdrawn_after_write: z.array(z.string()).optional(),
  /** The held deliveries a receipts connection waits on (`InboxHold`, `./legion-inbox`). */
  inbox_holds: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** The lines among them the bridge holds unanswered, and since when one has been
   *  (`InboxHeldLines`). */
  inbox_held: z
    .object({ since: z.number(), lines: z.array(z.tuple([z.string(), z.string()])) })
    .optional(),
  /** The person's wait start of each reservation this process handed over, while it stays
   *  reserved (`ReceiptTurnState.handOver`), as `[attempt key, milliseconds since the epoch]`. */
  handed_since: z.array(z.tuple([z.string(), z.number()])).optional(),
  /** The reason each reservation's first accept stated for coming late, as
   *  `[attempt key, reason]` (`UserTurnState.lateAccept`). */
  late_accepts: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Reservations Dispatch answered with their handoff pending (`UserTurnState.handoffOwed`). */
  handoff_pending: z.array(z.string()).optional(),
  /** Attempts whose handoff record at Dispatch this session still owes a clear
   *  (`RecordTurnState.oweHandoffClear`). */
  handoff_clears: z.array(z.string()).optional(),
  /** Reservations whose native write's receipt waits for the Legion bridge's durable take of their
   *  line (`ReceiptTurnState.takePending`). */
  take_pending: z.array(z.string()).optional(),
  /** A saved bridge take keeps its write-receipt retry from waiting for a second settled line. */
  take_confirmed: z.array(z.string()).optional(),
  /** Attempts whose receipt the cannot-tell reply confirmed while their own row can still
   *  supersede it (`ReceiptTurnState.confirmCannotTell`). */
  cannot_tell_own_row: z.array(z.string()).optional(),
  /** The watched Sends answered `transcript_unread` (`LateWrite`). */
  late_writes: z
    .array(z.object({ key: z.string(), uuid: z.string(), row: z.boolean(), take: z.boolean() }))
    .optional(),
  /** The row id the Legion bridge handed each attempt's line over again under
   *  (`UserTurnState.saveRowUuid`), as `[attempt key, row id]`. */
  row_uuids: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Reservations whose give-up error reply is owed, with the lasting drop it names
   *  (`UserTurnState.oweGivenUpReply`), as `[attempt key, drop]`. */
  given_up: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Cards whose error reply is owed, by the reply (`CardReply`, `UserTurnState.oweCardReply`), as
   *  `[attempt key, reply]`. */
  card_replies: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Reserved attempts whose transcript row a failed fsync may have dropped (`NativeRowSync`). */
  sync_failed: z.array(z.string()).optional(),
  /** Transcript files whose fsync failed (`RowSyncFailure`). */
  row_sync_failures: z
    .array(z.object({ file: z.string(), size: z.number(), directory: z.boolean() }))
    .optional(),
  /** The rows held while Sends of their words write, once for each such Send's attempt
   *  (`UserTurnState.linkRow`), as `[attempt key, row id]`. Written beside `attempts` for an
   *  earlier release to read; read only from a file that holds no `attempts`. */
  held_links: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Each attempt's record (`./attempt-record`), in a terminal session and a pane whose bridge
   *  takes no receipts. Where it is present, it is what the restore reads of each attempt, and
   *  `receipt_states`, `held_links` and the rows' `attempt` beside it are for an earlier release
   *  and, with the other receipt fields, for this release's session beside a bridge that takes
   *  receipts, which a restart can make of the same pane. */
  attempts: z.array(AttemptRecordSchema).optional(),
})

export type UserTurnStateFile = z.infer<typeof UserTurnStateSchema>

/** How the writer of a delivered row tied it to its Dispatch message (`UserTurnState.delivered`):
 *  by identity, as the row id the Legion bridge wrote the message's line under, the row Claude
 *  Code's mod returned for the write or recovered, or a stamp its writer put on the row's event
 *  naming the message (`ModEvent`'s `dispatchMessageId`); or by its words alone, which another
 *  input can say too. */
export type RowLink = "identity" | "words"

/** What `decide` reads of an attempt from the turn state (`RecordTurnState.attemptFacts`). */
export type AttemptFacts = Pick<DecideInput, "record" | "conflict" | "ownRowRead" | "withdrawal">

/** A person's Send whose line a receipt-capable bridge answered `transcript_unread`, as the turn
 *  state saves it: its attempt `key`, its line's row id `uuid`, whether its own row is known, from
 *  Claude Code's transcript or the bridge's `settled` line (`row`), and whether that line came
 *  (`take`). */
export interface LateWrite {
  readonly key: string
  readonly uuid: string
  readonly row: boolean
  readonly take: boolean
}

/** The receipt of attempt `key` is held: a failed fsync may have dropped its transcript row, so
 *  its write stays unknown. */
export class NativeRowUnsyncedError extends Error {
  override readonly name = "NativeRowUnsyncedError"

  constructor(key: string) {
    super(
      `a failed fsync may have dropped the transcript row of attempt ${key}, so its write receipt is held`,
    )
  }
}

/** The `.json` suffix is what keeps a session id of `.` or `..` a file of the directory itself,
 *  since `encodeURIComponent` leaves a dot alone. */
export function userTurnStateFile(stateDirectory: string, sessionId: string): string {
  return join(
    stateDirectory,
    TURNS_DIRECTORY,
    `${encodeURIComponent(sessionId)}${TURNS_FILE_SUFFIX}`,
  )
}

/**
 * What a session's file holds; nothing when there is no file, which is a session that has taken
 * no direct message yet. A file that cannot be read, or holds something else, rejects, and the
 * caller then builds no router for the session id (`restoreTurns`): every message arrives as a
 * card, since a record it could not read may hold an attempt already spent.
 */
export async function readUserTurnState(file: string): Promise<UserTurnStateFile> {
  return await readStateFile(
    file,
    UserTurnStateSchema,
    { handled: [], commands: [], rows: [] },
    "holds no record of this session's turns",
  )
}

/** What every turn state holds, of either kind (`UserTurnState`). */
export interface TurnState {
  handled(key: string): boolean
  /** Whether a release before write receipts recorded the attempt `key` names handled
   *  (`HandledSendRecovery.handledBeforeReceipts`, `@legion/pi-shared/accept-user-turn`): one the
   *  file held handled with no `handled_before_receipts` list beside it, or one recorded so
   *  (`recordBeforeReceipts`). No other attempt a release with write receipts records handled is
   *  one, and one the bounded history drops is one no more. */
  handledBeforeReceipts(key: string): boolean
  /** Records the attempt `key` handled, by a release before write receipts
   *  (`handledBeforeReceipts`), and resolves once the file holding it is in place: Dispatch
   *  answered this session's accept or recovery of it with such a release's acceptance naming a
   *  reply, which a new pod's turn file, made after the old pod's disk died, holds no record of
   *  (`HandledSendRecovery.recordBeforeReceipts`). A frame of it is then decided by Dispatch's
   *  thread and Claude Code's transcript, also after a restart, and never kept as a card. */
  recordBeforeReceipts(key: string): Promise<void>
  /**
   * Records the attempt `key` as handled, and resolves once the file holding it is in place. The
   * router awaits this before it asks Dispatch to accept: an attempt whose record did not reach
   * the disk must not be spent. `late` is the reason the attempt's first accept states for coming
   * late, saved with the reservation (`lateAccept`); a record that gives none keeps a saved one.
   */
  handle(key: string, late?: LateAcceptReason): Promise<void>
  /** Records the attempt `key` as handled, as `handle` does, and holds no reservation of it: an
   *  attempt this session refuses before any accept, which no recovery may accept. */
  handleWithoutReservation(key: string): Promise<void>
  /** The reason the first accept of the reservation `key` names stated for coming late
   *  (`handle`), which a retry's accept states again, or undefined for none or no reservation. */
  lateAccept(key: string): LateAcceptReason | undefined
  /** Records that Dispatch's answer to the accept or recovery of the reservation `key` names holds
   *  its handoff pending (`AcceptedUserTurnDelivery.handoffPending`), and resolves once the file
   *  holds it: the bridge may ask for the handoff record after a restart, before any answer of the
   *  attempt says so again. An attempt that holds no reservation, or already holds it, is left as
   *  it is. */
  oweHandoff(key: string): Promise<void>
  /** Whether Dispatch answered the reservation `key` names with its handoff pending
   *  (`oweHandoff`), so it serves the handoff record. */
  handoffOwed(key: string): boolean
  /** The Dispatch-confirmed command this attempt names, if any. */
  command(key: string): CommandReceipt | undefined
  /** An owned settlement already knows the command's outcome and is posting its reply. */
  commandReplyPending(key: string): boolean
  /** Records a confirmed command before the channel releases the next accept. */
  queueCommand(key: string): Promise<void>
  /** Called under the attempt owner. After earlier file writes, rechecks saved outcomes and
   *  `mayStart`, then records the start and hands off without yielding. It waits for no host result. */
  startCommand(key: string, mayStart: () => boolean, handoff: () => void): Promise<void>
  /** Resolves true for a started or answered command, or once Dispatch confirms the refusal of
   *  a queued one and the file records that fact. A command a Stop withdrew never ran: it is
   *  recorded answered with no reply, and its reservation stays for the recovery of the
   *  withdrawal, which posts the Stop's error reply where the Stop's answer is owed
   *  (`stopAnswerDue`). A replay can retry the same first reply. Each caller holds the
   *  attempt's owner (`actOnAttempt`, `@legion/pi-shared/accept-user-turn`), so two settlements
   *  of one attempt never post at once. */
  settleCommand(key: string, reply: () => Promise<boolean>): Promise<boolean>
  /** Records an answered command reply and confirms its reservation before releasing the owner. */
  confirmCommand(key: string): Promise<void>
  canRecover(key: string): boolean
  /** Drops the reservation of the attempt `key` names: its frame keeps the card, Dispatch refused
   *  the attempt for good, or a server without write receipts accepted it. Restores the reservation
   *  in memory if its deletion cannot be persisted. */
  retireReservation(key: string): Promise<void>
  hostQueued(key: string): boolean
  queuedAtHost(key: string): Promise<void>
  /** Modern reservations still needing reconciliation, even after their Envoy frame settled.
   *  A reservation stays until a native write, a stored reply or Dispatch's own answer settles
   *  it: the bound on this file's other lists never drops one. */
  receiptAttempts(): readonly string[]
  /** Records that Dispatch holds the outcome of the reservation `key` names, which leaves nothing
   *  to recover: its receipt, or an answer it holds of a Stop, a command or a card, confirms the
   *  record (`settledRecord`). Where records are kept, the error reply of an answer state is saved
   *  by `RecordTurnState.answerPosted` instead. An attempt that holds no reservation is left as it
   *  is. A withdrawal that owes its Stop's answer apart from the receipt still owes it
   *  (`stopAnswerDue`). */
  confirmReceipt(key: string): Promise<void>
  /** Records that Dispatch holds the reply refusing the attempt `key` names, which this session
   *  refused before any accept and holds no reservation of, or holds the answer of a Stop that
   *  withdrew it after its write (`stopAnswerDue`): no frame of it acts on it again, and no
   *  answer of its withdrawal is owed once the file holds that. Its native-write receipt stays
   *  as it is; a write that fails rejects and leaves the answer owed. */
  confirmRefusal(key: string): Promise<void>
  /** Whether Dispatch holds the outcome of the attempt `key` names (`confirmReceipt`,
   *  `confirmRefusal`). */
  receiptConfirmed(key: string): boolean
  /** Positive native evidence, retained independently of the bounded row history. */
  nativeWritten(key: string): boolean
  /** Whether the reservation `key` names is still reserved and its native write unknown: the
   *  restore's read of Claude Code's transcript failed, and neither a later read
   *  (`readNativeWrites`) nor a live row of its own (`nativeRow`) has settled it
   *  (`transcriptUnread`); or the bridge's evidence of it cannot be tied to this attempt
   *  (`writeUnknown`). Neither proves that Claude Code has the Send or that it does not, so no
   *  frame hands such an attempt to Claude Code, and no Stop withdraws it but where
   *  `transcriptUnread` says. */
  nativeUnknown(key: string): boolean
  /** Whether the reservation `key` names is still reserved and was restored while the restore's
   *  read of Claude Code's transcript failed, and neither a later read (`readNativeWrites`) nor a
   *  live row of its own (`nativeRow`) has settled it. A Stop the Legion bridge answers by the
   *  message's id withdraws such an attempt only where it is the one unsettled attempt of its
   *  message, since the line the bridge withdrew can then only be its own; beside another, the
   *  Stop leaves it unknown (`stopLeftUnknown`). */
  transcriptUnread(key: string): boolean
  /** Whether the reservation `key` names is still reserved and whether Claude Code has the Send
   *  cannot be told from what the bridge gave of it: a row or answer under its message's tag
   *  alone (`legacyUnknown`), or a guarded bridge's hold of its line for an earlier release's row
   *  or line of the message (`legacyConflict`); or whether its row survives a crash cannot be
   *  told (`rowUnsynced`, `rowUnsyncedAtBridge`). No Stop withdraws or names such an attempt, and
   *  recovery answers it with an error unless Dispatch's thread settles its row. */
  writeUnknown(key: string): boolean
  /** Whether the reservation `key` names is still reserved and a failed fsync may have dropped
   *  its transcript row (`sync_failed`, `NativeRowSync`), or the Legion bridge said no sync has
   *  covered it (`rowUnsyncedAtBridge`). */
  rowUnsynced(key: string): boolean
  /** Whether a failed fsync may have dropped the transcript row of the attempt `key` names,
   *  whatever its reservation: one this process recorded (`sync_failed`), or one a failure an
   *  earlier process saved holds (`row_sync_failures`, `NativeRowSync.held`). The Legion bridge's
   *  own handle cannot see such a failure, so its settled line proves no write of that row. A row
   *  such a failure holds is then held unknown in memory, as `recordNativeWrite` holds it. A read
   *  of the transcript that fails rejects. */
  rowDropped(key: string): Promise<boolean>
  /** Records that a Stop left the reserved attempt `key` names unknown (`leftUnknownByStop`): its
   *  transcript read failed (`transcriptUnread`), and another attempt of the message may own the
   *  line the bridge withdrew. A later read, or a live row, that finds its own row counts it
   *  written and drops the mark, and a read that finds none leaves it unknown, also after a
   *  restart. Resolves once the mark is saved, in the save of the Stop's records (`withdraw`). A
   *  withdrawn attempt, and one already counted written, is left as it is, and so is, in a session
   *  that keeps records, one a held row is linked to (`linkRow`), which that link decides. */
  stopLeftUnknown(key: string): Promise<void>
  /** Whether the reservation `key` names is still reserved and a Stop left it unknown
   *  (`stopLeftUnknown`), in this process or before a restart, and no row of its own or proof of
   *  its write has settled it since. */
  leftUnknownByStop(key: string): boolean
  /** Records, in one save, what a Stop that named nothing of them leaves of the handed Sends whose
   *  host may still hold them, since that host's cancel can end with Claude Code starting one:
   *  each in `unknown`, which no write of this process holds, is left unknown as `stopLeftUnknown`
   *  leaves one, resting on its own row where `row` names it, waiting for its bound from `since`
   *  and keeping the digest `words` of the words a row of it would carry; and each in `covered`,
   *  whose write this process still holds, is covered (`coveredByStop`) with its `since` and
   *  `words` until that write ends. So no frame hands one over after the Stop. Resolves once
   *  saved, in the save of the Stop's records (`withdraw`). */
  stopCovered(
    unknown: readonly {
      readonly key: string
      readonly row?: string
      readonly since?: number
      readonly words?: string
    }[],
    covered: readonly { readonly key: string; readonly since: number; readonly words?: string }[],
  ): Promise<void>
  /** Whether a Stop covered the attempt `key` names while a write of this process held it
   *  (`stopCovered`), and that write has not ended. */
  coveredByStop(key: string): boolean
  /** Ends the cover of the attempt `key` (`stopCovered`): its write ended with its host's answer,
   *  which decides it. The next save drops the cover. */
  uncover(key: string): void
  /** Turns the cover of the attempt `key` (`stopCovered`) into a Stop's unknown mark, with the wait
   *  start and the words digest the cover kept and resting on the row `row` names where the
   *  session knows its line's own row, in one save: its write ended with no answer of its host,
   *  which may still hold it, so where records are kept the record saves that write unknown.
   *  Resolves once saved; a failed write leaves the mark in memory. */
  coverUnanswered(key: string, row?: string): Promise<void>
  /** Takes a guarded bridge's hold of the line of the reserved attempt `key` names
   *  (`InboxLegacyConflictError`): an earlier release's row or line of its message, written or
   *  still waiting, may be the same Send, so the attempt is neither written nor unwritten
   *  (`writeUnknown`), in memory, and nothing hands it over again. A row under its message's tag
   *  that Claude Code appends later is message-scoped evidence of it (`nativeRow`). A withdrawn
   *  attempt, and one already counted written, is left as it is. */
  legacyConflict(key: string): void
  /** Takes a user row Claude Code appended with the id `uuid`. A restored reservation's own row
   *  (`inboxAttemptUUID`) counts it as written at once, in memory, as the restore's read of the
   *  transcript counts it (`restoredNativeCandidates`, `newWrittenEvidence`), its native write is
   *  no longer unknown, and a Stop's mark of it (`stopLeftUnknown`) is dropped. A row under a
   *  message's tag alone (`inboxUserUUID`), which a line of an earlier release or of a bridge
   *  without the guard carries, counts no attempt as written: each restored reservation of that
   *  message with no row of its own, and each attempt of it the bridge held back
   *  (`legacyConflict`), gets that row as message-scoped evidence (`legacyUnknown`). A withdrawn
   *  reservation's own row counts as a read's does; a row under its message's tag alone leaves it
   *  as it is, read or live, as no Stop's mark or bridge's answer marks it (`mayMarkUnknown`). */
  nativeRow(uuid: string): void
  /** Reads Claude Code's transcript again where the restore's read failed: each restored
   *  reservation whose own row, or row the bridge handed its line over again under (`rowUuid`),
   *  it holds counts as written (`newWrittenEvidence`), and loses a Stop's mark of it, one with
   *  only a row under its message's tag becomes unknown (`legacyUnknown`), and every other one is
   *  known unwritten unless a Stop left it unknown (`stopLeftUnknown`); beside a bridge that takes
   *  receipts, each watched Send whose row it holds is one `ReceiptTurnState.lateRowRead` names.
   *  Reads that overlap share one. A failed read rejects and changes nothing. Undefined where
   *  neither a restored reservation nor a watched Send waits on a read. */
  readNativeWrites(): Promise<void> | undefined
  /** The attempts whose write was proved since the last call, each named once in this process,
   *  whose take no answer of the bridge is sure to have recorded, withdrawn or not: a read and a
   *  live row count a withdrawn reservation's own row alike. A count proves the write of one
   *  still reserved: a restored plain reservation, by its own row, which the restore's read of
   *  Claude Code's transcript, a later read (`readNativeWrites`) or a live row (`nativeRow`)
   *  found, or by a row or answer under its message's tag that Dispatch's thread proved its own
   *  (`acceptLegacyRow`); a reservation whose line a guarded bridge held back
   *  (`legacyConflict`), by such a proved row; and, where records are kept, a Send a file of
   *  receipt states alone holds written while its receipt waited for a bridge's take
   *  (`take_pending`), by a read of its row. Where records are kept, a sync that moves such a
   *  record, or a cannot-tell answer it supersedes, to `written` proves it too, and so does the
   *  restore, since a process can end after a save of `written` and before its take is recorded;
   *  each names an attempt while its take is owed (`takeOwed`), and one no longer owed when the
   *  drain runs leaves the takes kept, so it is kept again once proved. Claude Code has each
   *  such Send, so the router records its take. A bridge's answer, an earlier process or a saved
   *  row can record it as well; that second record costs nothing, since a take marker is written
   *  once (`recordTakenMessage`). */
  newWrittenEvidence(): readonly string[]
  /** Records positive native evidence of the attempt `key` names at once, in memory and then on
   *  disk, without posting its receipt. An attempt that holds no reservation, or whose outcome
   *  Dispatch holds, is left as it is, but for a cannot-tell answer its own row supersedes
   *  (`supersedesCannotTell`, `ReceiptTurnState.confirmCannotTell`). A Stop's withdrawal of the
   *  attempt recorded before the write then owes its answer apart from the receipt, as one
   *  recorded after it does (`stopAnswerDue`), and is saved so with the evidence. A write that
   *  fails rejects and leaves both in memory, and the next write saves them: `settleNativeWrite`
   *  writes again before it posts the receipt. Where the host syncs rows (`NativeRowSync`), the
   *  disk holds the write only once the Send's transcript row is durable; a row that a failed
   *  fsync may have dropped rejects with `NativeRowUnsyncedError` and holds the write unknown
   *  (`writeUnknown`) for good. */
  recordNativeWrite(key: string): Promise<void>
  /** Persists a native write before confirming it, sharing an in-flight or successful receipt,
   *  and marks a withdrawal of the attempt as `recordNativeWrite` does. An observer that already
   *  started `recordNativeWrite` supplies that same promise as `recorded`, so confirmation waits
   *  for the record without writing the evidence twice. In a receipt state, while the receipt
   *  waits for the Legion bridge's take (`ReceiptTurnState.takePending`), it records the write
   *  and posts nothing. The receipt is posted only after the write is saved, so after its row's
   *  sync, and never for a row a failed fsync may have dropped. */
  settleNativeWrite(
    key: string,
    receipt: () => Promise<void>,
    recorded?: Promise<void>,
  ): Promise<void>
  unansweredCommands(): readonly (readonly [string, CommandReceipt])[]
  /** The Dispatch message a delivered row is: one recorded as delivered (`delivered`), a row the
   *  bridge handed an attempt's line over again under (`saveRowUuid`), or a row of the bridge for
   *  a restored reservation, read at the restore or appended live with no handoff of this process
   *  waiting for it: its attempt's own row (`inboxAttemptUUID`), or a row under its message's tag
   *  (`inboxUserUUID`), which names the message alone and no attempt. Undefined for a row of the
   *  session's own, a row held while a Send of its words writes among them (`linkRow`). It says
   *  which message a row shows, and proves no write. */
  messageOf(row: string): string | undefined
  /** Records the row `row` as the Dispatch message `messageId`, linked as `link` says
   *  (`RowLink`), which ends the row's links (`linkRow`). Where `key` names a reservation, its
   *  record takes the row (`AttemptRecord.row`): by its words, or by identity, named by the
   *  attempt. A second record of the same pair adds nothing, unless it ties a row first linked by
   *  words to the message by identity. */
  delivered(row: string, messageId: string, link: RowLink, key?: string): Promise<void>
  /** A row of the message `messageId` recorded by identity that no record rests on: one the mod
   *  stamped as the message alone, as a card's own row (`observe` in `./user-turn-router`), or an
   *  exact row an earlier release wrote with no attempt. Undefined where none is recorded. Only a
   *  card's decision reads it (`DecideInput.cardRow`). */
  unkeyedRowOf(messageId: string): string | undefined
  /** How the rows recorded as delivered (`delivered`) tie to the message `messageId`: "identity"
   *  where one is the message by identity, so the message reached Claude Code, as the person's
   *  turn or as its card: a row of the message's family, which the Legion bridge writes a line of
   *  the message under (`inboxLineUUID` in `./legion-inbox`), the row the bridge handed an
   *  attempt's line of the message over again under (`saveRowUuid`), or a row its writer tied to
   *  the message by identity (`exact`); "words" where each is linked by its words alone, as a
   *  release before write receipts linked each of its rows, or where none is recorded and a row
   *  is held for an attempt of the message (`linkRow`), so it may be another input that said the
   *  same and whether the message reached Claude Code cannot be told; undefined where neither is.
   *  The bounded history (`DELIVERED_ROWS_MAX`) keeps the newest rows alone. */
  deliveredRowLink(messageId: string): RowLink | undefined
  /** Links the row `row`, which a router holds while Sends of its words write, in a terminal
   *  session or a pane whose released bridge names lines by their message, and which may be any
   *  of theirs, to the attempt `key` of one of those Sends, by its words: in memory at once, then
   *  on disk in the attempt's record (`attempts`), so a restart before the hold ends finds the
   *  link there, or in `held_links` where an older file holds no `attempts`
   *  (`deliveredRowLink`). A link is no row of the message (`messageOf`) and no take, and it
   *  stands only while its attempt's reservation does. */
  linkRow(row: string, key: string): Promise<void>
  /** Drops the link of the row `row` to the attempt `key` (`linkRow`), and no other. */
  unlinkRow(row: string, key: string): Promise<void>
  /** Drops every link of the row `row` (`linkRow`), as where its hold ended with the row going to
   *  no Send. */
  endRowLinks(row: string): Promise<void>
  /** Resolves once every write queued so far has settled, landed or failed. It returns the same
   *  promise until a new write is queued, which a router's `idle` reads to tell that nothing was
   *  queued meanwhile (`routerWrites`, `./user-turn-router`). A save of a Stop's records that
   *  failed waits off the queue before it goes again (`withdraw`), so this can resolve while
   *  those records are not on disk. */
  idle(): Promise<void>
  /** The reason a Stop gave when it withdrew the write of the attempt `key` names: the bridge's
   *  words, or "" where the Stop held the write back before the host was asked. Undefined for an
   *  attempt no Stop withdrew. */
  withdrawal(key: string): string | undefined
  /** Whether the restore read the withdrawal of the attempt `key` names back from the file: a
   *  process before this one recorded it, so whether a stopped answer of that process names it,
   *  and whether that answer reached Dispatch, this process knows only from when its answer is
   *  owed (`stopAnswerDue`) and from Dispatch's outcome of the attempt. A withdrawal made again
   *  here stays one the restore read. False for an attempt no Stop withdrew. */
  withdrawalRestored(key: string): boolean
  /** Every attempt a Stop withdrew that this file still records (`withdrawal`). */
  withdrawnAttempts(): readonly string[]
  /** When the answer of the Stop that withdrew the attempt `key` names is owed
   *  (`UserTurnWithdrawals.stopAnswerDue`, `@legion/pi-shared/accept-user-turn`), while its
   *  reservation is held and not confirmed, or while the session has not handled the attempt at
   *  all: a Stop withdrew its frame before the frame's prepare, so no reservation of it exists
   *  yet and Dispatch holds no answer of it either. A withdrawal of an attempt whose native write
   *  is recorded, before the withdrawal or after it (`recordNativeWrite`), owes its answer apart
   *  from that receipt, until Dispatch is seen holding the answer (`confirmRefusal`): a confirmed
   *  write receipt shows the Send delivered, and says nothing of the Stop. One no answer of its
   *  Stop names (`withdrawalUnnamed`), which the file holds with no time, is owed at once; any
   *  other is timed from when it was recorded, on `now`'s clock, by this process or by one
   *  before a restart, so a restart inside the window of a Stop's answer still waits it out. A
   *  bridge withdrawal named by this server's Stop follows the same answer window. */
  stopAnswerDue(key: string): StopAnswerDue | undefined
  /** The clock this state times its withdrawals by, in milliseconds. */
  now(): number
  /** Records that a Stop withdrew the write of the attempt `key` names, for `withdrawal`, and
   *  resolves once a save holding it lands. It rides the save of the Stop's records, which the
   *  Stop's marks and covers (`stopLeftUnknown`, `stopCovered`) made before that save starts
   *  share. A save that fails leaves every record it carried in memory, where each frame reads
   *  it, and goes on the write queue again until one lands, so this never rejects: the Stop
   *  answers only once its records are on disk, and no frame writes a Send it withdrew meanwhile.
   *  A new withdrawal of an attempt whose receipt is written or confirmed owes its answer apart
   *  from that receipt (`stopAnswerDue`). A withdrawal made again, also one the restore read
   *  back, keeps its Stop's word that no answer names it (`withdrawalUnnamed`), whether it owes
   *  its answer apart from the receipt, and the time it was first given, or none where it had
   *  none, so re-recording it cannot extend the window of its Stop's answer (`stopAnswerDue`).
   *  Only a new withdrawal is timed from now. */
  withdraw(key: string, reason: string): Promise<void>
  /** Records that no answer of the Stop that withdrew the attempt `key` names it, so Dispatch
   *  never records that answer for it: the withdrawal's answer is owed at once
   *  (`stopAnswerDue`). The file then gives the withdrawal no time, so a restart reads it owed at
   *  once too; that write runs behind the state's other writes, the marks made before it starts
   *  share it, and one that fails leaves the time, after which a restart reads it owed once its
   *  window has passed. An attempt no Stop withdrew is left as it is. */
  withdrawalUnnamed(key: string): void
  /** Saves the record of the reservation `key` names as `given-up`, owed the give-up error reply
   *  that names the lasting drop `drop`, before that reply posts: a write that fails rejects, so
   *  the caller posts nothing. A session that keeps records then puts the record back; one that
   *  keeps no record states saves the reply beside the receipt (`given_up`) and keeps it in memory
   *  for the next write. */
  oweGivenUpReply(key: string, drop: InboxDrop): Promise<void>
  /** The lasting drop the owed give-up error reply of the attempt `key` names
   *  (`oweGivenUpReply`), while its reservation is reserved and not counted written; undefined
   *  once any answer settles it, a written receipt, a reply or that error reply. */
  givenUpReply(key: string): InboxDrop | undefined
  /** Records that the error reply `reply` of the attempt `key` names is owed where this session
   *  kept the attempt as its card and holds no reservation of it: the read of Dispatch's thread
   *  before the post, or the post, failed. In memory at once, then on disk (`card_replies`); a
   *  write that fails rejects, and the next write saves it. */
  oweCardReply(key: string, reply: CardReply): Promise<void>
  /** The attempts whose card's error reply is owed (`oweCardReply`). */
  owedCardReplies(): readonly string[]
  /** The owed error reply of the card of the attempt `key` names (`oweCardReply`); undefined
   *  once Dispatch is recorded holding the attempt's outcome (`confirmRefusal`), or the reply is
   *  forgone (`forgoCardReply`). */
  cardReply(key: string): CardReply | undefined
  /** Drops the owed error reply of the card of the attempt `key` names, which is not to be
   *  posted. In memory at once, then on disk; a write that fails rejects, and the next write
   *  saves it. */
  forgoCardReply(key: string): Promise<void>
  /** The row id the Legion bridge handed the line of the attempt `key` names over again under
   *  (`saveRowUuid`), or undefined. */
  rowUuid(key: string): string | undefined
  /** The attempt whose line the Legion bridge handed over again under the row id `row`
   *  (`saveRowUuid`), or undefined. */
  rowUuidAttempt(row: string): string | undefined
  /** Records that the Legion bridge handed the line of the attempt `key` names over again under
   *  the row id `row`, not the line's own (`InboxReceiptsHost.saveRow`): Claude Code's row of the
   *  Send is under it. A read of the transcript then counts a restored reservation written by that
   *  row as by its own (`readNativeWrites`), a sync of the Send's row reads for it
   *  (`NativeRowSync`), and `messageOf` names the attempt's message for it. In memory at once,
   *  then on disk (`row_uuids`); a write that fails rejects, and the next write saves it. */
  saveRowUuid(key: string, row: string): Promise<void>
}

/** An error reply a session that keeps records posts on an attempt, as its record saves it once
 *  posted (`RecordTurnState.answerPosted`). */
export type PostedAnswer =
  | { readonly state: "cannot-tell"; readonly cause: CannotTellCause }
  | { readonly state: "refused" }
  | { readonly state: "given-up"; readonly drop: InboxDrop }

/** The state of a session that keeps one record per attempt (`./attempt-record`): every session
 *  but one whose Legion bridge takes receipts. */
export interface RecordTurnState extends TurnState {
  readonly kind: "record"
  /** The record of the attempt `key` (`./attempt-record`), undefined where it holds none. */
  record(key: string): AttemptRecord | undefined
  /** What `decide` reads of the attempt `key` from this state: its record, and the evidence this
   *  process holds of it beside the record in memory (`DecideInput`). */
  attemptFacts(key: string): AttemptFacts
  /** Whether a sync of the row of attempt `key` runs in this process (`recordNativeWrite`). */
  rowSyncing(key: string): boolean
  /** Whether `handOver` saves the record of attempt `key` `handed`, moved from reserved, and that
   *  save has not settled: the Send goes over only once it lands, so no host has it yet, from this
   *  process or an earlier one (`Live.handing`). */
  handing(key: string): boolean
  /** The Stop's unknown marks of terminal Sends the restore read still owed, each with the digest
   *  of its Send's words (`AttemptRecord.wordsDigest`) and its person's wait start, whose wait for
   *  a row of those words a restart takes up again. Empty where the file cannot say which other
   *  Sends of those words were in flight: another record still awaits an answer whose words the
   *  file does not keep (a handed or prompt-taken Send, or a mark with no digest). A mark a row
   *  held before the restart is linked to is left out with every mark of its words. */
  restoredWordWaits(): readonly {
    readonly key: string
    readonly words: string
    readonly since: number
  }[]
  /** The attempt whose record is `cannot-tell` resting on its own row `row`
   *  (`supersedesCannotTell`), which a sync that finds `row` durable moves to `written`. */
  cannotTellRow(row: string): string | undefined
  /** The attempts whose posted cannot-tell answer rests on their own row (`supersedesCannotTell`)
   *  that no failed fsync may have dropped, which a sync that finds that row durable moves to
   *  `written`. It lists one whose last sync found the row missing too: the router keeps that
   *  evidence, and leaves such an attempt out of a recovery pass until a read finds its row
   *  (`rowLanded`). */
  supersedable(): readonly string[]
  /** Whether Claude Code's transcript now holds a row a sync of the write of attempt `key` reads
   *  (`syncRows`), read once with no wait and no fsync; false where this process syncs no rows. A
   *  read that fails rejects. */
  rowLanded(key: string): Promise<boolean>
  /** Reads the transcript once, with no wait, for each Send saved written while its receipt waited
   *  for the bridge's take that no read has counted (`take_pending`), while no receipt of it is
   *  recorded and it still rests on its own row unanswered, or a Stop's withdrawal of it owes its
   *  answer apart from the receipt (`withdrawn_after_write`), and counts the write of each whose
   *  row it finds, as the restore's read counts it. Nothing is read where this process syncs no
   *  rows. A read that fails rejects, and the next call reads again. */
  readTakesPending(): Promise<void>
  /** Notes that this process recorded the take of the attempt `key` names, from its host's answer
   *  that took the Send or with the Send's own row once saved (`takesKept`): a sync or a count
   *  that proves its write keeps no second. */
  takeAnswered(key: string): void
  /** Saves the record of the reserved attempt `key` as `handed`, with the person's wait start
   *  `since` where the caller has it and the record keeps none yet (`AttemptRecord.since`): a Send
   *  offered again after a refusal keeps its bound from its first wait start. With it the digest of
   *  its Send's words `words` where only they tie a row to it (`AttemptRecord.wordsDigest`), the
   *  Envoy event id `eventId` of the frame that hands it over where the frame carries one
   *  (`AttemptRecord.eventId`), and its write open (`AttemptRecord.wrote`), before its hand-over. A
   *  save that fails rejects and leaves the record reserved. */
  handOver(key: string, since?: number, words?: string, eventId?: string): Promise<void>
  /** Saves the record of the handed attempt `key` as reserved again, its links dropped and its open
   *  write refused, keeping the person's wait start: its write was refused and wrote nothing, so no
   *  host holds it. */
  unhand(key: string): Promise<void>
  /** Saves that a write of the handed attempt `key` may have written though its host answered
   *  (`AttemptRecord.wrote` `failed`): the mod's failure after which it may have written, or a
   *  refusal of a later offer after one that may have written. The record stays handed. Kept in
   *  memory where the save fails, and any later save carries it. */
  writeFailed(key: string): Promise<void>
  /** Saves that the write of the handed attempt `key` ended with no answer of its host
   *  (`AttemptRecord.wrote` `unknown`), unless a write already answered with a failure: the record
   *  stays handed. Kept in memory where the save fails, and any later save carries it. */
  writeUnanswered(key: string): Promise<void>
  /** Saves that the host refused the write of the handed attempt `key` having written nothing,
   *  after no earlier write that may have written (`AttemptRecord.wrote` `refused`), with the
   *  lasting drop `drop` the refusal names, where it names one: the record stays handed until the
   *  refusal settles. A restart before then finds that refusal (`restore`). Kept in memory where
   *  the save fails, and any later save carries it. */
  writeRefused(key: string, drop?: InboxDrop): Promise<void>
  /** Keeps with the handed attempt `key`'s record whether the mod's write-once record of the Send
   *  saved (`AttemptRecord.modRecord`), as the mod's answer to its write said. In memory: the save
   *  that answer brings, of its row or its prompt mark, carries it. */
  modRecorded(key: string, modRecord: ModRecordState): void
  /** Saves that the host answered the write of the attempt `key` taken, with the report `report`
   *  its taken status carries (`AttemptRecord.taken`), before the frame's acknowledgement: a handed
   *  record moves to `prompt-taken`, since no row names the Send yet, and a cannot-tell answer
   *  already posted keeps its state and owes the status beside it. A save that fails rejects and
   *  keeps it in memory, which any later save carries. */
  takenByHost(key: string, report: InboxTakenReport): Promise<void>
  /** Saves that the taken status the attempt `key` owed is posted (`AttemptRecord.taken`). */
  takenStatusPosted(key: string): Promise<void>
  /** Notes that the handoff record of the attempt `key` at Dispatch is owed a clear: its host
   *  refused its write having written nothing, after no write that may have written, and the clear
   *  did not land. Kept in memory until the next save, which the refusal's own save is. */
  oweHandoffClear(key: string): void
  /** The attempts whose handoff record is owed a clear (`oweHandoffClear`), oldest first. */
  owedHandoffClears(): readonly string[]
  /** Ends the clear the attempt `key` owes (`oweHandoffClear`): Dispatch has it. Resolves once
   *  saved. */
  handoffCleared(key: string): Promise<void>
  /** Saves the record of the handed attempt `key` as `prompt-taken`, before its frame's
   *  acknowledgement: the mod took the Send as a prompt. A save that fails rejects and keeps the
   *  state in memory, which a redelivered frame saves again; a record already `prompt-taken` is
   *  saved again. */
  promptTaken(key: string): Promise<void>
  /** Saves the record of the attempt `key` as `cannot-tell`, owed for `cause`, before its reply
   *  posts, keeping the links of held rows, which an earlier release reads (`held_links`), until
   *  the reply is posted. A save that fails rejects and puts the record back. An answered record
   *  is left as it is. Cause `missing` also drops the attempt's write counted on other evidence
   *  (`nativeWritten`), also where the save fails: a sync that found the attempt's own row missing
   *  from the transcript outweighs the read, the live row or the take that counted it. */
  oweCannotTell(key: string, cause: CannotTellCause): Promise<void>
  /** Saves the record of the attempt `key` as `refused`, owed, before its refusal posts. */
  oweRefusal(key: string): Promise<void>
  /** Saves the record of the attempt `key`, whose Stop's unknown mark already posted its
   *  cannot-tell reply, as `refused`, owed, before the reply that says the Legion bridge withdrew
   *  it posts: a later Stop's bridge removed its line untaken. Any other record is left as it is. */
  oweWithdrawnLate(key: string): Promise<void>
  /** The attempts of the Dispatch message `messageId` this state holds a record of. */
  attemptsOf(messageId: string): readonly string[]
  /** Saves that the error reply `posted` answered the attempt `key`, once it posted, from the
   *  record standing then: an owed answer of that state is posted, on its row and cause; a record
   *  the sync of its own row moved to `written` or `confirmed`, or a Stop withdrew, stays as it
   *  is; any other, as one that a row of its own landing during the post moved off the owed answer
   *  (`restOnOwnRow`), becomes the posted answer on its row. An attempt with no record stays as it
   *  is. A save that fails rejects and puts the record back. */
  answerPosted(key: string, posted: PostedAnswer): Promise<void>
}

/** The state of a session whose Legion bridge takes receipts (`INBOX_RECEIPTS_VARIABLE`,
 *  `./legion-inbox`): each reservation's receipt, beside the bridge's own journal. */
export interface ReceiptTurnState extends TurnState {
  readonly kind: "receipt"
  /** What `decide` reads of the attempt `key` for a frame of it: what this state keeps beside its
   *  receipt (`ReceiptFacts`). */
  receiptFacts(key: string): ReceiptFacts
  /** The watched Sends answered `transcript_unread`, as last saved (`late_writes`). */
  lateWrites(): readonly LateWrite[]
  /** Whether a read of Claude Code's transcript, the restore's or a later one (`readNativeWrites`),
   *  found the row `uuid`, or the row the bridge handed that line over again under (`rowUuid`), of
   *  a watched Send whose row had not come when it was saved. */
  lateRowRead(uuid: string): boolean
  /** Saves `watches` as those, behind the state's other writes. */
  saveLateWrites(watches: readonly LateWrite[]): Promise<void>
  /** Whether the reservation `key` names is still reserved and its native evidence is only
   *  message-scoped: a row Claude Code's transcript holds, read at the restore or appended live,
   *  under its message's tag (`inboxUserUUID`) and no row of its own attempt
   *  (`inboxAttemptUUID`), a bridge's answer under that tag alone (`legacyAnswer`), or a Stop that
   *  left it unknown beside another attempt (`stopLeftUnknown`). No read of the transcript
   *  settles it but one that finds its own row: it is this attempt's write only where Dispatch's
   *  thread of the message holds this one attempt and a row or answer under the message's tag was
   *  seen (`acceptLegacyRow`). A Stop's mark alone proves no write, whatever the thread holds, so
   *  recovery's error is the only answer of such an attempt. */
  legacyUnknown(key: string): boolean
  /** Records the attempt `key` as handled, as `handle` does, for a Legion bridge that takes
   *  receipts (`INBOX_RECEIPTS_VARIABLE`, `./legion-inbox`): the receipt of its native write waits
   *  for the bridge's durable take of its line (`takePending`). */
  handleAwaitingTake(key: string, late?: LateAcceptReason): Promise<void>
  /** Leaves the fsync of every Send's transcript row to the Legion bridge, whose take a receipt
   *  waits for (`handleAwaitingTake`): such a bridge reports a take only once it has synced the
   *  row, and a second syncer could see a success where the writeback error went to the other's
   *  handle (`NativeRowSync`). The router calls it where the bridge takes receipts, before any
   *  reservation of its own, and two things saved by a run beside no such bridge are then kept:
   *  every reservation restored still reserved or written waits for the bridge's take too
   *  (`takePending`), and a write whose row a saved failure holds stays unknown (`rowUnsynced`),
   *  since the bridge's own handle cannot see the error that run's handle saw. */
  leaveRowSyncToBridge(): void
  /** Holds the write of the reservation `key` names unknown in memory, one recorded already
   *  among them, where the Legion bridge's `transcript_unread` receipts line says that no sync has
   *  covered its row (`InboxReceiptsHost.unread`): recovery answers it with the cannot-tell reply
   *  (`writeUnknown`), and no row or take of it counts it written in this process. It resolves
   *  once the reservation is saved reserved. */
  rowUnsyncedAtBridge(key: string): Promise<void>
  /** Whether the receipt of the native write of the reservation `key` names waits for the Legion
   *  bridge's durable take of its line (`handleAwaitingTake`, `leaveRowSyncToBridge`), which no
   *  answer `taken` and no `settled` line has reported yet (`confirmTake`). A refusal or
   *  withdrawal of the line leaves it waiting. A reservation no such handling made, beside no
   *  such bridge, waits for none. */
  takePending(key: string): boolean
  /** Records the Legion bridge's durable take of the line of the reservation `key` names: its
   *  answer `taken`, or the `settled` line of its hold. The saved `take_confirmed` keeps a restart
   *  from waiting for a second settled line before posting its write-receipt retry. A write that
   *  fails rejects and leaves the take in memory for the next save. */
  confirmTake(key: string): Promise<void>
  /** Saves the cannot-tell reply posted on the reservation `key` names, of a Send a Stop left
   *  unknown, as `confirmReceipt` does, and in the same write keeps that reply one the Send's own
   *  row can still supersede (`cannot_tell_own_row`), as a session that keeps records keeps such
   *  an answer resting on that row: its row under its attempt's own id, or under the id the
   *  bridge handed its line over again under, live or found by a later read (`cannotTellRow`,
   *  `supersedable`), or the bridge's settled line of that line, shows the Send written, and the
   *  write then recorded (`recordNativeWrite`) waits for the bridge's take as a reserved one's
   *  does. A write that fails rejects and leaves the reservation as it was. */
  confirmCannotTell(key: string): Promise<void>
  /** The attempt whose posted cannot-tell reply its own row `row` supersedes
   *  (`confirmCannotTell`), but for one whose row a failed fsync may have dropped. */
  cannotTellRow(row: string): string | undefined
  /** The attempts whose posted cannot-tell reply their own row can still supersede
   *  (`confirmCannotTell`), but for one whose row a failed fsync may have dropped. */
  supersedable(): readonly string[]
  /** Whether Claude Code's transcript now holds the attempt `key`'s own row (`cannotTellRow`),
   *  read once with no wait and no fsync; false where this process reads no transcript. A read
   *  that fails rejects. */
  rowLanded(key: string): Promise<boolean>
  /** Takes the message-scoped evidence of the reservation `key` names (`legacyUnknown`) as its
   *  own write, in memory (`nativeWritten`), and answers whether it took it: Dispatch's thread of
   *  the message holds this one attempt, so the row can be no other attempt's. A restored
   *  reservation it takes, or one whose line a guarded bridge held back, is one
   *  `newWrittenEvidence` names. A guarded bridge's hold of its line (`legacyConflict`) with no
   *  such row or answer beside it is no write, and is left as it is; so is a Stop's mark
   *  (`stopLeftUnknown`) where no row or answer under the message's tag was seen, since the
   *  thread then proves nothing of the attempt's write. */
  acceptLegacyRow(key: string): boolean
  /** Takes a bridge's answer that names the reserved attempt `key` names by its message's tag
   *  alone as message-scoped evidence (`legacyUnknown`), in memory: its answer `taken` to a line
   *  that carried that tag (`InboxRows` `message`), which the bridge matches against every row
   *  and line of the message, another attempt's included. A later read that finds its own row
   *  counts it written, and one that finds none leaves it unknown. A withdrawn attempt, and one
   *  already counted written, is left as it is. */
  legacyAnswer(key: string): void
  /** Undoes the native write of the attempt `key` that `settleNativeWrite` recorded in memory
   *  where its row sync then found the row missing from the transcript (`TranscriptRowMissingError`,
   *  `./claude-transcript`): no save held it, so the reservation stands unwritten again. */
  unrecordNativeWrite(key: string): void
  /** A row recorded as the attempt `key`'s own by identity (`delivered`): a row the Legion bridge
   *  wrote under that attempt's own id (`inboxAttemptUUID`) or under the id it handed the attempt's
   *  line over again under (`saveRowUuid`), or a row its writer tied to that attempt. A row under
   *  the message's tag alone, or of another attempt of the message, is none, so it decides
   *  nothing for this attempt. Undefined where none is recorded. */
  identityRowOf(key: string): string | undefined
  /** The links the restore read from the file that still stand (`linkRow`), as
   *  `[attempt key, row id]`: the links of rows a process before this one held. */
  restoredRowLinks(): readonly (readonly [key: string, row: string])[]
  /** Whether a row is held linked to the attempt `key` names (`linkRow`) while its reservation
   *  stands. */
  rowHeldFor(key: string): boolean
  /** Whether the bridge may still hold the line of the reservation `key` names, still reserved,
   *  which only its own answer that it removed the line untaken withdraws: a restored plain
   *  reservation (`restoredNativeCandidates`), since the bridge journals its lines across a
   *  restart, or one whose line this process wrote on a connection that ended before the bridge
   *  answered (`lineUnanswered`). */
  bridgeMayHold(key: string): boolean
  /** Records that this process wrote the line of the reservation `key` names, whose person's wait
   *  began at `since`, on a connection that ended before the bridge answered it
   *  (`InboxUnansweredError`): the bridge read the line and keeps it, so it may still hand it to
   *  Claude Code (`bridgeMayHold`). */
  lineUnanswered(key: string, since: number): void
  /** Saves the person's wait start `since` of the reserved attempt `key` before its hand-over, so a
   *  restarted process still has it while the reservation stays reserved (`handedSince`), as a
   *  session that keeps records saves it in the handed record (`RecordTurnState.handOver`). The
   *  latest hand-over's start stands, since the bridge counts a line's wait from the start that
   *  line carries. A save that fails rejects and leaves the start as it was. */
  handOver(key: string, since: number): Promise<void>
  /** The person's wait start of the reserved attempt `key` names, as its latest hand-over by this
   *  process or one before it saved it (`handOver`); undefined where none did, or once the
   *  reservation is no longer reserved. */
  handedSince(key: string): number | undefined
  /** The wait start of the reservation `key` names where a Stop left it unknown from a handed Send
   *  (`stopCovered`), from which its cannot-tell reply waits for its bound
   *  (`UNKNOWN_SEND_BOUND_MS`); undefined where it has none, as for a mark an older file saved. */
  unknownSince(key: string): number | undefined
  /** The held deliveries a receipts connection waits on, as last saved (`inbox_holds`). */
  inboxHolds(): readonly InboxHold[]
  /** The lines among them the bridge held unanswered, with since when, as last saved
   *  (`inbox_held`). */
  inboxHeld(): InboxHeldLines | undefined
  /** Saves `holds` as those, and `held` as the lines among them the bridge holds unanswered,
   *  behind the state's other writes. */
  saveInboxHolds(holds: readonly InboxHold[], held: InboxHeldLines | undefined): Promise<void>
}

/** A session's turn state, of the kind its Legion bridge asks for (`userTurnState`). */
export type UserTurnState = RecordTurnState | ReceiptTurnState

/** Restored plain reservations whose native write still needs evidence. Commands have their
 *  own saved outcome, and withdrawals must finish their Stop answer, not a write receipt. An
 *  attempt above `ATTEMPT_MAX`, which only a forged frame names, has no row id of its own
 *  (`inboxAttemptUUID` refuses it), so no transcript holds evidence of its write: it is left to
 *  recovery as a reservation with no native evidence. */
export function restoredNativeCandidates(
  restored: UserTurnStateFile,
): readonly { readonly key: string; readonly messageId: string; readonly attempt: number }[] {
  const commands = new Set(restored.commands.map(([key]) => key))
  const withdrawn = new Set(restored.withdrawn?.map(([key]) => key))
  const candidates: { key: string; messageId: string; attempt: number }[] = []
  for (const [key, status] of restored.receipt_states ?? []) {
    if (status !== "reserved" || commands.has(key) || withdrawn.has(key)) continue
    const parsed = parseAttemptKey(key)
    if (parsed !== undefined && parsed.attempt <= ATTEMPT_MAX) candidates.push({ key, ...parsed })
  }
  return candidates
}

/** The restored plain reservations, as `restoredNativeCandidates` reads them from the receipt
 *  states, of a file that holds `records`: each unanswered, withdrawn by no Stop, and no command's
 *  (`commands`). */
function recordedNativeCandidates(
  records: ReadonlyMap<string, AttemptRecord>,
  commands: ReadonlyMap<string, unknown>,
): readonly { readonly key: string; readonly messageId: string; readonly attempt: number }[] {
  return [...records].flatMap(([key, record]) => {
    if (savedLifecycle(record) !== "reserved" || record.withdrawal !== undefined) return []
    if (record.state === "withdrawn" || commands.has(key)) return []
    const parsed = parseAttemptKey(key)
    return parsed !== undefined && parsed.attempt <= ATTEMPT_MAX ? [{ key, ...parsed }] : []
  })
}

/** Whether `restored` holds a watched Send answered `transcript_unread` whose own row has not come
 *  (`late_writes`): the restore of a session whose bridge takes receipts reads Claude Code's
 *  transcript for it as for a restored plain reservation, since a row written while no process of
 *  this plugin watched is reported by no live event. */
export function lateRowsUnread(restored: UserTurnStateFile): boolean {
  return restored.late_writes?.some(({ row }) => !row) === true
}

/** Whether a record's attempt is answered: its receipt posted, or its cannot-tell, refusal or
 *  give-up reply, or, for one a Stop withdrew, the receipt of a write recorded with it. A
 *  cannot-tell answer stays provisional (`supersedesCannotTell`). */
function answered(record: AttemptRecord): boolean {
  switch (record.state) {
    case "confirmed":
      return true
    case "withdrawn":
      return record.receipt === "confirmed"
    case "cannot-tell":
      return record.posted === true
    case "refused":
    case "given-up":
      return record.posted === true
    default:
      return false
  }
}

/** The receipt a record stands for in `receipt_states`, which an earlier release reads. */
function savedLifecycle(record: AttemptRecord): ReceiptLifecycle {
  if (record.state === "withdrawn") return record.receipt ?? "reserved"
  if (record.state === "written") return "written"
  return answered(record) ? "confirmed" : "reserved"
}

/** Whether a session whose Legion bridge takes receipts, restoring `record` from the receipt
 *  states, must hold its attempt's write unknown (`unknown_writes`) rather than hand the Send over:
 *  the Send may have reached Claude Code, and that bridge's journal holds no line of it, since a
 *  bridge before it had the Send, one that writes rows under ids of its own where it is a released
 *  bridge. Only an attempt's own row, which that session reads from the transcript, still proves
 *  its write. An owed cannot-tell answer of cause `unsynced` goes to `sync_failed` instead. */
function unknownBesideReceipts(record: AttemptRecord): boolean {
  switch (record.state) {
    case "handed":
    case "prompt-taken":
    case "row-by-words":
    case "row-by-identity":
      return true
    case "cannot-tell":
      return record.posted !== true && record.cause !== "unsynced"
    default:
      return false
  }
}

function withoutLinks(record: AttemptRecord): AttemptRecord {
  const { links: _, ...rest } = record
  return rest
}

/** A record with no lasting drop a refusal of its write named (`RecordTurnState.writeRefused`). */
function withoutRefusedDrop(record: AttemptRecord): AttemptRecord {
  if (record.state === "given-up") return record
  const { drop: _, ...rest } = record
  return rest
}

/** The row a record rests on, and how it names its attempt. */
function rowOf(record: {
  readonly row?: string | undefined
  readonly named?: RowNaming | undefined
}): Pick<AttemptRecord, "row" | "named"> {
  return {
    ...(record.row === undefined ? {} : { row: record.row }),
    ...(record.named === undefined ? {} : { named: record.named }),
  }
}

/** The record of an attempt a Stop withdrew (`withdrawal`), with the receipt of its write where
 *  one is recorded, before the withdrawal or after it (`receipt`). Its Stop's reply is owed until
 *  Dispatch holds the attempt's outcome, which a receipt shows, unless the withdrawal owes its
 *  answer apart from that receipt (`afterWrite`). Links of held rows go: no Send of it writes. */
function withdrawnRecord(
  record: AttemptRecord,
  withdrawal: Withdrawal,
  receipt: "written" | "confirmed" | undefined = receiptOf(record),
): AttemptRecord {
  return {
    state: "withdrawn",
    ...rowOf(record),
    withdrawal,
    ...(receipt === undefined ? {} : { receipt }),
    posted: withdrawal.afterWrite !== true && receipt !== undefined,
  }
}

/** The receipt of a write the record holds, where one is recorded. */
function receiptOf(record: AttemptRecord): "written" | "confirmed" | undefined {
  if (record.state === "withdrawn") return record.receipt
  const lifecycle = savedLifecycle(record)
  return lifecycle === "reserved" ? undefined : lifecycle
}

/** The record of an attempt once Dispatch holds its outcome, which its receipt, or an answer it
 *  holds of a Stop, a command or a card, gives (`confirm`): a withdrawn record's receipt is
 *  confirmed, and any other record is confirmed on its row. */
function settledRecord(standing: AttemptRecord | undefined): AttemptRecord {
  if (standing === undefined) return { state: "confirmed" }
  if (standing.state === "withdrawn" && standing.withdrawal !== undefined) {
    return withdrawnRecord(standing, standing.withdrawal, "confirmed")
  }
  return { state: "confirmed", ...rowOf(standing) }
}

/** The record of an attempt once the error reply `posted` answered it, from the record standing
 *  then (`RecordTurnState.answerPosted`), or undefined for one that stays as it is: written or
 *  confirmed by the sync of its own row. A withdrawn record never reaches it (`transition`). An
 *  owed answer of the posted state is posted, on its row and cause, its links dropped; any other
 *  record becomes the posted answer on its row. */
function postedRecord(standing: AttemptRecord, posted: PostedAnswer): AttemptRecord | undefined {
  if (standing.state === "written" || standing.state === "confirmed") return undefined
  if (standing.state === posted.state) return { ...withoutLinks(standing), posted: true }
  return { ...posted, ...rowOf(standing), posted: true }
}

/** The attempt `key`'s own row id (`inboxAttemptUUID`), where it has one. */
function ownIdOf(key: string): { readonly ownId?: string } {
  const attempt = parseAttemptKey(key)
  return attempt === undefined || attempt.attempt > ATTEMPT_MAX
    ? {}
    : { ownId: inboxAttemptUUID(attempt) }
}

/** Whether a write may still be recorded for a record: before its answer, or a cannot-tell
 *  answer its own row supersedes (`supersedesCannotTell`). */
function writable(record: AttemptRecord): boolean {
  if (record.state === "cannot-tell") {
    return record.row !== undefined && supersedesCannotTell(record, record.row)
  }
  return !answered(record) && record.state !== "refused"
}

/** A record as `attempts` saves it. */
function savedRecord(key: string, record: AttemptRecord): z.infer<typeof AttemptRecordSchema> {
  const { withdrawal } = record
  return {
    key,
    state: record.state,
    ...rowOf(record),
    ...(record.links === undefined || record.links.length === 0
      ? {}
      : { links: [...record.links] }),
    ...(record.posted === undefined ? {} : { posted: record.posted }),
    ...(record.cause === undefined ? {} : { cause: record.cause }),
    ...(withdrawal === undefined
      ? {}
      : {
          withdrawal: {
            reason: withdrawal.reason,
            ...(withdrawal.recordedAt === undefined ? {} : { recorded_at: withdrawal.recordedAt }),
            ...(withdrawal.unnamed === true ? { unnamed: true as const } : {}),
            ...(withdrawal.afterWrite === true ? { after_write: true as const } : {}),
          },
        }),
    ...(record.receipt === undefined ? {} : { receipt: record.receipt }),
    ...(record.drop === undefined ? {} : { drop: record.drop }),
    ...(record.since === undefined ? {} : { since: record.since }),
    ...(record.wrote === undefined ? {} : { wrote: record.wrote }),
    ...(record.modRecord === undefined ? {} : { mod_record: record.modRecord }),
    ...(record.taken === undefined ? {} : { taken: record.taken }),
    ...(record.wordsDigest === undefined ? {} : { words_digest: record.wordsDigest }),
    ...(record.eventId === undefined ? {} : { event_id: record.eventId }),
    ...(record.earlierRelease === true ? {} : { rv: RECORD_RV }),
  }
}

/** A record as `attempts` holds it, with no member left undefined: its withdrawal is one the
 *  restore read back from the file. A cannot-tell answer saved with no cause reads as `missing`, as
 *  one of a cause this release does not know does (`AttemptRecordSchema`). No release saves a
 *  give-up without the lasting drop its reply names, and one read so reads as the cannot-tell
 *  answer, which holds of any Send. A write saved open was cut short by the restart that reads it,
 *  so it may have written unseen, and a record saved under no guarantee this release gives is an
 *  earlier release's. */
function recordOf(saved: z.infer<typeof AttemptRecordSchema>): AttemptRecord {
  const { withdrawal } = saved
  const fields = {
    ...rowOf(saved),
    ...(saved.links === undefined || saved.links.length === 0 ? {} : { links: saved.links }),
    ...(saved.posted === undefined ? {} : { posted: saved.posted }),
    ...(withdrawal === undefined
      ? {}
      : {
          withdrawal: {
            reason: withdrawal.reason,
            ...(withdrawal.recorded_at === undefined ? {} : { recordedAt: withdrawal.recorded_at }),
            ...(withdrawal.unnamed === true ? { unnamed: true as const } : {}),
            restored: true as const,
            ...(withdrawal.after_write === true ? { afterWrite: true as const } : {}),
          },
        }),
    ...(saved.receipt === undefined ? {} : { receipt: saved.receipt }),
    ...(saved.since === undefined ? {} : { since: saved.since }),
    ...(saved.wrote === undefined
      ? {}
      : { wrote: saved.wrote === "open" ? ("unknown" as const) : saved.wrote }),
    ...(saved.mod_record === undefined ? {} : { modRecord: saved.mod_record }),
    ...(saved.taken === undefined ? {} : { taken: saved.taken }),
    ...(saved.words_digest === undefined ? {} : { wordsDigest: saved.words_digest }),
    ...(saved.event_id === undefined ? {} : { eventId: saved.event_id }),
    ...((saved.rv ?? 0) >= RECORD_RV ? {} : { earlierRelease: true as const }),
  }
  if (saved.state === "given-up" && saved.drop !== undefined) {
    return { ...fields, state: "given-up", drop: saved.drop }
  }
  if (saved.state === "cannot-tell" || saved.state === "given-up") {
    return { ...fields, state: "cannot-tell", cause: saved.cause ?? "missing" }
  }
  return {
    ...fields,
    ...(saved.state === "handed" && saved.wrote === "refused" && saved.drop !== undefined
      ? { drop: saved.drop }
      : {}),
    state:
      saved.state === "row-by-identity" && saved.named !== "attempt" ? "row-by-words" : saved.state,
  }
}

/** Whether a record is in a state before its answer: one a withdrawal, an owed answer or a mark
 *  an earlier release saved of the attempt can move to its own state. */
const awaitsAnswer = (record: AttemptRecord): boolean =>
  record.state === "reserved" ||
  record.state === "handed" ||
  record.state === "prompt-taken" ||
  record.state === "row-by-words" ||
  record.state === "row-by-identity"

/** Each reservation's record as `restored` holds it: its `attempts`, where the file holds them,
 *  and nothing of the receipt states, unknown marks and give-ups saved beside them, which are what
 *  a session whose Legion bridge takes receipts reads of those records (`receiptTurnState`). A
 *  file with receipt states and no records holds no row, link or mark this session reads, and a
 *  session that took receipts kept its takes apart:
 *  - a watch whose take came rests its attempt on the row it was taken on, by identity
 *    (`takenWatchRows`): its take syncs the row and posts the receipt once. Every other watch is
 *    dropped, and its attempt is as its receipt state gives it below;
 *  - a reserved attempt may have been handed over, so it is an owed cannot-tell answer (`missing`),
 *    never handed over again, until a read or a live row finds its own row, which it then rests
 *    on (`recordTurnState`'s `restOnOwnRow`);
 *  - a written one whose receipt waited for that bridge's take (`take_pending`) was never synced
 *    by this plugin, so it rests on its own row, which its take syncs before its receipt posts,
 *    and a sync that finds no row answers it cannot-tell (`missing`);
 *  - any other written or confirmed one keeps its state: its row was synced before it was saved
 *    written.
 *  A withdrawal moves into the record where the restore builds the withdrawals
 *  (`recordTurnState`). */
export function restoredRecords(restored: UserTurnStateFile): readonly [string, AttemptRecord][] {
  if (restored.attempts !== undefined) {
    return restored.attempts.map((saved): [string, AttemptRecord] => [saved.key, recordOf(saved)])
  }
  const awaitedTakes = new Set(restored.take_pending ?? [])
  const takenRows = takenWatchRows(restored)
  return (restored.receipt_states ?? []).map(([key, status]): [string, AttemptRecord] => {
    const taken = takenRows.get(key)
    if (taken !== undefined)
      return [key, { state: "row-by-identity", row: taken, named: "attempt" }]
    if (status === "reserved")
      return [key, { state: "cannot-tell", posted: false, cause: "missing" }]
    if (status !== "written" || !awaitedTakes.has(key)) return [key, { state: status }]
    const { ownId } = ownIdOf(key)
    return [
      key,
      ownId === undefined
        ? { state: "cannot-tell", posted: false, cause: "missing" }
        : { state: "row-by-identity", row: ownId, named: "attempt" },
    ]
  })
}

/** Whether a file with receipt states and no records holds the attempt `key` withdrawn by a
 *  Stop's Not run, which no proof of its write turns into a receipt: every withdrawal but one that
 *  owes its answer apart from the receipt (`withdrawn_after_write`), whose receipt the receipt
 *  bridge's session posted once the write was proved. */
function keepsWithdrawal(restored: UserTurnStateFile): (key: string) => boolean {
  const withdrawn = new Set(restored.withdrawn?.map(([key]) => key))
  const owedApart = new Set(restored.withdrawn_after_write ?? [])
  return (key) => withdrawn.has(key) && !owedApart.has(key)
}

/** The row each watch whose take came (`late_writes`) proved written, by attempt key, in a file
 *  with receipt states and no records: the line's own id, the attempt's or the one the bridge
 *  handed it over again under (`row_uuids`), since the bridge's settled line came once a read
 *  found that row and an fsync covered it. A watch on a row of the message's tag or with no take
 *  proves nothing, and an attempt the file holds withdrawn keeps its withdrawal
 *  (`keepsWithdrawal`). */
function takenWatchRows(restored: UserTurnStateFile): ReadonlyMap<string, string> {
  const rehanded = new Map(restored.row_uuids ?? [])
  const keeps = keepsWithdrawal(restored)
  const takenRows = new Map<string, string>()
  for (const { key, uuid, take } of restored.late_writes ?? []) {
    if (!take || keeps(key)) continue
    const again = rehanded.get(key)
    if (uuid === ownIdOf(key).ownId || uuid === again) takenRows.set(key, again ?? uuid)
  }
  return takenRows
}

/** The attempts a file with receipt states and no records saved `written` while their receipt
 *  waited for the bridge's take (`take_pending`), whose native write that session recorded: each
 *  rests on its own row (`restoredRecords`), and where the restore's read of the transcript holds
 *  that row, its write stands whatever Dispatch answers since, as the agent's own reply or a host
 *  failure settles an attempt whose write receipt is still pending. An attempt the file holds
 *  withdrawn keeps its withdrawal (`keepsWithdrawal`). */
function writtenAwaitingTake(restored: UserTurnStateFile): readonly string[] {
  const awaited = new Set(restored.take_pending ?? [])
  const keeps = keepsWithdrawal(restored)
  return (restored.receipt_states ?? []).flatMap(([key, status]) =>
    status === "written" && awaited.has(key) && ownIdOf(key).ownId !== undefined && !keeps(key)
      ? [key]
      : [],
  )
}

/** Whether a file with receipt states and no records holds a Send saved written while its
 *  receipt waited for the bridge's take (`writtenAwaitingTake`): a session that keeps records
 *  counts its write only where the restore's read of Claude Code's transcript holds its own row,
 *  so its restore reads the transcript for it. */
export function restoredTakesPending(restored: UserTurnStateFile): boolean {
  return restored.attempts === undefined && writtenAwaitingTake(restored).length > 0
}

/** An error reply a card of a person's Send is owed (`UserTurnState.oweCardReply`): its
 *  give-up's, by the lasting drop it names (`InboxDrop`), or, named by the reason it carries, the
 *  cannot-tell reply of a card the Legion bridge answered `transcript_unread` or held back
 *  `legacy_unknown`. */
export type CardReply = InboxDrop | "transcript_unread"

const LASTING_DROPS: readonly InboxDrop[] = ["hook", "prompt_check"]
const CARD_REPLIES: readonly CardReply[] = [...LASTING_DROPS, "transcript_unread"]
const LATE_ACCEPT_REASONS: readonly LateAcceptReason[] = ["before_receipts", "behind_bridge_hold"]

/** The `[attempt key, value]` pairs of a saved list (`given_up`, `card_replies`,
 *  `late_accepts`) whose value this plugin knows: one of `known`. */
function savedPairs<T extends string>(
  saved: readonly (readonly [string, string])[] | undefined,
  known: readonly T[],
): [string, T][] {
  return (saved ?? []).flatMap(([key, value]): [string, T][] => {
    const kind = known.find((each) => each === value)
    return kind === undefined ? [] : [[key, kind]]
  })
}

/** The restore's read of Claude Code's transcript that failed: `read` makes it again, for the
 *  session id the record was restored for (`UserTurnState.readNativeWrites`). */
export interface UnreadNativeRows {
  readonly read: () => Promise<ReadonlySet<string>>
}

/** How long a save of a Stop's records that failed waits before it goes on the write queue again
 *  (`stopRecordsSave`): the turn file is local, so a failure is the disk's, and the person's Stop
 *  waits for that save, which a short wait lands soon after the disk takes writes again. */
const STOP_SAVE_RETRY_MS = 250

/** The save of a Stop's records (`UserTurnState.withdraw`) on the write queue `afterWrites`, by
 *  `save`. One run of saves serves every record made while it runs, and resolves once a save that
 *  started after the latest of them lands. A save that fails leaves the records in memory and goes
 *  on the queue again after `STOP_SAVE_RETRY_MS`, as often as it takes, so the run never rejects;
 *  `warn` says once a run that a save failed. The wait between two saves is outside the queue, so
 *  the state's other writes go on meanwhile, and it holds no process open. */
function stopRecordsSave(
  afterWrites: (persist: () => Promise<void>) => Promise<void>,
  save: () => Promise<void>,
  warn: (text: string) => void,
): () => Promise<void> {
  let running: Promise<void> | undefined
  /** Whether a record came since the run's save under way started. */
  let unsaved = false
  const run = async (): Promise<void> => {
    let warned = false
    while (unsaved) {
      try {
        await afterWrites(() => {
          unsaved = false
          return save()
        })
      } catch (error) {
        unsaved = true
        if (!warned) {
          warn(
            `could not save a Stop's records — ${messageFor(error)}; saving them again until a save lands`,
          )
          warned = true
        }
        const waited = Promise.withResolvers<void>()
        setTimeout(waited.resolve, STOP_SAVE_RETRY_MS).unref()
        await waited.promise
      }
    }
    running = undefined
  }
  return () => {
    unsaved = true
    running ??= run()
    return running
  }
}

/** `nativeRows` is what the restore read of Claude Code's transcript for the restored plain
 *  reservations (`restoredNativeCandidates`), the watched Sends whose row has not come
 *  (`lateRowsUnread`) and, where records are kept, the Sends saved written while their receipt
 *  waited for the bridge's take (`restoredTakesPending`): the user row ids it holds, or the read
 *  that failed (`UnreadNativeRows`), or undefined where no read was made, as for a host whose
 *  transcript gives no such evidence. `syncRow` makes a Send's transcript row durable before its
 *  write is saved (`NativeRowSync`). `receiptBridge` says the session's Legion bridge takes
 *  receipts, which the server reads from the router's inbox before it builds the state
 *  (`inbox.receipts`): such a session keeps each reservation's receipt and no records
 *  (`receiptTurnState`); every other session keeps one record per attempt (`recordTurnState`).
 *  `warn` says on stderr that a save of a Stop's records failed (`UserTurnState.withdraw`). */
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now?: () => number,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
  options?: { readonly receiptBridge?: false; readonly warn?: (text: string) => void },
): RecordTurnState
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: (() => number) | undefined,
  nativeRows: ReadonlySet<string> | UnreadNativeRows | undefined,
  syncRow: NativeRowSync | undefined,
  options: { readonly receiptBridge: true; readonly warn?: (text: string) => void },
): ReceiptTurnState
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now?: () => number,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
  options?: { readonly receiptBridge?: boolean; readonly warn?: (text: string) => void },
): UserTurnState
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number = () => Date.now(),
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
  {
    receiptBridge = false,
    warn = () => undefined,
  }: { readonly receiptBridge?: boolean; readonly warn?: (text: string) => void } = {},
): UserTurnState {
  return receiptBridge
    ? receiptTurnState(file, restored, now, warn, nativeRows, syncRow)
    : recordTurnState(file, restored, now, warn, nativeRows, syncRow)
}

function recordTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number,
  warn: (text: string) => void,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
): RecordTurnState {
  const handled = new Set(restored.handled)
  const beforeReceipts = new Set(restored.handled_before_receipts ?? restored.handled)
  const commands = new Map<string, CommandReceipt>(
    restored.commands.map(([key, receipt]) => [
      key,
      receipt === "started" ? "interrupted" : receipt,
    ]),
  )
  const recoveryKeys = new Set(restored.commands.map(([key]) => key))
  /** Each reservation's record (`./attempt-record`), restored from `attempts`, or from a file that
   *  holds receipt states alone (`restoredRecords`). */
  const records = new Map<string, AttemptRecord>(restoredRecords(restored))
  /** The reservation whose record rests on each row id (`AttemptRecord.row`). */
  const recordOfRow = new Map<string, string>()
  for (const [key, record] of records) {
    if (record.row !== undefined) recordOfRow.set(record.row, key)
  }
  /** Each withdrawal no record holds, by its attempt key: of an attempt with no record, or in a
   *  session that keeps no record states. A recorded attempt's withdrawal is its record's
   *  (`withdrawn`), so no attempt holds two. The file holds `[key, reason]` in `withdrawn` and
   *  `[key, time]` in `withdrawn_recorded_at`: a withdrawal it gives no time is one no answer of
   *  its Stop names. Each is one the restore read (`withdrawalRestored`), and one
   *  `withdrawn_after_write` names still owes its answer apart from its receipt. */
  const withdrawals = new Map<string, Withdrawal>()
  /** Every withdrawal's attempt key, its record's or one no record holds, oldest first: the order
   *  the bound drops settled ones in (`pruneWithdrawals`) and the file lists them in. */
  const withdrawalAge = new Set<string>()
  const recordedTimes = new Map(restored.withdrawn_recorded_at ?? [])
  const owedApart = new Set(restored.withdrawn_after_write ?? [])
  for (const [key, reason] of restored.withdrawn ?? []) {
    withdrawalAge.add(key)
    const record = records.get(key)
    if (
      record?.state === "withdrawn" ||
      (restored.attempts !== undefined && record !== undefined)
    ) {
      continue
    }
    const recordedAt = recordedTimes.get(key)
    const withdrawal: Withdrawal = {
      reason,
      ...(recordedAt === undefined ? {} : { recordedAt }),
      restored: true,
      ...(owedApart.has(key) ? { afterWrite: true as const } : {}),
    }
    if (record !== undefined) records.set(key, withdrawnRecord(record, withdrawal))
    else withdrawals.set(key, withdrawal)
  }
  for (const [key, record] of records) {
    if (record.state === "withdrawn") withdrawalAge.add(key)
  }
  /** The withdrawal of the attempt `key`: its record's, or one no record holds. */
  const withdrawalOf = (key: string): Withdrawal | undefined =>
    records.get(key)?.withdrawal ?? withdrawals.get(key)
  /** The writes recorded in memory whose row no sync has made durable yet: the file holds their
   *  records as they were, so no saved "written" outlives a row that never reached the disk. */
  const unsynced = new Set<string>()
  /** The attempts whose record `handOver` saves `handed`, moved from reserved, while that save
   *  runs (`handing`). */
  const handing = new Set<string>()
  /** The records confirmed where the Send had run by the receipt's own test (`nativeWritten`),
   *  withdrawn ones among them (`confirm`). The file keeps each in `take_confirmed` beside the
   *  written ones, so a restart still reads that Send as run (`takeOwed`); a record Dispatch
   *  settled with no proved write is in none. */
  const confirmedWrites = new Set<string>(
    restored.attempts === undefined
      ? []
      : (restored.take_confirmed ?? []).filter((key) => {
          const record = records.get(key)
          return record !== undefined && savedLifecycle(record) === "confirmed"
        }),
  )
  /** Sets the record of `key`. A withdrawal no record held moves into it (`withdrawn`), as where
   *  the attempt's reservation comes after its Stop. Only a record that may still become a
   *  cannot-tell answer a host may still hold, or is one still owed, keeps the person's wait start
   *  and the write history (`AttemptRecord.since`, `wrote`): such an answer waits for the Send's
   *  bound from that start, and whether an earlier write may have written decides what answers it.
   *  A Send resting on its own row ran. Only a handed record and a Stop's owed unknown mark keep the
   *  digest of their Send's words (`AttemptRecord.wordsDigest`): the router counts the one among the
   *  Sends of those words in flight after a restart, and the other waits for a row of them. Only a
   *  handed record keeps the Envoy event id of its write (`AttemptRecord.eventId`), which a frame
   *  that hands it over again must carry. No other state reads them. */
  const setRecord = (key: string, given: AttemptRecord): void => {
    const pending = given.state !== "withdrawn" ? withdrawals.get(key) : undefined
    const moved = pending === undefined ? given : withdrawnRecord(given, pending)
    const keepsBound =
      moved.state === "cannot-tell"
        ? moved.posted !== true
        : awaitsAnswer(moved) && moved.state !== "row-by-identity"
    const { since: _since, wrote: _wrote, modRecord: _modRecord, ...unbound } = moved
    const timed: AttemptRecord =
      keepsBound ||
      (moved.since === undefined && moved.wrote === undefined && moved.modRecord === undefined)
        ? moved
        : unbound
    const { wordsDigest: _words, ...withoutWords } = timed
    const worded: AttemptRecord =
      owedUnknownMark(timed) || timed.state === "handed" || timed.wordsDigest === undefined
        ? timed
        : withoutWords
    const { eventId: _event, ...withoutEvent } = worded
    const evented: AttemptRecord =
      worded.state === "handed" || worded.eventId === undefined ? worded : withoutEvent
    // Only a Send that rests on no row of its own shows its host's take; a written receipt of its
    // row, or any other answer, replaces that status.
    const { taken: _taken, ...untaken } = evented
    const record: AttemptRecord =
      evented.taken === undefined ||
      evented.state === "prompt-taken" ||
      evented.state === "row-by-words" ||
      evented.state === "cannot-tell"
        ? evented
        : untaken
    const previous = records.get(key)?.row
    if (previous !== undefined && previous !== record.row && recordOfRow.get(previous) === key) {
      recordOfRow.delete(previous)
    }
    records.set(key, record)
    if (record.row !== undefined) recordOfRow.set(record.row, key)
    if (record.state === "withdrawn") withdrawals.delete(key)
  }
  /** Drops the record of `key`. A withdrawal it held stays, as one no record holds. */
  const dropRecord = (key: string): void => {
    const record = records.get(key)
    records.delete(key)
    confirmedWrites.delete(key)
    if (record?.row !== undefined && recordOfRow.get(record.row) === key) {
      recordOfRow.delete(record.row)
    }
    if (record?.withdrawal !== undefined) withdrawals.set(key, record.withdrawal)
  }
  /** Gives the attempt `key` the withdrawal `withdrawal`: its record's where it has one, else one
   *  no record holds. */
  const putWithdrawal = (key: string, withdrawal: Withdrawal): void => {
    const record = records.get(key)
    if (record !== undefined) setRecord(key, withdrawnRecord(record, withdrawal))
    else withdrawals.set(key, withdrawal)
  }
  /** The receipt each reservation's record stands for, as `receipt_states` names it: written once
   *  a sync found its row durable, or in memory while that sync runs (`unsynced`); confirmed once
   *  its receipt, or the reply that answers it, is posted; reserved before either. */
  const lifecycleOf = (key: string): ReceiptLifecycle | undefined => {
    const record = records.get(key)
    if (record === undefined) return undefined
    const saved = savedLifecycle(record)
    return saved === "reserved" && unsynced.has(key) ? "written" : saved
  }
  // A restored reservation's own row names its message and attempt (`inboxAttemptUUID`), and is
  // evidence of its write, which stays in memory until Dispatch authorizes that attempt through
  // recovery and is never saved as the attempt's own write.
  const recoverNative = new Set<string>()
  /** Each restored plain reservation's own row id, read from the transcript or appended live
   *  (`nativeRow`). */
  const restoredRows = new Map<string, string>()
  /** The restored plain reservations by their own row id. */
  const restoredByRow = new Map<string, string>()
  const candidates =
    restored.attempts === undefined
      ? restoredNativeCandidates(restored)
      : recordedNativeCandidates(records, commands)
  for (const { key, messageId, attempt } of candidates) {
    const own = inboxAttemptUUID({ messageId, attempt })
    restoredRows.set(key, own)
    restoredByRow.set(own, key)
  }
  /** The Sends saved written while their receipt waited for a bridge's take (`take_pending`) that
   *  a file of receipt states alone restores (`writtenAwaitingTake`). */
  const takesAwaited = new Set(restored.attempts === undefined ? writtenAwaitingTake(restored) : [])
  /** Whether no answer of a bridge in this process is sure to record the take of the attempt `key`
   *  names once its write is proved: a restored plain reservation, one whose line a guarded
   *  bridge held back (`legacyConflicts`), and a restored Send whose receipt waited for a bridge's
   *  take (`takesAwaited`). */
  const takeUnrecorded = (key: string): boolean =>
    restoredRows.has(key) || legacyConflicts.has(key) || takesAwaited.has(key)
  /** The proved writes whose take the router has not been told of (`newWrittenEvidence`). */
  const newlyWritten = new Set<string>()
  /** Each attempt whose take was kept for the router (`takeProved`), or recorded by the router
   *  from its host's answer or its own row (`takeAnswered`), and not dropped since, so a take still
   *  owed is kept once. The drain drops one no longer owed (`newWrittenEvidence`), so a later proof
   *  of its write keeps it again. */
  const takesKept = new Set<string>()
  /** Keeps for the router the take of the attempt `key` names, whose write is proved
   *  (`newWrittenEvidence`), unless it is kept already (`takesKept`). */
  const takeProved = (key: string): void => {
    if (takesKept.has(key)) return
    rememberBounded(takesKept, key, HANDLED_ATTEMPTS_MAX)
    newlyWritten.add(key)
  }
  /** Counts the reservation `key` written by evidence of its own (`recoverNative`). The first
   *  count of one that is still reserved and whose take no answer of a bridge is sure to record
   *  (`takeUnrecorded`) keeps its take for the router (`takeProved`). */
  const countWritten = (key: string): void => {
    if (recoverNative.has(key)) return
    recoverNative.add(key)
    if (lifecycleOf(key) !== "reserved") return
    if (takeUnrecorded(key)) takeProved(key)
  }
  /** The attempts a Stop left unknown in this process (`stopLeftUnknown`): a fact about the
   *  attempt, which outlives its record when the bounded history drops that record, so a
   *  reservation of the key made again stays unknown. A recorded one's record is also the owed
   *  cannot-tell answer, cause `unknown`, which the file saves. */
  const stopUnknown = new Set<string>()
  /** The handed Sends a Stop covered while a write of this process held them (`stopCovered`), each
   *  with its person's wait start, and the digest of the words of each that awaits a row of them,
   *  until that write ends (`uncover`, `coverUnanswered`). A restart reads each whose record is
   *  still handed as left unknown by that Stop. */
  const covered = new Map<string, number>(restored.stop_covered ?? [])
  const coveredWords = new Map<string, string>(restored.stop_covered_words ?? [])
  /** Leaves the reserved attempt `key` unknown in memory, as `stopLeftUnknown` saves it: its record,
   *  before its answer, becomes the owed cannot-tell answer of cause `unknown`, resting on the row
   *  `row` names where it rests on none, and keeping the wait start `since` and the words digest
   *  `words` where it has none. */
  const leaveUnknown = (key: string, row?: string, since?: number, words?: string): void => {
    if (!mayMarkUnknown(key)) return
    stopUnknown.add(key)
    const record = records.get(key)
    if (record === undefined || !awaitsAnswer(record)) return
    setRecord(key, {
      ...record,
      state: "cannot-tell",
      posted: false,
      cause: "unknown",
      ...(row === undefined || record.row !== undefined ? {} : { row, named: "attempt" as const }),
      ...(since === undefined || record.since !== undefined ? {} : { since }),
      ...(words === undefined || record.wordsDigest !== undefined ? {} : { wordsDigest: words }),
    })
  }
  /** The reservations whose line a guarded bridge held back (`legacyConflict`). */
  const legacyConflicts = new Set<string>()
  /** The row id the bridge handed each attempt's line over again under (`saveRowUuid`), and the
   *  attempt of each such row. A saved attempt with no row id of its own (`ATTEMPT_MAX`) is one no
   *  bridge wrote a line of, and is dropped. */
  const rowUuids = new Map<string, string>()
  const rowUuidAttempts = new Map<string, string>()
  for (const [key, row] of restored.row_uuids ?? []) {
    const parsed = parseAttemptKey(key)
    if (parsed === undefined || parsed.attempt > ATTEMPT_MAX) continue
    rowUuids.set(key, row)
    rowUuidAttempts.set(row, key)
  }
  /** Rests the reservation `key` on its own row (`inboxAttemptUUID`) once a read or a live row
   *  finds that row, which is its write (335 and 344), and takes away a Stop's unknown mark of it
   *  (`stopLeftUnknown`). An owed answer that row decides (`ownRowDecides`), the cannot-tell
   *  answer of cause `missing` a file of receipt states alone restored on no row
   *  (`restoredRecords`) or a Stop's unknown mark, becomes the record taken on that row, whose take
   *  syncs the row and posts its receipt. Such an answer posted already, of cause `missing` or a
   *  Stop's unknown mark, rests on the row as it stands, and a sync that finds the row durable
   *  supersedes it (`supersedesCannotTell`). */
  const restOnOwnRow = (key: string): void => {
    stopUnknown.delete(key)
    const record = records.get(key)
    const own = restoredRows.get(key)
    if (own === undefined || record?.state !== "cannot-tell") return
    if (ownRowDecides(record)) {
      setRecord(key, {
        ...(record.links === undefined ? {} : { links: record.links }),
        state: "row-by-identity",
        row: own,
        named: "attempt",
      })
    } else if (
      record.posted === true &&
      (record.cause === "missing" || record.cause === "unknown") &&
      record.row === undefined
    ) {
      setRecord(key, { ...record, row: own, named: "attempt" })
    }
  }
  /** Takes the own row of the restored reservation `key`, which a read of the transcript or a live
   *  append found: that row is its write, whether a Stop withdrew it or not, so the take follows
   *  the proof (`takeOwed`) and the receipt the write's record (`recordWritten`) however the row
   *  was seen. */
  const ownRowFound = (key: string): void => {
    countWritten(key)
    nativeUnknown.delete(key)
    restOnOwnRow(key)
    legacyConflicts.delete(key)
  }
  /** Takes the rows `found`, a read of the transcript, holds of the restored reservations `keys`. */
  const takeRows = (found: ReadonlySet<string>, keys: Iterable<string>): void => {
    for (const key of keys) {
      const own = restoredRows.get(key)
      if (own === undefined) continue
      const rehanded = rowUuids.get(key)
      if (found.has(own) || (rehanded !== undefined && found.has(rehanded))) ownRowFound(key)
    }
  }
  /** The restored plain reservations whose native write is unknown while the restore's failed
   *  read (`readNative`) waits to be made again (`readNativeWrites`). */
  const nativeUnknown = new Set<string>()
  let readNative: (() => Promise<ReadonlySet<string>>) | undefined
  let readingNative: Promise<void> | undefined
  if (nativeRows !== undefined && "read" in nativeRows) {
    readNative = nativeRows.read
    for (const key of restoredRows.keys()) nativeUnknown.add(key)
  } else if (nativeRows !== undefined) {
    takeRows(nativeRows, restoredRows.keys())
  }
  /** The row ids a sync of the write of attempt `key` reads, and no row of another attempt: the
   *  row its record rests on where that row is its own write's (`row-by-identity`,
   *  `row-by-words`, `written`, or a cannot-tell answer the row supersedes), its own id
   *  (`inboxAttemptUUID`), and the row the bridge handed its line over again under
   *  (`saveRowUuid`). A sync reads them as they stand at each step of its wait, so a row the
   *  record comes to rest on meanwhile is read too, as a pane's row tied to its Send by its words
   *  alone, which the Send takes after its write's answer starts the sync. */
  const syncRows = (key: string): ReadonlySet<string> => {
    const record = records.get(key)
    const candidates = new Set<string>()
    const row = record?.row
    if (
      record !== undefined &&
      row !== undefined &&
      (record.state === "row-by-identity" ||
        record.state === "row-by-words" ||
        record.state === "written" ||
        supersedesCannotTell(record, row))
    ) {
      candidates.add(row)
    }
    const own = ownIdOf(key).ownId
    if (own !== undefined) candidates.add(own)
    const rehanded = rowUuids.get(key)
    if (rehanded !== undefined) candidates.add(rehanded)
    return candidates
  }
  // A watch's take is its write's proof, since the bridge's settled line came only once a read
  // found that row and an fsync covered it. A Send saved written while its receipt waited for that
  // bridge's take was never synced by this plugin, so only a read of its own row, or of the row its
  // line was handed over again under, proves it: the restore's, or a recovery pass's
  // (`readTakesPending`). Each one counted posts its receipt once whatever receipt state the file
  // holds, also where Dispatch's recovery answers the attempt settled (`nativeWritten`). Until a
  // read finds its row it rests on that row uncounted, and its take's sync decides it, but for one
  // whose withdrawal owes its answer apart from the receipt, which keeps its withdrawal and gets
  // the Stop's reply where that is owed and Dispatch holds the attempt accepted and not settled,
  // with no sync.
  /** The Sends saved written while their receipt waited for the bridge's take that no read of the
   *  transcript has counted yet (`readTakesPending`). */
  const takesUnread = new Set<string>()
  if (restored.attempts === undefined) {
    for (const key of takenWatchRows(restored).keys()) countWritten(key)
    const read = nativeRows !== undefined && !("read" in nativeRows) ? nativeRows : undefined
    for (const key of takesAwaited) {
      if (read !== undefined && [...syncRows(key)].some((row) => read.has(row))) countWritten(key)
      else takesUnread.add(key)
    }
  }
  const hostQueued = new Set(restored.host_queued ?? [])
  const confirmingNative = new Map<string, Promise<void>>()
  const commandReplies = new Set<string>()
  /** Each delivered row's message, whether its writer tied it to that message by identity where
   *  the row's own id cannot show that (`exact`), and the attempt such a writer named, also of an
   *  attempt that holds no reservation. Which reservation rests on a row, its record says
   *  (`AttemptRecord.row`). */
  const rows = new Map<string, { messageId: string; exact: boolean; attempt?: string }>(
    restored.rows.map(({ row, message_id, exact, attempt }) => [
      row,
      {
        messageId: message_id,
        exact: exact === true,
        ...(exact === true && attempt !== undefined ? { attempt } : {}),
      },
    ]),
  )
  /** The attempt of the message `messageId` that the row `row` is, and how that shows: by the row's
   *  own id, one of the attempt's own (`inboxAttemptUUID`) or the id the bridge handed the attempt's
   *  line over again under (`saveRowUuid`), or by the record that rests on it, where its writer
   *  named that attempt (`AttemptRecord.row`); undefined for a row that names no attempt of the
   *  message. */
  const rowAttempt = (
    row: string,
    messageId: string,
  ): { readonly key: string; readonly byId: boolean } | undefined => {
    const own = attemptOfInboxRow(messageId, row)
    if (own !== undefined) return { key: handledAttemptKey(messageId, own.attempt), byId: true }
    const rehanded = rowUuidAttempts.get(row)
    if (rehanded !== undefined && parseAttemptKey(rehanded)?.messageId === messageId) {
      return { key: rehanded, byId: true }
    }
    const key = recordOfRow.get(row)
    if (key === undefined || records.get(key)?.named !== "attempt") return undefined
    return parseAttemptKey(key)?.messageId === messageId ? { key, byId: false } : undefined
  }
  /** Whether the row id `row` itself ties its row to the message `messageId`: an id of one of its
   *  attempts (`rowAttempt`). Claude Code gives every other row a random id, which ties it to
   *  nothing. */
  const rowNamesMessage = (row: string, messageId: string): boolean =>
    rowAttempt(row, messageId)?.byId === true
  /** Drops the link of the row `row` from the record of `key`, and answers whether it held one. */
  const unlinkFrom = (key: string, row: string): boolean => {
    const record = records.get(key)
    if (record?.links?.includes(row) !== true) return false
    const links = record.links.filter((linked) => linked !== row)
    setRecord(key, links.length === 0 ? withoutLinks(record) : { ...record, links })
    return true
  }
  /** Drops every record's link of the row `row`, and answers whether any held one. */
  const unlinkEverywhere = (row: string): boolean => {
    let unlinked = false
    for (const key of [...records.keys()]) unlinked = unlinkFrom(key, row) || unlinked
    return unlinked
  }
  /** Moves the record of `key` onto the row `row`, which its writer tied to it as `link` says, and
   *  answers whether the record changed. A record before its answer, or a Stop's unknown mark whose
   *  answer is still owed (`owedUnknownMark`), takes the row: by words, or by identity, named by
   *  the attempt. A row by identity replaces one by words; a record already on a row by identity
   *  keeps it. A written or answered record with no row keeps its state and takes the row, which
   *  its tag reads. */
  const takeRow = (key: string, row: string, link: RowLink): boolean => {
    const record = records.get(key)
    const attempt = parseAttemptKey(key)
    if (record === undefined || attempt === undefined) return false
    const ownRow = rowAttempt(row, attempt.messageId)
    // A row that is another attempt's decides nothing for this one.
    if (ownRow !== undefined && ownRow.key !== key) return false
    const named: RowNaming = link === "words" ? "words" : "attempt"
    if (record.row === row && record.named === named) return false
    const before =
      record.state === "reserved" ||
      record.state === "handed" ||
      record.state === "prompt-taken" ||
      owedUnknownMark(record)
    const upgrade = record.state === "row-by-words" && link === "identity"
    if (before || upgrade) {
      if (owedUnknownMark(record)) stopUnknown.delete(key)
      const { posted: _posted, cause: _cause, ...kept } = withoutLinks(record)
      setRecord(key, {
        ...kept,
        state: link === "words" ? "row-by-words" : "row-by-identity",
        row,
        named,
      })
      return true
    }
    if (record.row !== undefined) return false
    setRecord(key, { ...record, row, named })
    return true
  }
  /** A row of the message `messageId` recorded by identity that no record rests on: the row the
   *  mod stamped as the message alone, a card's own row. */
  const unkeyedRowOf = (messageId: string): string | undefined => {
    for (const [row, recorded] of rows) {
      if (recorded.messageId !== messageId || !recorded.exact) continue
      if (recorded.attempt === undefined && !recordOfRow.has(row)) return row
    }
    return undefined
  }
  const cardReplies = new Map<string, CardReply>(savedPairs(restored.card_replies, CARD_REPLIES))
  /** Whether the give-up reply of the attempt `key` is owed: its record is an owed give-up, and no
   *  row of its own counts its write. */
  const owesGivenUp = (key: string): boolean => {
    const record = records.get(key)
    return record?.state === "given-up" && record.posted !== true && !recoverNative.has(key)
  }
  /** Whether the reservation `key` names still stands: reserved, or written and unconfirmed. */
  const standing = (key: string): boolean => records.has(key) && lifecycleOf(key) !== "confirmed"
  /** The reason each reservation's first accept stated for coming late (`lateAccept`), and the
   *  reservations Dispatch answered with their handoff pending (`handoffOwed`). Each entry goes
   *  with its reservation's record (`forgetReservation`); while the record of a reservation that
   *  has ended stays, its entry reads as none, and the file leaves it out. */
  const lateAccepts = new Map<string, LateAcceptReason>(
    savedPairs(restored.late_accepts, LATE_ACCEPT_REASONS),
  )
  const handoffsOwed = new Set(restored.handoff_pending ?? [])
  const handoffClears = new Set(restored.handoff_clears ?? [])
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite
  /** Takes away the withdrawal of `key`, a settled one past the bound, putting back the receipt
   *  its record kept. */
  const removeWithdrawal = (key: string): void => {
    withdrawalAge.delete(key)
    const current = records.get(key)
    if (current?.state !== "withdrawn") {
      withdrawals.delete(key)
      return
    }
    if (current.receipt !== undefined) {
      setRecord(key, { state: current.receipt, ...rowOf(current) })
    } else setRecord(key, { state: "reserved" })
  }
  /** The write the marks of `withdrawalUnnamed` made since the last one started share. */
  let unnamedWrite: Promise<void> | undefined

  /** Bounds apply only to settled history, never to work a restart still has to finish.
   *  `onDrop`, where given, is called with each key dropped, after its deletion. */
  const pruneSettled = <Status>(
    records: Map<string, Status>,
    settled: Status,
    onDrop?: (key: string) => void,
  ): void => {
    for (const [key, status] of records) {
      if (records.size <= HANDLED_ATTEMPTS_MAX) break
      if (status !== settled) continue
      records.delete(key)
      onDrop?.(key)
    }
  }
  const rememberCommand = (key: string, status: CommandReceipt): void => {
    commands.set(key, status)
    pruneSettled(commands, "answered")
  }
  /** The oldest withdrawals past the bound go, each only once the Stop's answer it may owe is
   *  settled: its reservation confirmed, or no reservation of an attempt the session handled. A
   *  frame of a reserved attempt can still come back, a withdrawal of an attempt neither reserved
   *  nor handled is still owed its refusal (`stopAnswerDue`), and a Stop's answer owed apart from
   *  the receipt must still be posted. */
  const pruneWithdrawals = (): void => {
    for (const key of withdrawalAge) {
      if (withdrawalAge.size <= HANDLED_ATTEMPTS_MAX) break
      const withdrawal = withdrawalOf(key)
      if (withdrawal === undefined) {
        withdrawalAge.delete(key)
        continue
      }
      if (withdrawal.afterWrite === true) continue
      const reservation = lifecycleOf(key)
      if (reservation === "confirmed" || (reservation === undefined && handled.has(key))) {
        removeWithdrawal(key)
      }
    }
  }
  /** Drops the withdrawal of `key` once the record that showed its Stop's answer settled leaves
   *  the bounded history: with neither a receipt nor a handled mark, it would read as one of an
   *  attempt never prepared, whose refusal is still owed (`stopAnswerDue`). One that still owes
   *  its answer apart from the receipt (`afterWrite`) stays. */
  const retireSettledWithdrawal = (key: string): void => {
    if (withdrawals.get(key)?.afterWrite === true) return
    withdrawals.delete(key)
    withdrawalAge.delete(key)
  }
  /** Forgets what the reservation of `key` stated beside its record (`lateAccepts`,
   *  `handoffsOwed`) once that record is gone, so a reservation of the key made again states
   *  neither. */
  const forgetReservation = (key: string): void => {
    lateAccepts.delete(key)
    handoffsOwed.delete(key)
  }
  /** Drops the oldest answered records past the bound, and with each the withdrawal of its attempt
   *  it settled (`retireSettledWithdrawal`) and what its reservation stated (`forgetReservation`):
   *  a record still to be answered is never dropped. */
  const pruneReceipts = (): void => {
    for (const [key, record] of records) {
      if (records.size <= HANDLED_ATTEMPTS_MAX) break
      if (!answered(record)) continue
      dropRecord(key)
      retireSettledWithdrawal(key)
      forgetReservation(key)
    }
  }
  /** Forgets an attempt the handled history dropped as one a release before write receipts
   *  handled (`beforeReceipts`), and retires its withdrawal where it holds no reservation
   *  (`retireSettledWithdrawal`): only its handled mark showed that withdrawal settled. */
  const retireDroppedHandled = (dropped: string): void => {
    beforeReceipts.delete(dropped)
    if (!records.has(dropped)) retireSettledWithdrawal(dropped)
  }
  /** Remembers that the session handled `key` (`rememberBounded`), retiring the withdrawal of
   *  each attempt the bounded history drops with no reservation (`retireDroppedHandled`), `key`
   *  itself among them where a restored set already past the bound holds it oldest. */
  const rememberHandled = (key: string): void =>
    rememberBounded(handled, key, HANDLED_ATTEMPTS_MAX, retireDroppedHandled)

  /** Whether the record of `key` is saved with its receipt reserved (`savedLifecycle`), as the
   *  file's `receipt_states` holds it, also while a sync of its write runs in memory. */
  const savedReserved = (key: string): boolean => {
    const record = records.get(key)
    return record !== undefined && savedLifecycle(record) === "reserved"
  }
  /** Each record whose owed cannot-tell answer has the cause `cause`, while its receipt is saved
   *  reserved. */
  const owedCannotTell = (cause: CannotTellCause): string[] =>
    [...records]
      .filter(([, record]) => record.state === "cannot-tell" && record.cause === cause)
      .map(([key]) => key)
      .filter(savedReserved)
  const snapshot = (): string => {
    const allWithdrawals = [...withdrawalAge].flatMap((key): [string, Withdrawal][] => {
      const withdrawal = withdrawalOf(key)
      return withdrawal === undefined ? [] : [[key, withdrawal]]
    })
    // Wherever the file holds a withdrawal it holds the times too, an empty list included, so a
    // withdrawal given no time is one no answer of its Stop names, owed at once after a restart as
    // in this process.
    const recordedAt = allWithdrawals.flatMap(([key, withdrawal]): [string, number][] =>
      withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? []
        : [[key, withdrawal.recordedAt]],
    )
    // What a session whose bridge takes receipts reads of the records, chosen by the receipt each
    // record is saved with, so its restore answers each attempt as the record does.
    const unknownWrites = [
      ...new Set([
        ...[...stopUnknown].filter(savedReserved),
        ...[...records]
          .filter(([key, record]) => unknownBesideReceipts(record) && savedReserved(key))
          .map(([key]) => key),
      ]),
    ]
    const unknownSince = unknownWrites.flatMap((key): [string, number][] => {
      const record = records.get(key)
      return owedUnknownMark(record) && record?.since !== undefined ? [[key, record.since]] : []
    })
    const givenUpOwed = [
      ...[...records].flatMap(([key, { state, drop }]): [string, InboxDrop][] =>
        state === "given-up" && drop !== undefined && owesGivenUp(key) ? [[key, drop]] : [],
      ),
      // That session's restore holds no refusal reply of its own: an owed refusal comes back as
      // the give-up reply whose words say the same, that the Send did not run.
      ...[...records].flatMap(([key, { state, posted }]): [string, InboxDrop][] =>
        state === "refused" && posted !== true ? [[key, "prompt_check"]] : [],
      ),
    ]
    const syncFailedKeys = [
      ...new Set([...[...syncFailed].filter(savedReserved), ...owedCannotTell("unsynced")]),
    ]
    const lateAccepted = [...lateAccepts].filter(([key]) => standing(key))
    const owedHandoffs = [...handoffsOwed].filter(standing)
    const heldRows = [...records].flatMap(([key, record]) =>
      standing(key) ? (record.links ?? []).map((row): [string, string] => [key, row]) : [],
    )
    const afterWrite = allWithdrawals
      .filter(([, withdrawal]) => withdrawal.afterWrite === true)
      .map(([key]) => key)
    const receiptStates = [...records].map(([key, record]): [string, ReceiptLifecycle] => [
      key,
      savedLifecycle(record),
    ])
    // This plugin's own sync made the row of each record projected written durable, so its take
    // is confirmed, and a session restored beside a bridge that takes receipts posts its receipt
    // without asking that bridge for a take of its own (`leaveRowSyncToBridge`). A record
    // confirmed after its Send ran stays there, the proof its own restore reads (`confirmedWrites`).
    const takesConfirmed = [...records].flatMap(([key, record]) =>
      savedLifecycle(record) === "written" ||
      (savedLifecycle(record) === "confirmed" && confirmedWrites.has(key))
        ? [key]
        : [],
    )
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      ...(handled.size === 0 ? {} : { handled_before_receipts: [...beforeReceipts] }),
      ...(records.size === 0 ? {} : { receipt_states: receiptStates }),
      ...(records.size === 0
        ? {}
        : {
            attempts: [...records].map(([key, record]) =>
              savedRecord(key, standing(key) ? record : withoutLinks(record)),
            ),
          }),
      ...(hostQueued.size === 0 ? {} : { host_queued: [...hostQueued] }),
      ...(unknownWrites.length === 0 ? {} : { unknown_writes: unknownWrites }),
      ...(unknownSince.length === 0 ? {} : { unknown_since: unknownSince }),
      ...(covered.size === 0 ? {} : { stop_covered: [...covered] }),
      ...(coveredWords.size === 0
        ? {}
        : { stop_covered_words: [...coveredWords].filter(([key]) => covered.has(key)) }),
      ...(allWithdrawals.length === 0
        ? {}
        : {
            withdrawn: allWithdrawals.map(([key, { reason }]): [string, string] => [key, reason]),
            withdrawn_recorded_at: recordedAt,
          }),
      ...(afterWrite.length === 0 ? {} : { withdrawn_after_write: afterWrite }),
      ...(lateAccepted.length === 0 ? {} : { late_accepts: lateAccepted }),
      ...(handoffClears.size === 0 ? {} : { handoff_clears: [...handoffClears] }),
      ...(owedHandoffs.length === 0 ? {} : { handoff_pending: owedHandoffs }),
      ...(takesConfirmed.length === 0 ? {} : { take_confirmed: takesConfirmed }),
      ...(rowUuids.size === 0 ? {} : { row_uuids: [...rowUuids] }),
      ...(givenUpOwed.length === 0 ? {} : { given_up: givenUpOwed }),
      ...(cardReplies.size === 0 ? {} : { card_replies: [...cardReplies] }),
      ...(syncFailedKeys.length === 0 ? {} : { sync_failed: syncFailedKeys }),
      ...(rowSyncFailures.size === 0 ? {} : { row_sync_failures: [...rowSyncFailures.values()] }),
      ...(heldRows.length === 0 ? {} : { held_links: heldRows }),
      // A deployed plugin parses only queued|started|answered, and answers a returned frame of a
      // queued command that it was not sent. An interrupted command may have run, so it is saved
      // as started, which that plugin answers with nothing and a restore reads as interrupted.
      commands: [...commands].map(([key, receipt]) => [
        key,
        receipt === "interrupted" ? "started" : receipt,
      ]),
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, { messageId, exact, attempt }]) => ({
        row,
        message_id: messageId,
        ...(exact ? { exact } : {}),
        ...(attempt === undefined ? {} : { attempt }),
      })),
    }
    return `${JSON.stringify(state)}\n`
  }

  const afterWrites = (persist: () => void | Promise<void>): Promise<void> => {
    const run = settled.then(persist)
    lastWrite = run
    settled = run.catch(() => undefined)
    return run
  }
  const write = (): Promise<void> => afterWrites(() => writeDurableStateFile(file, snapshot()))
  const saveStopRecords = stopRecordsSave(
    afterWrites,
    () => writeDurableStateFile(file, snapshot()),
    warn,
  )
  /** Saves the record of `key` once Dispatch holds the attempt's outcome (`settledRecord`), putting
   *  back what it changed where the write fails. Where the Send had run by the receipt's own test
   *  (`nativeWritten`), the record keeps that proof (`confirmedWrites`) in the same write. */
  const confirm = async (key: string): Promise<void> => {
    const previous = records.get(key)
    const command = commands.get(key)
    const owedCardReply = cardReplies.get(key)
    const proved = nativeWritten(key) && !confirmedWrites.has(key)
    // Confirmation settles the withdrawal, including the queued command that never ran.
    if (withdrawalOf(key) !== undefined && command === "queued") rememberCommand(key, "answered")
    setRecord(key, settledRecord(previous))
    if (proved) confirmedWrites.add(key)
    cardReplies.delete(key)
    if (previous === undefined) pruneReceipts()
    try {
      await write()
    } catch (error) {
      if (previous === undefined) dropRecord(key)
      else setRecord(key, previous)
      if (proved) confirmedWrites.delete(key)
      if (command !== undefined) commands.set(key, command)
      if (owedCardReply !== undefined) cardReplies.set(key, owedCardReply)
      throw error
    }
  }
  // Confirms the reservation of `key`. An attempt that holds none, such as one retired while its
  // native write was being posted, stays as it is.
  const confirmReceipt = (key: string): Promise<void> => (records.has(key) ? confirm(key) : settled)
  // Confirms the refusal of `key`, which also answers a withdrawal that owed its Stop's answer
  // apart from the receipt (`afterWrite`): taken away in memory, and put back if the write fails.
  // Such a withdrawal keeps its receipt as it is; where the bounded history already dropped that
  // receipt, the refusal is confirmed as any other, so the answered withdrawal never reads as one
  // of an attempt never prepared.
  const confirmRefusal = async (key: string): Promise<void> => {
    const withdrawal = withdrawalOf(key)
    if (withdrawal?.afterWrite !== true) return confirm(key)
    const { afterWrite: _, ...answered } = withdrawal
    putWithdrawal(key, answered)
    try {
      await (records.has(key) ? write() : confirm(key))
    } catch (error) {
      const current = withdrawalOf(key)
      if (current !== undefined) putWithdrawal(key, { ...current, afterWrite: true })
      throw error
    }
  }
  // Records the native write of `key` in memory, and answers what puts back what it changed. A
  // withdrawal recorded while the Send was still unwritten owes its Stop's answer apart from the
  // receipt from then on (`afterWrite`), keeping its time and unnamed mark, and the next write
  // saves both: whichever came first, a written row the Stop withdrew owes it. Only the step from
  // reserved marks it, so a write recorded again after `confirmRefusal` answered the withdrawal
  // owes nothing more.
  const recordWritten = (key: string): (() => void) => {
    const withdrawal = withdrawalOf(key)
    if (lifecycleOf(key) !== "reserved" || withdrawal === undefined) return () => undefined
    if (withdrawal.afterWrite === true) return () => undefined
    putWithdrawal(key, { ...withdrawal, afterWrite: true })
    return () => {
      const current = withdrawalOf(key)
      if (current?.afterWrite !== true) return
      const { afterWrite: _, ...before } = current
      putWithdrawal(key, before)
    }
  }
  /** Moves the record of `key` to `written`, once its row is durable: from a state before its
   *  answer, from `cannot-tell` only where the row is its own (`supersedesCannotTell`), and, for a
   *  withdrawn attempt, its receipt alone. */
  const markWritten = (key: string): void => {
    const record = records.get(key)
    if (record === undefined || record.state === "written" || rowHeld(key)) return
    if (record.state === "withdrawn") {
      if (record.receipt === undefined && record.withdrawal !== undefined) {
        setRecord(key, withdrawnRecord(record, record.withdrawal, "written"))
      }
      return
    }
    if (record.state === "cannot-tell") {
      if (record.row === undefined || !supersedesCannotTell(record, record.row)) return
    } else if (answered(record) || record.state === "refused") {
      return
    }
    setRecord(key, { state: "written", ...rowOf(record) })
  }

  /** The row syncs started, by attempt key (`syncRow`): one under way or that succeeded answers
   *  every later save of the write; one that rejected before any fsync is dropped, and the next
   *  save tries it again. A row a failed fsync may have dropped is held in `syncFailed` instead,
   *  which no save passes. */
  const rowSyncs = new Map<string, Promise<void>>()
  /** The attempts whose row a failed fsync may have dropped. The mark is the attempt's, and outlives
   *  its record: a reservation of the attempt made again after the bounded history dropped the
   *  record is held unknown too. A record before its answer also becomes an owed cannot-tell
   *  answer, cause `unsynced` (`holdUnsynced`). */
  const syncFailed = new Set(restored.sync_failed ?? [])
  const rowSyncFailures = new Map<string, RowSyncFailure>(
    (restored.row_sync_failures ?? []).map((failure) => [failure.file, failure]),
  )
  /** The failed fsyncs a row sync holds rows by: a failure is kept in memory first, so a turn
   *  file that cannot be written still holds its rows in this process. */
  const failures: RowSyncFailures = {
    of: (file) => rowSyncFailures.get(file),
    record(failure) {
      const before = rowSyncFailures.get(failure.file)
      rowSyncFailures.set(
        failure.file,
        before === undefined
          ? failure
          : {
              file: failure.file,
              size: Math.max(before.size, failure.size),
              directory: before.directory || failure.directory,
            },
      )
      return write()
    },
  }
  /** Holds the write of `key` unknown for good: a failed fsync may have dropped its row. A record
   *  before its answer becomes an owed cannot-tell answer, cause `unsynced`, keeping its links. */
  const holdUnsynced = (key: string): void => {
    syncFailed.add(key)
    const record = records.get(key)
    if (record !== undefined && awaitsAnswer(record)) {
      setRecord(key, { ...record, state: "cannot-tell", posted: false, cause: "unsynced" })
    }
  }
  /** The saves of `written` under way (`saveMarkedWritten`), by attempt key. */
  const markingWritten = new Map<string, Promise<void>>()
  /** Moves the record of `key` to `written` (`markWritten`) and saves it, once a sync found its row
   *  durable: a save that fails puts back the record as it stood, before any caller sees it fail,
   *  so no receipt posts on a `written` the file does not hold. A caller that comes while that
   *  save is under way, as a second caller of the same sync does, gets that save and fails with
   *  it, since a save of its own would run after the record was put back. It answers with the save
   *  itself: a wrapper's extra turn would let the router's `idle` end before the receipt that waits
   *  for this save queues its own. A save that leaves a take owed (`takeOwed`) of a cannot-tell
   *  answer it supersedes, or of a record whose take no answer of a bridge is sure to record
   *  (`takeUnrecorded`), keeps that take for the router (`takeProved`), before any caller sees the
   *  save end. */
  const saveMarkedWritten = (key: string): Promise<void> => {
    unsynced.delete(key)
    const marking = markingWritten.get(key)
    if (marking !== undefined) return marking
    const before = records.get(key)
    markWritten(key)
    const marked = records.get(key)
    const saving = write()
    if (before === undefined || marked === before) return saving
    markingWritten.set(key, saving)
    void saving.then(
      () => {
        markingWritten.delete(key)
        if (takeOwed(key) && (before.state === "cannot-tell" || takeUnrecorded(key))) {
          takeProved(key)
        }
      },
      () => {
        markingWritten.delete(key)
        if (records.get(key) === marked) setRecord(key, before)
      },
    )
    return saving
  }
  /** Saves the native write of `key` recorded in memory, once its row is durable where this
   *  process syncs rows: its record moves to `written` only then. A record already `written` was
   *  saved so only after a sync, of rows it may not name, as a file of receipt states alone holds
   *  it, so it is saved again with no sync. A row a failed fsync may have dropped holds the write
   *  unknown and saves that, and rejects. A sync that rejects leaves the record as it was and
   *  calls `rejected`, which puts back what recording the write changed; a save of the file that
   *  fails leaves the record as it was too, for every caller of that sync, and the next save, on
   *  the same sync, tries again. */
  const saveWritten = (key: string, rejected: () => void = () => undefined): Promise<void> => {
    if (syncRow === undefined || records.get(key)?.state === "written") {
      return saveMarkedWritten(key)
    }
    let synced = rowSyncs.get(key)
    if (synced === undefined) {
      unsynced.add(key)
      synced = syncRow
        .sync(() => syncRows(key), failures)
        .then(
          async (outcome) => {
            if (outcome === "synced") return
            unsynced.delete(key)
            holdUnsynced(key)
            await write().catch(() => undefined)
            throw new NativeRowUnsyncedError(key)
          },
          (error: unknown) => {
            unsynced.delete(key)
            rowSyncs.delete(key)
            rejected()
            throw error
          },
        )
      void synced.catch(() => undefined)
      rememberBoundedEntry(rowSyncs, key, synced, HANDLED_ATTEMPTS_MAX)
    }
    return synced.then(() => saveMarkedWritten(key))
  }

  const confirmCommand = async (key: string): Promise<void> => {
    const status = commands.get(key)
    rememberCommand(key, "answered")
    // A withdrawn command leaves its reservation to withdrawal recovery, not a command reply.
    const previous = withdrawalOf(key) !== undefined ? undefined : records.get(key)
    if (previous !== undefined) setRecord(key, settledRecord(previous))
    try {
      await write()
    } catch (error) {
      if (commands.has(key)) commands.set(key, status ?? "queued")
      if (previous !== undefined) setRecord(key, previous)
      throw error
    }
  }
  /** Whether a failed fsync may have dropped the row of `key`: no row or take of it counts its
   *  write in this process. */
  const rowHeld = (key: string): boolean => {
    const record = records.get(key)
    return syncFailed.has(key) || (record?.state === "cannot-tell" && record.cause === "unsynced")
  }
  /** Whether the Send of the attempt `key` names ran, by what this session holds: written, in its
   *  record or the receipt of a write a Stop withdrew after; reserved and counted written by
   *  evidence of its own (`recoverNative`); or a record confirmed after it ran
   *  (`confirmedWrites`) that no Stop withdrew, since a Stop's answer reads this too; and with no
   *  failed fsync that may have dropped its row. Its write receipt posts only where this holds
   *  and Dispatch does not hold the outcome (`UserTurnReservations.nativeWritten`). */
  const nativeWritten = (key: string): boolean =>
    !rowHeld(key) &&
    (lifecycleOf(key) === "written" ||
      (lifecycleOf(key) === "reserved" && recoverNative.has(key)) ||
      (records.get(key)?.state === "confirmed" && confirmedWrites.has(key)))
  /** Whether the take of the attempt `key` names is owed: its write is proven, by the receipt's own
   *  test (`nativeWritten`) now or when Dispatch took its outcome (`confirmedWrites`), whether a
   *  Stop withdrew it or not, since the take says Claude Code has the Send and a withdrawal says
   *  what the Stop recorded. A sync's save (`saveMarkedWritten`), the drain
   *  (`newWrittenEvidence`) and the restore read it; no Stop's answer does. */
  const takeOwed = (key: string): boolean => nativeWritten(key) || confirmedWrites.has(key)
  /** Whether a Stop left the attempt `key` unknown (`stopLeftUnknown`) and its answer is owed. */
  const unknownMarked = (key: string): boolean =>
    stopUnknown.has(key) || owedUnknownMark(records.get(key))
  const writeUnknown = (key: string): boolean =>
    (legacyConflicts.has(key) || rowHeld(key) || unknownMarked(key)) &&
    lifecycleOf(key) === "reserved"
  const transcriptUnread = (key: string): boolean =>
    nativeUnknown.has(key) && lifecycleOf(key) === "reserved"
  /** Whether the attempt `key` names may be held neither written nor unwritten (`legacyAnswer`,
   *  `stopLeftUnknown`, `legacyConflict`): reserved, no Stop withdrew it, and not counted written. */
  const mayMarkUnknown = (key: string): boolean =>
    lifecycleOf(key) === "reserved" && withdrawalOf(key) === undefined && !recoverNative.has(key)
  const handle = (key: string, late?: LateAcceptReason): Promise<void> => {
    rememberHandled(key)
    if (!records.has(key)) setRecord(key, { state: "reserved" })
    if (late !== undefined) lateAccepts.set(key, late)
    pruneReceipts()
    return write()
  }
  const stopAnswerDueOf = (key: string): StopAnswerDue | undefined => {
    const withdrawal = withdrawalOf(key)
    if (withdrawal === undefined) return undefined
    if (withdrawal.afterWrite !== true) {
      const receipt = lifecycleOf(key)
      if (receipt === undefined ? handled.has(key) : receipt !== "reserved") return undefined
    }
    return withdrawal.recordedAt === undefined || withdrawal.unnamed === true
      ? { owed: "at-once" }
      : { owed: "after-window", recordedAt: withdrawal.recordedAt }
  }
  /** Moves the record of `key` as `next` answers and saves it, putting the record back where the
   *  save fails: no act the new state permits runs before the file holds it. A withdrawn record
   *  moves no more, and a session that keeps no record states moves none. The record goes back in
   *  the promise this returns, a turn after the save settles, which its callers, an answer saved
   *  before its reply, can wait for; `saveMarkedWritten` puts its record back beside the save
   *  instead and returns the save itself, since the router's `idle` must see the receipt that
   *  waits for a save of `written` queue its own save in the same turn. */
  const transition = (
    key: string,
    next: (record: AttemptRecord) => AttemptRecord | undefined,
  ): Promise<void> => {
    const record = records.get(key)
    if (record === undefined || record.state === "withdrawn") return settled
    const moved = next(record)
    if (moved === undefined) return settled
    setRecord(key, moved)
    // `setRecord` stores `moved` without the fields its state does not keep, as a copy.
    const stored = records.get(key)
    return write().catch((error: unknown) => {
      if (records.get(key) === stored) setRecord(key, record)
      throw error
    })
  }
  const attemptFacts = (key: string): AttemptFacts => {
    const record = records.get(key)
    const withdrawal = record !== undefined ? undefined : withdrawals.get(key)
    return {
      ...(record === undefined ? {} : { record }),
      conflict: legacyConflicts.has(key),
      ownRowRead: recoverNative.has(key) && ownIdOf(key).ownId !== undefined,
      ...(withdrawal === undefined
        ? {}
        : { withdrawal: { posted: stopAnswerDueOf(key) === undefined } }),
    }
  }
  // A process can end after a write's save of `written`, or of the confirmed record after it, and
  // before the take that write proved is recorded, and only the record is left. So the restore
  // keeps, for the first pass, the take of each Send it holds run.
  for (const key of records.keys()) if (takeOwed(key)) takeProved(key)
  // A Stop covered each of these while a write of the process before this one held it, and that
  // process ended before the write did: its host may still hold the Send, so it is left unknown as
  // the end of that write unanswered would leave it (`coverUnanswered`), unless a row held while it
  // wrote is linked to it: Claude Code may have that Send, and the link decides it (`decide`, cause
  // `link`), which a mark would hide. A write its host refused having written nothing, after no
  // write that may have written (`writeRefused`), ran nothing under a Stop that took, so its
  // refusal is owed: the never-took reply, or the give-up reply of the lasting drop it named.
  for (const [key, since] of covered) {
    const record = records.get(key)
    if (record?.state !== "handed" || (record.links?.length ?? 0) > 0) continue
    if (record.wrote !== "refused") {
      leaveUnknown(key, undefined, since, coveredWords.get(key))
      continue
    }
    const { drop } = record
    setRecord(
      key,
      drop === undefined
        ? { ...withoutRefusedDrop(record), state: "refused", posted: false }
        : { state: "given-up", ...rowOf(record), posted: false, drop },
    )
  }
  // Any other refusal a restart cut short goes back to reserved, as the refusal would have put it,
  // unless a row held while it wrote is linked to it, which decides it as above.
  for (const [key, record] of records) {
    if (record.state === "handed" && record.wrote === "refused" && record.links === undefined) {
      setRecord(key, { ...withoutRefusedDrop(record), state: "reserved" })
    }
  }
  covered.clear()
  coveredWords.clear()
  // A terminal Send's mark waits for a row of its words again, as it did in the process that
  // marked it, only where the restore can count the Sends of those words in flight again (369):
  // no other record still awaits an answer whose words the file does not keep, and no row held
  // before the restart is linked to a mark of those words. Each other mark rests on its owed
  // cannot-tell alone, as a mark an earlier release saved with no digest does.
  const wordsUnknown = [...records.values()].some(
    (record) =>
      record.state === "handed" ||
      record.state === "prompt-taken" ||
      (owedUnknownMark(record) && record.wordsDigest === undefined),
  )
  const linkedWords = new Set(
    [...records.values()].flatMap((record) =>
      owedUnknownMark(record) && record.wordsDigest !== undefined && (record.links?.length ?? 0) > 0
        ? [record.wordsDigest]
        : [],
    ),
  )
  const wordWaits = wordsUnknown
    ? []
    : [...records].flatMap(([key, record]) =>
        owedUnknownMark(record) &&
        record.wordsDigest !== undefined &&
        record.since !== undefined &&
        !linkedWords.has(record.wordsDigest)
          ? [{ key, words: record.wordsDigest, since: record.since }]
          : [],
      )
  return {
    kind: "record",
    handled: (key) => handled.has(key),
    handledBeforeReceipts: (key) => beforeReceipts.has(key),
    recordBeforeReceipts(key) {
      const recorded = beforeReceipts.has(key)
      rememberHandled(key)
      beforeReceipts.add(key)
      return write().catch((error: unknown) => {
        if (!recorded) beforeReceipts.delete(key)
        throw error
      })
    },
    handle,
    handleWithoutReservation(key) {
      rememberHandled(key)
      return write()
    },
    lateAccept: (key) => (standing(key) ? lateAccepts.get(key) : undefined),
    oweHandoff(key) {
      if (!standing(key) || handoffsOwed.has(key)) return settled
      handoffsOwed.add(key)
      return write().catch((error: unknown) => {
        handoffsOwed.delete(key)
        throw error
      })
    },
    handoffOwed: (key) => standing(key) && handoffsOwed.has(key),
    oweHandoffClear(key) {
      rememberBounded(handoffClears, key, HANDLED_ATTEMPTS_MAX)
    },
    owedHandoffClears: () => [...handoffClears],
    handoffCleared(key) {
      if (!handoffClears.delete(key)) return settled
      return write()
    },
    canRecover: standing,
    async retireReservation(key) {
      const previous = records.get(key)
      if (previous === undefined) return settled
      // Only `handle` makes a reservation, so the attempt was handled. A withdrawn attempt whose
      // handled mark the bounded history already dropped gets it back, the newest entry: with
      // neither mark nor receipt, its withdrawal would read as one of an attempt never
      // prepared, owed its refusal again. The mark stays where the write fails, being true.
      if (!handled.has(key) && withdrawalOf(key) !== undefined) rememberHandled(key)
      dropRecord(key)
      try {
        await write()
        forgetReservation(key)
      } catch (error) {
        setRecord(key, previous)
        throw error
      }
    },
    hostQueued: (key) => hostQueued.has(key),
    queuedAtHost(key) {
      rememberBounded(hostQueued, key, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    withdrawal: (key) => withdrawalOf(key)?.reason,
    withdrawalRestored: (key) => withdrawalOf(key)?.restored === true,
    withdrawnAttempts: () => [...withdrawalAge].filter((key) => withdrawalOf(key) !== undefined),
    stopAnswerDue: stopAnswerDueOf,
    now,
    withdraw(key, reason) {
      // A withdrawal made again keeps the first as it is: its reason, and the time it was first
      // given, or none, so re-recording it never extends the window of the Stop answer that may
      // name it, and a second Stop records no second withdrawal.
      if (withdrawalOf(key) === undefined) {
        // A withdrawal of an attempt whose receipt no longer says the Send is unwritten owes the
        // Stop's answer apart from that receipt.
        const receipt = lifecycleOf(key)
        putWithdrawal(key, {
          reason,
          recordedAt: now(),
          ...(receipt === "written" || receipt === "confirmed"
            ? { afterWrite: true as const }
            : {}),
        })
        withdrawalAge.add(key)
        pruneWithdrawals()
      }
      return saveStopRecords()
    },
    withdrawalUnnamed(key) {
      const withdrawal = withdrawalOf(key)
      if (withdrawal === undefined || withdrawal.unnamed === true) return
      putWithdrawal(key, { ...withdrawal, unnamed: true })
      // The file then gives the withdrawal no time. A write that fails leaves the time, and a
      // restart then reads the answer owed once its window has passed rather than at once. A mark
      // made before the shared write starts rides it; one made after queues the next.
      if (withdrawal.recordedAt === undefined || unnamedWrite !== undefined) return
      unnamedWrite = afterWrites(() => {
        unnamedWrite = undefined
        return writeDurableStateFile(file, snapshot())
      })
      void unnamedWrite.catch(() => undefined)
    },
    receiptAttempts: () => [...records.keys()].filter((key) => lifecycleOf(key) !== "confirmed"),
    confirmReceipt,
    confirmRefusal,
    receiptConfirmed: (key) => lifecycleOf(key) === "confirmed",
    nativeWritten,
    nativeUnknown: (key) => transcriptUnread(key) || writeUnknown(key),
    transcriptUnread,
    writeUnknown,
    rowUnsynced: (key) => rowHeld(key) && lifecycleOf(key) === "reserved",
    async rowDropped(key) {
      if (syncFailed.has(key)) return true
      if (syncRow === undefined || rowSyncFailures.size === 0) return false
      if (!(await syncRow.held(syncRows(key), failures))) return false
      syncFailed.add(key)
      return true
    },
    stopLeftUnknown(key) {
      // Claude Code may have a Send a held row is linked to, and the link decides it (`decide`,
      // cause `link`), which a mark would hide.
      if (!mayMarkUnknown(key) || (records.get(key)?.links?.length ?? 0) > 0) {
        return Promise.resolve()
      }
      leaveUnknown(key)
      return saveStopRecords()
    },
    leftUnknownByStop: (key) => unknownMarked(key) && lifecycleOf(key) === "reserved",
    stopCovered(unknown, coveredNow) {
      for (const { key, row, since, words } of unknown) leaveUnknown(key, row, since, words)
      for (const { key, since, words } of coveredNow) {
        rememberBoundedEntry(covered, key, since, HANDLED_ATTEMPTS_MAX)
        if (words !== undefined)
          rememberBoundedEntry(coveredWords, key, words, HANDLED_ATTEMPTS_MAX)
      }
      return unknown.length === 0 && coveredNow.length === 0 ? settled : saveStopRecords()
    },
    coveredByStop: (key) => covered.has(key),
    uncover(key) {
      covered.delete(key)
      coveredWords.delete(key)
    },
    coverUnanswered(key, row) {
      const since = covered.get(key)
      if (since === undefined) return settled
      const words = coveredWords.get(key)
      covered.delete(key)
      coveredWords.delete(key)
      const record = records.get(key)
      if (record?.state === "handed") setRecord(key, { ...record, wrote: "unknown" })
      leaveUnknown(key, row, since, words)
      return write()
    },
    legacyConflict(key) {
      if (!mayMarkUnknown(key) || legacyConflicts.has(key)) return
      legacyConflicts.add(key)
    },
    nativeRow(uuid) {
      const own = restoredByRow.get(uuid)
      if (own !== undefined) ownRowFound(own)
    },
    readNativeWrites() {
      const read = readNative
      if (read === undefined || nativeUnknown.size === 0) return undefined
      readingNative ??= Promise.resolve()
        .then(read)
        .then((rows) => {
          takeRows(rows, nativeUnknown)
          nativeUnknown.clear()
          readNative = undefined
        })
        .finally(() => {
          readingNative = undefined
        })
      return readingNative
    },
    newWrittenEvidence() {
      // A take no longer owed, as one whose sync found the row missing, leaves the takes kept
      // too, so a later proof of the write keeps it again.
      const keys: string[] = []
      for (const key of newlyWritten) {
        if (takeOwed(key)) keys.push(key)
        else takesKept.delete(key)
      }
      newlyWritten.clear()
      return keys
    },
    recordNativeWrite(key) {
      const record = records.get(key)
      if (record === undefined) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      if (!writable(record)) return settled
      return saveWritten(key, recordWritten(key))
    },
    settleNativeWrite(key, receipt, recorded) {
      const pending = confirmingNative.get(key)
      if (pending !== undefined) return pending
      const record = records.get(key)
      if (record === undefined) return settled
      // A row a failed fsync may have dropped holds the write unknown for good, here as in
      // `recordNativeWrite`, also once the record became the owed cannot-tell answer that hold
      // makes, which writes nothing more.
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      if (!writable(record)) return settled
      /** Saves the write, putting back what recording it changed where its sync rejects. */
      const save = (): Promise<void> => {
        const rejected = recordWritten(key)
        return recorded ?? saveWritten(key, rejected)
      }
      const confirmation = (async () => {
        // Write again after a failed persistence attempt, even when the evidence is in memory.
        await save()
        // An answer saved while the write's sync ran, as a group's end saves, stands over it.
        const current = records.get(key)
        if (current === undefined || !writable(current)) return
        await receipt()
        await confirmReceipt(key)
      })().finally(() => confirmingNative.delete(key))
      confirmingNative.set(key, confirmation)
      return confirmation
    },
    command: (key) => commands.get(key),
    commandReplyPending: (key) => commandReplies.has(key),
    queueCommand(key) {
      rememberCommand(key, "queued")
      return write()
    },
    startCommand(key, mayStart, handoff) {
      return afterWrites(() => {
        if (
          !mayStart() ||
          withdrawalOf(key) !== undefined ||
          lifecycleOf(key) === "written" ||
          lifecycleOf(key) === "confirmed" ||
          commands.get(key) !== "queued"
        )
          return
        rememberCommand(key, "started")
        try {
          // Do not yield between recording the start and handing the command to the host.
          writeDurableStateFileSync(file, snapshot())
        } catch (error) {
          commands.set(key, "queued")
          throw error
        }
        handoff()
      })
    },
    async settleCommand(key, reply) {
      const status = commands.get(key)
      if (status === "started" || status === "answered") return true
      commandReplies.add(key)
      try {
        rememberCommand(key, status === "interrupted" ? status : "queued")
        // The previous queue write may have failed after recording the receipt in memory.
        await write()
        // A command a Stop withdrew never ran, and gets no reply here: Dispatch is told of it by
        // the Stop's answer, which the recovery of its withdrawal finishes where it is owed
        // (`stopAnswerDue`), so its reservation stays for that recovery.
        const withdrawnCommand = withdrawalOf(key) !== undefined
        if (!withdrawnCommand && !(await reply())) return false
        await confirmCommand(key)
        return true
      } finally {
        commandReplies.delete(key)
      }
    },
    confirmCommand,
    messageOf: (row) => {
      const recorded = rows.get(row)
      if (recorded !== undefined) return recorded.messageId
      const key = rowUuidAttempts.get(row) ?? restoredByRow.get(row)
      return key === undefined ? undefined : parseAttemptKey(key)?.messageId
    },
    deliveredRowLink(messageId) {
      let link: RowLink | undefined
      for (const [row, recorded] of rows) {
        if (recorded.messageId !== messageId) continue
        if (recorded.exact || rowNamesMessage(row, messageId)) return "identity"
        link = "words"
      }
      if (link !== undefined) return link
      for (const [key, record] of records) {
        if ((record.links?.length ?? 0) === 0 || !standing(key)) continue
        if (parseAttemptKey(key)?.messageId === messageId) return "words"
      }
      return undefined
    },
    linkRow(row, key) {
      const record = records.get(key)
      if (record === undefined || record.links?.includes(row) === true) return settled
      setRecord(key, { ...record, links: [...(record.links ?? []), row] })
      return write()
    },
    unlinkRow(row, key) {
      return unlinkFrom(key, row) ? write() : settled
    },
    endRowLinks: (row) => (unlinkEverywhere(row) ? write() : settled),
    unansweredCommands: () =>
      [...commands].filter(
        ([key, status]) =>
          recoveryKeys.has(key) && (status === "queued" || status === "interrupted"),
      ),
    delivered(row, messageId, link, key) {
      // The router records a recovered composer prompt's row twice: from the write
      // (`recordRecovered`, `./user-turn-router`) and from the mod's append stamped as the message
      // (`observe`). A second call for a pair has nothing to add unless it carries the identity, or
      // the attempt, the first lacked. Each caller sees the actual write result, including a
      // failure to persist it.
      const exact = link === "identity" && !rowNamesMessage(row, messageId)
      const attempt = exact ? key : undefined
      const recorded = rows.get(row)
      const unlinked = unlinkEverywhere(row)
      const owner = rowAttempt(row, messageId)
      const target = key ?? owner?.key
      const taken = target !== undefined && takeRow(target, row, link)
      if (
        !unlinked &&
        !taken &&
        recorded?.messageId === messageId &&
        (recorded.exact || !exact) &&
        (attempt === undefined || recorded.attempt === attempt)
      ) {
        return lastWrite
      }
      rememberBoundedEntry(
        rows,
        row,
        { messageId, exact, ...(attempt === undefined ? {} : { attempt }) },
        DELIVERED_ROWS_MAX,
      )
      return write()
    },
    record: (key) => records.get(key),
    attemptFacts,
    rowSyncing: (key) => unsynced.has(key),
    handing: (key) => handing.has(key),
    restoredWordWaits: () => wordWaits,
    cannotTellRow(row) {
      const key = recordOfRow.get(row)
      const record = key === undefined ? undefined : records.get(key)
      return record !== undefined && supersedesCannotTell(record, row) ? key : undefined
    },
    supersedable: () =>
      [...records].flatMap(([key, record]) =>
        record.state === "cannot-tell" &&
        record.posted === true &&
        record.row !== undefined &&
        supersedesCannotTell(record, record.row) &&
        !rowHeld(key)
          ? [key]
          : [],
      ),
    rowLanded: (key) =>
      syncRow === undefined ? Promise.resolve(false) : syncRow.holds(() => syncRows(key)),
    async readTakesPending() {
      if (syncRow === undefined) return
      for (const key of [...takesUnread]) {
        const record = records.get(key)
        const restsOnRow =
          record?.state === "row-by-identity" ||
          (record?.state === "withdrawn" && record.withdrawal?.afterWrite === true)
        if (recoverNative.has(key) || !restsOnRow || lifecycleOf(key) !== "reserved") {
          takesUnread.delete(key)
        } else if (await syncRow.holds(() => syncRows(key))) {
          takesUnread.delete(key)
          countWritten(key)
        }
      }
    },
    takeAnswered(key) {
      rememberBounded(takesKept, key, HANDLED_ATTEMPTS_MAX)
    },
    handOver(key, since, words, eventId) {
      let moved = false
      const saving = transition(key, (record) => {
        if (record.state !== "reserved") return undefined
        moved = true
        return {
          ...record,
          state: "handed",
          wrote: record.wrote === "unknown" || record.wrote === "failed" ? record.wrote : "open",
          ...(since === undefined || record.since !== undefined ? {} : { since }),
          ...(words === undefined ? {} : { wordsDigest: words }),
          ...(eventId === undefined ? {} : { eventId }),
        }
      })
      if (!moved) return saving
      handing.add(key)
      return saving.finally(() => handing.delete(key))
    },
    unhand: (key) =>
      transition(key, (record) =>
        record.state === "handed"
          ? {
              ...withoutRefusedDrop(withoutLinks(record)),
              state: "reserved",
              ...(record.wrote === "open" ? { wrote: "refused" as const } : {}),
            }
          : undefined,
      ),
    writeFailed(key) {
      const record = records.get(key)
      if (record?.state !== "handed") return settled
      setRecord(key, { ...record, wrote: "failed" })
      return write()
    },
    writeUnanswered(key) {
      const record = records.get(key)
      if (record?.state !== "handed" || record.wrote === "failed") return settled
      setRecord(key, { ...record, wrote: "unknown" })
      return write()
    },
    writeRefused(key, drop) {
      const record = records.get(key)
      if (record?.state !== "handed") return settled
      setRecord(key, { ...record, wrote: "refused", ...(drop === undefined ? {} : { drop }) })
      return write()
    },
    modRecorded(key, modRecord) {
      const record = records.get(key)
      if (record?.state !== "handed") return
      setRecord(key, { ...record, modRecord })
    },
    takenByHost(key, report) {
      const record = records.get(key)
      if (record === undefined) return settled
      if (record.state === "handed") {
        setRecord(key, { ...record, state: "prompt-taken", taken: { report, posted: false } })
      } else if (
        (record.state === "prompt-taken" ||
          (record.state === "cannot-tell" && record.posted === true)) &&
        record.taken === undefined
      ) {
        setRecord(key, { ...record, taken: { report, posted: false } })
      } else return settled
      return write()
    },
    takenStatusPosted(key) {
      const record = records.get(key)
      if (record?.taken === undefined || record.taken.posted) return settled
      setRecord(key, { ...record, taken: { ...record.taken, posted: true } })
      return write()
    },
    promptTaken(key) {
      const record = records.get(key)
      if (record === undefined) return settled
      // Kept in memory where the save fails: a redelivered frame of the Send saves it again
      // before its acknowledgement, and any later save carries it.
      if (record.state === "handed") setRecord(key, { ...record, state: "prompt-taken" })
      else if (record.state !== "prompt-taken") return settled
      return write()
    },
    oweCannotTell: (key, cause) => {
      if (cause === "missing") recoverNative.delete(key)
      return transition(key, (record) =>
        awaitsAnswer(record) ||
        record.state === "written" ||
        (record.state === "cannot-tell" && record.posted !== true)
          ? { ...record, state: "cannot-tell", posted: false, cause }
          : undefined,
      )
    },
    oweRefusal: (key) =>
      transition(key, (record) =>
        awaitsAnswer(record) ||
        record.state === "written" ||
        (record.state === "refused" && record.posted !== true)
          ? { ...withoutLinks(record), state: "refused", posted: false }
          : undefined,
      ),
    oweWithdrawnLate: (key) =>
      transition(key, (record) =>
        record.state === "cannot-tell" && record.cause === "unknown" && record.posted === true
          ? { ...withoutLinks(record), state: "refused", posted: false }
          : undefined,
      ),
    attemptsOf: (messageId) =>
      [...records.keys()].filter((key) => parseAttemptKey(key)?.messageId === messageId),
    answerPosted: (key, posted) => transition(key, (record) => postedRecord(record, posted)),
    unkeyedRowOf,
    oweGivenUpReply: (key, drop) =>
      transition(key, (record) =>
        awaitsAnswer(record) || (record.state === "given-up" && record.posted !== true)
          ? { state: "given-up", ...rowOf(record), posted: false, drop }
          : undefined,
      ),
    givenUpReply: (key) => (owesGivenUp(key) ? records.get(key)?.drop : undefined),
    oweCardReply(key, reply) {
      cardReplies.set(key, reply)
      return write()
    },
    owedCardReplies: () => [...cardReplies.keys()],
    cardReply: (key) => cardReplies.get(key),
    forgoCardReply(key) {
      return cardReplies.delete(key) ? write() : settled
    },
    rowUuid: (key) => rowUuids.get(key),
    rowUuidAttempt: (row) => rowUuidAttempts.get(row),
    saveRowUuid(key, row) {
      const previous = rowUuids.get(key)
      if (previous !== undefined) rowUuidAttempts.delete(previous)
      rowUuids.set(key, row)
      rowUuidAttempts.set(row, key)
      // A restart still needs the row of a reservation that waits for its receipt.
      for (const [held, heldRow] of rowUuids) {
        if (rowUuids.size <= DELIVERED_ROWS_MAX) break
        const receipt = lifecycleOf(held)
        if (receipt === "reserved" || receipt === "written") continue
        rowUuids.delete(held)
        rowUuidAttempts.delete(heldRow)
      }
      return write()
    },
    idle: () => settled,
  }
}

/** The state of a session whose Legion bridge takes receipts: each reservation's receipt
 *  (`receipts`) and no records, since that bridge's own journal, not a record, decides what
 *  reached Claude Code. */
function receiptTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number,
  warn: (text: string) => void,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
): ReceiptTurnState {
  const handled = new Set(restored.handled)
  const beforeReceipts = new Set(restored.handled_before_receipts ?? restored.handled)
  const commands = new Map<string, CommandReceipt>(
    restored.commands.map(([key, receipt]) => [
      key,
      receipt === "started" ? "interrupted" : receipt,
    ]),
  )
  const recoveryKeys = new Set(restored.commands.map(([key]) => key))
  const receipts = new Map<string, ReceiptLifecycle>(restored.receipt_states ?? [])
  /** The receipts a cannot-tell reply confirmed that the Send's own row can still supersede
   *  (`confirmCannotTell`). */
  const ownRowAnswers = new Set(
    (restored.cannot_tell_own_row ?? []).filter((key) => receipts.get(key) === "confirmed"),
  )
  /** The receipts a write recorded over the cannot-tell reply its own row supersedes took back
   *  from confirmed (`recordWritten`), until its receipt is confirmed again: a row a failed fsync
   *  may have dropped gives each its reply back for good (`saveWritten`). */
  const reopened = new Set<string>()
  // A restored reservation's own row names its message and attempt (`inboxAttemptUUID`), and is
  // evidence of its write. A row an earlier release wrote names the message alone
  // (`inboxUserUUID`), and can be any attempt's, also a card's of a later attempt: it is no
  // evidence of a write until Dispatch's thread shows the message holds one attempt
  // (`acceptLegacyRow`). Either evidence stays in memory until Dispatch authorizes that attempt
  // through recovery, and is never saved as the attempt's own write.
  const recoverNative = new Set<string>()
  /** Each restored plain reservation's own row id and its message's tag, read from the
   *  transcript or appended live (`nativeRow`). */
  const restoredRows = new Map<string, { readonly own: string; readonly legacy: string }>()
  /** The restored plain reservations by their own row id. */
  const restoredByRow = new Map<string, string>()
  /** The restored plain reservations by their message's tag. */
  const restoredByLegacyRow = new Map<string, string[]>()
  for (const { key, messageId, attempt } of restoredNativeCandidates(restored)) {
    const own = inboxAttemptUUID({ messageId, attempt })
    const legacy = inboxUserUUID(messageId)
    restoredRows.set(key, { own, legacy })
    restoredByRow.set(own, key)
    const keys = restoredByLegacyRow.get(legacy)
    if (keys === undefined) restoredByLegacyRow.set(legacy, [key])
    else keys.push(key)
  }
  /** The reservations whose line this process wrote on a connection that ended before the bridge
   *  answered it (`lineUnanswered`), each with its person's wait start. */
  const unanswered = new Map<string, number>()
  /** The person's wait start of each reservation this process, or one before it, handed over
   *  (`handOver`), saved while it stays reserved (`handed_since`). */
  const handedWaitStarts = new Map<string, number>(restored.handed_since ?? [])
  /** The reservations counted written whose take the router has not been told of
   *  (`newWrittenEvidence`). */
  const newlyWritten = new Set<string>()
  /** Counts the reservation `key` written by evidence of its own (`recoverNative`). The first
   *  count of one that is still reserved, and that is restored or whose line a guarded bridge
   *  held back (`legacyConflicts`), so that no answer of the bridge is sure to have recorded its
   *  take, is kept for the router (`newWrittenEvidence`), so this evidence records its take once. */
  const countWritten = (key: string): void => {
    if (recoverNative.has(key)) return
    recoverNative.add(key)
    if (receipts.get(key) !== "reserved") return
    if (restoredRows.has(key) || legacyConflicts.has(key)) newlyWritten.add(key)
  }
  /** The reservations whose native evidence is only message-scoped (`legacyUnknown`): a row under
   *  their message's tag alone, a bridge's answer to a line under it, or a Stop's unknown mark. */
  const legacyUnknown = new Set<string>()
  /** The reservations a Stop left unknown, saved while their receipts are still reserved. */
  const stopUnknown = new Set<string>()
  for (const key of restored.unknown_writes ?? []) {
    if (!restoredRows.has(key)) continue
    stopUnknown.add(key)
    legacyUnknown.add(key)
  }
  /** The wait start of each reservation a Stop left unknown from a handed Send (`stopCovered`), from
   *  which its cannot-tell reply waits for its bound (`ReceiptTurnState.unknownSince`). */
  const unknownSince = new Map<string, number>(
    (restored.unknown_since ?? []).filter(([key]) => stopUnknown.has(key)),
  )
  /** The reservations a Stop covered while a write of this process held their line
   *  (`stopCovered`), each with its person's wait start, until that write ends. A restart reads
   *  each still reserved as left unknown by that Stop. */
  const covered = new Map<string, number>(restored.stop_covered ?? [])
  /** Leaves the reserved attempt `key` unknown in memory, as `stopLeftUnknown` saves it, with the
   *  wait start `since` where it has none. */
  const leaveUnknown = (key: string, since?: number): void => {
    if (!mayMarkUnknown(key)) return
    legacyUnknown.add(key)
    stopUnknown.add(key)
    if (since !== undefined && !unknownSince.has(key)) unknownSince.set(key, since)
  }
  /** The tags (`inboxUserUUID`) of restored reservations' messages under which a row Claude Code
   *  holds, or a bridge's answer, was seen: message-scoped evidence that some attempt of the
   *  message was written, which a Stop's mark is not (`acceptLegacyRow`). Only a restored
   *  reservation is ever left unknown by a Stop (`transcriptUnread`), so no other tag is kept. */
  const seenTags = new Set<string>()
  /** The tag of the message the attempt `key` names, or undefined for a key that names none. */
  const messageTag = (key: string): string | undefined => {
    const parsed = parseAttemptKey(key)
    return parsed === undefined ? undefined : inboxUserUUID(parsed.messageId)
  }
  /** The reservations whose line a guarded bridge held back (`legacyConflict`), each with its
   *  message's tag (`inboxUserUUID`), which a row under it matches (`nativeRow`), or undefined
   *  for a key that names no attempt. */
  const legacyConflicts = new Map<string, string | undefined>()
  /** The row id the bridge handed each attempt's line over again under (`saveRowUuid`), and the
   *  attempt of each such row. A saved attempt with no row id of its own (`ATTEMPT_MAX`) is one no
   *  bridge wrote a line of, and is dropped. */
  const rowUuids = new Map<string, string>()
  const rowUuidAttempts = new Map<string, string>()
  for (const [key, row] of restored.row_uuids ?? []) {
    const parsed = parseAttemptKey(key)
    if (parsed === undefined || parsed.attempt > ATTEMPT_MAX) continue
    rowUuids.set(key, row)
    rowUuidAttempts.set(row, key)
  }
  /** Takes evidence of the reservation `key`'s own write: a restored reservation's own row, which a
   *  read of the transcript or a live append found, or a row or answer under its message's tag
   *  that Dispatch's thread proved its own (`acceptLegacyRow`). Either counts it written, whether
   *  a Stop withdrew it or not, and drops what held its write unknown. */
  const writeProvedByOwnEvidence = (key: string): void => {
    countWritten(key)
    nativeUnknown.delete(key)
    legacyUnknown.delete(key)
    stopUnknown.delete(key)
    legacyConflicts.delete(key)
  }
  /** Takes the rows `found`, a read of the transcript, holds of the restored reservations `keys`. */
  const takeRows = (found: ReadonlySet<string>, keys: Iterable<string>): void => {
    for (const key of keys) {
      const rows = restoredRows.get(key)
      if (rows === undefined) continue
      const rehanded = rowUuids.get(key)
      if (found.has(rows.own) || (rehanded !== undefined && found.has(rehanded))) {
        writeProvedByOwnEvidence(key)
      } else if (found.has(rows.legacy)) {
        seenTags.add(rows.legacy)
        if (!withdrawals.has(key)) legacyUnknown.add(key)
      }
    }
  }
  /** The rows of watched Sends a read of the transcript found (`lateRowRead`). */
  const lateRowsRead = new Set<string>()
  const takeLateRows = (found: ReadonlySet<string>): void => {
    for (const { key, uuid, row } of restored.late_writes ?? []) {
      const rehanded = rowUuids.get(key)
      if (!row && (found.has(uuid) || (rehanded !== undefined && found.has(rehanded)))) {
        lateRowsRead.add(uuid)
      }
    }
  }
  /** Each withdrawal by its attempt key: the reason the Stop gave, and when it was recorded, for
   *  one whose Stop's answer may name it (`stopAnswerDue`). The file holds `[key, reason]` in
   *  `withdrawn` and `[key, time]` in `withdrawn_recorded_at`: a withdrawal it gives no time is
   *  one no answer of its Stop names. Each is one the restore read (`withdrawalRestored`), and one
   *  `withdrawn_after_write` names still owes its answer apart from its receipt. */
  const recordedTimes = new Map(restored.withdrawn_recorded_at ?? [])
  const owedApart = new Set(restored.withdrawn_after_write ?? [])
  const withdrawals = new Map<string, Withdrawal>(
    (restored.withdrawn ?? []).map(([key, reason]): [string, Withdrawal] => {
      const afterWrite = owedApart.has(key) ? { afterWrite: true as const } : {}
      const recordedAt = recordedTimes.get(key)
      return [
        key,
        recordedAt === undefined
          ? { reason, restored: true, ...afterWrite }
          : { reason, recordedAt, restored: true, ...afterWrite },
      ]
    }),
  )
  /** The restored plain reservations whose native write is unknown while the restore's failed
   *  read (`readNative`) waits to be made again (`readNativeWrites`), and whether watched Sends'
   *  rows wait for it too (`lateRowsUnknown`). */
  const nativeUnknown = new Set<string>()
  let lateRowsUnknown = false
  let readNative: (() => Promise<ReadonlySet<string>>) | undefined
  let readingNative: Promise<void> | undefined
  if (nativeRows !== undefined && "read" in nativeRows) {
    readNative = nativeRows.read
    for (const key of restoredRows.keys()) nativeUnknown.add(key)
    lateRowsUnknown = lateRowsUnread(restored)
  } else if (nativeRows !== undefined) {
    takeRows(nativeRows, restoredRows.keys())
    takeLateRows(nativeRows)
  }
  const hostQueued = new Set(restored.host_queued ?? [])
  const confirmingNative = new Map<string, Promise<void>>()
  const commandReplies = new Set<string>()
  /** Each delivered row's message, whether its writer tied it to that message by identity where
   *  the row's own id cannot show that (`exact`), and the attempt such a writer named. */
  const rows = new Map<string, { messageId: string; exact: boolean; attempt?: string }>(
    restored.rows.map(({ row, message_id, exact, attempt }) => [
      row,
      {
        messageId: message_id,
        exact: exact === true,
        ...(exact === true && attempt !== undefined ? { attempt } : {}),
      },
    ]),
  )
  /** The attempts each held row is linked to by its words (`linkRow`), by row, and the links the
   *  restore read (`restoredRowLinks`). */
  const heldLinks = new Map<string, Set<string>>()
  const restoredLinks = restored.held_links ?? []
  for (const [key, row] of restoredLinks) {
    const keys = heldLinks.get(row)
    if (keys === undefined) heldLinks.set(row, new Set([key]))
    else keys.add(key)
  }
  /** Whether the row id `row` itself ties its row to the message `messageId`: an id of the
   *  message's family (`inboxUserUUID`, `inboxAttemptUUID`), which the Legion bridge writes a line
   *  of the message under, or the id it handed an attempt's line of the message over again under
   *  (`saveRowUuid`). Claude Code gives every other row a random id, which ties it to nothing. */
  const rowNamesMessage = (row: string, messageId: string): boolean => {
    if (row === inboxUserUUID(messageId) || attemptOfInboxRow(messageId, row) !== undefined) {
      return true
    }
    const rehandedFor = rowUuidAttempts.get(row)
    return rehandedFor !== undefined && parseAttemptKey(rehandedFor)?.messageId === messageId
  }
  let inboxHolds: readonly InboxHold[] = restored.inbox_holds ?? []
  let inboxHeld: InboxHeldLines | undefined = restored.inbox_held
  let lateWrites: readonly LateWrite[] = restored.late_writes ?? []
  const givenUp = new Map<string, InboxDrop>(savedPairs(restored.given_up, LASTING_DROPS))
  const cardReplies = new Map<string, CardReply>(savedPairs(restored.card_replies, CARD_REPLIES))
  const owesGivenUp = (key: string): boolean =>
    givenUp.has(key) && receipts.get(key) === "reserved" && !recoverNative.has(key)
  /** The reservations whose receipt waits for the Legion bridge's take (`takePending`). An entry
   *  goes at the take (`confirmTake`) or with its reservation's record (`forgetReservation`);
   *  while the record of a reservation that has ended stays, its entry reads as none
   *  (`awaitsTake`), and the file leaves it out. */
  const takePending = new Set(restored.take_pending ?? [])
  const confirmedTakes = new Set(restored.take_confirmed ?? [])
  const awaitsTake = (key: string): boolean => {
    const receipt = receipts.get(key)
    return (
      takePending.has(key) &&
      (receipt === "reserved" || receipt === "written" || ownRowAnswers.has(key))
    )
  }
  /** Whether the reservation `key` names still stands: reserved, or written and unconfirmed. */
  const standing = (key: string): boolean => receipts.has(key) && receipts.get(key) !== "confirmed"
  /** The reason each reservation's first accept stated for coming late (`lateAccept`), and the
   *  reservations Dispatch answered with their handoff pending (`handoffOwed`). Each entry goes
   *  with its reservation's record (`forgetReservation`); while the record of a reservation that
   *  has ended stays, its entry reads as none, and the file leaves it out. */
  const lateAccepts = new Map<string, LateAcceptReason>(
    savedPairs(restored.late_accepts, LATE_ACCEPT_REASONS),
  )
  const handoffsOwed = new Set(restored.handoff_pending ?? [])
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite
  /** The write the marks of `withdrawalUnnamed` made since the last one started share. */
  let unnamedWrite: Promise<void> | undefined

  /** Bounds apply only to settled history, never to work a restart still has to finish.
   *  `onDrop`, where given, is called with each key dropped, after its deletion. */
  const pruneSettled = <Status>(
    records: Map<string, Status>,
    settled: Status,
    onDrop?: (key: string) => void,
  ): void => {
    for (const [key, status] of records) {
      if (records.size <= HANDLED_ATTEMPTS_MAX) break
      if (status !== settled) continue
      records.delete(key)
      onDrop?.(key)
    }
  }
  const rememberCommand = (key: string, status: CommandReceipt): void => {
    commands.set(key, status)
    pruneSettled(commands, "answered")
  }
  /** The oldest withdrawals past the bound go, each only once the Stop's answer it may owe is
   *  settled: its reservation confirmed, or no reservation of an attempt the session handled. A
   *  frame of a reserved attempt can still come back, a withdrawal of an attempt neither reserved
   *  nor handled is still owed its refusal (`stopAnswerDue`), and a Stop's answer owed apart from
   *  the receipt must still be posted. */
  const pruneWithdrawals = (): void => {
    for (const [key, withdrawal] of withdrawals) {
      if (withdrawals.size <= HANDLED_ATTEMPTS_MAX) break
      if (withdrawal.afterWrite === true) continue
      const reservation = receipts.get(key)
      if (reservation === "confirmed" || (reservation === undefined && handled.has(key))) {
        withdrawals.delete(key)
      }
    }
  }
  /** Drops the withdrawal of `key` once the record that showed its Stop's answer settled leaves
   *  the bounded history: with neither a receipt nor a handled mark, it would read as one of an
   *  attempt never prepared, whose refusal is still owed (`stopAnswerDue`). One that still owes
   *  its answer apart from the receipt (`afterWrite`) stays. */
  const retireSettledWithdrawal = (key: string): void => {
    if (withdrawals.get(key)?.afterWrite !== true) withdrawals.delete(key)
  }
  /** Forgets what the reservation of `key` stated beside its record (`lateAccepts`,
   *  `handoffsOwed`), its wait for the bridge's take (`takePending`), its hand-over's wait start
   *  (`handedWaitStarts`) and the cannot-tell reply its own row could supersede (`ownRowAnswers`,
   *  `reopened`) once that record is gone, so a reservation of the key made again states neither,
   *  waits for a take only where its own handling asks for one (`handleAwaitingTake`), and has a
   *  wait start only once handed over again. */
  const forgetReservation = (key: string): void => {
    lateAccepts.delete(key)
    handoffsOwed.delete(key)
    takePending.delete(key)
    handedWaitStarts.delete(key)
    ownRowAnswers.delete(key)
    reopened.delete(key)
  }
  /** Drops the oldest confirmed receipts past the bound (`pruneSettled`), and with each the
   *  withdrawal of its attempt it settled (`retireSettledWithdrawal`) and what its reservation
   *  stated (`forgetReservation`). */
  const pruneReceipts = (): void =>
    pruneSettled(receipts, "confirmed", (key) => {
      retireSettledWithdrawal(key)
      forgetReservation(key)
    })
  /** Forgets an attempt the handled history dropped as one a release before write receipts
   *  handled (`beforeReceipts`), and retires its withdrawal where it holds no reservation
   *  (`retireSettledWithdrawal`): only its handled mark showed that withdrawal settled. */
  const retireDroppedHandled = (dropped: string): void => {
    beforeReceipts.delete(dropped)
    if (!receipts.has(dropped)) retireSettledWithdrawal(dropped)
  }
  /** Remembers that the session handled `key` (`rememberBounded`), retiring the withdrawal of
   *  each attempt the bounded history drops with no reservation (`retireDroppedHandled`), `key`
   *  itself among them where a restored set already past the bound holds it oldest. */
  const rememberHandled = (key: string): void =>
    rememberBounded(handled, key, HANDLED_ATTEMPTS_MAX, retireDroppedHandled)

  const snapshot = (): string => {
    // Wherever the file holds a withdrawal it holds the times too, an empty list included, so a
    // withdrawal given no time is one no answer of its Stop names, owed at once after a restart as
    // in this process.
    const recordedAt = [...withdrawals].flatMap(([key, withdrawal]): [string, number][] =>
      withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? []
        : [[key, withdrawal.recordedAt]],
    )
    const unknownWrites = [...stopUnknown].filter((key) => receipts.get(key) === "reserved")
    const unknownSinceSaved = [...unknownSince].filter(([key]) => unknownWrites.includes(key))
    const handedSince = [...handedWaitStarts].filter(([key]) => receipts.get(key) === "reserved")
    const givenUpOwed = [...givenUp].filter(([key]) => owesGivenUp(key))
    const syncFailedKeys = [...syncFailed].filter((key) => receipts.get(key) === "reserved")
    const awaitingTake = [...takePending].filter(awaitsTake)
    const takesConfirmed = [...confirmedTakes].filter((key) => {
      const receipt = receipts.get(key)
      return receipt === "reserved" || receipt === "written"
    })
    const lateAccepted = [...lateAccepts].filter(([key]) => standing(key))
    const owedHandoffs = [...handoffsOwed].filter(standing)
    const heldRows = [...heldLinks].flatMap(([row, keys]) =>
      [...keys].filter(standing).map((key): [string, string] => [key, row]),
    )
    const afterWrite = [...withdrawals]
      .filter(([, withdrawal]) => withdrawal.afterWrite === true)
      .map(([key]) => key)
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      ...(handled.size === 0 ? {} : { handled_before_receipts: [...beforeReceipts] }),
      ...(receipts.size === 0
        ? {}
        : {
            receipt_states: [...receipts].map(([key, status]): [string, ReceiptLifecycle] => [
              key,
              status === "written" && unsynced.has(key) ? "reserved" : status,
            ]),
          }),
      ...(hostQueued.size === 0 ? {} : { host_queued: [...hostQueued] }),
      ...(unknownWrites.length === 0 ? {} : { unknown_writes: unknownWrites }),
      ...(unknownSinceSaved.length === 0 ? {} : { unknown_since: unknownSinceSaved }),
      ...(covered.size === 0 ? {} : { stop_covered: [...covered] }),
      ...(handedSince.length === 0 ? {} : { handed_since: handedSince }),
      ...(withdrawals.size === 0
        ? {}
        : {
            withdrawn: [...withdrawals].map(([key, { reason }]): [string, string] => [key, reason]),
            withdrawn_recorded_at: recordedAt,
          }),
      ...(afterWrite.length === 0 ? {} : { withdrawn_after_write: afterWrite }),
      ...(inboxHolds.length === 0
        ? {}
        : { inbox_holds: inboxHolds.map(([id, uuid]): [string, string] => [id, uuid]) }),
      ...(inboxHolds.length === 0 || inboxHeld === undefined
        ? {}
        : {
            inbox_held: {
              since: inboxHeld.since,
              lines: inboxHeld.lines.map(([id, uuid]): [string, string] => [id, uuid]),
            },
          }),
      ...(lateAccepted.length === 0 ? {} : { late_accepts: lateAccepted }),
      ...(owedHandoffs.length === 0 ? {} : { handoff_pending: owedHandoffs }),
      ...(awaitingTake.length === 0 ? {} : { take_pending: awaitingTake }),
      ...(takesConfirmed.length === 0 ? {} : { take_confirmed: takesConfirmed }),
      ...(ownRowAnswers.size === 0 ? {} : { cannot_tell_own_row: [...ownRowAnswers] }),
      ...(lateWrites.length === 0 ? {} : { late_writes: [...lateWrites] }),
      ...(rowUuids.size === 0 ? {} : { row_uuids: [...rowUuids] }),
      ...(givenUpOwed.length === 0 ? {} : { given_up: givenUpOwed }),
      ...(cardReplies.size === 0 ? {} : { card_replies: [...cardReplies] }),
      ...(syncFailedKeys.length === 0 ? {} : { sync_failed: syncFailedKeys }),
      ...(rowSyncFailures.size === 0 ? {} : { row_sync_failures: [...rowSyncFailures.values()] }),
      ...(heldRows.length === 0 ? {} : { held_links: heldRows }),
      // A deployed plugin parses only queued|started|answered, and answers a returned frame of a
      // queued command that it was not sent. An interrupted command may have run, so it is saved
      // as started, which that plugin answers with nothing and a restore reads as interrupted.
      commands: [...commands].map(([key, receipt]) => [
        key,
        receipt === "interrupted" ? "started" : receipt,
      ]),
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, { messageId, exact, attempt }]) => ({
        row,
        message_id: messageId,
        ...(exact ? { exact } : {}),
        ...(attempt === undefined ? {} : { attempt }),
      })),
    }
    return `${JSON.stringify(state)}\n`
  }

  const afterWrites = (persist: () => void | Promise<void>): Promise<void> => {
    const run = settled.then(persist)
    lastWrite = run
    settled = run.catch(() => undefined)
    return run
  }
  const write = (): Promise<void> => afterWrites(() => writeDurableStateFile(file, snapshot()))
  const saveStopRecords = stopRecordsSave(
    afterWrites,
    () => writeDurableStateFile(file, snapshot()),
    warn,
  )
  const confirm = async (key: string): Promise<void> => {
    const previous = receipts.get(key)
    const command = commands.get(key)
    const owedCardReply = cardReplies.get(key)
    // Confirmation settles the withdrawal, including the queued command that never ran.
    if (withdrawals.has(key) && command === "queued") rememberCommand(key, "answered")
    receipts.set(key, "confirmed")
    cardReplies.delete(key)
    if (previous === undefined) pruneReceipts()
    try {
      await write()
      confirmedTakes.delete(key)
      reopened.delete(key)
    } catch (error) {
      if (previous === undefined) receipts.delete(key)
      else receipts.set(key, previous)
      if (command !== undefined) commands.set(key, command)
      if (owedCardReply !== undefined) cardReplies.set(key, owedCardReply)
      throw error
    }
  }
  // Confirms the reservation of `key`. An attempt that holds none, such as one retired while its
  // native write was being posted, stays as it is.
  const confirmReceipt = (key: string): Promise<void> =>
    receipts.has(key) ? confirm(key) : settled
  // Confirms the refusal of `key`, which also answers a withdrawal that owed its Stop's answer
  // apart from the receipt (`afterWrite`): taken away in memory, and put back if the write fails.
  // Such a withdrawal keeps its receipt as it is; where the bounded history already dropped that
  // receipt, the refusal is confirmed as any other, so the answered withdrawal never reads as one
  // of an attempt never prepared.
  const confirmRefusal = async (key: string): Promise<void> => {
    const withdrawal = withdrawals.get(key)
    if (withdrawal?.afterWrite !== true) return confirm(key)
    const { afterWrite: _, ...answered } = withdrawal
    withdrawals.set(key, answered)
    try {
      await (receipts.has(key) ? write() : confirm(key))
    } catch (error) {
      const current = withdrawals.get(key)
      if (current !== undefined) withdrawals.set(key, { ...current, afterWrite: true })
      throw error
    }
  }
  // Records the native write of `key` in memory. A withdrawal recorded while the Send was still
  // unwritten owes its Stop's answer apart from the receipt from then on (`afterWrite`), keeping
  // its time and unnamed mark, and the next write saves both: whichever came first, a written row
  // the Stop withdrew owes it. Only the step from reserved marks it, so a write recorded again
  // after `confirmRefusal` answered the withdrawal owes nothing more.
  const recordWritten = (key: string): void => {
    const previous = receipts.get(key)
    if (previous === "confirmed") reopened.add(key)
    ownRowAnswers.delete(key)
    receipts.set(key, "written")
    const withdrawal = withdrawals.get(key)
    if (previous === "reserved" && withdrawal !== undefined && withdrawal.afterWrite !== true) {
      withdrawals.set(key, { ...withdrawal, afterWrite: true })
    }
  }

  /** The row syncs started, by attempt key (`syncRow`): one under way or that succeeded answers
   *  every later save of the write; one that rejected before any fsync is dropped, and the next
   *  save tries it again. A row a failed fsync may have dropped is held in `syncFailed` instead,
   *  which no save passes. */
  const rowSyncs = new Map<string, Promise<void>>()
  /** The writes recorded in memory whose row no sync has made durable yet: the file holds them
   *  reserved, so no saved "written" outlives a row that never reached the disk. */
  const unsynced = new Set<string>()
  const syncFailed = new Set(restored.sync_failed ?? [])
  /** The reservations whose row the Legion bridge said no sync has covered
   *  (`rowUnsyncedAtBridge`). In memory: the bridge keeps its own record of the row, and sends
   *  its line again until the router has answered it. */
  const bridgeUnsynced = new Set<string>()
  let bridgeSyncsRows = false
  const rowSyncFailures = new Map<string, RowSyncFailure>(
    (restored.row_sync_failures ?? []).map((failure) => [failure.file, failure]),
  )
  /** The failed fsyncs a row sync holds rows by: a failure is kept in memory first, so a turn
   *  file that cannot be written still holds its rows in this process. */
  const failures: RowSyncFailures = {
    of: (file) => rowSyncFailures.get(file),
    record(failure) {
      const before = rowSyncFailures.get(failure.file)
      rowSyncFailures.set(
        failure.file,
        before === undefined
          ? failure
          : {
              file: failure.file,
              size: Math.max(before.size, failure.size),
              directory: before.directory || failure.directory,
            },
      )
      return write()
    },
  }
  /** The row ids the write of attempt `key` may be under: its own (`inboxAttemptUUID`), its
   *  message's tag (`inboxUserUUID`), the row the bridge handed its line over again under
   *  (`saveRowUuid`), and each row this session recorded as its message's. */
  const syncRows = (key: string): ReadonlySet<string> => {
    const attempt = parseAttemptKey(key)
    if (attempt === undefined) return new Set()
    const candidates = new Set([inboxUserUUID(attempt.messageId)])
    if (attempt.attempt <= ATTEMPT_MAX) candidates.add(inboxAttemptUUID(attempt))
    const rehanded = rowUuids.get(key)
    if (rehanded !== undefined) candidates.add(rehanded)
    for (const [row, recorded] of rows) {
      if (recorded.messageId === attempt.messageId) candidates.add(row)
    }
    return candidates
  }
  /** The row ids that are the attempt `key`'s own row: under its own id (`inboxAttemptUUID`), and
   *  the one the bridge handed its line over again under (`saveRowUuid`). */
  const ownRows = (key: string): ReadonlySet<string> => {
    const attempt = parseAttemptKey(key)
    const own = new Set<string>()
    if (attempt !== undefined && attempt.attempt <= ATTEMPT_MAX) own.add(inboxAttemptUUID(attempt))
    const rehanded = rowUuids.get(key)
    if (rehanded !== undefined) own.add(rehanded)
    return own
  }
  /** Saves the native write of `key` recorded in memory, once its row is durable where this
   *  process syncs rows, or, where the bridge syncs them, once no failure an earlier process saved
   *  holds the row. A row a failed fsync may have dropped holds the write unknown and saves that,
   *  and rejects. */
  const saveWritten = (key: string): Promise<void> => {
    if (syncRow === undefined || (bridgeSyncsRows && rowSyncFailures.size === 0)) return write()
    let synced = rowSyncs.get(key)
    if (synced === undefined) {
      unsynced.add(key)
      const rows = syncRows(key)
      const check: Promise<"synced" | "failed"> = bridgeSyncsRows
        ? syncRow.held(rows, failures).then((held) => (held ? "failed" : "synced"))
        : syncRow.sync(rows, failures)
      synced = check.then(
        async (outcome) => {
          unsynced.delete(key)
          if (outcome === "synced") return
          syncFailed.add(key)
          if (receipts.get(key) === "written") {
            receipts.set(key, reopened.has(key) ? "confirmed" : "reserved")
          }
          await write().catch(() => undefined)
          throw new NativeRowUnsyncedError(key)
        },
        (error: unknown) => {
          rowSyncs.delete(key)
          throw error
        },
      )
      void synced.catch(() => undefined)
      rememberBoundedEntry(rowSyncs, key, synced, HANDLED_ATTEMPTS_MAX)
    }
    return synced.then(() => write())
  }

  const confirmCommand = async (key: string): Promise<void> => {
    const status = commands.get(key)
    rememberCommand(key, "answered")
    // A withdrawn command leaves its reservation to withdrawal recovery, not a command reply.
    const receipt = withdrawals.has(key) ? undefined : receipts.get(key)
    if (receipt !== undefined) receipts.set(key, "confirmed")
    try {
      await write()
    } catch (error) {
      if (commands.has(key)) commands.set(key, status ?? "queued")
      if (receipt !== undefined) receipts.set(key, receipt)
      throw error
    }
  }
  const writeUnknown = (key: string): boolean =>
    (legacyUnknown.has(key) ||
      legacyConflicts.has(key) ||
      syncFailed.has(key) ||
      bridgeUnsynced.has(key)) &&
    receipts.get(key) === "reserved"
  /** Whether no row or take of `key` counts its write in this process (`rowUnsyncedAtBridge`). */
  const rowHeld = (key: string): boolean => syncFailed.has(key) || bridgeUnsynced.has(key)
  const transcriptUnread = (key: string): boolean =>
    nativeUnknown.has(key) && receipts.get(key) === "reserved"
  const writeUntold = (key: string): boolean => transcriptUnread(key) || writeUnknown(key)
  const nativeWritten = (key: string): boolean =>
    !rowHeld(key) &&
    (receipts.get(key) === "written" ||
      (receipts.get(key) === "reserved" && recoverNative.has(key)))
  /** Whether the attempt `key` names may be held neither written nor unwritten (`legacyAnswer`,
   *  `stopLeftUnknown`, `legacyConflict`): reserved, no Stop withdrew it, and not counted written. */
  const mayMarkUnknown = (key: string): boolean =>
    receipts.get(key) === "reserved" && !withdrawals.has(key) && !recoverNative.has(key)
  const handle = (key: string, late?: LateAcceptReason): Promise<void> => {
    rememberHandled(key)
    if (!receipts.has(key)) receipts.set(key, "reserved")
    if (late !== undefined) lateAccepts.set(key, late)
    pruneReceipts()
    return write()
  }
  // A Stop covered each of these while a write of the process before this one held its line, and
  // that process ended before the write did: the bridge may still hold the line, so it is left
  // unknown as the end of that write unanswered would leave it (`coverUnanswered`).
  for (const [key, since] of covered) {
    if (restoredRows.has(key)) leaveUnknown(key, since)
  }
  covered.clear()
  return {
    kind: "receipt",
    receiptFacts: (key) => ({
      unknown: writeUntold(key),
      withdrawn: withdrawals.has(key),
      written: nativeWritten(key),
      confirmed: receipts.get(key) === "confirmed",
    }),
    handled: (key) => handled.has(key),
    handledBeforeReceipts: (key) => beforeReceipts.has(key),
    recordBeforeReceipts(key) {
      const recorded = beforeReceipts.has(key)
      rememberHandled(key)
      beforeReceipts.add(key)
      return write().catch((error: unknown) => {
        if (!recorded) beforeReceipts.delete(key)
        throw error
      })
    },
    handle,
    handleWithoutReservation(key) {
      rememberHandled(key)
      return write()
    },
    handleAwaitingTake(key, late) {
      takePending.add(key)
      return handle(key, late)
    },
    lateAccept: (key) => (standing(key) ? lateAccepts.get(key) : undefined),
    oweHandoff(key) {
      if (!standing(key) || handoffsOwed.has(key)) return settled
      handoffsOwed.add(key)
      return write().catch((error: unknown) => {
        handoffsOwed.delete(key)
        throw error
      })
    },
    handoffOwed: (key) => standing(key) && handoffsOwed.has(key),
    takePending: awaitsTake,
    confirmTake(key) {
      if (!receipts.has(key) || receipts.get(key) === "confirmed") return settled
      confirmedTakes.add(key)
      takePending.delete(key)
      return write()
    },
    confirmCannotTell(key) {
      if (!receipts.has(key)) return settled
      const added = !ownRowAnswers.has(key)
      ownRowAnswers.add(key)
      return confirm(key).catch((error: unknown) => {
        if (added) ownRowAnswers.delete(key)
        throw error
      })
    },
    cannotTellRow: (row) =>
      [...ownRowAnswers].find((key) => !rowHeld(key) && ownRows(key).has(row)),
    supersedable: () => [...ownRowAnswers].filter((key) => !rowHeld(key)),
    rowLanded: (key) =>
      syncRow === undefined ? Promise.resolve(false) : syncRow.holds(() => ownRows(key)),
    canRecover: standing,
    async retireReservation(key) {
      const previous = receipts.get(key)
      if (previous === undefined) return settled
      // Only `handle` makes a reservation, so the attempt was handled. A withdrawn attempt whose
      // handled mark the bounded history already dropped gets it back, the newest entry: with
      // neither mark nor receipt, its withdrawal would read as one of an attempt never
      // prepared, owed its refusal again. The mark stays where the write fails, being true.
      if (!handled.has(key) && withdrawals.has(key)) rememberHandled(key)
      receipts.delete(key)
      try {
        await write()
        confirmedTakes.delete(key)
        forgetReservation(key)
      } catch (error) {
        receipts.set(key, previous)
        throw error
      }
    },
    hostQueued: (key) => hostQueued.has(key),
    queuedAtHost(key) {
      rememberBounded(hostQueued, key, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    withdrawal: (key) => withdrawals.get(key)?.reason,
    withdrawalRestored: (key) => withdrawals.get(key)?.restored === true,
    withdrawnAttempts: () => [...withdrawals.keys()],
    stopAnswerDue(key) {
      const withdrawal = withdrawals.get(key)
      if (withdrawal === undefined) return undefined
      if (withdrawal.afterWrite !== true) {
        const receipt = receipts.get(key)
        if (receipt === undefined ? handled.has(key) : receipt !== "reserved") return undefined
      }
      return withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? { owed: "at-once" }
        : { owed: "after-window", recordedAt: withdrawal.recordedAt }
    },
    now,
    withdraw(key, reason) {
      const previous = withdrawals.get(key)
      // A withdrawal made again keeps the time it was first given, or none, so re-recording it
      // never extends the window of the Stop answer that may name it.
      const recordedAt = previous === undefined ? now() : previous.recordedAt
      // A new withdrawal of an attempt whose receipt no longer says the Send is unwritten owes the
      // Stop's answer apart from that receipt; one made again keeps what the first said.
      const receipt = receipts.get(key)
      const afterWrite =
        previous === undefined
          ? receipt === "written" || receipt === "confirmed"
          : previous.afterWrite === true
      withdrawals.set(key, {
        reason,
        ...(recordedAt === undefined ? {} : { recordedAt }),
        ...(previous?.unnamed === true ? { unnamed: true as const } : {}),
        ...(previous?.restored === true ? { restored: true as const } : {}),
        ...(afterWrite ? { afterWrite: true as const } : {}),
      })
      pruneWithdrawals()
      return saveStopRecords()
    },
    withdrawalUnnamed(key) {
      const withdrawal = withdrawals.get(key)
      if (withdrawal === undefined || withdrawal.unnamed === true) return
      withdrawals.set(key, { ...withdrawal, unnamed: true })
      // The file then gives the withdrawal no time. A write that fails leaves the time, and a
      // restart then reads the answer owed once its window has passed rather than at once. A mark
      // made before the shared write starts rides it; one made after queues the next.
      if (withdrawal.recordedAt === undefined || unnamedWrite !== undefined) return
      unnamedWrite = afterWrites(() => {
        unnamedWrite = undefined
        return writeDurableStateFile(file, snapshot())
      })
      void unnamedWrite.catch(() => undefined)
    },
    receiptAttempts: () =>
      [...receipts].filter(([, status]) => status !== "confirmed").map(([key]) => key),
    confirmReceipt,
    confirmRefusal,
    receiptConfirmed: (key) => receipts.get(key) === "confirmed",
    nativeWritten,
    nativeUnknown: writeUntold,
    transcriptUnread,
    writeUnknown,
    rowUnsynced: (key) => rowHeld(key) && receipts.get(key) === "reserved",
    async rowDropped(key) {
      if (syncFailed.has(key)) return true
      if (syncRow === undefined || rowSyncFailures.size === 0) return false
      if (!(await syncRow.held(syncRows(key), failures))) return false
      syncFailed.add(key)
      return true
    },
    leaveRowSyncToBridge() {
      bridgeSyncsRows = true
      for (const [key, receipt] of receipts) {
        if ((receipt === "reserved" || receipt === "written") && !confirmedTakes.has(key)) {
          takePending.add(key)
        }
      }
    },
    rowUnsyncedAtBridge(key) {
      const receipt = receipts.get(key)
      if (receipt !== "reserved" && receipt !== "written") return settled
      bridgeUnsynced.add(key)
      receipts.set(key, "reserved")
      return write()
    },
    legacyUnknown: (key) => legacyUnknown.has(key) && receipts.get(key) === "reserved",
    acceptLegacyRow(key) {
      if (!legacyUnknown.has(key)) return false
      // A Stop's mark is no evidence of a write: where no row or answer under the message's tag
      // was seen, a thread that holds this one attempt proves nothing of it.
      const tag = restoredRows.get(key)?.legacy
      if (stopUnknown.has(key) && (tag === undefined || !seenTags.has(tag))) return false
      writeProvedByOwnEvidence(key)
      return true
    },
    legacyAnswer(key) {
      const tag = messageTag(key)
      if (tag !== undefined && restoredByLegacyRow.has(tag)) seenTags.add(tag)
      if (mayMarkUnknown(key)) legacyUnknown.add(key)
    },
    stopLeftUnknown(key) {
      if (!mayMarkUnknown(key)) return Promise.resolve()
      leaveUnknown(key)
      return saveStopRecords()
    },
    leftUnknownByStop: (key) => stopUnknown.has(key) && receipts.get(key) === "reserved",
    stopCovered(unknown, coveredNow) {
      for (const { key, since } of unknown) leaveUnknown(key, since ?? unanswered.get(key))
      for (const { key, since } of coveredNow) {
        rememberBoundedEntry(covered, key, since, HANDLED_ATTEMPTS_MAX)
      }
      return unknown.length === 0 && coveredNow.length === 0 ? settled : saveStopRecords()
    },
    coveredByStop: (key) => covered.has(key),
    uncover(key) {
      covered.delete(key)
    },
    coverUnanswered(key) {
      const since = covered.get(key)
      if (since === undefined) return settled
      covered.delete(key)
      leaveUnknown(key, since)
      return write()
    },
    legacyConflict(key) {
      if (!mayMarkUnknown(key) || legacyConflicts.has(key)) return
      legacyConflicts.set(key, messageTag(key))
    },
    nativeRow(uuid) {
      const own = restoredByRow.get(uuid)
      if (own !== undefined) writeProvedByOwnEvidence(own)
      // A read of the transcript still under way may hold an attempt's own row, so a row of an
      // earlier release leaves that read to settle it (`nativeUnknown`) as well.
      const tagged = restoredByLegacyRow.get(uuid)
      if (tagged !== undefined) seenTags.add(uuid)
      for (const key of tagged ?? []) {
        if (!withdrawals.has(key) && !recoverNative.has(key)) legacyUnknown.add(key)
      }
      for (const [key, tag] of legacyConflicts) {
        if (tag === uuid) legacyUnknown.add(key)
      }
    },
    readNativeWrites() {
      const read = readNative
      if (read === undefined || (nativeUnknown.size === 0 && !lateRowsUnknown)) return undefined
      readingNative ??= Promise.resolve()
        .then(read)
        .then((rows) => {
          takeRows(rows, nativeUnknown)
          takeLateRows(rows)
          nativeUnknown.clear()
          lateRowsUnknown = false
          readNative = undefined
        })
        .finally(() => {
          readingNative = undefined
        })
      return readingNative
    },
    lateRowRead: (uuid) => lateRowsRead.has(uuid),
    newWrittenEvidence() {
      // Each attempt here was counted written by evidence of its own (`countWritten`), a count
      // this state never takes back, so its take is owed, withdrawn or not.
      const keys = [...newlyWritten]
      newlyWritten.clear()
      return keys
    },
    recordNativeWrite(key) {
      if (!standing(key) && !ownRowAnswers.has(key)) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      recordWritten(key)
      return saveWritten(key)
    },
    settleNativeWrite(key, receipt, recorded) {
      const pending = confirmingNative.get(key)
      if (pending !== undefined) return pending
      if (!standing(key) && !ownRowAnswers.has(key)) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      if (takePending.has(key)) {
        recordWritten(key)
        return recorded ?? saveWritten(key)
      }
      const confirmation = (async () => {
        recordWritten(key)
        // Write again after a failed persistence attempt, even when the evidence is in memory.
        await (recorded ?? saveWritten(key))
        await receipt()
        await confirmReceipt(key)
      })().finally(() => confirmingNative.delete(key))
      confirmingNative.set(key, confirmation)
      return confirmation
    },
    unrecordNativeWrite(key) {
      unsynced.delete(key)
      if (receipts.get(key) === "written") receipts.set(key, "reserved")
    },
    command: (key) => commands.get(key),
    commandReplyPending: (key) => commandReplies.has(key),
    queueCommand(key) {
      rememberCommand(key, "queued")
      return write()
    },
    startCommand(key, mayStart, handoff) {
      return afterWrites(() => {
        if (
          !mayStart() ||
          withdrawals.has(key) ||
          receipts.get(key) === "written" ||
          receipts.get(key) === "confirmed" ||
          commands.get(key) !== "queued"
        )
          return
        rememberCommand(key, "started")
        try {
          // Do not yield between recording the start and handing the command to the host.
          writeDurableStateFileSync(file, snapshot())
        } catch (error) {
          commands.set(key, "queued")
          throw error
        }
        handoff()
      })
    },
    async settleCommand(key, reply) {
      const status = commands.get(key)
      if (status === "started" || status === "answered") return true
      commandReplies.add(key)
      try {
        rememberCommand(key, status === "interrupted" ? status : "queued")
        // The previous queue write may have failed after recording the receipt in memory.
        await write()
        // A command a Stop withdrew never ran, and gets no reply here: Dispatch is told of it by
        // the Stop's answer, which the recovery of its withdrawal finishes where it is owed
        // (`stopAnswerDue`), so its reservation stays for that recovery.
        const withdrawnCommand = withdrawals.has(key)
        if (!withdrawnCommand && !(await reply())) return false
        await confirmCommand(key)
        return true
      } finally {
        commandReplies.delete(key)
      }
    },
    confirmCommand,
    messageOf: (row) => {
      const recorded = rows.get(row)
      if (recorded !== undefined) return recorded.messageId
      const key =
        rowUuidAttempts.get(row) ?? restoredByRow.get(row) ?? restoredByLegacyRow.get(row)?.[0]
      return key === undefined ? undefined : parseAttemptKey(key)?.messageId
    },
    deliveredRowLink(messageId) {
      let link: RowLink | undefined
      for (const [row, recorded] of rows) {
        if (recorded.messageId !== messageId) continue
        if (recorded.exact || rowNamesMessage(row, messageId)) return "identity"
        link = "words"
      }
      if (link !== undefined) return link
      for (const keys of heldLinks.values()) {
        for (const key of keys) {
          if (standing(key) && parseAttemptKey(key)?.messageId === messageId) return "words"
        }
      }
      return undefined
    },
    linkRow(row, key) {
      const keys = heldLinks.get(row)
      if (keys?.has(key) === true) return settled
      if (keys === undefined) heldLinks.set(row, new Set([key]))
      else keys.add(key)
      return write()
    },
    unlinkRow(row, key) {
      const keys = heldLinks.get(row)
      if (keys?.delete(key) !== true) return settled
      if (keys.size === 0) heldLinks.delete(row)
      return write()
    },
    endRowLinks: (row) => (heldLinks.delete(row) ? write() : settled),
    restoredRowLinks: () =>
      restoredLinks.filter(([key, row]) => standing(key) && heldLinks.get(row)?.has(key) === true),
    rowHeldFor: (key) => standing(key) && [...heldLinks.values()].some((keys) => keys.has(key)),
    bridgeMayHold: (key) =>
      (restoredRows.has(key) || unanswered.has(key)) && receipts.get(key) === "reserved",
    lineUnanswered(key, since) {
      rememberBoundedEntry(unanswered, key, since, HANDLED_ATTEMPTS_MAX)
    },
    handOver(key, since) {
      if (receipts.get(key) !== "reserved") return settled
      const previous = handedWaitStarts.get(key)
      rememberBoundedEntry(handedWaitStarts, key, since, HANDLED_ATTEMPTS_MAX)
      return write().catch((error: unknown) => {
        if (handedWaitStarts.get(key) === since) {
          if (previous === undefined) handedWaitStarts.delete(key)
          else handedWaitStarts.set(key, previous)
        }
        throw error
      })
    },
    handedSince: (key) =>
      receipts.get(key) === "reserved" ? handedWaitStarts.get(key) : undefined,
    unknownSince: (key) =>
      stopUnknown.has(key) && receipts.get(key) === "reserved" ? unknownSince.get(key) : undefined,
    unansweredCommands: () =>
      [...commands].filter(
        ([key, status]) =>
          recoveryKeys.has(key) && (status === "queued" || status === "interrupted"),
      ),
    delivered(row, messageId, link, key) {
      // The router records a recovered composer prompt's row twice: from the write
      // (`recordRecovered`, `./user-turn-router`) and from the mod's append stamped as the message
      // (`observe`). A second call for a pair has nothing to add unless it carries the identity, or
      // the attempt, the first lacked. Each caller sees the actual write result, including a
      // failure to persist it.
      const exact = link === "identity" && !rowNamesMessage(row, messageId)
      const attempt = exact ? key : undefined
      const recorded = rows.get(row)
      const held = heldLinks.delete(row)
      if (
        !held &&
        recorded?.messageId === messageId &&
        (recorded.exact || !exact) &&
        (attempt === undefined || recorded.attempt === attempt)
      ) {
        return lastWrite
      }
      rememberBoundedEntry(
        rows,
        row,
        { messageId, exact, ...(attempt === undefined ? {} : { attempt }) },
        DELIVERED_ROWS_MAX,
      )
      return write()
    },
    identityRowOf(key) {
      const attempt = parseAttemptKey(key)
      if (attempt === undefined) return undefined
      for (const [row, recorded] of rows) {
        if (recorded.messageId !== attempt.messageId) continue
        if (
          recorded.exact
            ? recorded.attempt === key
            : attemptOfInboxRow(attempt.messageId, row)?.attempt === attempt.attempt ||
              rowUuidAttempts.get(row) === key
        ) {
          return row
        }
      }
      return undefined
    },
    unkeyedRowOf(messageId) {
      for (const [row, recorded] of rows) {
        if (recorded.messageId === messageId && recorded.exact && recorded.attempt === undefined) {
          return row
        }
      }
      return undefined
    },
    inboxHolds: () => inboxHolds,
    inboxHeld: () => inboxHeld,
    saveInboxHolds(holds, held) {
      inboxHolds = holds
      inboxHeld = held
      return write()
    },
    lateWrites: () => lateWrites,
    saveLateWrites(watches) {
      lateWrites = watches
      return write()
    },
    oweGivenUpReply(key, drop) {
      givenUp.set(key, drop)
      return write()
    },
    givenUpReply: (key) => (owesGivenUp(key) ? givenUp.get(key) : undefined),
    oweCardReply(key, reply) {
      cardReplies.set(key, reply)
      return write()
    },
    owedCardReplies: () => [...cardReplies.keys()],
    cardReply: (key) => cardReplies.get(key),
    forgoCardReply(key) {
      return cardReplies.delete(key) ? write() : settled
    },
    rowUuid: (key) => rowUuids.get(key),
    rowUuidAttempt: (row) => rowUuidAttempts.get(row),
    saveRowUuid(key, row) {
      const previous = rowUuids.get(key)
      if (previous !== undefined) rowUuidAttempts.delete(previous)
      rowUuids.set(key, row)
      rowUuidAttempts.set(row, key)
      // A restart still needs the row of a reservation that waits for its receipt.
      for (const [held, heldRow] of rowUuids) {
        if (rowUuids.size <= DELIVERED_ROWS_MAX) break
        const receipt = receipts.get(held)
        if (receipt === "reserved" || receipt === "written") continue
        rowUuids.delete(held)
        rowUuidAttempts.delete(heldRow)
      }
      return write()
    },
    idle: () => settled,
  }
}

/** Whether one of `entries`, or anything under one that is a directory, shows activity inside
 *  STATE_FILE_MAX_AGE_MS, or cannot be read: nothing read after either can change that, so the
 *  rest is not read. An entry that is gone shows nothing. */
async function activeOrUnreadable(entries: string[]): Promise<boolean> {
  for (let index = 0; index < entries.length; index++) {
    const file = entries[index]
    if (file === undefined) continue
    try {
      const info = await lstat(file)
      const touched = Math.max(info.mtimeMs, info.isFile() ? info.atimeMs : 0)
      if (Date.now() - touched <= STATE_FILE_MAX_AGE_MS) return true
      if (info.isDirectory()) {
        for (const name of await readdir(file)) entries.push(join(file, name))
      }
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      return true
    }
  }
  return false
}

/** Takes have no age limit of their own: an as-of cut can keep an old message relevant.
 *  Remove them only with an untouched session's turns state. Cached/cut answers count as
 *  activity too, but are never removed here: a later token can impose that old cut afresh.
 *  After full cleanup an old targeted item has no local take and is excluded again, except a
 *  queued Codex take: its record lives in the Codex inbox's `sent/`, which this sweep keeps, so
 *  the take is recorded again when a resumed session's follower reads its rollout. */
export async function pruneStaleSessionTurns(stateDirectory: string): Promise<void> {
  const directory = join(stateDirectory, TURNS_DIRECTORY)
  const names = await readdir(directory).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  const sessions = new Map<string, string[]>()
  for (const name of names) {
    const suffix = SESSION_ENTRY_SUFFIXES.find((ending) => name.endsWith(ending))
    if (suffix === undefined) {
      const file = join(directory, name)
      if (await writtenLongAgo(file)) await rm(file, { recursive: true, force: true })
      continue
    }
    const encoded = name.slice(0, -suffix.length)
    const files = sessions.get(encoded) ?? []
    files.push(join(directory, name))
    sessions.set(encoded, files)
  }
  for (const [encoded, files] of sessions) {
    const sessionId = decodeURIComponent(encoded)
    // The session's own entries first; its Dispatch state directory is listed only when none of
    // them keeps the session.
    if (
      await activeOrUnreadable([
        ...files,
        replayStateFile(stateDirectory, sessionId),
        roleStateFile(stateDirectory, sessionId),
        sessionTitleFile(stateDirectory, sessionId),
      ])
    ) {
      continue
    }
    let dispatchEntries: string[]
    try {
      const dispatchState = sessionDirectory(process.env, sessionId)
      dispatchEntries = (
        await readdir(dispatchState).catch((error: unknown) => {
          if (hasErrnoCode(error, "ENOENT")) return []
          throw error
        })
      ).map((name) => join(dispatchState, name))
    } catch {
      // Cannot establish the session's last activity: keep its take evidence.
      continue
    }
    if (await activeOrUnreadable(dispatchEntries)) continue
    for (const file of files) await rm(file, { recursive: true, force: true })
  }
}
