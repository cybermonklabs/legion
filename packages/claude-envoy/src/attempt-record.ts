import type { ModRecordState } from "../hooks/mod-protocol"
import type { InboxTakenReport } from "./inbox-taken-report"
import type { InboxDrop } from "./legion-inbox"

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

export const ROW_NAMINGS = ["attempt", "words"] as const
export type RowNaming = (typeof ROW_NAMINGS)[number]

export const WRITE_HISTORIES = ["open", "refused", "unknown", "failed"] as const
export type WriteHistory = (typeof WRITE_HISTORIES)[number]

export type WriteClass = "nothing" | "maybe"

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

const WAIT_CAUSES: Readonly<Partial<Record<CannotTellCause, true>>> = {
  unsynced: true,
  conflict: true,
  unknown: true,
}

const REPLY_AT_ONCE: Readonly<Partial<Record<CannotTellCause, true>>> = {
  missing: true,
  unsynced: true,
  conflict: true,
}

export function cannotTellWaits(cause: CannotTellCause, held: boolean): boolean {
  return held && REPLY_AT_ONCE[cause] !== true
}

export interface Withdrawal {
  readonly reason: string
  readonly recordedAt?: number
  readonly unnamed?: true
  readonly restored?: true
  readonly afterWrite?: true
}

interface RecordFields {
  readonly row?: string
  readonly named?: RowNaming
  readonly links?: readonly string[]
  readonly posted?: boolean
  readonly cause?: CannotTellCause
  readonly withdrawal?: Withdrawal
  readonly receipt?: "written" | "confirmed"
  readonly drop?: InboxDrop
  readonly since?: number
  readonly wrote?: WriteHistory
  readonly modRecord?: ModRecordState
  readonly taken?: { readonly report: InboxTakenReport; readonly posted: boolean }
  readonly earlierRelease?: true
  readonly wordsDigest?: string
  readonly eventId?: string
  readonly withdrawnLate?: string
}

export type AttemptRecord =
  | (RecordFields & { readonly state: Exclude<AttemptState, "cannot-tell" | "given-up"> })
  | (RecordFields & { readonly state: "cannot-tell"; readonly cause: CannotTellCause })
  | (RecordFields & { readonly state: "given-up"; readonly drop: InboxDrop })

export interface Live {
  readonly holds: boolean
  readonly syncing: boolean
  readonly restoreReadPending: boolean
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

export type CardInput = "none" | "kept" | "answer-owed"

export interface DecideInput {
  readonly record?: AttemptRecord
  readonly live: Live
  readonly command: CommandInput
  readonly card: CardInput
  readonly cardRow?: boolean
  readonly conflict?: boolean
  readonly ownRowRead?: boolean
  readonly withdrawal?: { readonly posted: boolean }
  readonly unguardedPane?: boolean
  readonly modHost?: boolean
  readonly frame?: { readonly eventId?: string }
  readonly replyHeld: boolean
}

export interface ReceiptFacts {
  readonly unknown: boolean
  readonly withdrawn: boolean
  readonly written: boolean
  readonly confirmed: boolean
}

export interface ReceiptDecideInput {
  readonly receipts: ReceiptFacts
  readonly holds: boolean
}

export interface ReceiptDecision {
  readonly frame: Extract<FrameAnswer, "hand-over" | "take" | "taken" | "wait" | "refuse">
}

export type FrameAnswer =
  | "hand-over"
  | "take"
  | "taken"
  | "cannot-tell"
  | "wait"
  | "refuse"
  | "command"
  | "card"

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

const READ_STATES: Readonly<Partial<Record<AttemptState, true>>> = {
  reserved: true,
  handed: true,
  "prompt-taken": true,
  "row-by-words": true,
  "row-by-identity": true,
}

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

function receiptFrame({ receipts, holds }: ReceiptDecideInput): ReceiptDecision {
  if (receipts.unknown) return { frame: "wait" }
  if (receipts.withdrawn) return { frame: "refuse" }
  if (receipts.written) return { frame: "take" }
  if (receipts.confirmed || holds) return { frame: "taken" }
  return { frame: "hand-over" }
}

export function ownRowDecides(record: AttemptRecord): boolean {
  if (READ_STATES[record.state] === true || owedUnknownMark(record)) return true
  if (record.posted === true) return false
  if (record.state === "given-up") return true
  return record.state === "cannot-tell" && record.cause === "missing" && record.row === undefined
}

export function owedUnknownMark(record: AttemptRecord | undefined): boolean {
  return record?.state === "cannot-tell" && record.cause === "unknown" && record.posted !== true
}

export function postedUnknownMark(record: AttemptRecord | undefined): boolean {
  return record?.state === "cannot-tell" && record.cause === "unknown" && record.posted === true
}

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

const idle = (live: Live): boolean => !live.holds && !live.syncing && !live.restoreReadPending

function inForce(attempt: AttemptRecord | undefined, live: Live): boolean {
  if (attempt === undefined || live.holds || live.restoreReadPending) return false
  return attempt.state === "reserved" || attempt.state === "handed"
}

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

function noOfferMayHaveWritten(record: AttemptRecord): boolean {
  return (
    record.earlierRelease !== true &&
    (record.wrote === undefined || record.wrote === "open" || record.wrote === "refused")
  )
}

export function nothingWritten(record: AttemptRecord | undefined, answer: WriteClass): boolean {
  return answer === "nothing" && (record === undefined || noOfferMayHaveWritten(record))
}

function untold(cause: CannotTellCause): Decision {
  return {
    frame: "cannot-tell",
    pass: "cannot-tell",
    cannotTell: cause,
    canWithdraw: false,
    answerGivenUp: false,
  }
}

function untoldAtBound(input: DecideInput, cause: CannotTellCause): Decision {
  return cannotTellWaits(cause, input.replyHeld) ? answer("wait", "nothing") : untold(cause)
}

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
      return live.syncing || live.holds || attempt.taken !== undefined
        ? take()
        : untoldAtBound(input, "words")
    case "prompt-taken":
      if (attempt.taken !== undefined) return takenStatus(attempt.taken)
      return live.holds ? answer("taken", "nothing") : untoldAtBound(input, "prompt")
    case "handed":
      if (live.holds) return answer("taken", "nothing")
      if ((attempt.links?.length ?? 0) > 0) return untoldAtBound(input, "link")
      if (input.unguardedPane === true) return untoldAtBound(input, "unguarded")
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

function pastBoundAfterUnseenWrite(input: DecideInput, record: AttemptRecord): boolean {
  if (record.wrote !== "unknown" && record.wrote !== "failed") return false
  return !input.replyHeld
}

function modRecordUnsaved(record: AttemptRecord): boolean {
  return record.modRecord === "unsaved"
}

function writeOnceMayCover(record: AttemptRecord, frame: DecideInput["frame"]): boolean {
  if (record.eventId === undefined || modRecordUnsaved(record)) return false
  if (record.wrote !== "open" && record.wrote !== "unknown") return false
  return frame === undefined || frame.eventId === record.eventId
}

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

function untoldByPass(cause: CannotTellCause): Decision {
  return {
    frame: "wait",
    pass: "cannot-tell",
    cannotTell: cause,
    canWithdraw: false,
    answerGivenUp: false,
  }
}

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

export function supersedesCannotTell(record: AttemptRecord, row: string): boolean {
  if (record.state !== "cannot-tell" || record.row !== row || record.cause === "unsynced") {
    return false
  }
  return record.named === "attempt"
}
