// One record per attempt of a person's Send, for a terminal session and a pane whose Legion bridge
// takes no receipts, and the one decision every caller reads from it (`decide`). A frame, a
// recovery pass, a Stop and a give-up each read their answer from `decide`, so those four never
// disagree about one attempt. A session whose bridge takes receipts keeps no records: that bridge's
// journal decides what reached Claude Code (`receiptTurnState` in `./user-turn-state`), and its
// frame reads `decide` from the facts it keeps beside each receipt (`ReceiptFacts`).
import type { ModRecordState } from "../hooks/mod-protocol"
import type { InboxTakenReport } from "./inbox-taken-report"
import type { InboxDrop } from "./legion-inbox"

/** What an attempt came to, as its record saves it. Each state is saved before the act it permits:
 *  `handed` before the hand-over, `prompt-taken` before the frame's acknowledgement, `written`
 *  before the receipt posts, an answer before its reply posts.
 *  - `reserved`: Dispatch accepted the attempt with a write receipt to post; nothing went to
 *    Claude Code yet.
 *  - `handed`: the frame handed the Send over and the write's answer has not come.
 *  - `prompt-taken`: the mod took the Send as a prompt, or a released bridge answered it taken
 *    (`taken`), which names no row.
 *  - `row-by-words`: a row of the Send's words went to it, after the mod took it as a prompt or
 *    a released bridge answered it taken, alone or as one of a group of Sends of those words.
 *  - `row-by-identity`: a row tied to the Send by identity: its own id or its writer's word.
 *  - `written`: a sync found the record's row durable; the receipt posts next.
 *  - `confirmed`: the receipt posted.
 *  - `cannot-tell`: whether Claude Code has the Send cannot be told. It is held and provisional:
 *    only a written receipt of this attempt's own synced row supersedes it
 *    (`supersedesCannotTell`).
 *  - `refused`: the write was refused with a reply.
 *  - `withdrawn`: a Stop withdrew the Send (`withdrawal`); its reply is owed until posted.
 *  - `given-up`: the bridge gave the Send up for a lasting drop (`drop`); its reply is owed until
 *    posted. */
export const ATTEMPT_STATES = [
  "reserved",
  "handed",
  "prompt-taken",
  "row-by-words",
  "row-by-identity",
  "written",
  "confirmed",
  "cannot-tell",
  "refused",
  "withdrawn",
  "given-up",
] as const
export type AttemptState = (typeof ATTEMPT_STATES)[number]

/** How a record's row names its attempt: by the attempt itself (its own row id, or its writer's
 *  word for this attempt), or by its words alone, which can be another input that said the same
 *  and never shows a take. */
export const ROW_NAMINGS = ["attempt", "words"] as const
export type RowNaming = (typeof ROW_NAMINGS)[number]

/** What the hosts answered of an attempt's writes so far, as its record saves it (`wrote`). None
 *  while no write went out, and none on a record an earlier release saved, which says nothing of
 *  its writes (`earlierRelease`).
 *  - `open`: a write went out, saved before it, and no write may have written unseen.
 *  - `refused`: the latest write was refused having written nothing, and no write may have written
 *    unseen.
 *  - `unknown`: a write may have written unseen: it ended unanswered, or a restart cut it short.
 *  - `failed`: a host answered a write with a failure after which it may have written, or refused
 *    a later write after one that may have written.
 *  No later write or refusal takes back `unknown` or `failed`, since the write they name may still
 *  have run. */
export const WRITE_HISTORIES = ["open", "refused", "unknown", "failed"] as const
export type WriteHistory = (typeof WRITE_HISTORIES)[number]

/** What a host's answer that ended one write says that write wrote: `nothing` where the host shows
 *  the Send never reached Claude Code, and `maybe` wherever it cannot, as for a failure after the
 *  host may have taken it, or an answer that says nothing of it. */
export type WriteClass = "nothing" | "maybe"

/** Why an attempt cannot be told. The frame waits on the three a recovery pass answers (`unsynced`,
 *  `conflict`, `unknown`) and posts the reply itself on the others.
 *  - `link`: a Send handed over with a held row's link, after a restart.
 *  - `prompt`: a Send the mod took as a prompt whose row did not come: after a restart, or, live,
 *    a lone Send of its words past its bound (376).
 *  - `words`: a Send resting on a row of its words, after a restart.
 *  - `missing`: no row of the Send's own: a sync found it missing, or a file of receipt states
 *    alone restored the Send (`restoredRecords` in `./user-turn-state`).
 *  - `unguarded`: a Send handed over that no guard keeps from being written twice: in a pane whose
 *    bridge takes no receipts and writes no row under the attempt's own id, one handed over before
 *    a restart, or, live, a lone Send of its words whose row did not come by its bound; and a Send
 *    with a write that may have written though its host answered (`wrote` `failed`). No row can
 *    ever move it to written, so the answer is final in practice.
 *  - `same-words`: a Send of a group of Sends of the same words in flight whose rows did not all
 *    come by the group's end: no row can say whose it is, so the answer is final, and a row that
 *    comes after it gives no receipt. */
export const CANNOT_TELL_CAUSES = [
  "link",
  "prompt",
  "words",
  "missing",
  "unguarded",
  "unsynced",
  "conflict",
  "unknown",
  "same-words",
] as const
export type CannotTellCause = (typeof CANNOT_TELL_CAUSES)[number]

/** The causes whose frame waits for a recovery pass, which posts the cannot-tell reply. */
const WAIT_CAUSES: Readonly<Partial<Record<CannotTellCause, true>>> = {
  unsynced: true,
  conflict: true,
  unknown: true,
}

/** The causes whose cannot-tell reply posts at once, whatever holds the Send's reply
 *  (`DecideInput.replyHeld`): the Send's own row that a sync could not find or make durable
 *  (`missing`, `unsynced`), which follows Claude Code's take, so no host still holds the Send; and a
 *  guarded bridge's own answer (`conflict`), which that bridge gives at its own bound. */
const REPLY_AT_ONCE: Readonly<Partial<Record<CannotTellCause, true>>> = {
  missing: true,
  unsynced: true,
  conflict: true,
}

/** Whether a cannot-tell reply of `cause` must still wait, where `held` says whether the Send's
 *  reply is held (`DecideInput.replyHeld`). */
export function cannotTellWaits(cause: CannotTellCause, held: boolean): boolean {
  return held && REPLY_AT_ONCE[cause] !== true
}

/** A Stop's withdrawal of an attempt: the reason it gave, when it was first recorded, on the
 *  state's clock, by this process or one before it, whether no answer of the Stop names it
 *  (`unnamed`), whether the restore read it back from the file (`restored`), and whether the
 *  attempt's native write is recorded, before the withdrawal or after it, which owes its Stop's
 *  answer apart from that receipt until Dispatch is seen holding the answer (`afterWrite`). One no
 *  answer of its Stop names is read back with no time. */
export interface Withdrawal {
  readonly reason: string
  readonly recordedAt?: number
  readonly unnamed?: true
  readonly restored?: true
  readonly afterWrite?: true
}

interface RecordFields {
  /** The row the state rests on. */
  readonly row?: string
  readonly named?: RowNaming
  /** Rows held while this Send writes, linked to it by their words: no take, never drawn, and
   *  never the record's row. An owed cannot-tell answer keeps them until its reply posts. */
  readonly links?: readonly string[]
  /** For an answer state: its reply is posted (true) or owed (false). */
  readonly posted?: boolean
  readonly cause?: CannotTellCause
  /** For `withdrawn`: the Stop's withdrawal. */
  readonly withdrawal?: Withdrawal
  /** For `withdrawn`: the write's receipt, where a write is recorded: `written` once a sync found
   *  its row durable, `confirmed` once the receipt posted. */
  readonly receipt?: "written" | "confirmed"
  /** For `given-up`: the lasting drop its reply names. */
  readonly drop?: InboxDrop
  /** When the person's wait for the Send began (`waitStart`), in milliseconds since the epoch: saved
   *  with the record `handed`, and kept while the record may still become a cannot-tell answer a
   *  host may still hold, or is one still owed. The mark's cannot-tell reply waits for the Send's
   *  bound from it where no bridge's answer can come (`DecideInput.replyHeld`). */
  readonly since?: number
  /** What the hosts answered of the Send's writes so far, kept as `since` is, and on a cannot-tell
   *  answer after its reply posts: the write still open at the Send's bound may yet be refused,
   *  and that refusal proves nothing was written only where no earlier write may have run
   *  (`nothingWritten`). */
  readonly wrote?: WriteHistory
  /** For a Send the mod answered a write of: whether its write-once record of the Send's Envoy
   *  event saved (`ModRecordState`), as its answer said; an answer that names none reads as
   *  `unsaved`. */
  readonly modRecord?: ModRecordState
  /** For a Send whose host answered it taken, a released bridge's answer on a start or an echo:
   *  the report of that take its taken status carries (`InboxTakenReport`), and whether that
   *  status is posted. Kept while the Send rests on no row of its own, so a restart shows it taken
   *  rather than cannot-tell; a written receipt of its row replaces the status. */
  readonly taken?: { readonly report: InboxTakenReport; readonly posted: boolean }
  /** An earlier release saved the record, with no guarantee that its handed save was durable
   *  before the write: a reserved record it saved may have had a write its record does not show.
   *  This release saves every other record as one whose handed save was. */
  readonly earlierRelease?: true
  /** For a handed Send whose row only its words tie to it, and a Stop's unknown mark of a terminal
   *  Send that awaits a row of its words: the key those words are matched on, a SHA-256 digest
   *  (`wordsKey`, `./user-turn-router`) and never the words, so a restart counts the handed Send
   *  among the Sends of those words in flight (`lateAnswered`, `./user-turn-router`) and waits for
   *  the mark's row again (`RecordTurnState.restoredWordWaits`). */
  readonly wordsDigest?: string
  /** For a handed Send: the Envoy event id of the frame whose hand-over saved it, which the mod
   *  wrote once under that id (`writeOnce`, `../hooks/mod-writer.ts`). */
  readonly eventId?: string
  /** For `refused`: the reason the Legion bridge gave for removing the Send untaken after its
   *  cannot-tell reply posted, which the owed reply names until it posts
   *  (`bridgeWithdrewReply`). */
  readonly withdrawnLate?: string
}

/** A cannot-tell answer always carries its cause, and a give-up the lasting drop its reply names. */
export type AttemptRecord =
  | (RecordFields & { readonly state: Exclude<AttemptState, "cannot-tell" | "given-up"> })
  | (RecordFields & { readonly state: "cannot-tell"; readonly cause: CannotTellCause })
  | (RecordFields & { readonly state: "given-up"; readonly drop: InboxDrop })

/** What this process holds of the attempt, never saved: a restart begins with none of it. */
export interface Live {
  /** This process handed the Send over and still holds it: its write has not answered, or it
   *  waits for its row (`holdsAttempt`). */
  readonly holds: boolean
  /** A sync of the attempt's row runs in this process. */
  readonly syncing: boolean
  /** The restore's read of Claude Code's transcript has not succeeded for this restored attempt. */
  readonly restoreReadPending: boolean
  /** This process saves the attempt's record `handed`, moved from reserved, and has not handed
   *  the Send over yet: no host has it, from this process or an earlier one
   *  (`RecordTurnState.handing`). */
  readonly handing: boolean
}

export const NOT_LIVE: Live = {
  holds: false,
  syncing: false,
  restoreReadPending: false,
  handing: false,
}

export interface CommandInput {
  readonly state: "none" | "queued" | "started" | "answered" | "interrupted"
  readonly replyPending: boolean
}

export const NO_COMMAND: CommandInput = { state: "none", replyPending: false }

/** A card: an attempt handled with no reservation that no Stop withdrew and no Send of it is
 *  held (`kept`), or one whose card reply is owed (`answer-owed`). */
export type CardInput = "none" | "kept" | "answer-owed"

export interface DecideInput {
  /** The attempt's record: undefined for an attempt that holds no reservation. */
  readonly record?: AttemptRecord
  readonly live: Live
  readonly command: CommandInput
  readonly card: CardInput
  /** For a card: a row its message holds by identity that no record rests on stands, as the
   *  card's own row the mod stamped as the message. */
  readonly cardRow?: boolean
  /** A guarded bridge held the attempt's line back for a row or line of its message. */
  readonly conflict?: boolean
  /** The restore's read, or a live row after it, found the attempt's own row (its own id or the id
   *  the bridge handed its line over again under), for an attempt that has an own id. */
  readonly ownRowRead?: boolean
  /** A Stop's withdrawal of an attempt with no record. `posted` once its Stop's answer is owed no
   *  more. */
  readonly withdrawal?: { readonly posted: boolean }
  /** The session is a Legion pane whose bridge takes no receipts and names a line by the message's
   *  tag (`InboxRows` `message`): a released bridge, which writes each line under a fresh uuid and
   *  keeps no journal, so nothing keeps a Send handed over again from being written twice (the
   *  router's `inbox`). A bridge that writes under the attempt's own id is guarded by that id. */
  readonly unguardedPane?: boolean
  /** The session is a terminal one, whose mod writes a Send's Envoy event once from its own
   *  write-once record of it, so only that record keeps a Send handed over again from being
   *  written twice. */
  readonly modHost?: boolean
  /** The frame this answer is for, with the Envoy event id it carries where it carries one; none
   *  for a recovery pass's, a Stop's or a give-up's read. */
  readonly frame?: { readonly eventId?: string }
  /** Whether the Send's cannot-tell reply is held, since a host may still hold the Send: its bound
   *  has not passed, a row of its words is awaited, a restored mark's reply is not yet checked, or
   *  a guarded bridge holds its line (the router's `replyHeld`). A reply of a cause that posts at
   *  once (`cannotTellWaits`) does not wait for it. */
  readonly replyHeld: boolean
}

/** What a session whose Legion bridge takes receipts keeps of an attempt beside its receipt, which
 *  `decide` reads for that session's frame in place of a record
 *  (`ReceiptTurnState.receiptFacts` in `./user-turn-state`). */
export interface ReceiptFacts {
  /** Whether Claude Code has the Send cannot be told yet (`UserTurnState.nativeUnknown`): the
   *  restore's read of the transcript failed, or what the bridge gave of the Send cannot tie its
   *  write to the attempt. */
  readonly unknown: boolean
  /** A Stop's withdrawal of the attempt stands (`UserTurnState.withdrawal`). */
  readonly withdrawn: boolean
  /** The attempt's native write is counted (`UserTurnState.nativeWritten`). */
  readonly written: boolean
  /** Dispatch holds the attempt's outcome (`UserTurnState.receiptConfirmed`). */
  readonly confirmed: boolean
}

/** What `decide` reads for a frame of a session whose bridge takes receipts. */
export interface ReceiptDecideInput {
  readonly receipts: ReceiptFacts
  /** This process handed the Send over and still holds it (`Live.holds`). */
  readonly holds: boolean
}

/** What a frame of a session whose bridge takes receipts does (`FrameAnswer`). That session's
 *  recovery pass, Stop and give-up read the same facts themselves (`answerByRecord`,
 *  `canWithdrawByReceipts` and `answerGivenUpByReceipts` in `./user-turn-router`). */
export interface ReceiptDecision {
  readonly frame: Extract<FrameAnswer, "hand-over" | "take" | "taken" | "wait" | "refuse">
}

/** - `hand-over`: hand the Send to Claude Code, saving `handed` first.
 *  - `take`: settle the write: sync the record's row where it is not durable yet, then post the
 *    receipt.
 *  - `taken`: hand nothing over and post nothing now: a take this process holds answers, or the
 *    attempt is answered.
 *  - `cannot-tell`: hand nothing over and post the cannot-tell reply, once.
 *  - `wait`: return the frame to the listener undecided; a later frame or pass decides it.
 *  - `refuse`: hand nothing over; a refusal, a withdrawal or a give-up answers the attempt.
 *  - `command`: the command path decides.
 *  - `card`: the card path decides. */
export type FrameAnswer =
  | "hand-over"
  | "take"
  | "taken"
  | "cannot-tell"
  | "wait"
  | "refuse"
  | "command"
  | "card"

/** What a recovery pass does: settle the write, post the cannot-tell reply, post the reply a
 *  refusal or a give-up owes, post the taken status a host's take owes, or nothing. */
export type PassAnswer =
  | "take"
  | "cannot-tell"
  | "refusal-reply"
  | "give-up-reply"
  | "taken-status"
  | "nothing"

interface Permits {
  readonly canWithdraw: boolean
  readonly answerGivenUp: boolean
}

/** A cannot-tell answer carries the cause its owed answer saves, whose reply is the same for every
 *  cause, with reason `transcript_unread`; a give-up's reply carries its lasting drop, and a taken
 *  status the report of its take. */
export type Decision = Permits &
  (
    | {
        readonly frame: "cannot-tell" | "wait"
        readonly pass: "cannot-tell"
        readonly cannotTell: CannotTellCause
      }
    | { readonly frame: "refuse"; readonly pass: "give-up-reply"; readonly drop: InboxDrop }
    | { readonly frame: "taken"; readonly pass: "taken-status"; readonly taken: InboxTakenReport }
    | {
        readonly frame: Exclude<FrameAnswer, "cannot-tell">
        readonly pass: Exclude<PassAnswer, "cannot-tell" | "give-up-reply" | "taken-status">
      }
  )

const answer = (
  frame: Exclude<FrameAnswer, "cannot-tell">,
  pass: Exclude<PassAnswer, "cannot-tell" | "give-up-reply" | "taken-status">,
  more: Partial<Permits> = {},
): Decision => ({
  frame,
  pass,
  canWithdraw: more.canWithdraw ?? false,
  answerGivenUp: more.answerGivenUp ?? false,
})

/** The states before an answer, which take the attempt's own row once a read or a live row finds
 *  it (`ownRowDecides`). */
const READ_STATES: Readonly<Partial<Record<AttemptState, true>>> = {
  reserved: true,
  handed: true,
  "prompt-taken": true,
  "row-by-words": true,
  "row-by-identity": true,
}

/** The answer every caller in a session that keeps records reads for one attempt, and the frame a
 *  session whose bridge takes receipts reads for one (`receiptFrame`). Pure: it reads only its
 *  input. The command and card inputs are read first, so a command or a card takes its own answer
 *  whatever record it, or another attempt of its message, holds. A card a Stop finds waiting in
 *  this process's queue is withdrawn where this process holds nothing of it; a frame of a card that
 *  comes back is never a Stop's candidate (`UserTurnRouter.withdrawalCandidate`). */
export function decide(input: DecideInput): Decision
export function decide(input: ReceiptDecideInput): ReceiptDecision
export function decide(input: DecideInput | ReceiptDecideInput): Decision | ReceiptDecision {
  if ("receipts" in input) return receiptFrame(input)
  const { command, card, live } = input
  if (command.state !== "none") {
    const own = standing(input)
    const queued = command.state === "queued" && !command.replyPending
    return answer("command", "nothing", {
      canWithdraw: queued && stopMayWithdraw(own, live),
      answerGivenUp: inForce(own, live),
    })
  }
  if (card === "kept") {
    return answer("card", "nothing", {
      answerGivenUp: true,
      canWithdraw: !live.holds && !live.restoreReadPending && input.cardRow !== true,
    })
  }
  // An owed card reply is the attempt's one answer, which a Stop's withdrawal would contradict.
  if (card === "answer-owed") return answer("card", "nothing")
  if (
    live.restoreReadPending &&
    input.withdrawal === undefined &&
    input.record !== undefined &&
    ownRowDecides(input.record)
  ) {
    return answer("wait", "nothing", { canWithdraw: stopMayWithdraw(standing(input), live) })
  }
  return decideAttempt(input, standing(input))
}

/** A frame of a session whose bridge takes receipts. A Send whose write cannot be told hands
 *  nothing over and answers nothing, whatever else stands, a withdrawal or this process's hold
 *  included, until a read of the transcript or a recovery pass decides it: its frame goes back to
 *  the listener. */
function receiptFrame({ receipts, holds }: ReceiptDecideInput): ReceiptDecision {
  if (receipts.unknown) return { frame: "wait" }
  if (receipts.withdrawn) return { frame: "refuse" }
  if (receipts.written) return { frame: "take" }
  if (receipts.confirmed || holds) return { frame: "taken" }
  return { frame: "hand-over" }
}

/** Whether the attempt's own row, once a read or a live row finds it, decides the record, since that
 *  row is the attempt's write: a record before its answer (`READ_STATES`), which takes the row, and
 *  an owed answer the row overturns: a give-up, a Stop's unknown mark (`owedUnknownMark`), and the
 *  cannot-tell answer of cause `missing` on no row that a file of receipt states alone restores
 *  (`restoredRecords` in `./user-turn-state`). Any other answer stays the attempt's whatever the
 *  row is. `decide` waits for the restore's pending read where this holds, and `standing` places
 *  the row read over the record, an owed give-up's included; the turn state moves only a
 *  cannot-tell answer, of cause `missing` or a Stop's unknown mark, onto the row it finds
 *  (`restOnOwnRow`). */
export function ownRowDecides(record: AttemptRecord): boolean {
  if (READ_STATES[record.state] === true || owedUnknownMark(record)) return true
  if (record.posted === true) return false
  if (record.state === "given-up") return true
  return record.state === "cannot-tell" && record.cause === "missing" && record.row === undefined
}

/** Whether the record is a Stop's unknown mark whose cannot-tell answer is still owed
 *  (`UserTurnState.stopLeftUnknown`). */
export function owedUnknownMark(record: AttemptRecord | undefined): boolean {
  return record?.state === "cannot-tell" && record.cause === "unknown" && record.posted !== true
}

/** Whether the record is a Stop's unknown mark whose cannot-tell answer has posted. */
export function postedUnknownMark(record: AttemptRecord | undefined): boolean {
  return record?.state === "cannot-tell" && record.cause === "unknown" && record.posted === true
}

/** The record with the evidence beside it placed, in the order no two pieces of it can contradict:
 *  a withdrawal over every state; an owed answer kept; the attempt's own row over a guarded
 *  bridge's hold and a Stop's unknown mark; the hold over the mark. */
function standing(input: DecideInput): AttemptRecord | undefined {
  const { record, withdrawal } = input
  if (withdrawal !== undefined) {
    return {
      ...(record?.row === undefined ? {} : { row: record.row }),
      state: "withdrawn",
      posted: withdrawal.posted,
    }
  }
  if (record === undefined || !ownRowDecides(record)) return record
  if (input.ownRowRead === true && record.row === undefined) {
    return { state: "row-by-identity", named: "attempt" }
  }
  if (input.conflict === true && (READ_STATES[record.state] === true || owedUnknownMark(record))) {
    return { ...record, state: "cannot-tell", posted: false, cause: "conflict" }
  }
  return record
}

/** Whether nothing of the attempt is live in this process. */
const idle = (live: Live): boolean => !live.holds && !live.syncing && !live.restoreReadPending

/** Whether a give-up may answer the attempt: a reservation in force, neither written nor unknown,
 *  that no Stop withdrew and this process holds nothing of. */
function inForce(attempt: AttemptRecord | undefined, live: Live): boolean {
  if (attempt === undefined || live.holds || live.restoreReadPending) return false
  return attempt.state === "reserved" || attempt.state === "handed"
}

/** Whether a Stop may withdraw the attempt by its record: nothing shows Claude Code may have it.
 *  Its record, where it has one, is reserved, or handed while this process saves it so before
 *  handing the Send over (`handing`), no row or mark stands, and this process holds nothing of
 *  it; or a Stop withdrew it and its reply is still owed, since the Stop that recorded the
 *  withdrawal reads this again for each frame it captured, and must keep naming them until its
 *  reply is posted. Any other handed record is not: its host, a pane's bridge or a terminal's
 *  mod, may still hold the Send, handed by this process or an earlier one, and its cancel can end
 *  with Claude Code starting it, so only the host's own answer that it removed the Send untaken
 *  withdraws it (the bridge's withdrawn lines, the mod's withdrawn rows). While the restore's read
 *  of the transcript is pending, only a reservation whose record shows no write of its Send may
 *  have run is (`noOfferMayHaveWritten`): no host holds a Send never written, and no read can find
 *  a row of it. Every other record waits for that read, which may find the Send's row. */
function stopMayWithdraw(attempt: AttemptRecord | undefined, live: Live): boolean {
  if (live.holds) return false
  if (live.restoreReadPending) {
    return attempt?.state === "reserved" && noOfferMayHaveWritten(attempt)
  }
  if (attempt === undefined || attempt.state === "reserved") return true
  if (attempt.state === "handed") {
    return live.handing && (attempt.links?.length ?? 0) === 0
  }
  return attempt.state === "withdrawn" && attempt.posted !== true && idle(live)
}

/** Whether the record shows that no write of its Send may have run unseen: this release saved it,
 *  and no write went out (`wrote` absent), the one that went out is still the only one (`open`), or
 *  the latest was refused having written nothing with none before it that may have written
 *  (`refused`). An earlier release's record shows nothing of its writes (`earlierRelease`), and a
 *  record whose write ended unanswered, was cut short or failed may have had a write run
 *  (`unknown`, `failed`). */
function noOfferMayHaveWritten(record: AttemptRecord): boolean {
  return (
    record.earlierRelease !== true &&
    (record.wrote === undefined || record.wrote === "open" || record.wrote === "refused")
  )
}

/** Whether nothing of the Send was written: the host's answer that ended its write says that write
 *  wrote nothing (`answer`), and the record shows no earlier write that may have run
 *  (`noOfferMayHaveWritten`). Every answer that tells the person the Send never ran, or takes back
 *  its hand-over, reads this, so none follows a write that may have run. */
export function nothingWritten(record: AttemptRecord | undefined, answer: WriteClass): boolean {
  return answer === "nothing" && (record === undefined || noOfferMayHaveWritten(record))
}

/** The cannot-tell answer for `cause`. */
function untold(cause: CannotTellCause): Decision {
  return {
    frame: "cannot-tell",
    pass: "cannot-tell",
    cannotTell: cause,
    canWithdraw: false,
    answerGivenUp: false,
  }
}

/** The cannot-tell answer for `cause` once its reply may post, and until then a wait: the frame goes
 *  back to the listener undecided, and a pass posts nothing yet (`cannotTellWaits`). */
function untoldAtBound(input: DecideInput, cause: CannotTellCause): Decision {
  return cannotTellWaits(cause, input.replyHeld) ? answer("wait", "nothing") : untold(cause)
}

/** Settle the write on the record's row. */
const take = (): Decision => answer("take", "take")

function decideAttempt(input: DecideInput, attempt: AttemptRecord | undefined): Decision {
  const { live } = input
  if (attempt === undefined) {
    return answer("hand-over", "nothing", { canWithdraw: stopMayWithdraw(undefined, live) })
  }
  switch (attempt.state) {
    case "withdrawn":
      return answer("refuse", "nothing", { canWithdraw: stopMayWithdraw(attempt, live) })
    case "given-up":
      if (attempt.posted === true) return answer("refuse", "nothing")
      return {
        frame: "refuse",
        pass: "give-up-reply",
        drop: attempt.drop,
        canWithdraw: false,
        answerGivenUp: false,
      }
    case "refused":
      return answer("refuse", attempt.posted === true ? "nothing" : "refusal-reply")
    case "confirmed":
      return answer("taken", "nothing")
    case "written":
    case "row-by-identity":
      return take()
    case "cannot-tell":
      return cannotTell(attempt, input.replyHeld)
    case "row-by-words":
      // A row of the words of a Send its host took is its row.
      return live.syncing || live.holds || attempt.taken !== undefined
        ? take()
        : untoldAtBound(input, "words")
    case "prompt-taken":
      if (attempt.taken !== undefined) return takenStatus(attempt.taken)
      return live.holds ? answer("taken", "nothing") : untoldAtBound(input, "prompt")
    case "handed":
      if (live.holds) return answer("taken", "nothing")
      if ((attempt.links?.length ?? 0) > 0) return untoldAtBound(input, "link")
      // A Send handed over that no process holds was handed over before a restart; where nothing
      // guards its second write, whether Claude Code has it cannot be told.
      if (input.unguardedPane === true) return untoldAtBound(input, "unguarded")
      // While this process saves the record handed, no host has the Send yet.
      if (input.modHost === true && !live.handing && !writeOnceMayCover(attempt, input.frame)) {
        return untoldAtBound(input, "unguarded")
      }
      if (pastBoundAfterUnseenWrite(input, attempt)) return untoldByPass("unknown")
      return answer("hand-over", "nothing", {
        canWithdraw: stopMayWithdraw(attempt, live),
        answerGivenUp: inForce(attempt, live),
      })
    case "reserved":
      if (live.holds) return answer("taken", "nothing")
      if (pastBoundAfterUnseenWrite(input, attempt)) return untoldByPass("unknown")
      return answer("hand-over", "nothing", {
        canWithdraw: stopMayWithdraw(attempt, live),
        answerGivenUp: inForce(attempt, live),
      })
  }
}

/** Whether nothing holds the Send's reply any more (`DecideInput.replyHeld`), its bound passed among
 *  the rest, for a record a write of which may have run unseen: one that ended unanswered or a
 *  restart cut short (`wrote` `unknown`), or one the mod failed after it may have written
 *  (`failed`). Claude Code may have such a Send, so past its bound no frame hands it over again,
 *  and it gets the cannot-tell answer a Stop's unknown mark gets, which the attempt's own row,
 *  where one is read, still moves to written. A record whose every write was refused having
 *  written nothing is no such record, and is handed over again. */
function pastBoundAfterUnseenWrite(input: DecideInput, record: AttemptRecord): boolean {
  if (record.wrote !== "unknown" && record.wrote !== "failed") return false
  return !input.replyHeld
}

/** Whether the mod's answer to the record's write said its write-once record of the Send's event
 *  did not save, or named nothing of it (`modRecord` `unsaved`). */
function modRecordUnsaved(record: AttemptRecord): boolean {
  return record.modRecord === "unsaved"
}

/** Whether the mod's write-once record of the handed record's Envoy event may cover a second
 *  hand-over of the Send: the handed save kept the event id of its write, and no answer of the mod
 *  to that write came (`wrote` `open` or `unknown`), as where the server died or its request timed
 *  out while the mod went on, which leaves the mod's own record of it; a failure after which it may
 *  have written leaves none, and neither does an answer that said that record did not save. A
 *  frame that asks must carry that same event id, since the mod writes a frame with none unguarded
 *  and finds no record under another. A recovery pass asks with no frame, and waits for one. */
function writeOnceMayCover(record: AttemptRecord, frame: DecideInput["frame"]): boolean {
  if (record.eventId === undefined || modRecordUnsaved(record)) return false
  if (record.wrote !== "open" && record.wrote !== "unknown") return false
  return frame === undefined || frame.eventId === record.eventId
}

/** A cannot-tell answer's cell: posted, it is answered, by the taken status where a host's take
 *  came after it (`takenStatus`); owed, it waits while its reply must (`cannotTellWaits`), and then
 *  the frame posts it itself, except on the causes a recovery pass answers (`WAIT_CAUSES`). */
function cannotTell(
  attempt: Extract<AttemptRecord, { state: "cannot-tell" }>,
  replyHeld: boolean,
): Decision {
  if (attempt.posted === true) {
    return attempt.taken === undefined ? answer("taken", "nothing") : takenStatus(attempt.taken)
  }
  if (cannotTellWaits(attempt.cause, replyHeld)) return answer("wait", "nothing")
  if (WAIT_CAUSES[attempt.cause] !== true) return untold(attempt.cause)
  return untoldByPass(attempt.cause)
}

/** The cannot-tell answer for `cause` on one of the causes a recovery pass answers
 *  (`WAIT_CAUSES`): the frame goes back to the listener, and the pass posts the reply. */
function untoldByPass(cause: CannotTellCause): Decision {
  return {
    frame: "wait",
    pass: "cannot-tell",
    cannotTell: cause,
    canWithdraw: false,
    answerGivenUp: false,
  }
}

/** A Send its host took, which shows the taken status until a written receipt of its row replaces
 *  it: never a cannot-tell, and nothing handed over. Its pass posts the status while it is owed. */
function takenStatus(taken: NonNullable<AttemptRecord["taken"]>): Decision {
  if (taken.posted) return answer("taken", "nothing")
  return {
    frame: "taken",
    pass: "taken-status",
    taken: taken.report,
    canWithdraw: false,
    answerGivenUp: false,
  }
}

/** Whether a sync that found `row` durable for an attempt now `cannot-tell` supersedes that answer
 *  with a written receipt: this attempt's own row alone, never a words row, nor a row a failed
 *  fsync may have dropped. */
export function supersedesCannotTell(record: AttemptRecord, row: string): boolean {
  if (record.state !== "cannot-tell" || record.row !== row || record.cause === "unsynced") {
    return false
  }
  return record.named === "attempt"
}
