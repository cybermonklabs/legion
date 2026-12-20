// One record per attempt of a person's Send, for a terminal session and a pane whose Legion bridge
// takes no receipts, and the one decision every caller reads from it (`decide`). A frame, a
// recovery pass, a Stop, a give-up, the live write's row sync and the live view's tag each read
// their answer from `decide`, so no caller decides from facts of its own and two callers never
// disagree about one attempt.

/** What an attempt came to, as its record saves it. Each state is saved before the act it permits:
 *  `handed` before the hand-over, `prompt-taken` before the frame's acknowledgement, `written`
 *  before the receipt posts, an answer before its reply posts.
 *  - `reserved`: Dispatch accepted the attempt with a write receipt to post; nothing went to
 *    Claude Code yet.
 *  - `handed`: the frame handed the Send over and the write's answer has not come.
 *  - `prompt-taken`: the mod took the Send as a prompt, which names no row.
 *  - `row-by-words`: a row of the Send's words came after the mod took it as a prompt.
 *  - `row-by-identity`: a row tied to the Send by identity: its own id or its writer's word.
 *  - `written`: a sync found the record's row durable; the receipt posts next.
 *  - `confirmed`: the receipt posted.
 *  - `cannot-tell`: whether Claude Code has the Send cannot be told. It is held and provisional:
 *    only a written receipt of this attempt's own synced row supersedes it, or of a row its message
 *    alone names once Dispatch's thread, unread when the answer was given, proves this attempt
 *    (`supersedesCannotTell`).
 *  - `refused`: the write was refused with a reply. */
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
] as const
export type AttemptState = (typeof ATTEMPT_STATES)[number]

/** How a record's row names its attempt: by the attempt itself (its own row id, or its writer's
 *  word for this attempt), by the message alone (a row with no attempt, a mod's stamp of the
 *  message, an old pane's tag), which only Dispatch's thread can tie to this attempt, or by its
 *  words alone, which can be another input that said the same and never shows a take. */
export const ROW_NAMINGS = ["attempt", "message", "words"] as const
export type RowNaming = (typeof ROW_NAMINGS)[number]

/** Why an attempt cannot be told. The frame waits on the three a recovery pass answers (`unsynced`,
 *  `conflict`, `unknown`) and posts the reply itself on the others. `thread-unread` is a row its
 *  message alone names whose thread could not be read: a later read that proves this attempt
 *  moves it to written. */
export const CANNOT_TELL_CAUSES = [
  "link",
  "prompt",
  "words",
  "missing",
  "threads",
  "thread-unread",
  "unsynced",
  "conflict",
  "unknown",
] as const
export type CannotTellCause = (typeof CANNOT_TELL_CAUSES)[number]

export interface AttemptRecord {
  readonly state: AttemptState
  /** The row the state rests on. */
  readonly row?: string
  readonly named?: RowNaming
  /** Rows held while this Send writes, linked to it by their words: no take, never drawn, and
   *  never the record's row. */
  readonly links?: readonly string[]
  /** For `cannot-tell` and `refused`: the reply is posted (true) or owed (false). */
  readonly posted?: boolean
  readonly cause?: CannotTellCause
}

/** What the attempt came to, as `decide` reads it: the record's state, or a Stop's withdrawal or an
 *  owed give-up, which their own saved lists hold beside the record. */
export type AttemptViewState = AttemptState | "withdrawn" | "given-up"

export interface AttemptView extends Omit<AttemptRecord, "state">, ViewSource {
  readonly state: AttemptViewState
}

/** What this process holds of the attempt, never saved: a restart begins with none of it. */
export interface Live {
  /** This process handed the Send over and still holds it: its write has not answered, or it
   *  waits for its row (`holdsAttempt`). */
  readonly holds: boolean
  /** A sync of the attempt's row runs in this process. */
  readonly syncing: boolean
  /** The restore's read of Claude Code's transcript has not succeeded for this restored attempt. */
  readonly restoreReadPending: boolean
}

export const NOT_LIVE: Live = { holds: false, syncing: false, restoreReadPending: false }

/** An attempt view's extra facts: the saved record's own state, where the view shows a row its
 *  message holds that no record names (`fromMessage`), and whether its row is the message's tag
 *  row an earlier release's bridge wrote (`tagRow`), whose frame leaves the thread to a pass. */
export interface ViewSource {
  readonly recordState?: AttemptState
  readonly fromMessage?: boolean
  readonly tagRow?: boolean
}

/** Dispatch's thread of the message: it holds this attempt alone, it holds another too, or it
 *  could not be read. */
export type ThreadAnswer = "only" | "other" | "unread"

export interface CommandInput {
  readonly state: "none" | "queued" | "started" | "answered" | "interrupted"
  readonly replyPending: boolean
}

export const NO_COMMAND: CommandInput = { state: "none", replyPending: false }

/** A card: an attempt handled with no reservation that no Stop withdrew and no Send of it is
 *  held (`kept`), or one whose card reply is owed (`answer-owed`). */
export type CardInput = "none" | "kept" | "answer-owed"

export interface DecideInput {
  readonly attempt?: AttemptView
  /** The attempt's own row id (`inboxAttemptUUID`), where it has one. */
  readonly ownId?: string
  readonly live: Live
  readonly thread?: ThreadAnswer
  readonly command: CommandInput
  readonly card: CardInput
  /** For a card: a row its message holds by identity that no record rests on stands, as the
   *  card's own row the mod stamped as the message. */
  readonly cardRow?: boolean
}

/** - `hand-over`: hand the Send to Claude Code, saving `handed` first.
 *  - `take`: settle the write: sync the record's row where it is not durable yet, then post the
 *    receipt.
 *  - `taken`: hand nothing over and post nothing now: a take this process holds answers, or the
 *    attempt is answered.
 *  - `cannot-tell`: hand nothing over and post the cannot-tell reply, once.
 *  - `wait`: return the frame to the listener undecided; a later frame or pass decides it.
 *  - `refuse`: hand nothing over; a refusal, a withdrawal or a give-up answers the attempt.
 *  - `read-thread`: read Dispatch's thread and decide again with its answer.
 *  - `command`: the command path decides.
 *  - `card`: the card path decides. */
export type FrameAnswer =
  | "hand-over"
  | "take"
  | "taken"
  | "cannot-tell"
  | "wait"
  | "refuse"
  | "read-thread"
  | "command"
  | "card"

/** What a recovery pass does: settle the write, post the cannot-tell reply, post the reply a Stop,
 *  a refusal, a give-up or a card owes, read the thread first, leave the attempt to the command
 *  path, or nothing. */
export type PassAnswer =
  | "take"
  | "cannot-tell"
  | "stop-reply"
  | "refusal-reply"
  | "give-up-reply"
  | "card-reply"
  | "read-thread"
  | "command"
  | "nothing"

export type TagAnswer = "identity" | "words" | "none"

export interface Decision {
  readonly frame: FrameAnswer
  readonly pass: PassAnswer
  readonly canWithdraw: boolean
  readonly answerGivenUp: boolean
  /** The rows a sync of this attempt's write reads, its own and no other attempt's. */
  readonly sync: readonly string[]
  readonly tag: TagAnswer
}

const tagOf = (attempt: AttemptView | undefined): TagAnswer => {
  if (attempt?.row === undefined) return "none"
  return attempt.named === "words" ? "words" : "identity"
}

const answer = (
  frame: FrameAnswer,
  pass: PassAnswer,
  attempt: AttemptView | undefined,
  more: Partial<Pick<Decision, "canWithdraw" | "answerGivenUp" | "sync">> = {},
): Decision => ({
  frame,
  pass,
  canWithdraw: more.canWithdraw ?? false,
  answerGivenUp: more.answerGivenUp ?? false,
  sync: more.sync ?? [],
  tag: tagOf(attempt),
})

/** The answer every caller reads for one attempt. Pure: it reads only its input. The command and
 *  card inputs are read first, so a command or a card takes its own answer whatever record it,
 *  or another attempt of its message, holds. A card a Stop finds waiting in this process's queue
 *  is withdrawn where this process holds nothing of it; a frame of a card that comes back is
 *  never a Stop's candidate (`UserTurnRouter.withdrawalCandidate`). */
export function decide(input: DecideInput): Decision {
  const { command, card } = input
  if (command.state !== "none") {
    const queued = command.state === "queued" && !command.replyPending
    const own = ownView(input)
    return {
      frame: "command",
      pass: "command",
      canWithdraw: queued && stopMayWithdraw(own),
      answerGivenUp: inForce(own),
      sync: [],
      tag: "none",
    }
  }
  const cardWithdraw = !input.live.holds && !input.live.restoreReadPending
  if (card === "kept") {
    return answer("card", "nothing", undefined, {
      answerGivenUp: true,
      canWithdraw: cardWithdraw && input.cardRow !== true,
    })
  }
  // An owed card reply is the attempt's one answer, which a Stop's withdrawal would contradict.
  if (card === "answer-owed") return answer("card", "card-reply", undefined)
  return decideAttempt(input)
}

/** The input as the attempt's own record shows it, leaving out a row its message holds that no
 *  record names: a command attempt records and writes no row of its own, so such a row is another
 *  attempt's, which decides nothing for this one. */
function ownView(input: DecideInput): DecideInput {
  const { attempt } = input
  if (attempt?.fromMessage !== true || attempt.recordState === undefined) return input
  return {
    ...input,
    attempt: { state: attempt.recordState, ...(attempt.links ? { links: attempt.links } : {}) },
  }
}

/** Whether a give-up may answer the attempt: a reservation in force, neither written nor unknown,
 *  that no Stop withdrew and this process holds nothing of. */
function inForce({ attempt, live }: DecideInput): boolean {
  if (attempt === undefined || live.holds || live.restoreReadPending) return false
  return attempt.state === "reserved" || attempt.state === "handed"
}

/** Whether a Stop may withdraw the attempt: nothing shows Claude Code may have it. Its record,
 *  where it has one, is reserved or handed with no held row's link, no row or mark stands, and
 *  this process holds nothing of it. */
function stopMayWithdraw({ attempt, live }: DecideInput): boolean {
  if (live.holds || live.restoreReadPending) return false
  if (attempt === undefined) return true
  if (attempt.state === "reserved") return true
  return attempt.state === "handed" && (attempt.links?.length ?? 0) === 0
}

function decideAttempt(input: DecideInput): Decision {
  const { attempt, live, thread, ownId } = input
  if (attempt === undefined) {
    return answer("hand-over", "nothing", undefined, { canWithdraw: stopMayWithdraw(input) })
  }
  const ownSync = (row: string): readonly string[] =>
    ownId === undefined || ownId === row ? [row] : [row, ownId]
  switch (attempt.state) {
    case "withdrawn":
      return answer("refuse", attempt.posted === true ? "nothing" : "stop-reply", attempt)
    case "given-up":
      return answer("refuse", "give-up-reply", attempt)
    case "refused":
      return answer("refuse", attempt.posted === true ? "nothing" : "refusal-reply", attempt)
    case "confirmed":
      return answer("taken", "nothing", attempt)
    case "cannot-tell":
      // Only a pass reads the thread again for an answer given for want of a readable one; a
      // frame answers from the record as it stands.
      if (attempt.cause === "thread-unread" && attempt.row !== undefined && thread !== "unread") {
        if (thread === "only") return answer("take", "take", attempt, { sync: [attempt.row] })
        if (thread === undefined) {
          return answer(attempt.posted === true ? "taken" : "cannot-tell", "read-thread", attempt)
        }
      }
      if (attempt.posted === true) return answer("taken", "nothing", attempt)
      return attempt.cause === "unsynced" ||
        attempt.cause === "conflict" ||
        attempt.cause === "unknown"
        ? answer("wait", "cannot-tell", attempt)
        : answer("cannot-tell", "cannot-tell", attempt)
    case "written":
      return answer("take", "take", attempt)
    case "row-by-identity": {
      if (live.restoreReadPending) return answer("wait", "nothing", attempt)
      const row = attempt.row
      if (row === undefined) return answer("cannot-tell", "cannot-tell", attempt)
      if (attempt.named === "attempt" || live.syncing) {
        return answer("take", "take", attempt, { sync: ownSync(row) })
      }
      // A frame of an earlier release's tag row returns to the listener, and a pass reads the
      // thread and answers it.
      if (thread === undefined) {
        return answer(attempt.tagRow === true ? "wait" : "read-thread", "read-thread", attempt)
      }
      if (thread === "only") return answer("take", "take", attempt, { sync: [row] })
      // A thread that holds another attempt, or that cannot be read, leaves it untold.
      return answer("cannot-tell", "cannot-tell", attempt)
    }
    case "row-by-words":
      if (live.syncing || live.holds) {
        return answer(
          "take",
          "take",
          attempt,
          attempt.row === undefined ? {} : { sync: [attempt.row] },
        )
      }
      return answer("cannot-tell", "cannot-tell", attempt)
    case "prompt-taken":
      return live.holds
        ? answer("taken", "nothing", attempt)
        : answer("cannot-tell", "cannot-tell", attempt)
    case "handed":
      if (live.holds) {
        return answer("taken", "nothing", attempt, ownId === undefined ? {} : { sync: [ownId] })
      }
      if ((attempt.links?.length ?? 0) > 0) return answer("cannot-tell", "cannot-tell", attempt)
      if (live.restoreReadPending) return answer("wait", "nothing", attempt)
      return answer("hand-over", "nothing", attempt, {
        canWithdraw: stopMayWithdraw(input),
        answerGivenUp: inForce(input),
      })
    case "reserved":
      if (live.holds) return answer("taken", "nothing", attempt)
      if (live.restoreReadPending) return answer("wait", "nothing", attempt)
      return answer("hand-over", "nothing", attempt, {
        canWithdraw: stopMayWithdraw(input),
        answerGivenUp: inForce(input),
      })
  }
}

/** Whether a sync that found `row` durable for an attempt now `cannot-tell` supersedes that answer
 *  with a written receipt: this attempt's own row, or a row its message alone names that the
 *  answer rests on for want of a readable thread, once a read of the thread `proven` this attempt
 *  alone; never a words row. */
export function supersedesCannotTell(record: AttemptRecord, row: string, proven = false): boolean {
  if (record.state !== "cannot-tell" || record.row !== row) return false
  return record.named === "attempt" || (proven && record.cause === "thread-unread")
}
