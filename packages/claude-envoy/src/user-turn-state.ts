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
//   - each row a terminal session's router holds while Sends of its words write, linked by its
//     words to each such Send's attempt (`linkRow`) until the hold ends, so a restart meanwhile
//     reads each as a Send whose arrival cannot be told rather than hand it over again, and the
//     restored process answers each such Send so (`restoredRowLinks`). Such a link tags no row and
//     is no take.
//   - native-write evidence for reservations whose receipt still needs confirmation. It is
//     separate from the bounded row history, so pruning rows cannot force another host handoff.
//     A restored plain reservation also counts as written where Claude Code's transcript, or a
//     live row after the restore, holds the user row a guarded Legion bridge wrote for its own
//     attempt (`inboxAttemptUUID`): a person's Send, or a card of that same attempt. A row an
//     earlier release, or a bridge without the guard, wrote names the message alone
//     (`inboxUserUUID`), and can be any attempt's, a later attempt's card included; so can such a
//     bridge's answer `taken`. Neither counts an attempt as written: each reserved attempt of the
//     message with no row of its own stays unknown (`legacyUnknown`) until Dispatch's thread of
//     the message shows it holds that one attempt. A guarded bridge's hold of an attempt's line
//     for such a row or line (`legacyConflict`) leaves the attempt unknown too, and is no write
//     whatever the thread holds. This evidence stays in memory and is never saved as an
//     attempt's own write. Claude Code has each restored Send it counts written, and each Send a
//     guarded bridge held back that a row and the thread then prove written; no answer of the
//     bridge is sure to have recorded the take of either, so the router records that Send's take
//     once (`newWrittenEvidence`). A take marker is written once (`recordTakenMessage` ignores one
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
//   - the person's Sends whose line the Legion bridge answered `transcript_unread`, or named in its
//     `transcript_unread` receipts line, which the router watches for the Send's own row and the
//     bridge's later `settled` line (`LateWrite`), with whether each has come, so a restarted
//     server posts the write receipt once that settled line has, before the restart or after it.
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
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import type { LateAcceptReason, StopAnswerDue } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey, parseAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import {
  ATTEMPT_STATES,
  type AttemptRecord,
  type AttemptView,
  CANNOT_TELL_CAUSES,
  type CannotTellCause,
  decide,
  NO_COMMAND,
  ROW_NAMINGS,
  type RowNaming,
  supersedesCannotTell,
} from "./attempt-record"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import type { NativeRowSync, RowSyncFailure, RowSyncFailures } from "./claude-transcript"
import { ATTEMPT_MAX, attemptOfInboxRow, inboxAttemptUUID, inboxUserUUID } from "./inbox-uuid"
import type { InboxDrop, InboxHeldLines, InboxHold } from "./legion-inbox"
import { replayStateFile } from "./replay-state"
import { roleStateFile } from "./session-identity"
import {
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeAtomicStateFile,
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
/** One attempt's record (`./attempt-record`) as the file holds it. */
const AttemptRecordSchema = z.object({
  key: z.string(),
  state: z.enum(ATTEMPT_STATES),
  row: z.string().optional(),
  named: z.enum(ROW_NAMINGS).optional(),
  links: z.array(z.string()).optional(),
  posted: z.boolean().optional(),
  cause: z.enum(CANNOT_TELL_CAUSES).optional(),
})
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])
type CommandReceipt = z.infer<typeof CommandReceiptSchema> | "interrupted"
const ReceiptLifecycleSchema = z.enum(["reserved", "written", "confirmed"])
type ReceiptLifecycle = z.infer<typeof ReceiptLifecycleSchema>

/** A Stop's withdrawal of an attempt: the reason it gave (`UserTurnState.withdrawal`), when it was
 *  first recorded, on the state's clock, by this process or one before it, whether no answer of
 *  the Stop names it (`withdrawalUnnamed`), whether the restore read it back from the file
 *  (`withdrawalRestored`), and whether the attempt's native write is recorded, before the
 *  withdrawal or after it, which owes its Stop's answer apart from that receipt until Dispatch is
 *  seen holding the answer (`afterWrite`, `confirmRefusal`). One no answer of its Stop names is
 *  read back with no time. */
interface Withdrawal {
  readonly reason: string
  readonly recordedAt?: number
  readonly unnamed?: true
  readonly restored?: true
  readonly afterWrite?: true
}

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
 * take until that receipt is confirmed, so a restart needs no second settled line.
 * A reader of an earlier release ignores `take_confirmed` and waits for the bridge's take again.
 * `late_writes` names the watched Sends answered `transcript_unread`; a reader of an earlier
 * release ignores it and writes none, so after a rollback those Sends keep their cannot-tell reply.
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
 * `held_links` names each row a terminal session's router holds while Sends of its words write,
 * once for each such Send's attempt it is linked to by its words (`linkRow`). It is no row of
 * `rows`, which a reader of every release takes as the message's take. A reader of an earlier
 * release ignores it, and its rewrite of the file drops it, so a restart after that rewrite hands
 * such a Send over again, as that release itself does.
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
  /** The reason each reservation's first accept stated for coming late, as
   *  `[attempt key, reason]` (`UserTurnState.lateAccept`). */
  late_accepts: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Reservations Dispatch answered with their handoff pending (`UserTurnState.handoffOwed`). */
  handoff_pending: z.array(z.string()).optional(),
  /** Reservations whose native write's receipt waits for the Legion bridge's durable take of their
   *  line (`UserTurnState.takePending`). */
  take_pending: z.array(z.string()).optional(),
  /** A saved bridge take keeps its write-receipt retry from waiting for a second settled line. */
  take_confirmed: z.array(z.string()).optional(),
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
  /** The rows held while terminal Sends of their words write, once for each such Send's attempt
   *  (`UserTurnState.linkRow`), as `[attempt key, row id]`. Written beside `attempts` for an
   *  earlier release to read; read only from a file that holds no `attempts`. */
  held_links: z.array(z.tuple([z.string(), z.string()])).optional(),
  /** Each attempt's record (`./attempt-record`), in a terminal session and a pane whose bridge
   *  takes no receipts. Where it is present, it is what the restore reads of each attempt, and
   *  `receipt_states`, `held_links` and the rows' `attempt` beside it are for an earlier release. */
  attempts: z.array(AttemptRecordSchema).optional(),
})

export type UserTurnStateFile = z.infer<typeof UserTurnStateSchema>

/** How the writer of a delivered row tied it to its Dispatch message (`UserTurnState.delivered`):
 *  by identity, as the row id the Legion bridge wrote the message's line under, the row Claude
 *  Code's mod returned for the write or recovered, or a stamp its writer put on the row's event
 *  naming the message (`ModEvent`'s `dispatchMessageId`); or by its words alone, which another
 *  input can say too. */
export type RowLink = "identity" | "words"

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

export interface UserTurnState {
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
  /** Records the attempt `key` as handled, as `handle` does, for a Legion bridge that takes
   *  receipts (`INBOX_RECEIPTS_VARIABLE`, `./legion-inbox`): the receipt of its native write waits
   *  for the bridge's durable take of its line (`takePending`). */
  handleAwaitingTake(key: string, late?: LateAcceptReason): Promise<void>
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
   *  to recover. An attempt that holds no reservation is left as it is. A withdrawal that owes its
   *  Stop's answer apart from the receipt still owes it (`stopAnswerDue`). */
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
  /** Records that a Stop left the reserved attempt `key` names unknown (`legacyUnknown`): its
   *  transcript read failed (`transcriptUnread`), and another attempt of the message may own the
   *  line the bridge withdrew. A later read, or a live row, that finds its own row counts it
   *  written and drops the mark, and a read that finds none leaves it unknown, also after a
   *  restart. Resolves once the mark is saved; a failed write leaves it in memory. A withdrawn
   *  attempt, and one already counted written, is left as it is. */
  stopLeftUnknown(key: string): Promise<void>
  /** Whether the reservation `key` names is still reserved and a Stop left it unknown
   *  (`stopLeftUnknown`), in this process or before a restart, and no row of its own or proof of
   *  its write has settled it since. */
  leftUnknownByStop(key: string): boolean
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
   *  attempt is left as it is. */
  nativeRow(uuid: string): void
  /** Reads Claude Code's transcript again where the restore's read failed: each restored
   *  reservation whose own row, or row the bridge handed its line over again under (`rowUuid`),
   *  it holds counts as written (`newWrittenEvidence`), and loses a Stop's mark of it, one with
   *  only a row under its message's tag becomes unknown (`legacyUnknown`), and every other one is
   *  known unwritten unless a Stop left it unknown (`stopLeftUnknown`); each watched Send whose row
   *  it holds is one `lateRowRead` names. Reads that overlap share one. A failed read rejects and
   *  changes nothing. Undefined where neither a restored reservation nor a watched Send waits on a
   *  read. */
  readNativeWrites(): Promise<void> | undefined
  /** The reservations counted written since the last call, each named once, that were still
   *  reserved when counted and that no Stop withdrew, and whose take no answer of the bridge is
   *  sure to have recorded: a restored plain reservation, by its own row, which the restore's read
   *  of Claude Code's transcript, a later read (`readNativeWrites`) or a live row (`nativeRow`)
   *  found, or by a row or answer under its message's tag that Dispatch's thread proved its own
   *  (`acceptLegacyRow`); and a reservation whose line a guarded bridge held back
   *  (`legacyConflict`), by such a proved row. Claude Code has each such Send, so the router
   *  records its take. A bridge's answer can record it as well: a restored Send the restore's read
   *  did not find is handed to the bridge again, and its row can come before the answer `taken`.
   *  That second record costs nothing, since a take marker is written once
   *  (`recordTakenMessage`). */
  newWrittenEvidence(): readonly string[]
  /** Records positive native evidence of the attempt `key` names at once, in memory and then on
   *  disk, without posting its receipt. An attempt that holds no reservation, or whose outcome
   *  Dispatch holds, is left as it is. A Stop's withdrawal of the attempt recorded before the
   *  write then owes its answer apart from the receipt, as one recorded after it does
   *  (`stopAnswerDue`), and is saved so with the evidence. A write that fails rejects and leaves
   *  both in memory, and the next write saves them: `settleNativeWrite` writes again before it
   *  posts the receipt. Where the host syncs rows (`NativeRowSync`), the disk holds the write only
   *  once the Send's transcript row is durable; a row that a failed fsync may have dropped
   *  rejects with `NativeRowUnsyncedError` and holds the write unknown (`writeUnknown`) for good. */
  recordNativeWrite(key: string): Promise<void>
  /** Persists a native write before confirming it, sharing an in-flight or successful receipt,
   *  and marks a withdrawal of the attempt as `recordNativeWrite` does. An observer that already
   *  started `recordNativeWrite` supplies that same promise as `recorded`, so confirmation waits
   *  for the record without writing the evidence twice. While the receipt waits for the Legion
   *  bridge's take (`takePending`), it records the write and posts nothing. The receipt is posted
   *  only after the write is saved, so after its row's sync, and never for a row a failed fsync
   *  may have dropped. */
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
   *  record takes the row (`AttemptRecord.row`): by its words, or by identity, named by the attempt
   *  where the row's id or its writer names it and by the message where only the message's tag
   *  does. A second record of the same pair adds nothing, unless it ties a row first linked by
   *  words to the message by identity. */
  delivered(row: string, messageId: string, link: RowLink, key?: string): Promise<void>
  /** A row of the message `messageId` recorded by identity that no record rests on: one the mod
   *  stamped as the message alone, as a card's own row (`observe` in `./user-turn-router`), or an
   *  exact row an earlier release wrote with no attempt. Undefined where none is recorded. */
  unkeyedRowOf(messageId: string): string | undefined
  /** What the attempt `key` came to, as `decide` (`./attempt-record`) reads it: its record, or a
   *  Stop's withdrawal or an owed give-up beside it; an unknown write as `cannot-tell` owed; and, for
   *  a record before its answer that rests on no row, a row its message holds that no record rests
   *  on, marked `fromMessage`. Undefined where the attempt holds no record and no withdrawal. */
  view(key: string): AttemptView | undefined
  /** The attempt's own row id (`inboxAttemptUUID`), where it has one. */
  ownId(key: string): string | undefined
  /** Whether a sync of the row of attempt `key` runs in this process (`recordNativeWrite`). */
  rowSyncing(key: string): boolean
  /** The attempt whose record is `cannot-tell` resting on its own row `row`
   *  (`supersedesCannotTell`), which a sync that finds `row` durable moves to `written`. */
  cannotTellRow(row: string): string | undefined
  /** Saves the record of the reserved attempt `key` as `handed`, before its hand-over. A save that
   *  fails rejects and leaves the record reserved. */
  handOver(key: string): Promise<void>
  /** Saves the record of the handed attempt `key` as reserved again, its links dropped: its write
   *  was rejected with no reply. */
  unhand(key: string): Promise<void>
  /** Saves the record of the handed attempt `key` as `prompt-taken`, before its frame's
   *  acknowledgement: the mod took the Send as a prompt. A save that fails rejects and keeps the
   *  state in memory, which a redelivered frame saves again; a record already `prompt-taken` is
   *  saved again. */
  promptTaken(key: string): Promise<void>
  /** Saves the record of the attempt `key` as `cannot-tell`, owed for `cause`, before its reply
   *  posts. A save that fails rejects and puts the record back. An answered record is left as it
   *  is. */
  oweCannotTell(key: string, cause: CannotTellCause): Promise<void>
  /** Saves the record of the attempt `key` as `refused`, owed, before its refusal posts. */
  oweRefusal(key: string): Promise<void>
  /** Ends the open cannot-tell answer of the attempt `key` given for want of a readable thread
   *  (`thread-unread`) as a final one for `cause`, keeping whether its reply is posted: a read that
   *  showed another attempt (`threads`), or a read that proved this attempt whose row the sync
   *  found missing (`missing`). A save that fails rejects and puts the record back. */
  closeCannotTell(key: string, cause: "threads" | "missing"): Promise<void>
  /** Rests the record of the attempt `key`, before its answer and on no row, on the row `row` its
   *  message holds (`unkeyedRowOf`), named by the message: Dispatch's thread proved the message
   *  holds this one attempt, so the take syncs that row, or it could not be read, so the
   *  cannot-tell answer rests on that row. In memory; the next save carries it. */
  takeRowFor(key: string, row: string): void
  /** Takes a read of Dispatch's thread that proved the attempt `key` alone for the row its
   *  cannot-tell answer rests on for want of a readable thread (`thread-unread`), so a sync that
   *  finds that row durable supersedes the answer (`supersedesCannotTell`). In memory. */
  proveThread(key: string): void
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
  /** Links the row `row`, which a terminal session's router holds while Sends of its words write
   *  and may be any of theirs, to the attempt `key` of one of those Sends, by its words: in memory
   *  at once, then on disk (`held_links`), so a restart before the hold ends finds a row linked to
   *  that Send by its words (`deliveredRowLink`). A link is no row of the message (`messageOf`) and
   *  no take, and it stands only while its attempt's reservation does. */
  linkRow(row: string, key: string): Promise<void>
  /** Drops the link of the row `row` to the attempt `key` (`linkRow`), and no other. */
  unlinkRow(row: string, key: string): Promise<void>
  /** Drops every link of the row `row` (`linkRow`), as where its hold ended with the row going to
   *  no Send. */
  endRowLinks(row: string): Promise<void>
  /** Resolves once every write queued so far has landed. It returns the same promise until a new
   *  write is queued, which a router's `idle` reads to tell that nothing was queued meanwhile
   *  (`routerWrites`, `./user-turn-router`). */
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
   *  resolves once the file holding it is in place. The withdrawals made before that write starts
   *  share it. A write that fails rejects each of them and takes each back, so `withdrawal` no
   *  longer reads it: the Send goes on as if no Stop had withdrawn it. A new withdrawal of an
   *  attempt whose receipt is written or confirmed owes its answer apart from that receipt
   *  (`stopAnswerDue`). A withdrawal made again, also one the restore read back, keeps its Stop's
   *  word that no answer names it (`withdrawalUnnamed`), whether it owes its answer apart from
   *  the receipt, and the time it was first given, or none where it had none, so re-recording it
   *  cannot extend the window of its Stop's answer (`stopAnswerDue`). Only a new withdrawal is
   *  timed from now. */
  withdraw(key: string, reason: string): Promise<void>
  /** Records that no answer of the Stop that withdrew the attempt `key` names it, so Dispatch
   *  never records that answer for it: the withdrawal's answer is owed at once
   *  (`stopAnswerDue`). The file then gives the withdrawal no time, so a restart reads it owed at
   *  once too; that write runs behind the state's other writes, the marks made before it starts
   *  share it, and one that fails leaves the time, after which a restart reads it owed once its
   *  window has passed. An attempt no Stop withdrew is left as it is. */
  withdrawalUnnamed(key: string): void
  /** The held deliveries a receipts connection waits on, as last saved (`inbox_holds`). */
  inboxHolds(): readonly InboxHold[]
  /** The lines among them the bridge held unanswered, with since when, as last saved
   *  (`inbox_held`). */
  inboxHeld(): InboxHeldLines | undefined
  /** Saves `holds` as those, and `held` as the lines among them the bridge holds unanswered,
   *  behind the state's other writes. */
  saveInboxHolds(holds: readonly InboxHold[], held: InboxHeldLines | undefined): Promise<void>
  /** The watched Sends answered `transcript_unread`, as last saved (`late_writes`). */
  lateWrites(): readonly LateWrite[]
  /** Whether a read of Claude Code's transcript, the restore's or a later one (`readNativeWrites`),
   *  found the row `uuid`, or the row the bridge handed that line over again under (`rowUuid`), of
   *  a watched Send whose row had not come when it was saved. */
  lateRowRead(uuid: string): boolean
  /** Saves `watches` as those, behind the state's other writes. */
  saveLateWrites(watches: readonly LateWrite[]): Promise<void>
  /** Records that the give-up error reply of the reservation `key` names, which names the lasting
   *  drop `drop`, is owed: its post failed past the reply route's retries. In memory at once, then
   *  on disk (`given_up`); a write that fails rejects, and the next write saves it. */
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

/** Whether `restored` holds a watched Send answered `transcript_unread` whose own row has not come
 *  (`late_writes`): the restore reads Claude Code's transcript for it as for a restored plain
 *  reservation, since a row written while no process of this plugin watched is reported by no
 *  live event. */
export function lateRowsUnread(restored: UserTurnStateFile): boolean {
  return restored.late_writes?.some(({ row }) => !row) === true
}

/** Whether a record's attempt is answered: its receipt posted, or its cannot-tell or refusal
 *  reply. A cannot-tell answer stays provisional (`supersedesCannotTell`), and one given for want
 *  of a readable thread stays open once posted, so that each recovery pass reads the thread again.
 *  Those reads end, as the record does, once a read shows another attempt (`closeCannotTell`,
 *  cause `threads`), once a read proves this attempt and the sync finds its row (`written`) or
 *  finds it missing (`closeCannotTell`, cause `missing`), or once Dispatch settles the attempt
 *  (`retireReservation`); the bound never drops an open record (`pruneReceipts`). */
function answered(record: AttemptRecord): boolean {
  if (record.state === "confirmed") return true
  if (record.state === "cannot-tell" && record.cause === "thread-unread") return false
  return (record.state === "cannot-tell" || record.state === "refused") && record.posted === true
}

/** The receipt a record stands for in `receipt_states`, which an earlier release reads. */
function savedLifecycle(record: AttemptRecord): ReceiptLifecycle {
  if (record.state === "written") return "written"
  return answered(record) ? "confirmed" : "reserved"
}

function withoutLinks(record: AttemptRecord): AttemptRecord {
  const { links: _, ...rest } = record
  return rest
}

/** The record of an attempt once its receipt, or the reply that answers it, is posted: a
 *  cannot-tell or refusal reply posted keeps its state, and any other answer confirms it. */
function answeredRecord(previous: AttemptRecord | undefined): AttemptRecord {
  if (previous === undefined) return { state: "confirmed" }
  const kept = {
    ...(previous.row === undefined ? {} : { row: previous.row }),
    ...(previous.named === undefined ? {} : { named: previous.named }),
  }
  if (previous.state === "cannot-tell" || previous.state === "refused") {
    return {
      state: previous.state,
      ...kept,
      posted: true,
      ...(previous.cause === undefined ? {} : { cause: previous.cause }),
    }
  }
  return { state: "confirmed", ...kept }
}

/** The attempt `key`'s own row id (`inboxAttemptUUID`), where it has one. */
function ownIdOf(key: string): { readonly ownId?: string } {
  const attempt = parseAttemptKey(key)
  return attempt === undefined || attempt.attempt > ATTEMPT_MAX
    ? {}
    : { ownId: inboxAttemptUUID(attempt) }
}

/** Whether a write may still be recorded for a record: before its answer, or a cannot-tell
 *  answer its row supersedes, where a read of Dispatch's thread `proven` this attempt for a row
 *  its message alone names (`supersedesCannotTell`). */
function writable(record: AttemptRecord, proven: boolean): boolean {
  if (record.state === "cannot-tell") {
    return record.row !== undefined && supersedesCannotTell(record, record.row, proven)
  }
  return !answered(record) && record.state !== "refused"
}

/** A record as `attempts` saves it. */
function savedRecord(key: string, record: AttemptRecord): z.infer<typeof AttemptRecordSchema> {
  return {
    key,
    state: record.state,
    ...(record.row === undefined ? {} : { row: record.row }),
    ...(record.named === undefined ? {} : { named: record.named }),
    ...(record.links === undefined || record.links.length === 0
      ? {}
      : { links: [...record.links] }),
    ...(record.posted === undefined ? {} : { posted: record.posted }),
    ...(record.cause === undefined ? {} : { cause: record.cause }),
  }
}

/** A record as `attempts` holds it, with no member left undefined. */
function recordOf(saved: z.infer<typeof AttemptRecordSchema>): AttemptRecord {
  return {
    state: saved.state,
    ...(saved.row === undefined ? {} : { row: saved.row }),
    ...(saved.named === undefined ? {} : { named: saved.named }),
    ...(saved.links === undefined || saved.links.length === 0 ? {} : { links: saved.links }),
    ...(saved.posted === undefined ? {} : { posted: saved.posted }),
    ...(saved.cause === undefined ? {} : { cause: saved.cause }),
  }
}

/** Each reservation's record as `restored` holds it: its `attempts`, or, in a file an earlier
 *  release wrote, a record made from what that release saved of the attempt. Its receipt state
 *  gives the state; a row the file ties to the attempt (an exact row with its `attempt`, or a row
 *  under the attempt's own id) makes a reserved attempt `row-by-identity`; a held row's link
 *  makes it `handed`, linked to that row. A row the file ties to the message alone, or by its
 *  words, stays the message's (`UserTurnState.view`). */
export function restoredRecords(restored: UserTurnStateFile): readonly [string, AttemptRecord][] {
  if (restored.attempts !== undefined) {
    const records = new Map(
      restored.attempts.map((saved): [string, AttemptRecord] => [saved.key, recordOf(saved)]),
    )
    // A key `receipt_states` holds that `attempts` lacks keeps the receipt state it names.
    for (const [key, status] of restored.receipt_states ?? []) {
      if (!records.has(key)) records.set(key, { state: status })
    }
    return [...records]
  }
  const records = new Map<string, AttemptRecord>()
  for (const [key, status] of restored.receipt_states ?? []) records.set(key, { state: status })
  for (const { row, message_id, exact, attempt } of restored.rows) {
    const own = attemptOfInboxRow(message_id, row)
    const key =
      exact === true ? attempt : own === undefined ? undefined : `${message_id}#${own.attempt}`
    const record = key === undefined ? undefined : records.get(key)
    if (key === undefined || record === undefined || record.row !== undefined) continue
    records.set(key, {
      ...record,
      ...(record.state === "reserved" ? { state: "row-by-identity" as const } : {}),
      row,
      named: "attempt",
    })
  }
  for (const [key, row] of restored.held_links ?? []) {
    const record = records.get(key)
    if (record === undefined) continue
    records.set(key, {
      ...record,
      ...(record.state === "reserved" ? { state: "handed" as const } : {}),
      links: [...(record.links ?? []), row],
    })
  }
  return [...records]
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

/** `nativeRows` is what the restore read of Claude Code's transcript for the restored plain
 *  reservations (`restoredNativeCandidates`) and the watched Sends whose row has not come
 *  (`lateRowsUnread`): the user row ids it holds, or the read that failed (`UnreadNativeRows`), or
 *  undefined for a host whose transcript gives no such evidence. `syncRow` makes a Send's
 *  transcript row durable before its write is saved (`NativeRowSync`). */
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number = () => Date.now(),
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
): UserTurnState {
  const handled = new Set(restored.handled)
  const beforeReceipts = new Set(restored.handled_before_receipts ?? restored.handled)
  const commands = new Map<string, CommandReceipt>(
    restored.commands.map(([key, receipt]) => [
      key,
      receipt === "started" ? "interrupted" : receipt,
    ]),
  )
  const recoveryKeys = new Set(restored.commands.map(([key]) => key))
  /** Each reservation's record (`./attempt-record`), restored from `attempts`, or from an earlier
   *  release's `receipt_states`, `held_links` and the rows' `attempt` (`restoredRecords`). */
  const records = new Map<string, AttemptRecord>(restoredRecords(restored))
  /** The reservation whose record rests on each row id (`AttemptRecord.row`). */
  const recordOfRow = new Map<string, string>()
  for (const [key, record] of records) {
    if (record.row !== undefined) recordOfRow.set(record.row, key)
  }
  /** The writes recorded in memory whose row no sync has made durable yet: the file holds their
   *  records as they were, so no saved "written" outlives a row that never reached the disk. */
  const unsynced = new Set<string>()
  /** The cannot-tell answers given for want of a readable thread that a later read proved this
   *  attempt's (`proveThread`). */
  const proven = new Set<string>()
  const setRecord = (key: string, record: AttemptRecord): void => {
    const previous = records.get(key)?.row
    if (previous !== undefined && previous !== record.row && recordOfRow.get(previous) === key) {
      recordOfRow.delete(previous)
    }
    records.set(key, record)
    if (record.row !== undefined) recordOfRow.set(record.row, key)
  }
  const dropRecord = (key: string): void => {
    const row = records.get(key)?.row
    records.delete(key)
    if (row !== undefined && recordOfRow.get(row) === key) recordOfRow.delete(row)
  }
  /** The receipt each reservation's record stands for, as `receipt_states` names it: written once
   *  a sync found its row durable, or in memory while that sync runs (`unsynced`); confirmed once
   *  its receipt, or the reply that answers it, is posted; reserved before either. */
  const lifecycleOf = (key: string): ReceiptLifecycle | undefined => {
    const record = records.get(key)
    if (record === undefined) return undefined
    if (record.state === "written" || unsynced.has(key)) return "written"
    return answered(record) ? "confirmed" : "reserved"
  }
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
    if (lifecycleOf(key) !== "reserved") return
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
  /** Takes the rows `found`, a read of the transcript, holds of the restored reservations `keys`. */
  const takeRows = (found: ReadonlySet<string>, keys: Iterable<string>): void => {
    for (const key of keys) {
      const rows = restoredRows.get(key)
      if (rows === undefined) continue
      const rehanded = rowUuids.get(key)
      if (found.has(rows.own) || (rehanded !== undefined && found.has(rehanded))) {
        countWritten(key)
        legacyUnknown.delete(key)
        stopUnknown.delete(key)
      } else if (found.has(rows.legacy)) {
        seenTags.add(rows.legacy)
        legacyUnknown.add(key)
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
  /** The rows the restore read, which a process before this one recorded. */
  const restoredRowIds = new Set(restored.rows.map(({ row }) => row))
  /** The attempt of the message `messageId` that the row `row` is, and how that shows: by the row's
   *  own id, one of the attempt's own (`inboxAttemptUUID`) or the id the bridge handed the attempt's
   *  line over again under (`saveRowUuid`), or by the record that rests on it, where its writer
   *  named that attempt (`AttemptRecord.row`). "tag" for the message's tag (`inboxUserUUID`), which
   *  names the message and no attempt; undefined for a row that names no attempt of the message. */
  const rowAttempt = (
    row: string,
    messageId: string,
  ): { readonly key: string; readonly byId: boolean } | "tag" | undefined => {
    if (row === inboxUserUUID(messageId)) return "tag"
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
  /** Whether the row id `row` itself ties its row to the message `messageId`: the message's tag or
   *  an id of one of its attempts (`rowAttempt`). Claude Code gives every other row a random id,
   *  which ties it to nothing. */
  const rowNamesMessage = (row: string, messageId: string): boolean => {
    const named = rowAttempt(row, messageId)
    return named === "tag" || named?.byId === true
  }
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
   *  answers whether the record changed. A record before its answer takes the row: by words, or by
   *  identity, named by the attempt where the row's id or its writer names it (`exact`), and by
   *  the message where only the message's tag does. A row by identity replaces one by words; a
   *  record already on a row by identity keeps it. A written or answered record with no row keeps
   *  its state and takes the row, which its tag reads. */
  const takeRow = (key: string, row: string, link: RowLink, exact: boolean): boolean => {
    const record = records.get(key)
    const attempt = parseAttemptKey(key)
    if (record === undefined || attempt === undefined) return false
    const ownRow = rowAttempt(row, attempt.messageId)
    // A row that is another attempt's decides nothing for this one.
    if (ownRow !== undefined && ownRow !== "tag" && ownRow.key !== key) return false
    const named: RowNaming =
      link === "words"
        ? "words"
        : exact || (ownRow !== "tag" && ownRow?.key === key)
          ? "attempt"
          : "message"
    if (record.row === row && record.named === named) return false
    const before =
      record.state === "reserved" || record.state === "handed" || record.state === "prompt-taken"
    const upgrade = record.state === "row-by-words" && link === "identity"
    if (before || upgrade) {
      setRecord(key, {
        ...withoutLinks(record),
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
  /** A row of the message `messageId` recorded by identity that no record rests on: one the mod
   *  stamped as the message alone, or an exact row an earlier release wrote with no attempt. */
  const unkeyedRowOf = (messageId: string): string | undefined => {
    for (const [row, recorded] of rows) {
      if (recorded.messageId !== messageId || !recorded.exact) continue
      if (recorded.attempt === undefined && !recordOfRow.has(row)) return row
    }
    return undefined
  }
  /** A row of the message `messageId` that the restore read as linked by its words alone and that
   *  no record rests on: a process before this one recorded it for a Send it took as a prompt. */
  const restoredWordsRowOf = (messageId: string): string | undefined => {
    for (const [row, recorded] of rows) {
      if (recorded.messageId !== messageId || recorded.exact || !restoredRowIds.has(row)) continue
      if (!recordOfRow.has(row) && !rowNamesMessage(row, messageId)) return row
    }
    return undefined
  }
  let inboxHolds: readonly InboxHold[] = restored.inbox_holds ?? []
  let inboxHeld: InboxHeldLines | undefined = restored.inbox_held
  let lateWrites: readonly LateWrite[] = restored.late_writes ?? []
  const givenUp = new Map<string, InboxDrop>(savedPairs(restored.given_up, LASTING_DROPS))
  const cardReplies = new Map<string, CardReply>(savedPairs(restored.card_replies, CARD_REPLIES))
  const owesGivenUp = (key: string): boolean =>
    givenUp.has(key) && lifecycleOf(key) === "reserved" && !recoverNative.has(key)
  /** The reservations whose receipt waits for the Legion bridge's take (`takePending`). An entry
   *  goes at the take (`confirmTake`) or with its reservation's record (`forgetReservation`);
   *  while the record of a reservation that has ended stays, its entry reads as none
   *  (`awaitsTake`), and the file leaves it out. */
  const takePending = new Set(restored.take_pending ?? [])
  const confirmedTakes = new Set(restored.take_confirmed ?? [])
  const awaitsTake = (key: string): boolean => {
    const receipt = lifecycleOf(key)
    return takePending.has(key) && (receipt === "reserved" || receipt === "written")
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
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite
  /** The write the withdrawals made since the last one started wait for (`withdraw`). */
  let withdrawalWrite: Promise<void> | undefined
  /** Each withdrawal that write carries, with the withdrawal it replaced: what a failed write puts
   *  back, reason and time together. */
  const unwrittenWithdrawals = new Map<string, Withdrawal | undefined>()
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
      const reservation = lifecycleOf(key)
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
   *  `handoffsOwed`) and its wait for the bridge's take (`takePending`) once that record is gone,
   *  so a reservation of the key made again states neither and waits for a take only where its
   *  own handling asks for one (`handleAwaitingTake`). */
  const forgetReservation = (key: string): void => {
    lateAccepts.delete(key)
    handoffsOwed.delete(key)
    takePending.delete(key)
  }
  /** Drops the oldest answered records past the bound, and with each the withdrawal of its attempt
   *  it settled (`retireSettledWithdrawal`) and what its reservation stated (`forgetReservation`):
   *  a record still to be answered is never dropped. A cannot-tell answer posted for want of a
   *  readable thread counts answered here: dropping it ends the passes' reads of its thread. */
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

  const snapshot = (): string => {
    // Wherever the file holds a withdrawal it holds the times too, an empty list included, so a
    // withdrawal given no time is one no answer of its Stop names, owed at once after a restart as
    // in this process.
    const recordedAt = [...withdrawals].flatMap(([key, withdrawal]): [string, number][] =>
      withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? []
        : [[key, withdrawal.recordedAt]],
    )
    const unknownWrites = [...stopUnknown].filter((key) => lifecycleOf(key) === "reserved")
    const givenUpOwed = [...givenUp].filter(([key]) => owesGivenUp(key))
    const syncFailedKeys = [...syncFailed].filter((key) => lifecycleOf(key) === "reserved")
    const awaitingTake = [...takePending].filter(awaitsTake)
    const takesConfirmed = [...confirmedTakes].filter((key) => {
      const receipt = lifecycleOf(key)
      return receipt === "reserved" || receipt === "written"
    })
    const lateAccepted = [...lateAccepts].filter(([key]) => standing(key))
    const owedHandoffs = [...handoffsOwed].filter(standing)
    const heldRows = [...records].flatMap(([key, record]) =>
      standing(key) ? (record.links ?? []).map((row): [string, string] => [key, row]) : [],
    )
    const afterWrite = [...withdrawals]
      .filter(([, withdrawal]) => withdrawal.afterWrite === true)
      .map(([key]) => key)
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      ...(handled.size === 0 ? {} : { handled_before_receipts: [...beforeReceipts] }),
      ...(records.size === 0
        ? {}
        : {
            receipt_states: [...records].map(([key, record]): [string, ReceiptLifecycle] => [
              key,
              savedLifecycle(record),
            ]),
          }),
      ...(records.size === 0 || bridgeSyncsRows
        ? {}
        : {
            attempts: [...records].map(([key, record]) =>
              savedRecord(key, standing(key) ? record : withoutLinks(record)),
            ),
          }),
      ...(hostQueued.size === 0 ? {} : { host_queued: [...hostQueued] }),
      ...(unknownWrites.length === 0 ? {} : { unknown_writes: unknownWrites }),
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
  const write = (): Promise<void> => afterWrites(() => writeAtomicStateFile(file, snapshot()))
  const confirm = async (key: string): Promise<void> => {
    const previous = records.get(key)
    const command = commands.get(key)
    const owedCardReply = cardReplies.get(key)
    // Confirmation settles the withdrawal, including the queued command that never ran.
    if (withdrawals.has(key) && command === "queued") rememberCommand(key, "answered")
    setRecord(key, answeredRecord(previous))
    cardReplies.delete(key)
    if (previous === undefined) pruneReceipts()
    try {
      await write()
      confirmedTakes.delete(key)
    } catch (error) {
      if (previous === undefined) dropRecord(key)
      else setRecord(key, previous)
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
    const withdrawal = withdrawals.get(key)
    if (withdrawal?.afterWrite !== true) return confirm(key)
    const { afterWrite: _, ...answered } = withdrawal
    withdrawals.set(key, answered)
    try {
      await (records.has(key) ? write() : confirm(key))
    } catch (error) {
      const current = withdrawals.get(key)
      if (current !== undefined) withdrawals.set(key, { ...current, afterWrite: true })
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
    const withdrawal = withdrawals.get(key)
    if (lifecycleOf(key) !== "reserved" || withdrawal === undefined) return () => undefined
    if (withdrawal.afterWrite === true) return () => undefined
    withdrawals.set(key, { ...withdrawal, afterWrite: true })
    return () => {
      const current = withdrawals.get(key)
      if (current?.afterWrite !== true) return
      const { afterWrite: _, ...before } = current
      withdrawals.set(key, before)
    }
  }
  /** Moves the record of `key` to `written`, once its row is durable: from a state before its
   *  answer, or from `cannot-tell` only where the row is its own (`supersedesCannotTell`). */
  const markWritten = (key: string): void => {
    const record = records.get(key)
    if (record === undefined || record.state === "written") return
    if (syncFailed.has(key) || bridgeUnsynced.has(key)) return
    if (record.state === "cannot-tell") {
      if (record.row === undefined || !supersedesCannotTell(record, record.row, proven.has(key))) {
        return
      }
    } else if (answered(record) || record.state === "refused") {
      return
    }
    setRecord(key, {
      state: "written",
      ...(record.row === undefined ? {} : { row: record.row }),
      ...(record.named === undefined ? {} : { named: record.named }),
    })
  }

  /** The row syncs started, by attempt key (`syncRow`): one under way or that succeeded answers
   *  every later save of the write; one that rejected before any fsync is dropped, and the next
   *  save tries it again. A row a failed fsync may have dropped is held in `syncFailed` instead,
   *  which no save passes. */
  const rowSyncs = new Map<string, Promise<void>>()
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
  /** The row ids a sync of the write of attempt `key` reads: its own (`inboxAttemptUUID`), the row
   *  its record rests on (`AttemptRecord.row`), and the row the bridge handed its line over again
   *  under (`saveRowUuid`), and no row of another attempt (`decide`'s `sync`). A cannot-tell record
   *  on its own row reads that row as the row's take does: only a sync that finds it durable
   *  supersedes the answer (`supersedesCannotTell`). */
  const syncRows = (key: string): ReadonlySet<string> => {
    const record = records.get(key)
    const ownRow =
      record?.state === "cannot-tell" &&
      record.row !== undefined &&
      supersedesCannotTell(record, record.row, proven.has(key))
    const candidates = new Set(
      record === undefined
        ? []
        : decide({
            attempt: ownRow ? { ...record, state: "row-by-identity" } : record,
            ...ownIdOf(key),
            live: { holds: false, syncing: true, restoreReadPending: false },
            command: NO_COMMAND,
            card: "none",
          }).sync,
    )
    if (candidates.size === 0) {
      const own = ownIdOf(key).ownId
      if (own !== undefined) candidates.add(own)
    }
    const rehanded = rowUuids.get(key)
    if (rehanded !== undefined) candidates.add(rehanded)
    return candidates
  }
  /** Saves the native write of `key` recorded in memory, once its row is durable where this
   *  process syncs rows, or, where the bridge syncs them, once no failure an earlier process saved
   *  holds the row: its record moves to `written` only then. A row a failed fsync may have dropped
   *  holds the write unknown and saves that, and rejects. A sync that rejects leaves the record as
   *  it was and calls `rejected`, which puts back what recording the write changed; a save of the
   *  file that fails keeps the write in memory for the next save. */
  const saveWritten = (key: string, rejected: () => void = () => undefined): Promise<void> => {
    if (syncRow === undefined || (bridgeSyncsRows && rowSyncFailures.size === 0)) {
      markWritten(key)
      return write()
    }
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
          if (outcome === "synced") {
            markWritten(key)
            return
          }
          syncFailed.add(key)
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
    return synced.then(() => write())
  }

  const confirmCommand = async (key: string): Promise<void> => {
    const status = commands.get(key)
    rememberCommand(key, "answered")
    // A withdrawn command leaves its reservation to withdrawal recovery, not a command reply.
    const previous = withdrawals.has(key) ? undefined : records.get(key)
    if (previous !== undefined) setRecord(key, answeredRecord(previous))
    try {
      await write()
    } catch (error) {
      if (commands.has(key)) commands.set(key, status ?? "queued")
      if (previous !== undefined) setRecord(key, previous)
      throw error
    }
  }
  const writeUnknown = (key: string): boolean =>
    (legacyUnknown.has(key) ||
      legacyConflicts.has(key) ||
      syncFailed.has(key) ||
      bridgeUnsynced.has(key)) &&
    lifecycleOf(key) === "reserved"
  /** Whether no row or take of `key` counts its write in this process (`rowUnsyncedAtBridge`). */
  const rowHeld = (key: string): boolean => syncFailed.has(key) || bridgeUnsynced.has(key)
  const transcriptUnread = (key: string): boolean =>
    nativeUnknown.has(key) && lifecycleOf(key) === "reserved"
  /** Whether the attempt `key` names may be held neither written nor unwritten (`legacyAnswer`,
   *  `stopLeftUnknown`, `legacyConflict`): reserved, no Stop withdrew it, and not counted written. */
  const mayMarkUnknown = (key: string): boolean =>
    lifecycleOf(key) === "reserved" && !withdrawals.has(key) && !recoverNative.has(key)
  const handle = (key: string, late?: LateAcceptReason): Promise<void> => {
    rememberHandled(key)
    if (!records.has(key)) setRecord(key, { state: "reserved" })
    if (late !== undefined) lateAccepts.set(key, late)
    pruneReceipts()
    return write()
  }
  const stopAnswerDueOf = (key: string): StopAnswerDue | undefined => {
    const withdrawal = withdrawals.get(key)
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
   *  save fails: no act the new state permits runs before the file holds it. */
  const transition = (
    key: string,
    next: (record: AttemptRecord) => AttemptRecord | undefined,
  ): Promise<void> => {
    const record = records.get(key)
    const moved = record === undefined ? undefined : next(record)
    if (record === undefined || moved === undefined) return settled
    setRecord(key, moved)
    return write().catch((error: unknown) => {
      if (records.get(key) === moved) setRecord(key, record)
      throw error
    })
  }
  /** Whether the record is before any answer and rests on no row. */
  const beforeAnswer = (record: AttemptRecord): boolean =>
    record.state === "reserved" || record.state === "handed" || record.state === "prompt-taken"
  /** Whether the attempt `key` holds evidence under its message's tag that Dispatch's thread can
   *  prove its write (`acceptLegacyRow`): a row or answer under the tag, and not a Stop's mark
   *  alone, which is no evidence of a write where no such row or answer was seen. */
  const legacyProvable = (key: string): boolean => {
    if (!legacyUnknown.has(key)) return false
    const tag = restoredRows.get(key)?.legacy
    return !stopUnknown.has(key) || (tag !== undefined && seenTags.has(tag))
  }
  /** What the attempt `key` came to, before its row is told apart by kind (`viewOf`). */
  const recordView = (key: string): AttemptView | undefined => {
    const record = records.get(key)
    const withdrawal = withdrawals.get(key)
    if (withdrawal !== undefined) {
      return {
        ...(record ?? {}),
        state: "withdrawn",
        posted: stopAnswerDueOf(key) === undefined,
        ...(record === undefined ? {} : { recordState: record.state }),
      }
    }
    if (record === undefined) return undefined
    const base: AttemptView = { ...record, recordState: record.state }
    if (owesGivenUp(key)) return { ...base, state: "given-up" }
    if (answered(record) || record.state === "written" || record.state === "refused") return base
    if (record.state === "cannot-tell") return base
    if (syncFailed.has(key) || bridgeUnsynced.has(key)) {
      return { ...base, state: "cannot-tell", posted: false, cause: "unsynced" }
    }
    const attempt = parseAttemptKey(key)
    // A row or answer under the message's tag goes to Dispatch's thread before a guarded bridge's
    // hold of the line or a Stop's mark does: a thread that proves this attempt clears both
    // (`acceptLegacyRow`).
    if (attempt !== undefined && legacyProvable(key)) {
      const row = inboxUserUUID(attempt.messageId)
      return { ...base, state: "row-by-identity", row, named: "message", fromMessage: true }
    }
    const unknown: CannotTellCause | undefined = legacyConflicts.has(key)
      ? "conflict"
      : stopUnknown.has(key)
        ? "unknown"
        : undefined
    if (unknown !== undefined)
      return { ...base, state: "cannot-tell", posted: false, cause: unknown }
    if (attempt === undefined) return base
    if (recoverNative.has(key) && record.row === undefined && attempt.attempt <= ATTEMPT_MAX) {
      const own = inboxAttemptUUID(attempt)
      return { ...base, state: "row-by-identity", row: rowUuids.get(key) ?? own, named: "attempt" }
    }
    if (record.row !== undefined || record.state === "prompt-taken") return base
    const unkeyed = unkeyedRowOf(attempt.messageId)
    if (unkeyed !== undefined) {
      return {
        ...base,
        state: "row-by-identity",
        row: unkeyed,
        named: "message",
        fromMessage: true,
      }
    }
    const words = restoredWordsRowOf(attempt.messageId)
    if (words !== undefined) {
      return { ...base, state: "row-by-words", row: words, named: "words", fromMessage: true }
    }
    return base
  }
  /** What the attempt `key` came to, as `decide` reads it (`UserTurnState.view`): a row that is
   *  its message's tag (`inboxUserUUID`), which an earlier release's bridge wrote, is marked so. */
  const viewOf = (key: string): AttemptView | undefined => {
    const view = recordView(key)
    const attempt = parseAttemptKey(key)
    return view?.row !== undefined &&
      attempt !== undefined &&
      view.row === inboxUserUUID(attempt.messageId)
      ? { ...view, tagRow: true }
      : view
  }
  return {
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
      if (!records.has(key) || lifecycleOf(key) === "confirmed") return settled
      confirmedTakes.add(key)
      takePending.delete(key)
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
      if (!handled.has(key) && withdrawals.has(key)) rememberHandled(key)
      dropRecord(key)
      try {
        await write()
        confirmedTakes.delete(key)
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
    withdrawal: (key) => withdrawals.get(key)?.reason,
    withdrawalRestored: (key) => withdrawals.get(key)?.restored === true,
    withdrawnAttempts: () => [...withdrawals.keys()],
    stopAnswerDue: stopAnswerDueOf,
    now,
    withdraw(key, reason) {
      const previous = withdrawals.get(key)
      if (!unwrittenWithdrawals.has(key)) unwrittenWithdrawals.set(key, previous)
      // A withdrawal made again keeps the time it was first given, or none, so re-recording it
      // never extends the window of the Stop answer that may name it.
      const recordedAt = previous === undefined ? now() : previous.recordedAt
      // A new withdrawal of an attempt whose receipt no longer says the Send is unwritten owes the
      // Stop's answer apart from that receipt; one made again keeps what the first said.
      const receipt = lifecycleOf(key)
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
      withdrawalWrite ??= afterWrites(async () => {
        withdrawalWrite = undefined
        const carried = new Map(unwrittenWithdrawals)
        unwrittenWithdrawals.clear()
        try {
          await writeAtomicStateFile(file, snapshot())
        } catch (error) {
          for (const [key, previous] of carried) {
            // A withdrawal made again since this write started rides the next one, whose failure
            // puts back what came before both. A brand-new withdrawal goes, since no file holds
            // it. A withdrawal made again changed its reason alone, so the failure puts back only
            // that reason: what else happened to the withdrawal since stands, a duty a native
            // write gave it or a confirmed refusal took away (`afterWrite`), a Stop's word that
            // no answer names it (`unnamed`), and its retirement once settled history dropped it.
            const current = withdrawals.get(key)
            if (unwrittenWithdrawals.has(key)) unwrittenWithdrawals.set(key, previous)
            else if (previous === undefined || current === undefined) withdrawals.delete(key)
            else withdrawals.set(key, { ...current, reason: previous.reason })
          }
          throw error
        }
      })
      return withdrawalWrite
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
        return writeAtomicStateFile(file, snapshot())
      })
      void unnamedWrite.catch(() => undefined)
    },
    receiptAttempts: () => [...records.keys()].filter((key) => lifecycleOf(key) !== "confirmed"),
    confirmReceipt,
    confirmRefusal,
    receiptConfirmed: (key) => lifecycleOf(key) === "confirmed",
    nativeWritten: (key) =>
      !rowHeld(key) &&
      (lifecycleOf(key) === "written" ||
        (lifecycleOf(key) === "reserved" && recoverNative.has(key))),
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
    leaveRowSyncToBridge() {
      bridgeSyncsRows = true
      for (const key of records.keys()) {
        const receipt = lifecycleOf(key)
        if ((receipt === "reserved" || receipt === "written") && !confirmedTakes.has(key)) {
          takePending.add(key)
        }
      }
    },
    rowUnsyncedAtBridge(key) {
      const receipt = lifecycleOf(key)
      if (receipt !== "reserved" && receipt !== "written") return settled
      bridgeUnsynced.add(key)
      const record = records.get(key)
      if (record?.state === "written") setRecord(key, { ...record, state: "reserved" })
      return write()
    },
    legacyUnknown: (key) => legacyUnknown.has(key) && lifecycleOf(key) === "reserved",
    acceptLegacyRow(key) {
      if (!legacyProvable(key)) return false
      legacyUnknown.delete(key)
      stopUnknown.delete(key)
      countWritten(key)
      legacyConflicts.delete(key)
      nativeUnknown.delete(key)
      return true
    },
    legacyAnswer(key) {
      const tag = messageTag(key)
      if (tag !== undefined && restoredByLegacyRow.has(tag)) seenTags.add(tag)
      if (mayMarkUnknown(key)) legacyUnknown.add(key)
    },
    stopLeftUnknown(key) {
      if (!mayMarkUnknown(key)) return Promise.resolve()
      legacyUnknown.add(key)
      stopUnknown.add(key)
      return write()
    },
    leftUnknownByStop: (key) => stopUnknown.has(key) && lifecycleOf(key) === "reserved",
    legacyConflict(key) {
      if (!mayMarkUnknown(key) || legacyConflicts.has(key)) return
      legacyConflicts.set(key, messageTag(key))
    },
    nativeRow(uuid) {
      const own = restoredByRow.get(uuid)
      if (own !== undefined && !withdrawals.has(own)) {
        countWritten(own)
        nativeUnknown.delete(own)
        legacyUnknown.delete(own)
        stopUnknown.delete(own)
        legacyConflicts.delete(own)
      }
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
      // A Stop may have withdrawn an attempt before a later read found its row (`takeRows`).
      const keys = [...newlyWritten].filter((key) => !withdrawals.has(key))
      newlyWritten.clear()
      return keys
    },
    recordNativeWrite(key) {
      const record = records.get(key)
      if (record === undefined || !writable(record, proven.has(key))) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      return saveWritten(key, recordWritten(key))
    },
    settleNativeWrite(key, receipt, recorded) {
      const pending = confirmingNative.get(key)
      if (pending !== undefined) return pending
      const record = records.get(key)
      if (record === undefined || !writable(record, proven.has(key))) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      /** Saves the write, putting back what recording it changed where its sync rejects. */
      const save = (): Promise<void> => {
        const rejected = recordWritten(key)
        return recorded ?? saveWritten(key, rejected)
      }
      if (takePending.has(key)) return save()
      const confirmation = (async () => {
        // Write again after a failed persistence attempt, even when the evidence is in memory.
        await save()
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
          withdrawals.has(key) ||
          lifecycleOf(key) === "written" ||
          lifecycleOf(key) === "confirmed" ||
          commands.get(key) !== "queued"
        )
          return
        rememberCommand(key, "started")
        try {
          // Do not yield between recording the start and handing the command to the host.
          writeAtomically(file, snapshot())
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
      const target = key ?? (owner !== undefined && owner !== "tag" ? owner.key : undefined)
      const taken = target !== undefined && takeRow(target, row, link, exact)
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
    view: viewOf,
    ownId: (key) => ownIdOf(key).ownId,
    rowSyncing: (key) => unsynced.has(key),
    cannotTellRow(row) {
      const key = recordOfRow.get(row)
      const record = key === undefined ? undefined : records.get(key)
      return record !== undefined && supersedesCannotTell(record, row) ? key : undefined
    },
    handOver: (key) =>
      transition(key, (record) =>
        record.state === "reserved" ? { ...record, state: "handed" } : undefined,
      ),
    unhand: (key) =>
      transition(key, (record) =>
        record.state === "handed" ? { ...withoutLinks(record), state: "reserved" } : undefined,
      ),
    promptTaken(key) {
      const record = records.get(key)
      if (record === undefined) return settled
      // Kept in memory where the save fails: a redelivered frame of the Send saves it again
      // before its acknowledgement, and any later save carries it.
      if (record.state === "handed") setRecord(key, { ...record, state: "prompt-taken" })
      else if (record.state !== "prompt-taken") return settled
      return write()
    },
    oweCannotTell: (key, cause) =>
      transition(key, (record) =>
        answered(record) ||
        record.state === "refused" ||
        (record.state === "cannot-tell" && record.posted === true)
          ? undefined
          : { ...withoutLinks(record), state: "cannot-tell", posted: false, cause },
      ),
    oweRefusal: (key) =>
      transition(key, (record) =>
        answered(record) ? undefined : { ...withoutLinks(record), state: "refused", posted: false },
      ),
    closeCannotTell: (key, cause) =>
      transition(key, (record) =>
        record.state === "cannot-tell" && record.cause === "thread-unread"
          ? { ...record, cause }
          : undefined,
      ),
    takeRowFor(key, row) {
      const record = records.get(key)
      if (record === undefined || !beforeAnswer(record) || record.row !== undefined) return
      setRecord(key, { ...record, state: "row-by-identity", row, named: "message" })
    },
    proveThread(key) {
      const record = records.get(key)
      if (record?.state === "cannot-tell" && record.cause === "thread-unread") {
        rememberBounded(proven, key, HANDLED_ATTEMPTS_MAX)
      }
    },
    unkeyedRowOf,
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
