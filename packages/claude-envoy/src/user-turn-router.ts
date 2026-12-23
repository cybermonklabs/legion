// Where a person's message from Dispatch's Agents page goes.
//
// An inbound frame arrives as one rendered card naming its sender, which is the delivery, unless
// it is a person's own direct message to this session: that becomes the session's own user turn,
// a `/` message runs as the command it is, a pick sets what it names, and a BTW is answered off
// to the side.
//
// The accept step is the security of all of it, and it is one step both Envoy plugins take:
// `acceptUserTurn` in `@legion/pi-shared/accept-user-turn`, which the Oh My Pi plugin
// (`acceptedUserTurn`, `packages/pi-envoy/extensions/envoy.ts`) calls too, so a fix to the rule
// lands in both. The order of its steps - and why the attempt is recorded before Dispatch is
// asked, a 404 included - is stated there. What this host puts into it: its own record of
// handled attempts (`./user-turn-state`, a file that outlives the process), the session's
// Dispatch bounded by `ACCEPT_TIMEOUT_MS`, the session id a `/clear` moves, and these warnings.
// The listener takes an envelope's source from whoever publishes it and every session on the
// bus holds that token, so a frame saying a person wrote it proves nothing: what makes a turn
// is Dispatch recording that this session accepted that very attempt, and what it injects is
// the body Dispatch answers with, never the frame's own text.
import { createHash } from "node:crypto"
import { comparableLines, type MessageDelivery, type MessageRead } from "@legion/contracts"
import { mayHaveReachedServer } from "@legion/contracts/http-status"
import {
  type DeliveryReplyAnswer,
  type DeliveryReplyArgs,
  type DeliveryReplyTarget,
  type DispatchDelivery,
  inboundTimestamp,
  messageReplyTarget,
  type RenderInboundResult,
} from "@legion/envoy-client/delivery"
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  stillRunningText,
  writeStillRunning,
} from "@legion/envoy-client/dispatch-http"
import { pictureAddresses } from "@legion/envoy-client/dispatch-pictures"
import { messageFor } from "@legion/envoy-client/errors"
import { readInboundCard } from "@legion/envoy-client/inbound-card"
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  actOnAttempt,
  confirmWrite,
  frameOwnsHandoff,
  type HandledSendWords,
  isOwnMovedReply,
  isUserTurnCandidate,
  type QueuedRecovery,
  recoverOnAttempt,
  recoverReservations,
  type SavedSendOutcome,
  savedSendOutcome,
  stopAnswerOwed,
  UserTurnAcceptanceUnresolvedError,
  type UserTurnAcceptFrame,
  type UserTurnReservations,
  UserTurnUndecidedError,
  type UserTurnWithdrawals,
} from "@legion/pi-shared/accept-user-turn"
import { withDeliveredPictures } from "@legion/pi-shared/delivery-pictures"
import {
  type AcceptedUserTurn,
  handledAttemptKey,
  INTERRUPTED_COMMAND_REPLY,
  MOVED_COMMAND_REFUSAL,
  parseAttemptKey,
  typedInputReply,
} from "@legion/pi-shared/dispatch-user-turn"
import type { ContentBlock } from "@legion/pi-shared/pi-types"
import type { ModContentBlock, ModEffort, ModEvent } from "../hooks/mod-protocol"
import { CLAUDE_EFFORT_LEVELS, CLAUDE_PROVIDER, listedModels } from "./agent-stream-claude"
import { AGENT_STREAM_CALL_TIMEOUT_MS } from "./agent-stream-runner"
import {
  type CannotTellCause,
  type CardInput,
  type CommandInput,
  type DecideInput,
  type Decision,
  decide,
  type FrameAnswer,
  type Live,
  nothingWritten,
  owedUnknownMark,
  supersedesCannotTell,
  type WriteClass,
} from "./attempt-record"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import {
  type NativeSendText,
  ROW_SYNC_WAIT_MS,
  TranscriptRowMissingError,
} from "./claude-transcript"
import type { ChannelNotificationOutcome } from "./envoy-channel-server"
import type { InboxTakenReport } from "./inbox-taken-report"
import { attemptOfInboxRow } from "./inbox-uuid"
import {
  HANDOFF_RETRY_MS,
  type InboxDrop,
  InboxDropError,
  type InboxHold,
  InboxLegacyConflictError,
  type InboxNotifier,
  InboxNotTakenError,
  InboxRowUnsavedError,
  InboxUnansweredError,
  inboxLineUUID,
  RECEIPTS_BACKOFF_MAX_MS,
} from "./legion-inbox"
import { ModRequestNotSentError, ModRequestUnansweredError, writeClass } from "./mod-link"
import { ComposerSendRefused, type ModSession } from "./mod-session"
import type { TakenMessage } from "./taken-messages"
import {
  type CardReply,
  HANDLED_ATTEMPTS_MAX,
  type LateWrite,
  NativeRowUnsyncedError,
  type PostedAnswer,
  type ReceiptTurnState,
  type RecordTurnState,
  type RowLink,
  UNKNOWN_SEND_BOUND_MS,
  type UserTurnState,
} from "./user-turn-state"

/**
 * How long a person's direct message waits on Dispatch's acceptance. An unresolved answer leaves
 * the frame for listener redelivery, without holding every later message behind this one.
 */
const ACCEPT_TIMEOUT_MS = 10_000

/**
 * How long after Dispatch's router answered a handoff record `404 NO_ROUTE` the session writes each
 * Send whose record it does not owe with no record before it asks for one again, so a Dispatch
 * rolled forward to a build that serves the route records the handoffs again within this long; and
 * how long an owed record holds its Send while the router answers so (`recordHandoff`).
 */
export const HANDOFF_ROUTE_RECHECK_MS = 10 * 60_000

const PICTURES_TIMEOUT_MS = 20_000

/**
 * How long a command runs before the person is told it is still running. Deliberately below the
 * 30 seconds the Agents page waits for a pick's answer (`SWITCH_ANSWER_DEADLINE_MS` in
 * `packages/dispatch/web/src/features/agent-view/use-session-switch.ts`), so a person learns why
 * the answer is late before the page stops waiting for it.
 */
export const COMMAND_WAITING_MS = 10_000

/** The variable that names a shorter wait than `COMMAND_WAITING_MS` for the channel server's
 *  router (`shorterInterval`): the real-binary row whose command is still running waits for the
 *  notice it sends. */
export const COMMAND_WAITING_VARIABLE = "CLAUDE_ENVOY_COMMAND_WAITING_MS"

/** The most messages whose row of the conversation has not arrived yet. In a terminal session a
 *  person's messages are delivered one at a time and the row follows within a moment; in a Legion
 *  pane the queue hands the bridge each line without waiting for the one before it, and a row is
 *  matched by its line's id alone. This is the bound that keeps a message whose row never came from
 *  being matched against a much later one. It bounds the rows a terminal session holds while a
 *  Send of their words writes too (`takeByWords`). */
export const AWAITED_ROWS_MAX = 16

/** The most user rows this session remembers that matched no message, and for how long. The
 *  Legion bridge announces the row id it hands a Send's line over again under (`rehand`) before
 *  Claude Code can write a row of it, so that row is the line's at once (`lineOf`); a row whose id
 *  only a later line names (`row_uuid`), as where the announcement never reached this process, is
 *  taken from here then (`InboxReceiptsHost.saveRow`). A tool result never counts, so in a pane
 *  only the rows of agents' messages, cards, reminders and command echoes fill this. A row gone
 *  from here, past either bound, is found by the next restart's read of the transcript, by its
 *  saved id (`UserTurnState.saveRowUuid`). */
const UNMATCHED_ROWS_MAX = 64
const UNMATCHED_ROW_MS = 60 * 60_000

/** The most answered deliveries this session remembers, so a second answer to one asks Dispatch
 *  to post it. A delivery is answered twice at most, within one command's run; this is the bound
 *  that keeps the record from growing for the session's life. */
const ANSWERED_DELIVERIES_MAX = 64

/** How many recovery passes of one process ask Dispatch to recover a Send whose native write this
 *  session recorded and whose write receipt waits only for the Legion bridge's take of its line
 *  (`ReceiptTurnState.takePending`). No answer of Dispatch's posts that receipt; the bridge's take
 *  does, which the line marked `row_seen` asks for (`handSeenAgain`), so later passes ask Dispatch
 *  nothing of the Send. A frame of the Send that comes back still recovers it once. */
export const TAKE_WAIT_RECOVERS = 1

/** How long before Dispatch stored a person's message a row of its words may be dated and still be
 *  its row: Claude Code dates the row by its host's clock, and Dispatch the message by its own. */
const HANDLED_SEND_CLOCK_ALLOWANCE_MS = 2_000

/** Whether the comparable lines `row` holds the comparable lines `send` as a run of their own: a
 *  row Claude Code folded several inputs into holds each input's lines one after another, beside
 *  the others'. A line that says more than a line of `send` holds none of it. */
function holdsLines(row: readonly string[], send: readonly string[]): boolean {
  for (let start = 0; start + send.length <= row.length; start++) {
    if (send.every((line, index) => row[start + index] === line)) return true
  }
  return false
}

/** Whether the comparable lines `part` are the first part of the comparable lines `send`, as an
 *  event that cut a body carries it: every line but the last is the Send's own, and the last
 *  starts the Send's next line, since the cut can fall inside a line. */
function opensLines(part: readonly string[], send: readonly string[]): boolean {
  const last = part.length - 1
  return (
    last >= 0 &&
    last < send.length &&
    part.every((line, index) =>
      index === last ? send[index]?.startsWith(line) : send[index] === line,
    )
  )
}

/** Whether the transcript row text `text` holds the comparable lines `send` of the message
 *  `messageId`: among its own lines (`holdsLines`), or in a card it holds (`readInboundCard`). A
 *  card writes the message's words on one line of its own (`body`), so no line of the row says them
 *  alone, and it may stand after other inputs Claude Code folded into the row, so each line that
 *  opens a card (`envoy:`) is read as one. A card whose event cut the body (`bodyNote`) holds the
 *  Send where its words are the Send's first part (`opensLines`), and one that carries no words, a
 *  stand-in of an event the bus refused whole, where it names the Send's message: the agent may
 *  have read the message through either. */
function rowHolds(text: string, send: readonly string[], messageId: string): boolean {
  if (holdsLines(comparableLines(text), send)) return true
  const lines = text.split("\n")
  return lines.some((line, index) => {
    if (line !== "envoy:") return false
    const card = readInboundCard(lines.slice(index).join("\n"))
    if (card === undefined) return false
    const words = card.words?.text
    if (card.bodyNote === undefined)
      return words !== undefined && holdsLines(comparableLines(words), send)
    return words === undefined
      ? card.messageId === messageId
      : opensLines(comparableLines(words), send)
  })
}

/** Whether the transcript row text `text` shows every picture of a Send of the message `messageId`
 *  that holds no words, by the links `pictures` its body gives them (`pictureAddresses`): the
 *  Send's own turn and its card each give a picture as its link, so a row whose links hold them,
 *  alone or folded with other inputs, may be either. A card that carries no words, a stand-in of
 *  an event the bus refused whole, holds the Send where it names the Send's message, as for a Send
 *  of words (`rowHolds`). */
function rowShowsPictures(text: string, pictures: readonly string[], messageId: string): boolean {
  const shown = new Set(pictureAddresses(text))
  if (pictures.every((address) => shown.has(address))) return true
  const lines = text.split("\n")
  return lines.some((line, index) => {
    if (line !== "envoy:") return false
    const card = readInboundCard(lines.slice(index).join("\n"))
    return card?.bodyNote !== undefined && card.words === undefined && card.messageId === messageId
  })
}

export function commandStillRunning(command: string): string {
  return `${command} is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.`
}

/**
 * What a person is told when the command they sent printed nothing at all, so a Send is never
 * met with silence.
 *
 * `typedInputReply` answers undefined for an empty output, and that helper is the Oh My Pi
 * plugin's too (`packages/pi-shared/src/dispatch-user-turn.ts`), so the line is written here
 * rather than there.
 */
export function commandPrintedNothing(command: string): string {
  return `${command} ran in this session and printed nothing.`
}

export function modelPicked(model: string): string {
  return `The session's model is now ${model}.`
}

/**
 * What a person is told of a pick of `model` Claude Code did not set: what it said of the pick,
 * and the models this session offers, or why that list could not be read.
 */
export function modelNotSet(
  model: string,
  said: string,
  offered: readonly string[] | { readonly error: string },
): string {
  const why = said.trim().replace(/[.!?\u2026]+$/u, "")
  const models =
    "error" in offered
      ? `The models this session offers could not be read (${offered.error}).`
      : offered.length === 0
        ? "This session lists no model to pick."
        : `The models this session offers: ${offered.join(", ")}.`
  return `Claude Code did not set the model ${model} (${why === "" ? "it printed nothing" : why}). ${models}`
}

/**
 * How Claude Code's own `/model <name>` starts the line that says it put a model in force.
 * Measured on 2.1.310 in a `claude -p` session through a Legion pod's model gateway:
 * `/model haiku` printed "Set model to `Haiku 5.5` for this session only", and
 * `/model claude-haiku-4-5` "Set model to `Haiku 4.5` for this session only". The command takes an
 * alias at once and probes any other name with a one-token request to the model API before it
 * changes anything, so a name the API does not serve is answered with the refusal alone, the model
 * left as it was: `/model probe-missing-model` printed "API error: 403 The requested model
 * 'probe-missing-model' is not available for this API key, or the model name is invalid. Check the
 * models available to you and try again · model not changed". A refusal repeats the name it was
 * given, and a name can hold these words and line breaks, so the line counts only where Claude
 * Code itself writes it: first, or second behind its own notice that it put another model in force
 * (`CLAUDE_MODEL_SUBSTITUTED`). What follows it is Claude Code's too: a line naming a settings file
 * that pins another model, or the organization default that applies on restart, and a
 * `PreModelSwitch` hook's messages (2.1.310 builds the answer as that notice, this line and
 * those, read from its binary). The words are the constant both 2.1.310 and 2.1.311 build the line
 * from.
 */
const CLAUDE_MODEL_SET = "Set model to "

/** A name as Claude Code 2.1.310's notice prints one (`hb` in its binary): only these characters,
 *  cut at 128 with an ellipsis, or "(unrecognized model name)" where none is left. */
const NOTICE_NAME = String.raw`(?:[A-Za-z0-9._:/@[\]-]+…?|\(unrecognized model name\))`

/** The line Claude Code 2.1.310's `/model` writes first when an organization's restriction made it
 *  put another model in force than the one asked for (`bv` in its binary). It holds no line break,
 *  and no refusal of that command starts with these words: each opens with Claude Code's own. */
const CLAUDE_MODEL_SUBSTITUTED = new RegExp(
  String.raw`^Model "${NOTICE_NAME}" is restricted by your organization's settings\. Using ${NOTICE_NAME} instead\.$`,
)

export function thinkingPicked(effort: ModEffort): string {
  return `The session's thinking level is now ${effort}.`
}

/** What stderr says of an accept of message `messageId` Dispatch recorded and gave no copy of its
 *  answer for (`DispatchWriteLandedError`): the attempt is spent as this session's, and the
 *  stored body a turn is made of is not in hand. Every host of this package says it in these
 *  words (`./codex/codex-user-turns`). */
export function acceptLanded(messageId: string, error: DispatchWriteLandedError): string {
  return `Dispatch recorded this session's accept of message ${messageId} and gave no copy of its answer (${error.message}), so no turn or card follows; the delivery waits for recovery`
}

/** What stderr says of a read of Claude Code's transcript for the restored plain reservations
 *  that failed (`UserTurnState.readNativeWrites`): those reservations wait for a later read. The
 *  channel's restore (`./envoy-channel-server`) and each recovery pass say it in these words. */
export function nativeWritesUnread(error: unknown): string {
  return `could not read native writes from this session's transcript (${messageFor(error)}); its restored messages wait for a later read`
}

/** The error reply of a Send a Stop withdrew that no `stopped` answer Dispatch recorded names:
 *  one a Stop's answer left out, or every one of a Stop whose records were on disk only past its
 *  switch point, which sends no answer (`markWaitingPersonMessages`, `./envoy-channel-server`),
 *  and one whose Stop answer is owed, where Dispatch answers the attempt accepted and unsettled
 *  (`stopAnswerOwed`, `@legion/pi-shared/accept-user-turn`). */
export const STOP_WITHDREW_SEND =
  "Claude Code did not run this message: a Stop withdrew it before it reached the session. Send it again to run it."

/** The error reply of a Send whose write cannot be told. In a session that keeps records every
 *  cause of it (`CannotTellCause`, `./attempt-record`) posts it with reason `transcript_unread`
 *  (`answerCannotTell`). Beside a bridge that takes receipts it answers a Send whose write the
 *  bridge's evidence cannot tie to its attempt (`UserTurnState.writeUnknown`): a row or answer
 *  under its message's tag alone, where Dispatch's thread of the message holds more than that
 *  attempt or cannot be read, a guarded bridge's hold of its line, a row a failed fsync may have
 *  dropped, or a Stop's unknown mark. It carries the reason there where the bridge answered the
 *  Send's line `transcript_unread` or `legacy_unknown`, where a failed fsync may have dropped the
 *  row, and where a Stop left the Send unknown, and on a Send its rows answer (`answerByRecord`)
 *  and on a card (`answerCard`); a row under the message's tag alone, or a
 *  hold whose answer named neither, gets it with no reason. It goes out once Dispatch answers the
 *  attempt accepted and unsettled: whether Claude Code has the Send cannot be told, and it is
 *  never handed over again. It says only that outcome, since its cause is not always known. It is
 *  an error, not a body, because the Send may have run: an error sets no reply, so Dispatch still
 *  stores the session's real reply to the attempt as its reply, which moves the attempt from
 *  failed to sent (`packages/envoy/internal/dispatch/api/message_delivery.go`). With the reason,
 *  Dispatch keeps the attempt's state and held report rather than failing it, and answers it
 *  answered as it does a failed one. */
export const NATIVE_WRITE_UNKNOWN_REPLY =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice."

/** The error reply of a Send whose line the bridge answered `transcript_unread`, where the bridge's
 *  later evidence decided Claude Code did not take it and no Stop withdrew it (its `refused` line,
 *  `InboxReceiptsHost`). It replaces the cannot-tell reply (`NATIVE_WRITE_UNKNOWN_REPLY`): a reply
 *  without a reason settles the attempt failed and clears its hold. */
export const NATIVE_WRITE_REFUSED_REPLY =
  "Claude Code did not run this message: the session never took it. Send it again to run it."

/** The error reply of a Send whose frame was given up (`UserTurnRouter.answerGivenUp`) after the
 *  Legion bridge's last answer of its line, an answer not taken or the refused line of its hold,
 *  named Claude Code's lasting drop of it (`InboxDrop`), by that drop. The last answer alone
 *  chooses the text, and earlier offers may have met the other drop, so neither text says how
 *  often. A reply without a reason settles the attempt failed and clears its hold, so no later
 *  Send waits behind it. */
export const GIVEN_UP_REPLIES: Readonly<Record<InboxDrop, string>> = {
  hook: "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it.",
  prompt_check:
    "Claude Code did not run this message: it refused it before the turn began. Send it again to run it.",
}

/** The error reply of a Send the Legion bridge withdrew at a Stop, with the Stop's words
 *  `reason`: a withdrawal the bridge answered on the Send's own line, or sent later as its
 *  `refused` line (`InboxReceiptsHost`). */
export function bridgeWithdrewReply(reason: string): string {
  return `Claude Code did not run this message: the Legion bridge withdrew it (${reason}). Send it again to run it.`
}

/** What stderr says where Dispatch's answer to an error reply carries no `reply_reason` for its
 *  `reason` and is not of an attempt settled before the reply (`settledBefore`): a Dispatch older
 *  than reply reasons ignored the reason and settled the attempt failed, as it settles every error
 *  reply, which the session takes as it always has
 *  (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"). */
export function replyReasonUnacknowledged(key: string, reason: string): string {
  return `Dispatch's answer to the error reply of attempt ${key} does not acknowledge its reason ${reason}: that Dispatch settled the attempt failed, as it settles every error reply`
}

/** Whether Dispatch's answer to the error reply `error` is of an attempt it held settled before
 *  that reply, where it stores no reason whatever its release (`messageDeliverySettled` and the
 *  reply route in packages/envoy/internal/dispatch/api/message_delivery.go): the reply message
 *  that settled it, which carries no `state`; an attempt a reply or a Stop's withdrawal settled;
 *  or one failed by an error other than this reply's. A Dispatch older than reply reasons answers
 *  the attempt this very reply failed, with its error. */
function settledBefore(answer: DeliveryReplyAnswer, error: string): boolean {
  return (
    answer.state === undefined ||
    answer.reply_id != null ||
    answer.withdrawn_at != null ||
    (answer.state === "failed" && answer.write_receipt_expired_at == null && answer.error !== error)
  )
}

/** The person's wait start `waitStart` (RFC 3339, `wait_start`) in milliseconds since the epoch, or
 *  `fallback` where the frame gave none or it cannot be read. */
function waitSinceOf(waitStart: string | undefined, fallback: number): number {
  const since = waitStart === undefined ? Number.NaN : Date.parse(waitStart)
  return Number.isNaN(since) ? fallback : since
}

/** What stderr says when a recovery pass's step for an attempt waits behind another action on
 *  that attempt (`recoverReservations`' `queued`), and when that step has ended. Every host of
 *  this package says it in these words (`./codex/codex-user-turns`), so a test can wait for the
 *  first line before it lets that other action go. */
export function recoveryQueuedLine(step: Pick<QueuedRecovery, "key">): string {
  return `the recovery of attempt ${step.key} waits behind another action on that attempt`
}

export function recoveryEndedLine(step: Pick<QueuedRecovery, "key">): string {
  return `the recovery of attempt ${step.key} that waited has ended`
}

/** Says on `log` that a recovery step waits, and then that it ended. */
export function logQueuedRecovery(
  log: ((text: string) => void) | undefined,
  step: QueuedRecovery,
): void {
  log?.(recoveryQueuedLine(step))
  void step.ended.then(() => log?.(recoveryEndedLine(step)))
}

/** A reply Dispatch took whose record in the session's turn state could not then be saved
 *  (`UserTurnState.confirmReceipt`, `confirmCommand`): the reply is posted, and the attempt's
 *  reservation stays, so a later recovery reads Dispatch's answer that the attempt is settled and
 *  saves the record then, with no second reply. */
class ReplyNotRecordedError extends Error {
  override readonly name = "ReplyNotRecordedError"

  constructor(messageId: string, cause: unknown) {
    super(
      `a reply to message ${messageId} was posted, and this session could not record that Dispatch holds it — ${messageFor(cause)}`,
      { cause },
    )
  }
}

/** The frame whose envelope is `envelope`, as `decide` reads it: the Envoy event id it carries,
 *  where it carries one. */
function eventFrame(envelope: RenderInboundResult["envelope"]): NonNullable<DecideInput["frame"]> {
  return envelope?.event_id === undefined ? {} : { eventId: envelope.event_id }
}

/** The message `messageId` in Dispatch's `thread`: its root, or else the first reply with that
 *  id. */
function threadMessage(thread: MessageRead, messageId: string): MessageRead["message"] | undefined {
  return thread.message.id === messageId
    ? thread.message
    : thread.replies?.find((reply) => reply.id === messageId)
}

/** Attempt `attempt` of message `messageId` in Dispatch's `thread`. A thread that holds no such
 *  attempt throws. */
function threadAttemptOf(thread: MessageRead, messageId: string, attempt: number): MessageDelivery {
  const delivery = threadMessage(thread, messageId)?.deliveries?.find(
    (each) => each.attempt === attempt,
  )
  if (delivery === undefined) {
    throw new Error(`Dispatch's read of message ${messageId} holds no attempt ${attempt}`)
  }
  return delivery
}

/** Attempt `attempt` of message `messageId`, as Dispatch's read of the message's conversation as
 *  the session `actorId` holds it (`DispatchClient.getMessageThread`). A read that fails, or that
 *  holds no such attempt, rejects. */
async function threadAttempt(
  dispatch: DispatchClient,
  messageId: string,
  attempt: number,
  actorId: string,
): Promise<MessageDelivery> {
  return threadAttemptOf(await dispatch.getMessageThread(messageId, actorId), messageId, attempt)
}

/** Whether Dispatch's `thread` shows `delivery`, an attempt the session `actorId` accepted and no
 *  Stop withdrew, answered by nothing but that session's own moved-Send reply (`isOwnMovedReply`).
 *  That reply says only that the session's relay closed before its host had the Send, so the
 *  session's cannot-tell reply takes its place: Dispatch stores the reason and names the reply no
 *  more (`replacesMovedReply`, `packages/envoy/internal/dispatch/api/message_delivery.go`). */
function answeredByOwnMovedReply(
  thread: MessageRead,
  delivery: MessageDelivery,
  actorId: string,
): boolean {
  if (
    delivery.reply_id == null ||
    delivery.accepted_at == null ||
    delivery.withdrawn_at != null ||
    delivery.session_id !== actorId
  ) {
    return false
  }
  const reply = threadMessage(thread, delivery.reply_id)
  return reply !== undefined && isOwnMovedReply(reply, actorId)
}

/** Whether Dispatch holds the outcome of the attempt `delivery`: it is withdrawn (`withdrawn_at`),
 *  which is how Dispatch records a Stop's answer that names it, or settled by a reply
 *  (`reply_id`) or a host failure (`state` failed with no `write_receipt_expired_at`), as
 *  Dispatch's own rule reads a settled attempt (`messageDeliverySettled`,
 *  `packages/envoy/internal/dispatch/api/message_write_receipts.go`). Nothing else answers the
 *  publish of a Stop's answer. */
function deliverySettled(delivery: MessageDelivery): boolean {
  const present = (value: string | null | undefined): boolean =>
    value !== undefined && value !== null
  return (
    present(delivery.withdrawn_at) ||
    present(delivery.reply_id) ||
    (delivery.state === "failed" && !present(delivery.write_receipt_expired_at))
  )
}

/** Whether a post that ended in `error` may or may not have been posted: it ended with no
 *  definitive answer while an attempt of it may have reached Dispatch
 *  (`DispatchWriteUnsettledError`: an earlier attempt got a 5xx or a 408 or failed in transport,
 *  or the last was cut off for silence or by the deadline), or on a status after which the request
 *  may have reached Dispatch (`mayHaveReachedServer`: a 5xx or a 408, a gateway's included), which
 *  can follow a write Dispatch committed. The Dispatch client's keyed POST, which every host's
 *  reply goes through, already ends a 5xx or a 408 as `DispatchWriteUnsettledError`
 *  (`answerEvent`'s `may-have-run`), so the second test holds for such an error that reaches here
 *  unclassified. Dispatch's other 4xx, and an error raised before anything was sent, say it was
 *  not posted. */
function mayHaveBeenPosted(error: unknown): boolean {
  return (
    error instanceof DispatchWriteUnsettledError ||
    (error instanceof DispatchServiceError && mayHaveReachedServer(error.status))
  )
}

/** Whether `error` is Dispatch's own answer that its build serves no route for a handoff record:
 *  its router's `404 NO_ROUTE`, a code no handler answers (`writeNoRoute` in
 *  packages/envoy/internal/dispatch/routes/router.go). */
function handoffRouteAbsent(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    error.status === 404 &&
    error.code === "NO_ROUTE"
  )
}

/** Whether `error` is Dispatch's own refusal of a post about an attempt that every later post of it
 *  gets too: the message or the attempt is not found (`404 MESSAGE_NOT_FOUND`), or the caller is
 *  not the session that accepted it (`403 ACCEPT_FORBIDDEN`). It holds of a handoff record and of
 *  a receipt alike (`confirmMessageDeliveryWritten` in
 *  packages/envoy/internal/dispatch/api/message_write_receipts.go). The same status from something
 *  in Dispatch's place (`DispatchGatewayError`) says nothing of the attempt. */
function refusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    ((error.status === 404 && error.code === "MESSAGE_NOT_FOUND") ||
      (error.status === 403 && error.code === "ACCEPT_FORBIDDEN"))
  )
}

function retryWithTimer(retry: () => void, ms: number): void {
  setTimeout(retry, ms).unref()
}

export function replyWarning(messageId: string, error: unknown): string {
  if (error instanceof ReplyNotRecordedError) return error.message
  if (writeStillRunning(error)) {
    return `a reply to message ${messageId} ${stillRunningText(error.running.told)} on Dispatch under key ${error.key}`
  }
  if (error instanceof DispatchWriteLandedError) {
    return `a reply to message ${messageId} landed on Dispatch, which gave no copy of its answer — ${error.message}`
  }
  if (mayHaveBeenPosted(error)) {
    return `a reply to message ${messageId} may or may not have been posted — ${messageFor(error)}`
  }
  return `a reply to message ${messageId} was not posted — ${messageFor(error)}`
}

/** What stderr says of a BTW answer to message `messageId` whose post ended in `error`. One a
 *  named deadline ended while Dispatch is, or may be, still running it (`writeStillRunning`) is
 *  named with its key, and nothing more is posted for it. One Dispatch made and gave no copy of
 *  its answer for (`DispatchWriteLandedError`) answered the attempt, so no error reply follows it;
 *  one that may have landed (`mayHaveBeenPosted`: a `DispatchWriteUnsettledError`, a 5xx or a
 *  408) may or may not have been posted, and the line says so; any other was not posted, whether
 *  Dispatch refused it or it never reached Dispatch, and the error's message says which. */
export function btwAnswerWarning(messageId: string, error: unknown): string {
  if (writeStillRunning(error)) {
    return `a BTW answer to message ${messageId} ${stillRunningText(error.running.told)} on Dispatch under key ${error.key}; nothing more is posted`
  }
  if (error instanceof DispatchWriteLandedError) {
    return `a BTW answer to message ${messageId} landed on Dispatch, which gave no copy of its answer — ${error.message}`
  }
  if (mayHaveBeenPosted(error)) {
    return `a BTW answer to message ${messageId} may or may not have been posted — ${messageFor(error)}`
  }
  return `a BTW answer to message ${messageId} was not posted — ${messageFor(error)}`
}

/** Posts the session's reply to a person's message with `post`, then records the take of that
 *  message with `recordTake`: once the reply posted, or where Dispatch made it and gave no copy of
 *  its answer (`DispatchWriteLandedError`), since that reply landed. A reply still running on
 *  Dispatch (`writeStillRunning`), or one that may or may not have been posted, proves no take.
 *  The post's error is rethrown for the caller to report. A command's final reply, a BTW's answer
 *  and Codex's refusal of a command all record their take here. */
export async function postThenRecordTake(
  post: () => Promise<unknown>,
  recordTake: () => void,
): Promise<void> {
  try {
    await post()
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) recordTake()
    throw error
  }
  recordTake()
}

/** Answers a BTW on Dispatch with what `ask` makes of its body, and returns without waiting for
 *  it, so the frame is answered at once. A question `ask` could not answer, and an answer whose
 *  post Dispatch refused or that never reached it, is answered with the error that stopped it,
 *  and that error reply is all that is said of it. A reply Dispatch made and gave no copy of its
 *  answer for (`DispatchWriteLandedError`) answered the attempt. A reply still running on
 *  Dispatch may settle it later, so neither gets another error reply under a new key. The answer
 *  records the take of the BTW (`taken`, through `postThenRecordTake`), and an error reply does
 *  not. Stderr gets a line (`btwAnswerWarning`) only where the last post made for the BTW ended
 *  in an error: that landed reply, or an error reply that failed too. Every host of this package
 *  answers a BTW through it (`./codex/codex-user-turns`). */
export function answerBtw(
  delivery: DispatchDelivery,
  ask: (question: string) => Promise<string>,
  reply: (
    delivery: DispatchDelivery,
    result: { readonly body?: string; readonly error?: string },
  ) => Promise<unknown>,
  warn: (text: string) => void,
  taken: () => void,
): void {
  void (async () => {
    let body: string
    try {
      body = await ask(delivery.body)
    } catch (error) {
      await reply(delivery, { error: messageFor(error) })
      return
    }
    // Only the answer's own post failing gets an error reply: a take record that throws after
    // the answer posted or landed is said on stderr alone.
    let answerPosted = false
    try {
      await postThenRecordTake(
        () => reply(delivery, { body }),
        () => {
          answerPosted = true
          taken()
        },
      )
    } catch (error) {
      if (answerPosted || writeStillRunning(error)) throw error
      await reply(delivery, { error: messageFor(error) })
    }
  })().catch((error: unknown) => {
    warn(btwAnswerWarning(delivery.id, error))
  })
}

/** A message whose row of the conversation has not arrived yet: the person's own words, which
 *  is what the row will say, the Dispatch message that row is, and the attempt it was handed as
 *  (`handledAttemptKey`). Until the row arrives, the session holds the Send that attempt's frame
 *  handed it, as the mod holds a prompt Claude Code has not written yet. A `/` message has no
 *  such row: Claude Code echoes the command it ran in a row of the run's own (`runsCommandRow`).
 *  In a Legion pane, `uuid` is the row id the bridge writes the line under (`inboxLineUUID`): only
 *  a row of that id, or of the id the bridge handed the line over again under (`lineOf`), is this
 *  Send's write, whatever another row says. */
interface AwaitedRow {
  readonly body: string
  readonly messageId: string
  readonly key: string
  readonly uuid?: string
  readonly written?: () => Promise<void>
  /** Its place among the rows this router expected (`expectRow`): a row held while a Send of its
   *  words wrote goes only to a Send expected before that row came (`endWrite`). */
  readonly order: number
  /** The key its words are matched on (`wordsKey`). A Send the restore waits for again by the
   *  digest its mark kept (`RecordTurnState.restoredWordWaits`), or counts late by the digest its
   *  handed record kept (`lateAnswered`), has this alone, and no `body`. */
  readonly words: string
  /** When the person's wait for it began (`waitStart`), on the turn state's clock where the frame
   *  gave none: the start of the bound a Stop that covers it gives its cannot-tell reply
   *  (`UserTurnState.stopCovered`). */
  readonly since: number
  /** When its write's answer named no row (`endWrite`), on the turn state's clock: from then on it
   *  awaits a row of its words, and its wait for one runs from then (`waitEnds`). */
  answeredAt?: number
}

/** A row that came while Sends of its words were in flight (`takeByWords`): its words, how many
 *  rows had been expected when it came (`expectRow`), and the end of its hold, once the router has
 *  decided which Send's the row is, if any, which the live view waits for before it draws the row
 *  (`UserTurnRouter.heldRow`). The turn file keeps which of those Sends the row may be
 *  (`UserTurnState.linkRow`). */
interface HeldRow {
  readonly row: string
  readonly words: string
  readonly expected: number
  readonly decided: PromiseWithResolvers<void>
}

export interface UserTurnRouterOptions {
  /** This session as Dispatch knows it: the actor the accept names, and the author of its
   *  replies. Read at each use, since a `/clear` moves it. */
  readonly sessionId: () => string
  /** Records a confirmed take under its original recipient, even after a /clear. The router
   *  keeps the write it returns until it lands (`idle`). */
  readonly taken: (take: TakenMessage) => Promise<void>
  readonly state: UserTurnState
  readonly session: ModSession
  /** The session's Dispatch for one request, with `ms` to answer; undefined when Dispatch is not
   *  configured, and a rejection when its configuration cannot be read. */
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  /** Answers the attempt `target` names on Dispatch: the reply the person reads, or the error
   *  that stopped it. `followUp` is the ask that Dispatch post this answer although the attempt is
   *  already answered, which every answer to a delivery after the first carries (`post`). When
   *  reporting a command outcome, `acceptingSessionId` names the original session of the Send or
   *  Aside. */
  readonly reply: (
    target: DeliveryReplyTarget,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
  ) => Promise<DeliveryReplyAnswer | undefined>
  /**
   * Where a person's own message goes in a Legion pane: the bridge's inbox, which makes it a user
   * turn (`./legion-inbox`), and the row ids it writes a Send's line under (`InboxRows`), as its
   * notifier was made for: on a bridge without the guard (`message`), its answer `taken` counts
   * this attempt's write only where Dispatch's thread of the message holds this one attempt.
   * Undefined in a terminal session, where it goes to the mod.
   */
  readonly inbox?: InboxNotifier
  /** Refreshes the live view's settings frame, so the header already shows a pick's new value
   *  when the reply naming it arrives. */
  readonly refreshSettings: () => void
  /** Tells the live view the effort a thinking pick put in force. Claude Code reports an effort
   *  only on a request's own `turn.step`, so a refresh alone leaves the header on the level the
   *  session ran at before the pick until its next turn. */
  readonly effortPicked: (effort: ModEffort) => void
  /** Where a failure that must not stop the session is written. */
  readonly warn: (text: string) => void
  /** Where the router says what it does that is no failure: a recovery step that waits behind
   *  another action on its attempt, and that step's end (`recoveryQueuedLine`), and an answer it
   *  does not post because a Stop withdrew its attempt (`post`). */
  readonly log?: (text: string) => void
  /** Settles once every Stop of this session still waiting for the bridge's answer has finished
   *  with it or passed its switch point (`ChannelDeliveryPath.stopsSettled`): a refused line that
   *  says a Stop withdrew a watched Send waits for it, so that Stop's answer, which may name the
   *  Send, comes first (`lateRefusal`). Omitted, nothing is waited for. */
  readonly stopsSettled?: () => Promise<void>
  readonly commandWaitingMs?: number
  /** The person's words Claude Code's transcript of this session holds (`readClaudeNativeSendTexts`
   *  in `./claude-transcript`), which decide what becomes of a Send an earlier release accepted
   *  (`sendWords`): it is the person's own turn where no row holds them, and one whose arrival
   *  cannot be told where a row does, as a turn or as a card. A session that reads none keeps such
   *  a Send's card. */
  readonly nativeSends?: () => Promise<readonly NativeSendText[]>
  /** Calls `retry` once `ms` have passed: the wait before an owed handoff record is asked again
   *  (`HANDOFF_RETRY_MS`). A timer that keeps no process alive, unless a test names another. */
  readonly retryAfter?: (retry: () => void, ms: number) => void
}

type PersonWriteOutcome = ChannelNotificationOutcome | "withdrawn" | "refused"

/** The tries of a Send's owed handoff record (`owedHandoffRecord`). */
interface OwedHandoffRecord {
  /** Asks Dispatch for the record once, and answers what it allows. */
  step(): Promise<"handed" | "refused" | "held">
  /** Waits before the next try. */
  pause(): Promise<void>
}

/** What a frame's try of its owed handoff record answers where the record holds the frame in place
 *  (`beginByRecords`). */
const RECORD_HELD: unique symbol = Symbol("the handoff record holds the frame")

/** The outcome of a write a Stop withdrew for `reason`: "" where the Stop held the write back
 *  itself, and otherwise the bridge's words (`UserTurnState.withdrawal`). */
const withdrawnOutcome = (reason: string): PersonWriteOutcome =>
  reason === "" ? "withdrawn" : { outcome: "withdrawn", reason }

/** Wait for a Stop to settle before handing off an already accepted person message. */
type GuardPersonWrite = (write: () => Promise<PersonWriteOutcome>) => Promise<PersonWriteOutcome>

/** What the channel adds to a frame it prepares (`UserTurnRouter.prepare`). */
interface PrepareOptions {
  /** The relay frame, whose timing the accept reports, and whose wait behind the bridge's hold
   *  it states (`UserTurnAcceptFrame`). */
  readonly frame?: UserTurnAcceptFrame | undefined
  /** Waits for a Stop after picture reads and before the host write. */
  readonly guardWrite?: GuardPersonWrite
  /** When the person's wait for the frame began, as the channel took it into its queue: the line
   *  of a pane's Send carries it (`ChannelNotification.waitStart`). */
  readonly waitStart?: string
  /** Settles once the channel is done with the frame: the frame's claim on the attempt's
   *  handoff ends then (`UserTurnAcceptOptions.handoffEnds`). */
  readonly handoffEnds: Promise<unknown>
}

export type PreparedUserTurn =
  | { readonly acceptedKind: "command"; readonly handoff: () => void }
  | {
      readonly acceptedKind?: "plain"
      readonly unconfirmedWrite?: boolean
      readonly handoff: () => void | Promise<void> | Promise<PersonWriteOutcome>
    }

/** A prepared frame that hands Claude Code nothing, as a turn or as a card: its handoff starts
 *  (`startHandoff`) and answers "refused", so the frame settles with no delivery recorded. */
function handsNothing(startHandoff: () => void): PreparedUserTurn {
  return {
    handoff: (): Promise<PersonWriteOutcome> => {
      startHandoff()
      return Promise.resolve("refused")
    },
  }
}

/** A host's whole reply to a `/` Send it never runs: one body for every path that posts it, and
 *  the `refused` outcome. It names no command, since a saved command receipt keeps none of the
 *  line's text. */
export interface CommandRefusalReply {
  readonly body: string
  readonly command_outcome: "refused"
}

/** Who asks a Stop's withdrawal of an attempt beside this session's own record
 *  (`UserTurnRouter.canWithdraw`), with the one fact only that asker holds:
 *  - `restored`: the Stop's finish, for a reservation of this session that no frame the Stop
 *    captured names. `movedReply`: the attempt's frame's closed relay posted the moved Send's
 *    reply (`ChannelDeliveryPath`), which says the Send can reach the agent if this session
 *    resumes. */
export type WithdrawalAsk = { readonly restored: { readonly movedReply: boolean } }

export interface UserTurnRouter {
  recover(): Promise<void>
  /** The host's reply to every `/` Send it never runs (Codex's), or undefined for a host that
   *  runs a `/` Send (Claude Code). */
  readonly commandRefusal: CommandRefusalReply | undefined
  /** Whether the native host still holds this attempt unwritten. The caller holds its owner. */
  holdsAttempt(key: string): boolean
  /** Whether a Stop may withdraw the attempt `key` names by this session's own record: nothing
   *  shows the host may have its Send. A Send handed to the host, by this process or an earlier
   *  one, never is, nor, beside a bridge that takes receipts, is a reservation whose line the
   *  bridge may still hold: only the host's own answer that it removed it untaken withdraws it.
   *  `asked` adds what its asker holds (`WithdrawalAsk`): a restored reservation is withdrawn
   *  only where no withdrawal stands already, no frame owns its handoff and no moved Send's reply
   *  is its outcome. A host whose Sends never reach the channel's Stop reads no `asked`. The
   *  caller holds its owner. */
  canWithdraw(key: string, asked?: WithdrawalAsk): boolean
  /** Records, before a Stop that named nothing of them answers, that it covered each handed Send
   *  whose host may still hold it (`UserTurnState.stopCovered`), so no frame hands one over after
   *  it: one this process's write still holds is covered until that write ends, and any other is
   *  left unknown. Resolves once that is saved. */
  coverHanded(): Promise<void>
  /**
   * Prepares the frame without handing anything to the host. Undefined keeps its card.
   * Unresolved acceptance rejects, leaving the frame for listener redelivery without a card.
   * `handoff` runs in delivery order and throws if the host cannot take the frame.
   * A withdrawn or refused handoff settles the frame without recording a delivery.
   * `acceptedKind` identifies a Dispatch-confirmed Send or Aside as plain text or a slash command.
   * The channel uses it to record commands and decide what to reply when the relay closes.
   * Check the recipient before accepting. For commands the channel guards the handoff itself;
   * for other frames, call `startHandoff` after any reads and just before starting host work.
   */
  prepare(
    rendered: RenderInboundResult,
    checkRecipient: () => void,
    startHandoff: () => void,
    options?: PrepareOptions,
  ): Promise<PreparedUserTurn | undefined>
  /** Identifies turns a Stop could still withdraw before their new host handoff. A reserved,
   *  unwritten attempt can qualify again after restart or deferral; a saved outcome or live
   *  host hold cannot. Dispatch still decides whether to accept. */
  withdrawalCandidate?(rendered: RenderInboundResult): DispatchDelivery | undefined
  /** The attempts of message `messageId` whose line the bridge answered `transcript_unread`, whose
   *  cannot-tell reply may have confirmed them, and which this router watches for the bridge's
   *  later settled or refused line (`LateWatch`) with neither their row nor that settled line come.
   *  A Stop whose bridge answer withdrew a line of the message may take one of them as its own
   *  (`ChannelDeliveryPath.markWaitingPersonMessages`'s `finish`). A host whose Sends never reach a
   *  bridge has none. */
  lateWatched?(messageId: string): readonly string[]
  /** Answers a Send of the message `messageId` whose Stop mark's cannot-tell reply already posted,
   *  where a later Stop's bridge removed its line untaken (`reason`, the bridge's words): with the
   *  reply that says the Legion bridge withdrew it (`bridgeWithdrewReply`), the attempt then
   *  settled refused, since Dispatch keeps no late withdrawal. Returns whether such a Send, the
   *  message's only one, stands; its reply posts after. A host with no bridge has none. */
  withdrawnLate?(messageId: string, reason: string): boolean
  /** Posts the error reply of the person's Send `delivery` names (`GIVEN_UP_REPLIES`), whose frame
   *  the relay or the Legion bridge gave up after the bridge's last answer of its line named Claude
   *  Code's lasting drop `drop` of it, and records that Dispatch holds the attempt's outcome. It posts
   *  nothing where this session holds its write, a write it cannot tell, a Stop's withdrawal or the
   *  Send itself, nor where it holds no unsettled reservation of the attempt but where it kept the
   *  attempt as its card: a card's reply posts only where Dispatch's thread shows the attempt never
   *  accepted and unanswered. Answers whether Dispatch holds the attempt's outcome. A post that fails
   *  is a warning, and the reply is saved owed (`UserTurnState.oweGivenUpReply`, and `oweCardReply`
   *  for a card), which each recovery pass posts until an answer settles the attempt. A host whose
   *  Sends never reach a bridge has none. */
  answerGivenUp?(delivery: DispatchDelivery, drop: InboxDrop): Promise<boolean>
  /** Posts the cannot-tell reply (`NATIVE_WRITE_UNKNOWN_REPLY`, reason `transcript_unread`) of the
   *  person's Send `delivery` names, which this session kept as its card and whose card the Legion
   *  bridge answered `transcript_unread` or held back `legacy_unknown`, never writing it, and
   *  records that Dispatch holds the attempt's answer: only where Dispatch's thread shows the
   *  attempt unanswered, or answered by nothing but this session's own moved-Send reply, and never
   *  accepted or accepted with no write receipt, as an earlier release accepted it (`answerCard`).
   *  Answers whether Dispatch holds the attempt's answer;
   *  false, posting nothing, for an attempt this session did not keep as its card. A read or a
   *  post that fails is a warning, and the reply is saved owed (`UserTurnState.oweCardReply`),
   *  which each recovery pass posts until Dispatch holds it. A host whose Sends never reach a
   *  bridge has none. */
  answerCardCannotTell?(delivery: DispatchDelivery): Promise<boolean>
  /** Takes one of the mod's events, to recognise the row each delivered message turned out to
   *  be, which tags that row on the live view's frames. */
  observe(event: ModEvent): void
  /** The end of this router's hold of the user row `row`, which came while a Send of its words
   *  wrote and which only that write's answer or end can give to a Send: it settles once the
   *  router has decided which Send's the row is, if any, and the live view draws the row only then,
   *  with the message decided (`./agent-stream-runner`). Undefined for a row it does not hold. A
   *  host that ties a row to a Send by the row's id alone holds none. */
  heldRow?(row: string): Promise<void> | undefined
  /** Resolves once every write this router started has settled: each recognised row's record, and
   *  each take it recorded, then the state's own writes (`UserTurnState.idle`), which leave out a
   *  save of a Stop's records waiting to go again. A stop awaits it, so a message taken just before
   *  the stop is on disk when the process goes, where the disk takes the write. */
  idle(): Promise<void>
}

/** Writes nothing else waits for: each is kept from `track` until it settles, and `idle` resolves
 *  once none is left. A write that settles can start another (a row's record starts its take), so
 *  `idle` looks again after each wait. */
export function pendingWrites(): {
  readonly track: (write: Promise<void>) => Promise<void>
  readonly idle: () => Promise<void>
  /** How many tracked writes have not settled yet. */
  readonly pending: () => number
} {
  const pending = new Set<Promise<void>>()
  return {
    track(write) {
      pending.add(write)
      const settle = (): void => {
        pending.delete(write)
      }
      write.then(settle, settle)
      return write
    },
    async idle() {
      while (pending.size > 0) await Promise.allSettled(pending)
    },
    pending: () => pending.size,
  }
}

/** The writes a router starts that nothing else waits for, and the router's `idle` over them and
 *  the state's own writes. Every host's router records its takes through `take`, which says a
 *  write that failed on stderr (`warn`) and never rejects. */
export function routerWrites(
  taken: UserTurnRouterOptions["taken"],
  state: UserTurnState,
  warn: (text: string) => void,
): {
  readonly track: (write: Promise<void>) => Promise<void>
  readonly take: (take: TakenMessage) => Promise<void>
  readonly idle: () => Promise<void>
} {
  const writes = pendingWrites()
  return {
    track: writes.track,
    take: (take) =>
      writes.track(
        taken(take).catch((error: unknown) => {
          warn(
            `could not record the take of Dispatch message ${take.messageId} — ${messageFor(error)}`,
          )
        }),
      ),
    async idle() {
      // A row recognised meanwhile queues a state write, and its take starts once that lands
      // (`record`), so neither wait alone covers the other: both are waited for until one look,
      // with nothing in between, finds no tracked write and no state write queued since.
      for (;;) {
        const queued = state.idle()
        await writes.idle()
        await queued
        if (writes.pending() === 0 && state.idle() === queued) return
      }
    },
  }
}

/**
 * Prepares a frame (`prepare`) with the end of that frame, which is when the frame's claim on its
 * attempt's handoff ends (`UserTurnAcceptOptions.handoffEnds`): `frameEnds`, the `handoffEnds` of
 * the options the caller passes, as the channel does for each frame it runs. Only a caller that
 * passes no options, a test among them, runs the frame itself: its claim then ends when the
 * handoff `prepare` returns ends, or with `prepare` where that returns none or fails.
 */
export async function preparedFrame(
  frameEnds: Promise<unknown> | undefined,
  prepare: (frameEnds: Promise<unknown>) => Promise<PreparedUserTurn | undefined>,
): Promise<PreparedUserTurn | undefined> {
  if (frameEnds !== undefined) return prepare(frameEnds)
  const ended = Promise.withResolvers<void>()
  const end = (): void => ended.resolve()
  let prepared: PreparedUserTurn | undefined
  try {
    prepared = await prepare(ended.promise)
  } catch (error) {
    end()
    throw error
  }
  if (prepared === undefined) {
    end()
    return undefined
  }
  const { handoff } = prepared
  return {
    ...prepared,
    handoff: () => {
      try {
        const outcome = handoff()
        void Promise.resolve(outcome).then(end, end)
        return outcome
      } catch (error) {
        end()
        throw error
      }
    },
  }
}

/** What a Send's body and a row's text are matched on in a terminal session: the SHA-256, in hex,
 *  of the comparable lines of the text (`comparableLines`, `@legion/contracts`) joined back into
 *  one string. Every wait for a row of a Send's words compares this key, live or restored, and a
 *  Send's handed record and a Stop's unknown mark save it (`AttemptRecord.wordsDigest`), never the
 *  words. */
function wordsKey(text: string): string {
  return createHash("sha256").update(comparableLines(text).join("\n")).digest("hex")
}

/** The text a row's content holds, so a row can be recognised by the message it carries: its text
 *  blocks alone, since a picture crosses as an image block that carries no text of its own. */
function rowText(content: readonly ModContentBlock[]): string {
  const pieces: string[] = []
  for (const block of content) {
    const text = block["text"]
    if (block.type === "text" && typeof text === "string") pieces.push(text)
  }
  return pieces.join("\n")
}

/** A delivery's content as Claude Code's own blocks: the text, and one image block per picture,
 *  as the Messages API shapes them (`@legion/pi-shared/delivery-pictures` answers an Oh My Pi
 *  host's blocks, whose images carry their bytes and type under other names). */
export function claudeContentBlocks(content: string | readonly ContentBlock[]): ModContentBlock[] {
  if (typeof content === "string") return [{ type: "text", text: content }]
  return content.map((block) =>
    block.type === "text"
      ? { type: "text", text: block.text }
      : {
          type: "image",
          source: { type: "base64", media_type: block.mimeType, data: block.data },
        },
  )
}

/** The effort a `/effort` pick names: one of the levels the view offers, or a number for a model
 *  that takes one; undefined for anything else, which runs as the command it is. */
function pickedEffort(value: string): ModEffort | undefined {
  const named = CLAUDE_EFFORT_LEVELS.find((level) => level === value)
  if (named !== undefined) return named
  const number = Number(value)
  return value !== "" && Number.isFinite(number) ? number : undefined
}

/** What a failure of the mod's write of a Send wrote (`writeClass`, `./mod-link`): a request that
 *  never left this process wrote nothing, and an error that names no class may have written. */
function modWriteClass(error: unknown): WriteClass {
  if (error instanceof ModRequestNotSentError) return "nothing"
  return error instanceof Error ? writeClass(error) : "maybe"
}

export function createUserTurnRouter(options: UserTurnRouterOptions): UserTurnRouter {
  const { reply, session, state, warn } = options
  const rowRecipient = options.sessionId()
  const inPane = options.inbox !== undefined
  /** The row ids the pane's inbox writes a Send's line under; undefined outside a pane. */
  const inboxRows = options.inbox?.rows
  /** Whether the session's state is of the kind a pane's bridge that takes receipts asks for
   *  (`ReceiptTurnState`, `InboxNotifier.receipts`): the bridge answers a Send's line taken only
   *  once the take's record is durable, and the receipt of the Send's native write waits for that
   *  take (`ReceiptTurnState.handleAwaitingTake`). */
  const receiptBridge = state.kind === "receipt"
  if (receiptBridge) state.leaveRowSyncToBridge()
  /** Whether only its words tie a Send's row to the Send in this pane: its bridge takes no
   *  receipts and names a line by its message (rows `message`), as a released bridge does, which
   *  writes each line's row under an id of its own, so no row under a line's own id ever comes. */
  const paneWordsTake = inPane && !receiptBridge && inboxRows === "message"
  const waitingMs = options.commandWaitingMs ?? COMMAND_WAITING_MS
  /** The pictures this session has been shown, so one is sent once (`withDeliveredPictures`). */
  const shownPictures = new Set<string>()
  const awaited: AwaitedRow[] = []
  /** How many rows this router has expected (`expectRow`), which orders each `AwaitedRow`. */
  let expectations = 0
  /** The Sends whose write has not ended (`endWrite`): in a terminal session from the hand-over
   *  until the mod answers, and for a prompt the mod denied `HOST_STOPPED`, on through the
   *  composer's recovery of it until that recovery ends (`ModSession.deliver`); in a pane whose
   *  Send rows only their words tie to a Send (`paneWordsTake`), from the hand-over until the
   *  bridge answers the line. A row the mod or such a bridge wrote carries no line's id, so only
   *  its words tie it to a Send, and while a Send of those words writes, the row may be that
   *  Send's own, which only the write's answer can tell: an answer that names a row makes the row
   *  that Send's, and the mod's answer "prompt" or the bridge's answer taken, which name none, let
   *  the Send take a row by its words from then on. */
  const writingSends = new Set<AwaitedRow>()
  /** The Stops' marks the restore waits for a row of their words again (`restoredWordWaits`) while
   *  Dispatch has not said whether each one's cannot-tell reply already stands
   *  (`checkRestoredMarks`): a process can end after that reply posted and before it saved it
   *  posted. Until then no row of their words goes to them or to another Send. */
  const uncheckedMarks = new Set<AwaitedRow>()
  /** The rows that came while a Send of their words wrote, oldest first (`AWAITED_ROWS_MAX`,
   *  `endWrite`). */
  const held: HeldRow[] = []
  /** The Sends awaited by their words whose wait for a row ended past their bound with no row of
   *  their own (`endUntold`), each with the cause of its cannot-tell answer, until that answer
   *  saves: no row of their words goes to them meanwhile, and a pass that finds one unsaved saves
   *  it again, so a member whose save failed never reads as a lone Send of its words. */
  const ended = new Map<AwaitedRow, CannotTellCause>()
  /** The user rows this session saw that matched no message, each with when it came, oldest first
   *  (`UNMATCHED_ROWS_MAX`, `UNMATCHED_ROW_MS`). */
  const unmatched = new Map<string, number>()
  /** The deliveries this session has already answered, oldest first: every answer after the
   *  first has to ask Dispatch to post it (`post`). */
  const answered = new Set<string>()
  /** The attempts whose line the bridge answered `transcript_unread` or `legacy_unknown`: whether
   *  Claude Code has the Send cannot be told, so recovery's error reply gives that reason
   *  (`answerByRecord`). In memory, as the hold of the line it marks is
   *  (`UserTurnState.legacyConflict`). */
  const cannotTell = new Set<string>()
  /** The bridge's report of each attempt's take whose transcript record is missing
   *  (`InboxTakenReport`), which recovery posts as the attempt's taken receipt in place of the
   *  cannot-tell reply (`answerByRecord`). In memory, as `cannotTell` is: the bridge sends its
   *  line again on each new receipts connection until it is acknowledged. */
  const takenReports = new Map<string, InboxTakenReport>()
  /** The attempts whose taken receipt this process posted, oldest first, so a report the bridge
   *  gives twice, on the Send's `transcript_unread` answer and its `taken` line, or on a `taken`
   *  line it sends again, posts once (`answerTakenLine`). In memory: a process end after the post,
   *  before the line's ack or, for a report the answer carried, before the line came, posts the
   *  receipt once more at the line the bridge then sends, and Dispatch takes a second taken
   *  receipt of an attempt as the first, leaving the attempt as it stands and adding one more
   *  `message.delivery` event of that state. */
  const takenPosted = new Set<string>()
  /** The session that accepted each attempt this process handed over (`inject`), oldest first: a
   *  `/clear` moves this session's id, and Dispatch takes an attempt's receipt only from the
   *  session that accepted it, so the watch a `transcript_unread` line begins and a settled line
   *  no watch names post as this one (`LateWatch.actor`, `settledHold`). An attempt an earlier
   *  process accepted is in no such record, and posts as this session's id. */
  const acceptedBy = new Map<string, string>()
  let recovering: Promise<void> | undefined
  let recoverAgain = false
  /** When, on the turn state's clock, a Send last went with no record on Dispatch's router's
   *  `404 NO_ROUTE` for its handoff record, with no record taken since: until
   *  `HANDOFF_ROUTE_RECHECK_MS` after it, the bridge's handoff lines of Sends whose record is not
   *  owed are acknowledged with no record (`recordHandoff`), a session keeping records hands such
   *  Sends over with none (`beginByRecords`), and no accept asks for one (`recordsHandoff`). In
   *  memory, so a restarted plugin asks the route again at once. */
  let handoffRouteAbsentAt: number | undefined
  /** When, on the turn state's clock, Dispatch's router first answered a handoff record `404
   *  NO_ROUTE` with no record taken, and no Send answered with its handoff pending, since: one
   *  clock for the whole plugin, not one for each Send. Until `HANDOFF_ROUTE_RECHECK_MS` after it,
   *  such an answer to an owed record can come from an older replica of a rolling deploy, and holds
   *  the Send; past it, Dispatch has gone without the route longer than such a deploy lasts, as one
   *  rolled back does, and the Send goes with its record asked again later (`owedHandoffRecord`).
   *  In memory, as `handoffRouteAbsentAt` is: a restarted plugin holds such a Send for up to that
   *  bound again. */
  let handoffRouteRefusedSince: number | undefined
  /** Whether a handoff record can be asked for now: false within `HANDOFF_ROUTE_RECHECK_MS` of
   *  Dispatch's router answering one `404 NO_ROUTE`. */
  const handoffRouteServed = (): boolean =>
    handoffRouteAbsentAt === undefined ||
    state.now() - handoffRouteAbsentAt >= HANDOFF_ROUTE_RECHECK_MS
  const retryAfter = options.retryAfter ?? retryWithTimer
  /** The handoff record of each bridge's handoff line Dispatch has not taken yet, by attempt key,
   *  whose tries the inbox makes (`recordHandoff`). */
  const handoffsHeld = new Map<string, OwedHandoffRecord>()
  /** Whether an accept made now asks Dispatch to hold its Send's handoff pending until the record
   *  (`UserTurnAcceptOptions.recordsHandoff`): only beside a bridge that asks for the record, and
   *  only while one can be made, since a pending handoff no record follows would read, once the
   *  session is gone, as a Send it never handed over. */
  const recordsHandoff = (): boolean => receiptBridge && handoffRouteServed()
  const inboxReceipts = options.inbox?.receipts
  if (receiptBridge !== (inboxReceipts !== undefined)) {
    throw new Error(
      "a pane's bridge that takes receipts needs a turn state of receipts, and only it",
    )
  }
  if (inboxReceipts !== undefined && state.kind === "receipt") {
    inboxReceipts.bind({
      saved: state.inboxHolds(),
      savedHeld: state.inboxHeld(),
      save: (holds, held) => state.saveInboxHolds(holds, held),
      saveTake: async (hold) => {
        const late = lateWrite(hold)
        if (late !== undefined) {
          late.take = true
          await persistLateWrites()
        }
        const key = late?.key ?? settledAttempt(hold)
        if (key !== undefined) {
          if (late === undefined) {
            // An attempt this session handled and holds no reservation of was retired: a Dispatch
            // with no write receipts accepted it, its frame kept the card, or Dispatch refused it for
            // good, so it has no receipt to post. Only the bounded history (`HANDLED_ATTEMPTS_MAX`)
            // forgets such an attempt, which a settled line then reserves once more.
            if (!state.canRecover(key) && !state.receiptConfirmed(key) && !state.handled(key)) {
              await state.handle(key)
            }
            // A row that may not be durable (`NativeRowUnsyncedError`) stays unknown whatever this
            // line says, for recovery's cannot-tell reply. That recovery passes over an attempt a
            // frame holds, and the hold this line ends keeps the Send's frame until the line is
            // taken, so it is taken.
            await syncedWrite(state.recordNativeWrite(key)).catch((error: unknown) => {
              if (!(error instanceof NativeRowUnsyncedError)) throw error
            })
          }
          await state.confirmTake(key)
        }
      },
      settled: async (hold) => {
        const late = lateWrite(hold)
        if (late !== undefined) {
          settledWatch(hold[1], late)
          return
        }
        settledHold(hold)
      },
      refused: (hold, reason, withdrawn, drop) => lateRefusal(hold, reason, withdrawn, drop),
      saveRow: (hold, row) => rehanded(hold, row),
      unread: (hold, _reason, taken) => answerUnreadLine(state, hold, taken),
      taken: (hold, taken) => answerTakenLine(hold, taken),
      handedOver: (hold) => recordHandoff(hold),
    })
  }

  /** Asks Dispatch once to record the handoff of `attempt`, and answers its refusal, or undefined
   *  once it holds the record, which shows it serves the route (`handoffRouteRefusedSince`).
   *  Dispatch answers a record of a settled attempt as it stands. */
  const askHandoffRecord = async (attempt: {
    readonly messageId: string
    readonly attempt: number
  }): Promise<{ readonly refusal: unknown } | undefined> => {
    const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
    if (dispatch === undefined) throw new Error("Dispatch is not configured to record a handoff")
    const started = Date.now()
    try {
      await dispatch.recordMessageDeliveryHandoff(attempt.messageId, attempt.attempt, {
        actor: { kind: "session", id: options.sessionId() },
      })
    } catch (refusal) {
      return { refusal }
    }
    handoffRouteAbsentAt = undefined
    handoffRouteRefusedSince = undefined
    options.log?.(
      `recorded the handoff of attempt ${attempt.attempt} of message ${attempt.messageId} in Dispatch in ${Date.now() - started} ms`,
    )
    return undefined
  }

  /**
   * The tries of the handoff record of `attempt`, of the reservation `key` where one names it, which
   * `owed` says whether its accept owes. `step` asks Dispatch once and answers `handed` where the
   * Send may go: Dispatch took the record; or its router answered `404 NO_ROUTE`, a Dispatch that
   * serves no route for the record, and either the record is not owed, which no record is then
   * asked for until `HANDOFF_ROUTE_RECHECK_MS` after that answer, or the router has answered handoff
   * records so for `HANDOFF_ROUTE_RECHECK_MS` (`handoffRouteRefusedSince`), longer than a rolling
   * deploy lasts, as where Dispatch is rolled back while this plugin runs. Such a Dispatch takes no
   * record and shows the person no held line, so that owed Send goes with none, and its record is
   * asked again on the timer, holding nothing, until Dispatch takes it or the attempt settles
   * (`late`). It answers `refused` where Dispatch refused the record for good
   * (`refusedForGood`): the Send is given up and never handed over. Every other failure
   * answers `held`, a `404 NO_ROUTE` to an owed record within that bound among them: the Send waits
   * for the record, with every line behind it, with no other bound, since a Dispatch that answers so
   * may still take it. A frame's next try waits for `pause`, `HANDOFF_RETRY_MS` doubling to
   * `RECEIPTS_BACKOFF_MAX_MS`, as the inbox waits before it asks again for the bridge's line, and
   * the late tries wait for it too. stderr names a held Send once, and again once Dispatch takes
   * its record.
   */
  const owedHandoffRecord = (
    attempt: { readonly messageId: string; readonly attempt: number },
    key: string | undefined,
    owed: () => boolean,
  ): OwedHandoffRecord => {
    const send = `the Send of attempt ${attempt.attempt} of message ${attempt.messageId}`
    let wait = HANDOFF_RETRY_MS
    let held = false
    const pause = (): Promise<void> => {
      const waited = Promise.withResolvers<void>()
      retryAfter(waited.resolve, wait)
      wait = Math.min(wait * 2, RECEIPTS_BACKOFF_MAX_MS)
      return waited.promise
    }
    const late = async (): Promise<void> => {
      for (;;) {
        await pause()
        if (key === undefined || !state.canRecover(key)) return
        const asked = await askHandoffRecord(attempt)
        if (asked === undefined) {
          warn(
            `Dispatch took the handoff record of ${send} late, after it went to Claude Code with none`,
          )
          return
        }
        if (refusedForGood(asked.refusal)) {
          warn(
            `Dispatch refused the handoff record of ${send} for good, after it went to Claude Code with none: ${messageFor(asked.refusal)}`,
          )
          return
        }
        if (handoffRouteAbsent(asked.refusal)) handoffRouteRefusedSince ??= state.now()
      }
    }
    const step = async (): Promise<"handed" | "refused" | "held"> => {
      if (!owed() && !handoffRouteServed()) return "handed"
      const asked = await askHandoffRecord(attempt)
      if (asked === undefined) {
        if (held) {
          warn(
            `Dispatch took the handoff record of ${send}, which waited for it: it goes to Claude Code in its order`,
          )
        }
        return "handed"
      }
      const { refusal } = asked
      if (refusedForGood(refusal)) {
        warn(
          `Dispatch refused the handoff record of ${send} for good, so that Send is given up and never goes to Claude Code, and the lines behind it go on: ${messageFor(refusal)}`,
        )
        return "refused"
      }
      if (handoffRouteAbsent(refusal)) {
        const now = state.now()
        handoffRouteRefusedSince ??= now
        if (!owed()) {
          if (handoffRouteAbsentAt === undefined) {
            warn(
              `Dispatch has no route for a Send's handoff record (its build is older than this plugin's), so each person's Send whose record is not owed goes to Claude Code with none, and the route is asked again after ${HANDOFF_ROUTE_RECHECK_MS / 60_000} minutes: ${messageFor(refusal)}`,
            )
          }
          handoffRouteAbsentAt = now
          return "handed"
        }
        if (now - handoffRouteRefusedSince >= HANDOFF_ROUTE_RECHECK_MS) {
          warn(
            `Dispatch has no route for a Send's handoff record: its router has answered handoff records 404 NO_ROUTE for ${HANDOFF_ROUTE_RECHECK_MS / 60_000} minutes with none taken, longer than a rolling deploy lasts, as where Dispatch is rolled back, so ${send} goes to Claude Code with no record yet, as does each later Send whose record the router answers so, and its record is asked again until Dispatch takes it: ${messageFor(refusal)}`,
          )
          handoffRouteAbsentAt = now
          void late().catch((error: unknown) => {
            warn(`could not ask again for the handoff record of ${send}: ${messageFor(error)}`)
          })
          return "handed"
        }
      }
      if (!held) {
        held = true
        warn(
          `${send} waits for its handoff record, with every line behind it, until Dispatch takes it: ${messageFor(refusal)}`,
        )
      }
      return "held"
    }
    return { step, pause }
  }

  /** Records in Dispatch the handoff of the attempt `hold` names, which the bridge asks for before
   *  it writes the Send to Claude Code, so a gone session's Send reads as handed over: the reserved
   *  attempt its row id names, or, where no reservation names it, the attempt that row id itself
   *  gives (`attemptOfInboxRow`), as for a hold the turn state restored. The record is owed where
   *  the accept of the reservation reserved a write receipt (`UserTurnState.handoffOwed`). It asks
   *  once (`owedHandoffRecord`), and resolves once the Send may go, and the inbox acknowledges the
   *  bridge's line only then; `wait` where the record holds the Send, which the inbox asks again on
   *  its timer; and `refused` where Dispatch refused the record for good, once the reservation is
   *  retired, so no reply is owed: the inbox then has the bridge retire the line unwritten. A hold
   *  whose row id names no attempt, a line of an earlier release's form, has no record to make: it
   *  resolves at once, and stderr says so. */
  const recordHandoff = async (hold: InboxHold): Promise<"refused" | "wait" | undefined> => {
    const key = heldAttempt(hold)
    const attempt =
      key === undefined
        ? inboxRows === "attempt"
          ? attemptOfInboxRow(hold[0], hold[1])
          : undefined
        : parseAttemptKey(key)
    if (attempt === undefined) {
      warn(
        `the Legion bridge asked for the handoff record of delivery ${hold[0]}, which names no attempt this session holds; it is handed over with none`,
      )
      return undefined
    }
    const id = handledAttemptKey(attempt.messageId, attempt.attempt)
    const record =
      handoffsHeld.get(id) ??
      owedHandoffRecord(attempt, key, () => key !== undefined && state.handoffOwed(key))
    const step = await record.step()
    if (step === "held") {
      handoffsHeld.set(id, record)
      return "wait"
    }
    handoffsHeld.delete(id)
    if (step === "handed") return undefined
    if (key !== undefined) await actOnAttempt(key, () => state.retireReservation(key))
    return "refused"
  }

  /** Clears at Dispatch the handoff record of the attempt `key` names, whose host refused its write
   *  having written nothing after no write that may have written (`nothingWritten`), so a gone
   *  session's Send reads "Not delivered" again, and answers whether Dispatch has the clear. One
   *  that does not land is owed (`RecordTurnState.oweHandoffClear`), and a later pass, or the next
   *  offer's record, asks again. A Dispatch with no handoff route holds no record to clear. */
  const clearHandoff = async (records: RecordTurnState, key: string): Promise<boolean> => {
    const attempt = parseAttemptKey(key)
    if (attempt === undefined) return true
    try {
      const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
      if (dispatch === undefined) throw new Error("Dispatch is not configured to clear a handoff")
      await dispatch.clearMessageDeliveryHandoff(attempt.messageId, attempt.attempt, {
        actor: { kind: "session", id: options.sessionId() },
      })
    } catch (error) {
      if (!handoffRouteAbsent(error)) {
        warn(
          `could not clear the handoff record of attempt ${attempt.attempt} of message ${attempt.messageId} in Dispatch, which a later pass asks again: ${messageFor(error)}`,
        )
        records.oweHandoffClear(key)
        return false
      }
    }
    await records.handoffCleared(key).catch((error: unknown) => {
      warn(`could not save the cleared handoff record of attempt ${key}: ${messageFor(error)}`)
    })
    return true
  }

  /** Takes the bridge's `transcript_unread` receipts line of the reserved attempt `hold` names, as
   *  that answer of its line is taken: its write is held unknown, a recorded one too
   *  (`ReceiptTurnState.rowUnsyncedAtBridge`), the cannot-tell reply posts once, and the Send is
   *  watched for the bridge's `settled` line a later sync of its row sends (`LateWatch`), which
   *  posts the write receipt. It resolves once the reply is recorded, so the inbox acknowledges
   *  the line only then; a reply not recorded rejects, and the line comes again. */
  const answerUnreadLine = async (
    receipts: ReceiptTurnState,
    hold: InboxHold,
    taken: InboxTakenReport | undefined,
  ): Promise<void> => {
    const key = heldAttempt(hold)
    const attempt = key === undefined ? undefined : parseAttemptKey(key)
    if (key === undefined || attempt === undefined) return
    if (taken !== undefined) takenReports.set(key, taken)
    const row = state.nativeWritten(key)
    await receipts.rowUnsyncedAtBridge(key)
    rememberBounded(cannotTell, key, ANSWERED_DELIVERIES_MAX)
    if (lateWrite(hold) === undefined) {
      const actor = acceptedBy.get(key) ?? options.sessionId()
      lateWrites.set(hold[1], {
        key,
        messageId: attempt.messageId,
        confirm: () => confirmAs(actor, attempt.messageId, attempt.attempt),
        restored: false,
        actor,
        row,
        take: false,
      })
      await persistLateWrites()
    }
    await recoverUnknownWrites(options.sessionId())
    if (state.receiptAttempts().includes(key)) {
      throw new Error(`the cannot-tell reply of attempt ${key} is not recorded yet`)
    }
  }

  /** Takes the bridge's `taken` line of the attempt `hold` names, a watched Send's or a reserved
   *  one's, with the bridge's report of a take that its echo or a result naming it alone proved
   *  after its `transcript_unread` answer or line went out. Where the cannot-tell reply has not
   *  posted, the report goes in its place, as one on that answer or line does
   *  (`answerByRecord`), and the line rejects until that pass has posted it, but only while the
   *  Send's write is unknown (`UserTurnState.writeUnknown`): no pass posts the report of any other
   *  reserved Send, so its line is acknowledged with the report kept for a pass a later answer
   *  starts. Once the reply has posted, the report posts as the taken receipt over it, so the
   *  person reads that the session took the Send and that its transcript record is not saved yet,
   *  until the written receipt of the Send's settled line replaces it; a watch that line ended
   *  meanwhile posts nothing. It posts as the watch's session (`LateWatch.actor`), since a
   *  `/clear` moves this session's id and Dispatch takes a receipt only from the session that
   *  accepted the attempt. A report this process posted already, from that answer or an earlier
   *  taken line, posts nothing more (`takenPosted`). It resolves once the receipt is posted, or
   *  once Dispatch refused it as it refuses every later post of it (`refusedForGood`),
   *  which stderr says, so the inbox acknowledges the line only then; any other failure rejects,
   *  and the line comes again. */
  const answerTakenLine = async (hold: InboxHold, taken: InboxTakenReport): Promise<void> => {
    const late = lateWrite(hold)
    const key = late?.key ?? settledAttempt(hold)
    const attempt = key === undefined ? undefined : parseAttemptKey(key)
    if (key === undefined || attempt === undefined || takenPosted.has(key)) return
    if (state.receiptAttempts().includes(key)) {
      if (!takenReports.has(key)) takenReports.set(key, taken)
      await recoverUnknownWrites(options.sessionId())
      if (state.receiptAttempts().includes(key) && state.writeUnknown(key)) {
        throw new Error(`the taken receipt of attempt ${key} is not recorded yet`)
      }
      return
    }
    await actOnAttempt(key, async () => {
      if (takenPosted.has(key) || (late !== undefined && lateWrites.get(hold[1]) !== late)) return
      try {
        await syncedWrite({
          report: taken,
          delivery: { id: attempt.messageId, attempt: attempt.attempt },
          actor: late?.actor ?? options.sessionId(),
        })
      } catch (error) {
        if (!refusedForGood(error)) throw error
        warn(
          `Dispatch refused the taken receipt of attempt ${key} for good, so the Legion bridge's taken line of it is acknowledged with none posted: ${messageFor(error)}`,
        )
        return
      }
      rememberBounded(takenPosted, key, ANSWERED_DELIVERIES_MAX)
    })
  }

  /** Posts the write receipt of attempt `attempt` of message `messageId` as the session `actor`
   *  (`confirmWrite`). A refusal Dispatch gives every later post of it too
   *  (`refusedForGood`) ends the post as done, which stderr says, so nothing saves it to be
   *  posted again; any other failure rejects. */
  const confirmAs = async (actor: string, messageId: string, attempt: number): Promise<void> => {
    try {
      await confirmWrite(() => options.dispatch(ACCEPT_TIMEOUT_MS), actor, messageId, attempt)
    } catch (error) {
      if (!refusedForGood(error)) throw error
      warn(
        `Dispatch refused the write receipt of attempt ${handledAttemptKey(messageId, attempt)} for good, so none is posted: ${messageFor(error)}`,
      )
    }
  }

  /** The reserved attempt whose line the bridge holds as `hold`: the one attempt of the hold's
   *  message whose line the inbox writes under the hold's row id (`inboxLineUUID`). */
  const heldAttempt = ([id, uuid]: InboxHold): string | undefined => {
    if (inboxRows === undefined) return undefined
    const keys = state.receiptAttempts().filter((key) => {
      const attempt = parseAttemptKey(key)
      return attempt?.messageId === id && inboxLineUUID(attempt, inboxRows) === uuid
    })
    return keys.length === 1 ? keys[0] : undefined
  }

  const settledAttempt = (hold: InboxHold): string | undefined => {
    const reserved = heldAttempt(hold)
    if (reserved !== undefined) return reserved
    const attempt = inboxRows === "attempt" ? attemptOfInboxRow(hold[0], hold[1]) : undefined
    return attempt === undefined ? undefined : handledAttemptKey(attempt.messageId, attempt.attempt)
  }

  /** Takes the bridge's settled line of a hold no frame of this process holds and no watch names:
   *  one the turn state restored after a restart, a Send's the bridge answered taken, which the
   *  inbox watches for the settled line of that take, or a watched Send's whose row came while its
   *  reservation stood, which went the way every Send's row goes (`lateRow`). The bridge sends
   *  that line only once a read of the transcript found the Send's row and an fsync covered it,
   *  so it also supersedes a cannot-tell reply posted while the bridge held the line
   *  (`ReceiptTurnState.confirmCannotTell`). `saveTake` saves its native-write retry before the
   *  inbox drops the hold, so a crash after the ack needs no second settled line. The post runs
   *  apart from the ack, shared with any row event through `nativeWrite`, as the session that
   *  accepted the Send where this process accepted it (`acceptedBy`), since a `/clear` moves this
   *  session's id. */
  const settledHold = (hold: InboxHold): void => {
    const key = settledAttempt(hold)
    const attempt = key === undefined ? undefined : parseAttemptKey(key)
    if (key === undefined || attempt === undefined) {
      throw new Error(
        `the settled line of delivery ${hold[0]} names no attempt: its uuid ${hold[1]} matches no saved reservation and carries no attempt number`,
      )
    }
    void syncedWrite({ taken: { sessionId: rowRecipient, messageId: attempt.messageId }, key })
    const actor = acceptedBy.get(key) ?? options.sessionId()
    void nativeWrite(key, () => confirmAs(actor, attempt.messageId, attempt.attempt)).catch(
      (error: unknown) =>
        warn(`could not confirm the native write of attempt ${key}: ${messageFor(error)}`),
    )
  }

  /** A person's Send whose line a receipt-capable bridge answered `transcript_unread`, which the
   *  inbox watches for the `settled` or `refused` line the bridge's later evidence sends
   *  (`InboxReceiptsHost`), by its line's row id: `row` is whether Claude Code's row of the Send
   *  is known, from the transcript or from that settled line, and `take` whether that line came.
   *  While its reservation stands and a row can count its write, a row of it goes the way every
   *  Send's row goes (`nativeWrite`). Once the cannot-tell reply confirmed it, or while no row can
   *  count its write (`UserTurnState.rowUnsynced`), no receipt posts there, so `confirm` posts the
   *  write receipt at the settled line, which proves the write whether or not the row has come,
   *  but for a row a failed fsync may have dropped (`postLateWrite`), and a refused line posts its
   *  error reply (`lateRefusal`). The turn state of a session whose Legion bridge takes receipts
   *  saves each with what has come (`ReceiptTurnState.lateWrites`), so a restarted server keeps
   *  watching and posts once the settled line is in; `restored` marks one a restart read back.
   *  `actor` is the session its receipts post as (`answerTakenLine`, `confirm`): the one that
   *  accepted the Send where this process accepted it (`acceptedBy`), and otherwise the one this
   *  process ran as when the bridge's line or the restart began the watch.
   *  None is dropped unanswered: the watches are as many as the Sends whose owed mark the bridge
   *  holds, each of which its settled or refused line ends. */
  interface LateWatch {
    readonly key: string
    readonly messageId: string
    readonly confirm: () => Promise<void>
    readonly restored: boolean
    readonly actor: string
    row: boolean
    take: boolean
  }
  const lateWrites = new Map<string, LateWatch>()

  // Only a session whose Legion bridge takes receipts watches a Send (`ReceiptTurnState`).
  const persistLateWrites = (): Promise<void> =>
    state.kind === "receipt"
      ? state.saveLateWrites(
          [...lateWrites].map(
            ([uuid, { key, row, take }]): LateWrite => ({ key, uuid, row, take }),
          ),
        )
      : Promise.resolve()

  const saveLateWrites = (): void => {
    void persistLateWrites().catch((error: unknown) => {
      warn(`could not save the watched Sends answered transcript_unread: ${messageFor(error)}`)
    })
  }

  const lateWrite = ([id, uuid]: InboxHold): LateWatch | undefined => {
    const late = lateWrites.get(uuid)
    return late?.messageId === id ? late : undefined
  }

  /** Posts the write receipt of the watch `late` (`syncedWrite`) once the settled line is in and
   *  the cannot-tell reply has confirmed the reservation. The watch stays saved until the post
   *  succeeds, so a failed one is posted again by the next restart. */
  const postLateWrite = (uuid: string, late: LateWatch): void => {
    if (!late.take || !state.receiptConfirmed(late.key)) return
    lateWrites.delete(uuid)
    void actOnAttempt(late.key, () => syncedWrite({ watched: late })).then(
      () => saveLateWrites(),
      (error: unknown) => {
        warn(`could not confirm the native write of attempt ${late.key}: ${messageFor(error)}`)
        lateWrites.set(uuid, late)
        saveLateWrites()
      },
    )
  }

  /** Takes the bridge's settled line of the watch `late`, whose line has the row id `uuid`: the
   *  bridge sends it only once a read of the transcript found the Send's row and an fsync covered
   *  it, so the row, under the line's id or the one the bridge handed the line over again under
   *  (`UserTurnState.rowUuid`), is tagged as the Send's message now, and the write receipt posts.
   *  Where the cannot-tell reply is not recorded yet, it posts once that reply is
   *  (`answerByRecord`). */
  const settledWatch = (uuid: string, late: LateWatch): void => {
    if (!late.row) {
      late.row = true
      record(state.rowUuid(late.key) ?? uuid, late.messageId, "identity", late.key)
    }
    if (state.receiptConfirmed(late.key)) postLateWrite(uuid, late)
    else saveLateWrites()
  }

  /** Takes the row of the watch whose line has the row id `uuid`: Claude Code's row under that id,
   *  or under the one the bridge handed the line over again under (`UserTurnState.rowUuid`). A
   *  row counts no write where the row may not be durable (`UserTurnState.rowUnsynced`), as where
   *  the transcript_unread line that made the watch said no sync has covered it, so the watch then
   *  stays for the settled line, as it does once the cannot-tell reply confirmed the reservation. */
  const lateRow = (uuid: string): void => {
    const late = lateWrites.get(uuid)
    if (late === undefined || late.row) return
    late.row = true
    record(state.rowUuid(late.key) ?? uuid, late.messageId, "identity", late.key)
    if (state.receiptConfirmed(late.key) || state.rowUnsynced(late.key)) {
      saveLateWrites()
      postLateWrite(uuid, late)
      return
    }
    lateWrites.delete(uuid)
    saveLateWrites()
    void nativeWrite(late.key, late.confirm).catch((error: unknown) =>
      warn(`could not confirm a native write: ${messageFor(error)}`),
    )
  }

  /** The row id of the line whose Send Claude Code wrote as the row `row`: the line's own where the
   *  bridge handed the line over again under `row` (`UserTurnState.rowUuidAttempt`), and `row`
   *  itself otherwise. An awaited Send, a watched one and a restored reservation are each known by
   *  their line's id. */
  const lineOf = (row: string): string => {
    const key = state.rowUuidAttempt(row)
    const attempt = key === undefined ? undefined : parseAttemptKey(key)
    return attempt === undefined || inboxRows === undefined
      ? row
      : inboxLineUUID(attempt, inboxRows)
  }

  /** Takes a user row Claude Code appended, by the row id of its line (`lineOf`). A restored Send's
   *  own row is evidence for that attempt at once, even if it was appended after the restore read,
   *  and records its take, and where a file of receipt states alone restored the Send, its record
   *  rests on that row (`UserTurnState.nativeRow`). Beside a bridge that takes receipts, a
   *  message-tag-only row instead leaves the attempt unknown until Dispatch's thread proves which
   *  attempt it was. A watched Send's row is taken too (`lateRow`). */
  const takeUserRow = (line: string): void => {
    state.nativeRow(line)
    takeWrittenEvidence()
    lateRow(line)
  }

  /** Takes `row` as the row of the awaited Send at `index` (`expectRow`): tagged as its message,
   *  and the bridge's evidence of its write, which `written` weighs. `link` says how `row` is tied
   *  to the Send: by the id of its line (`identity`), or by its words alone (`words`). */
  const takeAwaited = (index: number, row: string, link: RowLink): void => {
    const [taken] = awaited.splice(index, 1)
    if (taken === undefined) return
    record(row, taken.messageId, link, taken.key)
    void taken
      .written?.()
      .catch((error: unknown) => warn(`could not confirm a native write: ${messageFor(error)}`))
  }

  /** The Sends of the words `words` whose row may be any row of those words while what came of them
   *  is undecided, and that no Stop withdrew: each that writes (`writingSends`, `wordsKey`), and
   *  each restored mark Dispatch has not answered for yet (`uncheckedMarks`). A line the bridge
   *  withdrew at a Stop is one it never wrote, so no row of it comes, and its write holds no row of
   *  those words. */
  const writersOf = (words: string): AwaitedRow[] =>
    [...writingSends, ...uncheckedMarks].filter(
      (send) => send.words === words && state.withdrawal(send.key) === undefined,
    )

  /** Whether the awaited Send `send` takes a row by its words: one awaited by no line's id, as the
   *  mod's write of a terminal Send is, and each in a pane whose Send rows only their words tie to
   *  a Send (`paneWordsTake`). */
  const awaitedByWords = (send: AwaitedRow): boolean => send.uuid === undefined || paneWordsTake

  /** Whether the awaited Send `send` may still take a row by its words (`awaitedByWords`): its wait
   *  for a row has not ended (`ended`), and no Stop withdrew it. */
  const takesByWords = (send: AwaitedRow): boolean =>
    awaitedByWords(send) && !ended.has(send) && state.withdrawal(send.key) === undefined

  /** Takes the row `row` of the words `words` as the first awaited Send of those words that may
   *  take a row by its words (`takesByWords`) and was expected no later than `expected`
   *  (`expectRow`), and answers whether one took it. Its callers ask only where no Send of those
   *  words writes, so each such Send is one the mod answered "prompt" or the bridge answered
   *  taken. */
  const takePrompted = (row: string, words: string, expected: number): boolean => {
    const index = awaited.findIndex(
      (send) => takesByWords(send) && send.order <= expected && send.words === words,
    )
    if (index < 0) return false
    takeAwaited(index, row, "words")
    return true
  }

  /** Takes the row `row` of the words `words`, which came after the Sends expected no later than
   *  `expected` (`expectRow`), as the one Send of those words in flight, `lone`, where it awaits a
   *  row and was expected by then, and with none in flight as `takePrompted` gives it. Answers
   *  whether a Send took it. */
  const takeAsLone = (
    row: string,
    words: string,
    expected: number,
    lone: AwaitedRow | undefined,
  ): boolean => {
    if (lone === undefined) return takePrompted(row, words, expected)
    if (!awaited.includes(lone) || lone.order > expected) return false
    takeAwaited(awaited.indexOf(lone), row, "words")
    return true
  }

  /** Says on stderr where a change `saving` to the links of the held row `row`
   *  (`UserTurnState.linkRow`) did not save; the next save of the turn file carries it. */
  const savingLinks = (row: string, saving: Promise<void>): void => {
    void saving.catch((error: unknown) => {
      warn(`could not save the Sends the held row ${row} is linked to: ${messageFor(error)}`)
    })
  }

  /** The late Sends of the words `words` (`lateAnswered`): each whose record is still handed.
   *  Whatever answers one moves its record on, as the answer to its frame's next write, a Stop's
   *  mark or withdrawal, or a cannot-tell answer, and then it is late no more. */
  const lateOf = (words: string): AwaitedRow[] =>
    [...lateAnswered.values()].filter(
      (send) =>
        send.words === words &&
        state.kind === "record" &&
        state.record(send.key)?.state === "handed",
    )

  /** Whether `send`, one of the Sends of its words in flight (`inFlight`), is a late one
   *  (`lateOf`), which takes no row of them and carries no link of one. */
  const isLate = (send: AwaitedRow): boolean => lateAnswered.get(send.key) === send

  /** The Sends of the words `words` in flight, oldest first: each still writing that no Stop
   *  withdrew (`writersOf`), each that may take a row by its words (`takesByWords`), and each
   *  late one, whose row may still come though it awaits none (`lateOf`). A Send leaves when its
   *  write ends with no take, unless it ended unanswered, when it takes a row, when a Stop
   *  withdraws it, or when its wait ends (`endUntold`). */
  const inFlight = (words: string): AwaitedRow[] =>
    [
      ...new Set([
        ...awaited.filter((send) => takesByWords(send) && send.words === words),
        ...writersOf(words),
        ...lateOf(words),
      ]),
    ].sort((a, b) => a.order - b.order)

  /** Takes a row the mod wrote in a terminal session, or the bridge in a pane whose Send rows only
   *  their words tie to a Send (`paneWordsTake`), whose words `said` gives, read only where such a
   *  Send waits or writes. The one Send of those words in flight takes it at once where it no
   *  longer writes. Otherwise the row is held, linked in the turn file to each Send of those words
   *  in flight before anything acts on it (`UserTurnState.linkRow`), until the rows held for those
   *  words are decided (`settleHeld`). A late Send gets no link: its record stays handed for its
   *  own frame to decide, which a link would answer cannot-tell (`decide`). Past
   *  `AWAITED_ROWS_MAX` held rows, the oldest is no Send's, and its hold and its links end. */
  const takeByWords = (row: string, said: () => string): void => {
    if (writingSends.size === 0 && uncheckedMarks.size === 0 && !awaited.some(awaitedByWords)) {
      return
    }
    const words = said()
    const members = inFlight(words)
    if (members.length <= 1 && writersOf(words).length === 0) {
      takeAsLone(row, words, expectations, members[0])
      return
    }
    for (const member of members) {
      if (!isLate(member)) savingLinks(row, state.linkRow(row, member.key))
    }
    held.push({ decided: Promise.withResolvers(), expected: expectations, row, words })
    for (const dropped of held.splice(0, Math.max(0, held.length - AWAITED_ROWS_MAX))) {
      options.log?.(
        `row ${dropped.row}, held while a Send of its words wrote, is no Send's: more than ${AWAITED_ROWS_MAX} rows are held`,
      )
      savingLinks(dropped.row, state.endRowLinks(dropped.row))
      dropped.decided.resolve()
    }
    settleHeld(words)
  }

  /** Decides the rows held for the words `words` (`held`) once no Send of them writes. A row
   *  recorded as a message meanwhile is no Send's by its words. With one Send of them in flight,
   *  the first row that came after its write began goes to it and the rest to none; with none,
   *  each goes as `takePrompted` gives it. With more, no row can say whose it is until as many rows
   *  came as there are Sends, each after its Send's write began: then they go oldest first to
   *  those Sends, oldest first, and the one a late Send's place gets is no Send's; until then, or
   *  the end of their wait (`endUntold`), they stay held. Each row this decides ends its hold
   *  (`heldRow`), and its links, which the row's record ends (`UserTurnState.delivered`). */
  const settleHeld = (words: string): void => {
    if (writersOf(words).length > 0) return
    const release = (entry: HeldRow): void => {
      held.splice(held.indexOf(entry), 1)
      entry.decided.resolve()
    }
    for (const entry of held.filter((each) => each.words === words)) {
      if (state.messageOf(entry.row) !== undefined) release(entry)
    }
    const rows = held.filter((entry) => entry.words === words)
    const members = inFlight(words)
    if (members.length <= 1) {
      const [lone] = members
      for (const entry of rows) {
        if (!takeAsLone(entry.row, words, entry.expected, lone)) {
          savingLinks(entry.row, state.endRowLinks(entry.row))
        }
        release(entry)
      }
      return
    }
    if (rows.length !== members.length) return
    if (rows.some((entry, index) => entry.expected < (members[index]?.order ?? Infinity))) return
    rows.forEach((entry, index) => {
      const member = members[index]
      if (member === undefined || isLate(member)) {
        savingLinks(entry.row, state.endRowLinks(entry.row))
      } else takeAwaited(awaited.indexOf(member), entry.row, "words")
      release(entry)
    })
  }

  /** Ends the write of the Send `send` (`writingSends`), whose answer named the row `named`, if
   *  any, which is that Send's. A Send the mod took as a prompt, or the bridge answered taken,
   *  awaits a row of its words from then on (`answeredAt`), and each row held for those words
   *  stays linked to it; a Send whose write ended any other way is no longer linked to them. The
   *  rows held for its words are then decided as they stand (`settleHeld`). */
  const endWrite = (send: AwaitedRow, named?: string): void => {
    writingSends.delete(send)
    if (named === undefined && awaited.includes(send)) send.answeredAt = state.now()
    const words = send.words
    for (const entry of held.filter((entry) => entry.row === named || entry.words === words)) {
      if (!awaited.includes(send)) savingLinks(entry.row, state.unlinkRow(entry.row, send.key))
      if (entry.row !== named) continue
      held.splice(held.indexOf(entry), 1)
      if (
        state.messageOf(entry.row) === undefined &&
        !takePrompted(entry.row, words, entry.expected)
      ) {
        savingLinks(entry.row, state.endRowLinks(entry.row))
      }
      entry.decided.resolve()
    }
    settleHeld(words)
  }

  /** When the wait of Sends of the same words in flight (`inFlight`) for their rows ends: each Send
   *  waits `ROW_SYNC_WAIT_MS` from its own write's answer, as long as the sync of a Send's own row
   *  waits, so a group of them ends at its latest member's answer plus that wait (370), and a lone
   *  Send at its own (376); undefined while one still writes, or while a restored mark waits for
   *  Dispatch's word (`uncheckedMarks`). A released bridge sends no bound answer of its own, so a
   *  Send whose line it has not answered, alone or in a group, holds the wait's end no longer than
   *  its own bound, `UNKNOWN_SEND_BOUND_MS` from its person's wait start. A Stop's unknown mark waits
   *  until its cannot-tell reply is due, as long from its person's wait start
   *  (`AttemptRecord.since`), the same in the process that marked it and after a restart, so a
   *  group with one ends no earlier. A late Send's row may come until its own bound, as long from
   *  its person's wait start (`AwaitedRow.since`), so a group with one ends no earlier either. A
   *  recovery pass checks it with no timer of its own, so the answer comes up to one heartbeat
   *  (`SESSION_HEARTBEAT_MS`, 90 s by default) after the bound, which `ENVOY_HEARTBEAT_MS`
   *  changes. */
  const waitEnds = (members: readonly AwaitedRow[]): number | undefined => {
    let end = 0
    for (const member of members) {
      if (uncheckedMarks.has(member)) return undefined
      if (isLate(member)) {
        end = Math.max(end, member.since + UNKNOWN_SEND_BOUND_MS)
        continue
      }
      const record = state.kind === "record" ? state.record(member.key) : undefined
      if (owedUnknownMark(record) && record?.since !== undefined) {
        end = Math.max(end, record.since + UNKNOWN_SEND_BOUND_MS)
        continue
      }
      if (member.answeredAt === undefined) {
        if (!paneWordsTake) return undefined
        end = Math.max(end, member.since + UNKNOWN_SEND_BOUND_MS)
        continue
      }
      end = Math.max(end, member.answeredAt + ROW_SYNC_WAIT_MS)
    }
    return end
  }

  /** Ends the wait of each Send awaited by its words whose rows have not come by the end of its
   *  group's wait (`waitEnds`) and by its own bound, its person's wait start plus
   *  `UNKNOWN_SEND_BOUND_MS`: whether Claude Code has it cannot be told. Until its bound Claude Code
   *  may still start it (445), so it stays in its group, rows of its words still going to it, and it
   *  then leaves, whether or not its reply then posts, the oldest bound first; the rows held for
   *  those words are decided again for the Sends that still wait (`settleHeld`), and once none of
   *  them is left, each row still held is no Send's. A group's members get cause `same-words`, since
   *  no row can say whose it is; a lone Send `prompt` in a terminal session and `unguarded` in a
   *  pane whose released bridge writes no row under the attempt's own id. Either way no own row can
   *  come, so the answer is final and a row that comes after it gives no receipt. A late Send gets
   *  no answer here: its own frame decides it. A member whose line a released bridge has not
   *  answered leaves its write too, and its frame, which still holds the attempt, answers it
   *  (`frameAnswers`). Each answer is saved before the pass posts it; a member whose save fails
   *  stays ended (`ended`), so no row goes to it, and this pass saves it again whatever is left of
   *  its group. */
  const endUntold = async (): Promise<void> => {
    // Only a session that keeps records holds rows for Sends of their words.
    if (state.kind !== "record") return
    const now = state.now()
    const groups = new Set(
      [...awaited, ...writingSends].filter(awaitedByWords).map((send) => send.words),
    )
    for (const words of groups) {
      const members = inFlight(words)
      const deadline = waitEnds(members)
      if (members.length === 0 || deadline === undefined || now < deadline) continue
      const leaving = members.filter(
        (member) => !isLate(member) && now >= member.since + UNKNOWN_SEND_BOUND_MS,
      )
      if (leaving.length === 0) continue
      const cause = members.length > 1 ? "same-words" : paneWordsTake ? "unguarded" : "prompt"
      for (const member of leaving) {
        ended.set(member, cause)
        if (paneWordsTake) writingSends.delete(member)
      }
      if (inFlight(words).some((member) => !isLate(member))) {
        settleHeld(words)
        continue
      }
      for (const entry of held.filter((each) => each.words === words)) {
        held.splice(held.indexOf(entry), 1)
        savingLinks(entry.row, state.endRowLinks(entry.row))
        entry.decided.resolve()
      }
    }
    for (const [member, cause] of [...ended]) {
      // A Stop's unknown mark keeps its cause, whose reply waits for the Send's bound, and a Send
      // its host took keeps its taken status.
      const ending = state.kind === "record" ? state.record(member.key) : undefined
      if (owedUnknownMark(ending) || ending?.taken !== undefined) {
        ended.delete(member)
        forgetRow(member)
        continue
      }
      try {
        await state.oweCannotTell(member.key, cause)
        ended.delete(member)
        forgetRow(member)
      } catch (error) {
        warn(
          `could not save attempt ${member.key} as one whose write cannot be told: ${messageFor(error)}`,
        )
        continue
      }
      await frameAnswers
        .get(member.key)?.()
        .catch((error: unknown) => {
          warn(`could not recover Claude message ${member.messageId}: ${messageFor(error)}`)
        })
    }
  }

  /** Asks Dispatch, for each restored mark (`uncheckedMarks`), whether its cannot-tell reply
   *  already stands. A thread that shows the attempt settled, or answered with a reason
   *  (`reply_reason`), which Dispatch counts answered too, holds an answer that landed before the
   *  process saved it: the mark is saved posted (`answerPosted`) and awaits no row. Otherwise it
   *  awaits a row of its words again. A mark whose record moved on since the restore is decided by
   *  that record and is dropped. A read or a save that fails is a warning, and the next pass asks
   *  again; until then the mark's words and its reply wait. The rows held for its words are decided
   *  again either way (`settleHeld`). */
  const checkRestoredMarks = async (actorId: string): Promise<void> => {
    if (state.kind !== "record") return
    for (const mark of [...uncheckedMarks]) {
      const attempt = parseAttemptKey(mark.key)?.attempt
      if (attempt === undefined) continue
      await actOnAttempt(mark.key, async () => {
        if (!owedUnknownMark(state.record(mark.key))) {
          uncheckedMarks.delete(mark)
          return
        }
        try {
          const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
          if (dispatch === undefined)
            throw new Error("Dispatch is not configured to read the thread")
          const delivery = await threadAttempt(dispatch, mark.messageId, attempt, actorId)
          if (options.sessionId() !== actorId) return
          if (
            deliverySettled(delivery) ||
            (delivery.reply_reason !== undefined && delivery.reply_reason !== null)
          ) {
            await state.answerPosted(mark.key, { state: "cannot-tell", cause: "unknown" })
            uncheckedMarks.delete(mark)
            return
          }
          uncheckedMarks.delete(mark)
          awaited.push(mark)
          while (awaited.length > AWAITED_ROWS_MAX) awaited.shift()
        } catch (error) {
          warn(
            `could not ask Dispatch whether the cannot-tell reply of attempt ${mark.key} already stands: ${messageFor(error)}`,
          )
        }
      })
      settleHeld(mark.words)
    }
  }

  /** How a recovery pass answers the attempt of a Send whose frame still holds its handoff while
   *  this process's write of it runs, by key: as that frame's pass would (`answerByRecord`), since
   *  a walk of reservations reaches no attempt a frame holds. */
  const frameAnswers = new Map<string, () => Promise<unknown>>()

  /** Leaves unknown, at the Send's bound, each Send a Stop covered while this process's write of it
   *  still runs to a host that sends no bound answer of its own, the mod or a released bridge, and
   *  answers it: the open write does not hold its cannot-tell reply back (436). The Send leaves its
   *  words group first, so no row of its words goes to it after its reply. Beside a bridge that
   *  writes a line under the attempt's own id, that bridge's own answer ends the write. */
  const answerCoversAtBound = async (): Promise<void> => {
    if (state.kind !== "record" || (inPane && !paneWordsTake)) return
    for (const send of [...writingSends]) {
      if (!state.coveredByStop(send.key) || state.now() < send.since + UNKNOWN_SEND_BOUND_MS) {
        continue
      }
      forgetRow(send)
      writingSends.delete(send)
      settleHeld(send.words)
      try {
        await state.coverUnanswered(send.key)
      } catch (error) {
        warn(`could not save attempt ${send.key} unknown after a Stop: ${messageFor(error)}`)
        continue
      }
      await frameAnswers
        .get(send.key)?.()
        .catch((error: unknown) => {
          warn(`could not recover Claude message ${send.messageId}: ${messageFor(error)}`)
        })
    }
  }

  /** Remembers the user row `row`, which matched no message, for a line that may name it later
   *  (`rehanded`), dropping the rows past either bound first. */
  const rememberUnmatched = (row: string): void => {
    const now = state.now()
    for (const [seen, at] of unmatched) {
      if (now - at <= UNMATCHED_ROW_MS) break
      unmatched.delete(seen)
    }
    rememberBoundedEntry(unmatched, row, now, UNMATCHED_ROWS_MAX)
  }

  /** Takes the bridge's word that Claude Code takes, or took, the line `hold` names under the row
   *  id `row` (`InboxReceiptsHost.saveRow`): its `rehand` line before it writes the line under
   *  `row`, or the line that carries the take. `row` is saved as the attempt's
   *  (`UserTurnState.saveRowUuid`), so a row of that id is read as the line's from now on
   *  (`lineOf`), tagged as its message where the live view first draws it, also after a restart;
   *  a row of that id that came before is taken as the line's now, from the rows that matched no
   *  message (`unmatched`). It resolves once `row` is saved. */
  const rehanded = async (hold: InboxHold, row: string): Promise<void> => {
    const key = settledAttempt(hold) ?? lateWrite(hold)?.key
    if (key === undefined) return
    const saving = state.saveRowUuid(key, row)
    const seen = unmatched.get(row)
    unmatched.delete(row)
    if (seen !== undefined && state.now() - seen <= UNMATCHED_ROW_MS) {
      const line = hold[1]
      takeUserRow(line)
      const index = awaited.findIndex((awaitedRow) => awaitedRow.uuid === line)
      if (index >= 0) takeAwaited(index, row, "identity")
    }
    await saving
  }

  /** Posts the error reply of the bridge's refused line of the watch `hold` names, and resolves
   *  once that reply is recorded and the watch's end saved: the inbox acknowledges the line only
   *  then, so a plugin that dies before gets the line again. A restored watch first reads
   *  Dispatch's thread, where a reply posted before the restart shows as the attempt's failure
   *  (`deliverySettled`: an error reply with no reason fails the attempt, which the
   *  cannot-tell reply's reason did not), so a reply that landed and was not recorded is posted
   *  no second time. A line that says a Stop withdrew the Send first waits out each Stop still
   *  waiting for the bridge's answer (`stopsSettled`), since the bridge answers that Stop before it
   *  sends this line and the Stop's answer may name the watched attempt. Where a Stop has recorded
   *  its withdrawal of the attempt (`UserTurnState.withdrawal`), that Stop's answer is the
   *  attempt's outcome, named or answered by its own error reply once owed, so the line posts
   *  nothing and only ends the watch. A line that names a lasting drop the bridge classified posts
   *  that drop's give-up reply (`GIVEN_UP_REPLIES`), the text of what the refusal proves. */
  const lateRefusal = async (
    hold: InboxHold,
    reason: string,
    withdrawn: boolean,
    drop: InboxDrop | undefined,
  ): Promise<void> => {
    if (withdrawn) await options.stopsSettled?.()
    const late = lateWrite(hold)
    const attempt = late === undefined ? undefined : parseAttemptKey(late.key)
    if (late === undefined || attempt === undefined) return
    const target = messageReplyTarget({ id: attempt.messageId, attempt: attempt.attempt })
    const text = withdrawn
      ? bridgeWithdrewReply(reason)
      : drop === undefined
        ? NATIVE_WRITE_REFUSED_REPLY
        : GIVEN_UP_REPLIES[drop]
    const posted = async (): Promise<boolean> => {
      if (!late.restored) return false
      const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
      if (dispatch === undefined) throw new Error("Dispatch is not configured to read the thread")
      return deliverySettled(
        await threadAttempt(dispatch, attempt.messageId, attempt.attempt, options.sessionId()),
      )
    }
    await actOnAttempt(late.key, async () => {
      if (lateWrites.get(hold[1]) !== late) return
      const stopped = withdrawn && state.withdrawal(late.key) !== undefined
      if (!stopped) {
        if (await posted()) await recordReply(late.key)
        else await errorReplyRecorded(target, text, recordReply)
      }
      lateWrites.delete(hold[1])
      await persistLateWrites()
      options.log?.(
        stopped
          ? `the Legion bridge withdrew attempt ${late.key}, which a Stop's answer settles: ${reason}`
          : withdrawn
            ? `the Legion bridge withdrew attempt ${late.key}: ${reason}`
            : `the Legion bridge decided Claude Code did not take attempt ${late.key}: ${reason}`,
      )
    })
  }

  const holdsAttempt = (key: string): boolean => awaited.some((row) => row.key === key)

  /** The outcome this session saved for the attempt `key` names (`savedSendOutcome`): its native
   *  write, Dispatch's record of its outcome, or this session's hold of the Send. Read inside an
   *  action on the attempt (`actOnAttempt`). */
  const savedOutcome = (key: string): SavedSendOutcome | undefined =>
    savedSendOutcome({
      written: state.nativeWritten(key),
      confirmed: state.receiptConfirmed(key),
      held: holdsAttempt(key),
    })

  /** What this process holds of the attempt `key` names (`Live`, `./attempt-record`): the Send it
   *  handed over and still awaits, or a row it holds linked to the Send (`held`), which a link a
   *  restore read never is; a sync of its row under way; the restore's transcript read still
   *  pending; and the save of its record `handed` before its handoff (`RecordTurnState.handing`). */
  const liveOf = (records: RecordTurnState, key: string): Live => ({
    holds:
      holdsAttempt(key) ||
      (records.record(key)?.links ?? []).some((row) => held.some((entry) => entry.row === row)),
    syncing: records.rowSyncing(key),
    restoreReadPending: records.transcriptUnread(key),
    handing: records.handing(key),
  })

  /** The slash command the attempt `key` names, as the state saves it. */
  const commandOf = (key: string): CommandInput => ({
    state: state.command(key) ?? "none",
    replyPending: state.commandReplyPending(key),
  })

  /** The card the attempt `key` names: one this session keeps (`keptAsCard`), or one whose reply
   *  is owed (`UserTurnState.cardReply`). */
  const cardOf = (key: string): CardInput =>
    keptAsCard(key) ? "kept" : state.cardReply(key) === undefined ? "none" : "answer-owed"

  /** When a cannot-tell reply of the cause `cause` for the attempt `key` names may post: at once,
   *  undefined, where no host may still hold the Send, and otherwise at the Send's bound, so that no
   *  such reply comes while its line may still start or its row may still land (445). At once
   *  where its own row's sync ended (`missing`, `unsynced`) or a guarded bridge held its line back
   *  (`conflict`). Otherwise never while the Send still awaits a row of its words in a group
   *  whose wait has not ended (`endUntold`), so no row of its words goes to it after its reply, nor
   *  while a bridge that takes receipts holds its line unanswered, since that bridge answers it at
   *  its own bound; a line the bridge answered, which this process only watches (`lateWrite`),
   *  holds nothing back. Else at the person's wait start its record or receipt saved plus
   *  `UNKNOWN_SEND_BOUND_MS`, and at once where none is saved, as for a record an earlier release
   *  saved. A recovery pass checks it with no timer of its own, so the reply comes up to one
   *  heartbeat after its bound. */
  const replyDue = (key: string, cause: CannotTellCause): number | undefined => {
    if (cause === "missing" || cause === "unsynced" || cause === "conflict") return undefined
    if (awaited.some((row) => row.key === key && takesByWords(row))) return Infinity
    if ([...uncheckedMarks].some((mark) => mark.key === key)) return Infinity
    if (
      state.kind === "receipt" &&
      state
        .inboxHolds()
        .some((hold) => lateWrite(hold) === undefined && settledAttempt(hold) === key)
    ) {
      return Infinity
    }
    const since = state.kind === "record" ? state.record(key)?.since : state.unknownSince(key)
    return since === undefined ? undefined : since + UNKNOWN_SEND_BOUND_MS
  }

  /** Whether a cannot-tell reply of the cause `cause` for the attempt `key` names must still wait
   *  (`replyDue`). */
  const replyWaits = (key: string, cause: CannotTellCause): boolean => {
    const due = replyDue(key, cause)
    return due !== undefined && state.now() < due
  }

  /** The answer every caller in a session that keeps records reads for the attempt `key` names
   *  (`decide`), with what this process holds of it (`live`, `liveOf` where not given), for the frame
   *  `frame` where a frame asks. Read inside an action on the attempt (`actOnAttempt`). */
  const decisionOf = (
    records: RecordTurnState,
    key: string,
    live: Live = liveOf(records, key),
    frame?: DecideInput["frame"],
  ): Decision => {
    const card = cardOf(key)
    const messageId = parseAttemptKey(key)?.messageId
    return decide({
      ...records.attemptFacts(key),
      live,
      command: commandOf(key),
      card,
      cardRow:
        card !== "none" && messageId !== undefined && records.unkeyedRowOf(messageId) !== undefined,
      ...(paneWordsTake ? { unguardedPane: true } : {}),
      ...(inPane ? {} : { modHost: true }),
      ...(frame === undefined ? {} : { frame }),
      replyWaits: (cause) => replyWaits(key, cause),
    })
  }

  /** What the frame `frame` does with the attempt `key` names (`decide`), for either kind of
   *  session: by its record's decision (`decisionOf`), or, beside a bridge that takes receipts, by
   *  the facts the state keeps beside its receipt and this process's hold of its Send. Read inside
   *  an action on the attempt (`actOnAttempt`), or before a frame's accept (`prepare`). */
  const frameOf = (key: string, frame: DecideInput["frame"]): FrameAnswer =>
    state.kind === "record"
      ? decisionOf(state, key, undefined, frame).frame
      : decide({ receipts: state.receiptFacts(key), holds: holdsAttempt(key) }).frame

  /** Sets the terminal Send of the attempt `key` awaiting a row of its words again (`awaitWordsOf`)
   *  where a frame of it after a restart finds its handed record one the mod's write-once record
   *  cannot be shown to cover (`decide` answers `wait` until the Send's bound): its write may have
   *  run, and such a row decides it, as one decides a Stop's unknown mark the restore restored.
   *  Past the bound a recovery pass gives it its cannot-tell reply instead, which a wait for a row
   *  would hold back. */
  const awaitWordsOfUncovered = (records: RecordTurnState, key: string): void => {
    const record = records.record(key)
    const live = liveOf(records, key)
    if (inPane || record?.state !== "handed" || (record.links?.length ?? 0) > 0) return
    if (live.holds || live.restoreReadPending || !replyWaits(key, "unknown")) return
    awaitWordsOf(key)
  }

  /** Saves again the mark of the Send of the attempt `key` names that the mod took as a prompt
   *  (`RecordTurnState.promptTaken`), before a frame of it is acknowledged: the frame that first
   *  saved it was not acknowledged where that save failed. */
  const savePromptTaken = async (records: RecordTurnState, key: string): Promise<void> => {
    if (records.record(key)?.state === "prompt-taken") await records.promptTaken(key)
  }

  /** Expects the row a message is about to become, so the row is recorded as that message as soon
   *  as the session reports it - which it may do before the call that delivered it answers. */
  const expectRow = (
    body: string,
    messageId: string,
    key: string,
    uuid: string | undefined,
    written: (() => Promise<void>) | undefined,
    since: number,
  ): AwaitedRow => {
    const row = {
      body,
      words: wordsKey(body),
      messageId,
      key,
      ...(uuid === undefined ? {} : { uuid }),
      ...(written === undefined ? {} : { written }),
      order: ++expectations,
      since,
    }
    awaited.push(row)
    while (awaited.length > AWAITED_ROWS_MAX) awaited.shift()
    return row
  }

  const forgetRow = (row: AwaitedRow): void => {
    const index = awaited.indexOf(row)
    if (index >= 0) awaited.splice(index, 1)
  }

  /** The awaited rows of the Sends whose host may have written them though no answer of their write
   *  came, by attempt key: a terminal Send whose write the mod answered late
   *  (`ModRequestUnansweredError`), one whose line a released bridge left unanswered
   *  (`InboxUnansweredError`), and a handed Send a restart left with the digest of its words
   *  (`AttemptRecord.wordsDigest`). Any row of its words may be its, so each counts among the Sends
   *  of those words in flight while it is late (`lateOf`), and a Stop that leaves one unknown sets
   *  it awaiting a row of its words again (`awaitWordsOf`). */
  const lateAnswered = new Map<string, AwaitedRow>()
  /** Sets the late terminal Send of the attempt `key` (`lateAnswered`) awaiting a row of its words
   *  from now on, as a prompt the mod took awaits one (`endWrite`): a Stop left it unknown, and
   *  such a row, taken under the same-words rules (`takeByWords`), decides it. */
  const awaitWordsOf = (key: string): void => {
    const row = lateAnswered.get(key)
    if (row === undefined) return
    lateAnswered.delete(key)
    if (!awaited.includes(row)) awaited.push(row)
    while (awaited.length > AWAITED_ROWS_MAX) awaited.shift()
    row.answeredAt = state.now()
  }

  /** Takes the Legion bridge's durable take of the attempt `key` names
   *  (`ReceiptTurnState.confirmTake`): the receipt of its native write, which waited for the take,
   *  posts now where the Send's own row is recorded already (`written`), and otherwise once the
   *  row comes (`observe`) or the bridge's settled line of the take does (`settledHold`), which
   *  proves the write itself. The hold of a Send's frame that the bridge's settled line ends waits
   *  for no row either (`inject`). */
  const bridgeTake = async (
    receipts: ReceiptTurnState,
    key: string,
    written: (() => Promise<void>) | undefined,
  ): Promise<void> => {
    await receipts.confirmTake(key)
    if (receipts.nativeWritten(key)) await written?.()
  }

  const writes = routerWrites(options.taken, state, warn)
  const record = (row: string, messageId: string, link: RowLink, key?: string): void => {
    void writes.track(
      state.delivered(row, messageId, link, key).then(
        () => syncedWrite({ taken: { sessionId: rowRecipient, messageId }, key }),
        (error: unknown) =>
          warn(
            `could not record which Dispatch message a row of this session is — ${messageFor(error)}`,
          ),
      ),
    )
  }

  /** Records the take of each Send whose write the state proved since it last did, by a count, a
   *  sync or the restore, and whose take no answer of the bridge is sure to have recorded
   *  (`UserTurnState.newWrittenEvidence`). It goes under the session whose record holds the
   *  attempt, which accepted it, as `record` records one after a saved row: Claude Code has the
   *  Send. Where a bridge's answer recorded the take too, this second record costs nothing, since
   *  a take marker is written once (`recordTakenMessage` ignores one already there). No row is
   *  saved for it: the answers hook lists a message by its take marker
   *  (`../hooks/session-hook.ts`), and a saved row would only add the same take (a restore copies
   *  saved rows into markers, `./envoy-channel-server`). */
  const takeWrittenEvidence = (): void => {
    for (const key of state.newWrittenEvidence()) {
      const parsed = parseAttemptKey(key)
      if (parsed === undefined) continue
      void writes.take({ sessionId: rowRecipient, messageId: parsed.messageId })
    }
  }

  /** Records that a Stop withdrew the write of the attempt `key` names, for a frame of it that
   *  comes back (`prepare`), and resolves once that record is on disk (`UserTurnState.withdraw`).
   *  The Send leaves any group of Sends of its words in flight, whose held rows are decided again
   *  (`settleHeld`). */
  const recordWithdrawal = async (key: string, reason: string): Promise<void> => {
    await state.withdraw(key, reason)
    const send = awaited.find((each) => each.key === key)
    if (send !== undefined) settleHeld(send.words)
  }

  /** A person's Send's take or write receipt shown apart from the state's own proof of its write,
   *  which `syncedWrite` records:
   *  - `taken`: the take of the Send's message under the session `taken.sessionId`, which a host's
   *    answer that took the Send, the bridge's settled line of its hold or its take of a line
   *    marked `row_seen`, or a row recorded as the Send's shows; `key` names its attempt where
   *    known;
   *  - `watched`: the write receipt of a watched Send at the bridge's settled line (`LateWatch`);
   *  - `report`: the bridge's report of a take whose transcript record is missing
   *    (`InboxTakenReport`), which posts as the taken receipt of the attempt `delivery` names,
   *    as the session `actor`. */
  type ShownWrite =
    | { readonly taken: TakenMessage; readonly key: string | undefined }
    | { readonly watched: LateWatch }
    | {
        readonly report: InboxTakenReport
        readonly delivery: Pick<DispatchDelivery, "id" | "attempt">
        readonly actor: string
      }

  /** `syncedWrite`'s form for a call of the state that can save a native write. */
  const keepTakes = async (sync: Promise<void>): Promise<void> => {
    try {
      await sync
    } finally {
      takeWrittenEvidence()
    }
  }

  /** `syncedWrite`'s form for a watched Send's write receipt. */
  const postWatched = async (late: LateWatch): Promise<void> => {
    if (await state.rowDropped(late.key)) {
      warn(
        `the Legion bridge's settled line of attempt ${late.key} proves no write: a failed fsync may have dropped its transcript row, so no write receipt posts`,
      )
      return
    }
    await late.confirm()
  }

  /** `syncedWrite`'s form for the bridge's report of a take. */
  const postReport = async (
    report: InboxTakenReport,
    delivery: Pick<DispatchDelivery, "id" | "attempt">,
    actor: string,
  ): Promise<void> => {
    const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
    if (dispatch === undefined) throw new Error("Dispatch is not configured to record a take")
    await posted(
      delivery,
      dispatch.confirmMessageDeliveryWritten(delivery.id, delivery.attempt, {
        actor: { kind: "session", id: actor },
        taken: report,
      }),
    )
  }

  /** Records a person's Send's take, or posts its write receipt: every path of this router that
   *  does either for a Send it writes goes through here, and the takes a proved write leaves are
   *  recorded from here (`takeWrittenEvidence`). A command's and a BTW's final reply record the
   *  take of their message beside that reply (`answer`, `runBtw`). `write` is a call of the state
   *  that can save a native write (`recordNativeWrite`, `settleNativeWrite`), or a take or receipt
   *  shown apart from it (`ShownWrite`). The caller gets the call's own outcome.
   *  - A call of the state is waited for, and once it settles, resolved or rejected, each take the
   *    state kept for a write it proved is recorded (`takeWrittenEvidence`). The state keeps a
   *    take only once the save of a proved write lands, and a rejection after that, as a receipt
   *    post that fails, does not unprove the write, so no path saves a write without its take.
   *  - A shown take is recorded at once, and a state that keeps records notes it
   *    (`RecordTurnState.takeAnswered`), so no sync or count that proves its write records a
   *    second.
   *  - A watched Send's write receipt posts, but where a failed fsync may have dropped its row
   *    (`UserTurnState.rowDropped`): the bridge's handle cannot see a failure an earlier process
   *    saved, so its line proves no write of that row, and the cannot-tell reply that confirmed
   *    the reservation stands. */
  const syncedWrite = (write: Promise<void> | ShownWrite): Promise<void> => {
    if ("taken" in write) {
      const taking = writes.take(write.taken)
      if (write.key !== undefined && state.kind === "record") state.takeAnswered(write.key)
      return taking
    }
    if ("watched" in write) return postWatched(write.watched)
    if ("report" in write) return postReport(write.report, write.delivery, write.actor)
    return keepTakes(write)
  }

  /** The receipt of the native write of the attempt `key` names, which `confirm` posts. The write
   *  is recorded at once, in memory and on disk, where a frame's recovery, a pass and a restart
   *  read it, and its receipt is posted as one action on the attempt (`actOnAttempt`) once the
   *  owner is free: a recovery that holds the attempt meanwhile posts the receipt itself where
   *  its answer shows it pending, and this action then finds it confirmed. A Stop error reply
   *  posted meanwhile settles the Stop, not this unposted receipt. The caller does not hold the
   *  owner. A failed record leaves the native evidence in memory for a later frame or recovery
   *  to persist again; this action reports the failure without posting a receipt. The router's
   *  `idle` waits for neither the record, whose sync can wait out its bound for a row a later event
   *  brings, nor the receipt's post. */
  const nativeWrite = (key: string, confirm: () => Promise<void>): Promise<void> => {
    const recorded = state.recordNativeWrite(key)
    void syncedWrite(recorded).catch(() => undefined)
    return actOnAttempt(key, () => syncedWrite(state.settleNativeWrite(key, confirm, recorded)))
  }

  /** The lines marked `row_seen` whose answer this process awaits, by attempt key
   *  (`handSeenAgain`). */
  const seenLines = new Map<string, Promise<void>>()

  /** Hands the Legion bridge the line of the Send the attempt `key` names once more, marked
   *  `row_seen` (`InboxReceipts.rowSeen`), where this session recorded its native write and its
   *  receipt waits for the bridge's take (`ReceiptTurnState.takePending`) with no hold of its
   *  line waiting on a receipts line (`ReceiptTurnState.inboxHolds`) and no Stop's withdrawal: no
   *  take of the line reached this session, as where the bridge that took it ended before it
   *  answered. The bridge never hands that line to Claude Code. Its take, at once or at the
   *  settled line of a hold, posts the receipt through `confirm` (`bridgeTake`); its withdrawal is
   *  recorded as a Stop's; its refusal, and a bridge that predates the mark, leave the receipt
   *  held, which stderr says. Overlapping calls for one attempt share one line. */
  const handSeenAgain = (key: string, confirm: () => Promise<void>): Promise<void> => {
    const pending = seenLines.get(key)
    if (pending !== undefined) return pending
    const receipts = options.inbox?.receipts
    const attempt = parseAttemptKey(key)
    if (
      state.kind !== "receipt" ||
      receipts === undefined ||
      inboxRows === undefined ||
      attempt === undefined ||
      !state.takePending(key) ||
      !state.nativeWritten(key) ||
      state.withdrawal(key) !== undefined
    ) {
      return Promise.resolve()
    }
    const uuid = inboxLineUUID(attempt, inboxRows)
    if (state.inboxHolds().some(([id, held]) => id === attempt.messageId && held === uuid)) {
      return Promise.resolve()
    }
    const handing = (async () => {
      const outcome = await receipts.rowSeen(attempt)
      if (typeof outcome === "object" && outcome.outcome === "withdrawn") {
        await recordWithdrawal(key, outcome.reason)
        return
      }
      if (typeof outcome === "object") await outcome.decided
      void syncedWrite({ taken: { sessionId: rowRecipient, messageId: attempt.messageId }, key })
      await bridgeTake(state, key, () => nativeWrite(key, confirm))
    })()
      .catch((error: unknown) => {
        warn(
          `the Legion bridge took no line of attempt ${key} marked row_seen, so its write receipt stays held: ${messageFor(error)}`,
        )
      })
      .finally(() => seenLines.delete(key))
    seenLines.set(key, handing)
    return handing
  }

  /** Takes the row of each watched Send that a read of Claude Code's transcript made by the
   *  restore, or again by a recovery pass, found (`ReceiptTurnState.lateRowRead`): a row written
   *  while no process of this plugin watched the transcript, which no live event reports. */
  const takeLateRows = (): void => {
    if (state.kind !== "receipt") return
    for (const uuid of [...lateWrites.keys()]) {
      if (state.lateRowRead(uuid)) lateRow(uuid)
    }
  }

  // A restored watch posts under the session this record is for, as recovery's accepts do. Its
  // confirmed receipt is the cannot-tell reply, so a refusal it posts is a follow-up of that reply.
  const restoredActor = options.sessionId()
  for (const { key, uuid, row, take } of state.kind === "receipt" ? state.lateWrites() : []) {
    const attempt = parseAttemptKey(key)
    if (attempt === undefined) continue
    const late: LateWatch = {
      key,
      messageId: attempt.messageId,
      confirm: () =>
        confirmWrite(
          () => options.dispatch(ACCEPT_TIMEOUT_MS),
          restoredActor,
          attempt.messageId,
          attempt.attempt,
        ),
      restored: true,
      actor: restoredActor,
      row,
      take,
    }
    lateWrites.set(uuid, late)
    if (state.receiptConfirmed(key)) rememberBounded(answered, key, ANSWERED_DELIVERIES_MAX)
    postLateWrite(uuid, late)
  }
  takeLateRows()

  /** The reservations restored with their receipt waiting for the Legion bridge's take
   *  (`ReceiptTurnState.takePending`), which `handRestoredTakes` hands to the bridge once more. */
  const restoredTakes = new Set(
    state.kind === "receipt" ? state.receiptAttempts().filter((key) => state.takePending(key)) : [],
  )

  /** Hands each restored reservation whose receipt still waits for the bridge's take to the bridge
   *  once more, marked `row_seen` (`handSeenAgain`), once its native write is recorded: the
   *  restore's read of Claude Code's transcript, a later read or a live row records it. Its receipt
   *  posts under the session this record is for, as a restored watch's does. */
  const handRestoredTakes = (): void => {
    if (state.kind !== "receipt") return
    for (const key of restoredTakes) {
      if (state.takePending(key) && !state.nativeWritten(key)) continue
      restoredTakes.delete(key)
      const attempt = parseAttemptKey(key)
      if (attempt === undefined) continue
      void handSeenAgain(key, () =>
        confirmWrite(
          () => options.dispatch(ACCEPT_TIMEOUT_MS),
          restoredActor,
          attempt.messageId,
          attempt.attempt,
        ),
      )
    }
  }

  /** How many recovery passes asked Dispatch of each Send whose receipt waits only for the
   *  bridge's take (`TAKE_WAIT_RECOVERS`). */
  const takeWaitRecovers = new Map<string, number>()

  /** Whether this recovery pass asks Dispatch of the reservation `key` names: every one but a Send
   *  whose native write is recorded and whose receipt waits for the bridge's take, which only the
   *  first `TAKE_WAIT_RECOVERS` passes of this process ask of, each counted here. */
  const passRecovers = (key: string): boolean => {
    if (state.kind !== "receipt" || !state.takePending(key) || !state.nativeWritten(key)) {
      return true
    }
    const passes = takeWaitRecovers.get(key) ?? 0
    if (passes >= TAKE_WAIT_RECOVERS) return false
    takeWaitRecovers.set(key, passes + 1)
    return true
  }

  /** What Claude Code's transcript holds of the person's words `body` of the message `messageId`,
   *  which Dispatch stored at `createdAt` (`HandledSendRecovery.words`): a row holds them where its
   *  lines hold the body's lines, by the shared line rule (`comparableLines`), also among the
   *  inputs Claude Code folded into the row, or where a card it holds carries them (`rowHolds`). A
   *  message of pictures alone, whose words the line rule leaves none of, is matched by the links
   *  its body gives the pictures, which its own turn and its card would both write
   *  (`rowShowsPictures`). A row dated before then, beyond the clocks' allowance, is an earlier
   *  message that said the same. A transcript that cannot be read tells nothing yet (`unread`), and
   *  a message of neither words nor a picture's link nothing ever (`unmatchable`). A row this
   *  session recorded delivered as the message by identity (`deliveredRowLink`) is the message's
   *  own, so the Send reached Claude Code (`delivered`), whatever the words: a frame that comes
   *  back after its turn ran neither runs it again nor posts the cannot-tell reply. A row linked
   *  to the message by its words alone, as an earlier release linked each of its rows and as this
   *  release links the prompt row of a Send an idle terminal session took, is no such row, since
   *  it may be another input that said the same, and it shows that such a row reached Claude Code,
   *  which the transcript may no longer hold: whether the Send reached Claude Code cannot be told
   *  (`row`), whatever the transcript holds now. A frame of a Send this session holds reserved
   *  never asks this, so `preparedTurn` applies the same test of the row's link to it. */
  const sendWords = async (
    body: string,
    createdAt: number,
    messageId: string,
  ): Promise<HandledSendWords> => {
    const link = state.deliveredRowLink(messageId)
    if (link === "identity") return "delivered"
    if (link === "words") return "row"
    if (options.nativeSends === undefined) return "unmatchable"
    const words = comparableLines(body)
    const pictures = words.length === 0 ? pictureAddresses(body) : []
    if (words.length === 0 && pictures.length === 0) {
      options.log?.(
        `the Send ${messageId} an earlier release handled holds neither words nor a picture's link that Claude Code's transcript could hold, so whether Claude Code has it cannot be read there; its frame keeps its card`,
      )
      return "unmatchable"
    }
    let sends: readonly NativeSendText[]
    try {
      sends = await options.nativeSends()
    } catch (error) {
      warn(
        `could not read this session's transcript for the words of a Send an earlier release handled (${messageFor(error)})`,
      )
      return "unread"
    }
    const since = createdAt - HANDLED_SEND_CLOCK_ALLOWANCE_MS
    return sends.some(
      ({ text, at }) =>
        (at === undefined || at >= since) &&
        (words.length > 0
          ? rowHolds(text, words, messageId)
          : rowShowsPictures(text, pictures, messageId)),
    )
      ? "row"
      : "absent"
  }

  /** The frame of each attempt this session keeps unresolved because its record of the Send's
   *  words cannot be read (`UserTurnUndecidedError`), with what ends its announcement to the Legion
   *  bridge, which holds the Send undecided_input until then: no line of it reaches the bridge,
   *  which would otherwise show the person no held line while every redelivery reads again. */
  const undecided = new Map<string, () => void>()

  /** Announces the frame of `delivery`, kept unresolved, to the bridge, once however many
   *  redeliveries find it so (`ChannelAnnouncement.reason`), with the person's wait from
   *  `waitStart`. A bridge that reads no waiting line gets nothing. */
  const announceUndecided = (delivery: DispatchDelivery, waitStart: string | undefined): void => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    const announce = options.inbox?.announce
    if (announce === undefined || undecided.has(key)) return
    undecided.set(
      key,
      announce({
        id: delivery.id,
        nativeAttempt: { messageId: delivery.id, attempt: delivery.attempt },
        waitStart: waitStart ?? new Date().toISOString(),
        reason: "undecided_input",
      }),
    )
  }

  /** Takes the announcement of the attempt `key` names out of `undecided`, once a frame of it is
   *  decided or unresolved for another reason, and answers what ends it. */
  const takeUndecided = (key: string): (() => void) => {
    const end = undecided.get(key)
    undecided.delete(key)
    return end ?? (() => undefined)
  }

  const accepted = (
    rendered: RenderInboundResult,
    actorId: string,
    checkRecipient: () => void,
    frame: UserTurnAcceptFrame | undefined,
    handoffEnds: Promise<unknown>,
  ): Promise<
    AcceptedUserTurnDelivery | "taken" | "withdrawn" | "cannot-tell" | "settled" | undefined
  > =>
    acceptUserTurn({
      actorId,
      ...(inboxReceipts === undefined
        ? {}
        : { bridgeHeld: (from: number, to: number) => inboxReceipts.heldThrough(from, to) }),
      canRecover: state.canRecover,
      checkRecipient,
      dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
      frame,
      handle: (key, _delivery, late) =>
        receiptBridge ? state.handleAwaitingTake(key, late) : state.handle(key, late),
      handoffEnds,
      handled: state.handled,
      handledSends: {
        handledBeforeReceipts: state.handledBeforeReceipts,
        recordBeforeReceipts: state.recordBeforeReceipts,
        words: sendWords,
      },
      lateAccept: state.lateAccept,
      rendered,
      receiptConfirmed: state.receiptConfirmed,
      recordsHandoff,
      reservations: reconciled,
      retireReservation: state.retireReservation,
      withdrawals,
      warn: (refusal) => {
        const { delivery } = refusal
        if (refusal.reason === "handled") {
          warn(
            `a frame names the Dispatch attempt ${delivery.attempt} of message ${delivery.id}, which this session has already delivered; it arrives as a card`,
          )
          return
        }
        if (refusal.reason === "no-body") {
          warn(
            `Dispatch accepted message ${delivery.id} without the stored body to inject; the delivery waits for recovery`,
          )
          return
        }
        if (refusal.reason === "landed") {
          warn(acceptLanded(delivery.id, refusal.error))
          return
        }
        warn(
          `Dispatch acceptance of message ${delivery.id} failed (${messageFor(refusal.error)}); no native turn follows`,
        )
      },
    })

  /** The person's message, as the session's own: a row of the turn running, or the prompt of a
   *  new one. Throws when the session could not take it, so the frame is sent again - which is
   *  why the frame's own Envoy event id (`envelope.event_id`) goes with it: the mod writes one
   *  event id once, so the copy Envoy sends next, which arrives as a card because this attempt is
   *  spent, is answered with the row this write left and the person's words reach the model one
   *  time (`./mod-session`, `../hooks/mod-writer.ts`, `writeOnce`). The Legion bridge's line also
   *  gives the envelope's time (`ChannelNotification.publishedAt`). */
  const inject = async (
    delivery: DispatchDelivery,
    turn: AcceptedUserTurn,
    envelope: RenderInboundResult["envelope"],
    startHandoff: () => void,
    acceptingSessionId: string,
    guardWrite: GuardPersonWrite | undefined,
    waitStart: string | undefined,
    confirm?: () => Promise<void>,
  ): Promise<PersonWriteOutcome> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    rememberBoundedEntry(acceptedBy, key, acceptingSessionId, HANDLED_ATTEMPTS_MAX)
    const waitSince = waitSinceOf(waitStart, state.now())
    const written = confirm === undefined ? undefined : () => nativeWrite(key, confirm)
    /** Takes the bridge's evidence of this write, its answer `taken`, the settled line of its hold
     *  or the row it wrote. Beside a bridge that takes receipts and names a line by its message's
     *  tag, that evidence is message-scoped (`messageTagWrite`). A released bridge, which takes no
     *  receipts, answers each line on its own request and writes it under a fresh uuid, so its
     *  `taken` is this line's own write. */
    const bridgeWritten =
      written !== undefined && receiptBridge && inboxRows === "message"
        ? () => messageTagWrite(state, delivery, written)
        : written
    /** Records the take of this Send that the bridge's answer that took it shows
     *  (`syncedWrite`). */
    const takeByAnswer = (): void => {
      void syncedWrite({ taken: { sessionId: acceptingSessionId, messageId: turn.messageId }, key })
    }
    /** Settles the write this session saved for the attempt (`settleSaved` "written"): its receipt
     *  posts, or, where it waits for the Legion bridge's take that no line of this frame asks for,
     *  the bridge is asked once more (`handSeenAgain`). */
    const savedWritten = async (): Promise<void> => {
      await written?.()
      if (confirm !== undefined) void handSeenAgain(key, confirm)
    }
    /** Read inside an action on the attempt (`actOnAttempt`): what the attempt's record and this
     *  session's hold of it answer a frame (`decisionOf`), which the answer from Dispatch this frame
     *  acts on may predate: a native write to settle, or a take that answers it, as this session's
     *  hold of the Send an earlier frame of the attempt handed it, the row it still waits for
     *  (`expectRow`). Where one stands, it starts the handoff, with no second write, and answers
     *  "written" for a Send whose write receipt is still to be posted once the attempt is free
     *  again, and "taken" for the rest, posting first the taken status a host's take still owes
     *  (`postTakenStatus`). Undefined where none stands. */
    const settleSavedByRecords = async (
      records: RecordTurnState,
    ): Promise<"written" | "taken" | undefined> => {
      const decision = decisionOf(records, key)
      const { frame } = decision
      if (frame !== "take" && frame !== "taken") return undefined
      await savePromptTaken(records, key)
      if (decision.pass === "taken-status") {
        await postTakenStatus(records, delivery, decision.taken)
      }
      startHandoff()
      return frame === "take" ? "written" : "taken"
    }
    /** Read inside an action on the attempt (`actOnAttempt`): what a frame of the attempt does
     *  (`frameOf`), which the answer from Dispatch this frame acts on may predate: a native write
     *  to settle, whether Dispatch holds its write receipt or not, or this session's hold of the
     *  Send an earlier frame of the attempt handed it, the row it still waits for (`expectRow`).
     *  Where one stands, it starts the handoff, with no second write, and answers "written" for a
     *  Send whose write receipt is still to be posted once the attempt is free again, and "taken"
     *  for the rest. Undefined where none stands. */
    const settleSavedByReceipts = (): "written" | "taken" | undefined => {
      const frame = frameOf(key, eventFrame(envelope))
      if (frame !== "take" && frame !== "taken") return undefined
      startHandoff()
      return frame === "take" ? "written" : "taken"
    }
    const settleSaved = receiptBridge ? settleSavedByReceipts : () => settleSavedByRecords(state)
    /** Puts the record of the attempt back to reserved, its links dropped, where its write was
     *  refused and wrote nothing (`RecordTurnState.unhand`), so a frame of the attempt hands it over
     *  again. A save that fails is a warning: the frame rejects all the same. */
    const unhand = (records: RecordTurnState): Promise<void> =>
      records.unhand(key).catch((error: unknown) => {
        warn(`could not save attempt ${key} back to reserved: ${messageFor(error)}`)
      })
    /** Keeps the record of this Send handed where its write ended with an answer after which
     *  something of it may have been written (`nothingWritten`), so no frame hands it over again
     *  and its cannot-tell stands: a Stop that covered it leaves it unknown, whose cannot-tell
     *  reply waits for its bound, and any other is saved as one a write may have written
     *  (`RecordTurnState.writeFailed`), this one's or an earlier offer's. */
    const keepHanded = async (records: RecordTurnState): Promise<void> => {
      if (records.coveredByStop(key)) {
        await records.coverUnanswered(key).catch((saveError: unknown) => {
          warn(`could not save attempt ${key} unknown after a Stop: ${messageFor(saveError)}`)
        })
        return
      }
      await records.writeFailed(key).catch((saveError: unknown) => {
        warn(
          `could not save that a write may have written attempt ${key}: ${messageFor(saveError)}`,
        )
      })
    }
    /** Posts the reply `post` makes of this attempt's refusal, saved owed before it
     *  (`RecordTurnState.oweRefusal`), and records it posted once in this process
     *  (`replyRecorded`), as one action on the attempt: a frame or a pass that comes back posts the
     *  owed reply where this post did not land, and never writes the Send. A Stop answers an attempt
     *  it withdrew (`answeredByStop`), so its refusal posts nothing. */
    const postRefusal = (records: RecordTurnState, post: () => Promise<unknown>): Promise<void> =>
      actOnAttempt(key, async () => {
        if (answeredByStop(key)) return
        await replyRecorded(
          key,
          delivery.id,
          async () => {
            await post()
            return "posted"
          },
          () => recordAnswerPosted(records, key, { state: "refused" }),
        )
      })
    /** Whether a Stop that took covers this Send (`coveredByStop`) once a refusal of its write,
     *  which wrote nothing of this offer, has waited for every Stop in flight (`stopsSettled`). The
     *  write still holds the Send while it waits, so a Stop that takes covers it and its answer
     *  names nothing of it; the Stop's answer never waits for the refusal. Where no earlier offer
     *  may have written either (`nothing`), the handoff record's clear at Dispatch is the first
     *  call (`clearHandoff`), and the refusal is saved next (`RecordTurnState.writeRefused`),
     *  holding the clear owed where it did not land, so a restart in the wait still settles the
     *  Send failed once beside the Stop's saved cover. */
    const refusalCovered = async (
      records: RecordTurnState,
      nothing: boolean,
      drop?: InboxDrop,
    ): Promise<boolean> => {
      if (nothing) {
        await clearHandoff(records, key)
        await records.writeRefused(key, drop).catch((saveError: unknown) => {
          warn(`could not save attempt ${key} refused: ${messageFor(saveError)}`)
        })
      }
      await options.stopsSettled?.()
      return records.coveredByStop(key)
    }
    /** Settles once, failed, a Send a Stop that took covered whose write was refused having
     *  written nothing (`nothingWritten`): with the reply that says the session never took it, or
     *  with a lasting drop's given-up reply where the refusal names one the bridge classified,
     *  since the text follows what the refusal proves. */
    const settleCovered = async (records: RecordTurnState, drop?: InboxDrop): Promise<void> => {
      if (drop === undefined) await records.oweRefusal(key)
      else await records.oweGivenUpReply(key, drop)
      records.uncover(key)
      if (drop === undefined) {
        await postRefusal(records, () => postErrorReply(delivery, NATIVE_WRITE_REFUSED_REPLY))
        return
      }
      await actOnAttempt(key, async () => {
        if (!answeredByStop(key)) await postGivenUpReply(records, delivery, drop)
      })
    }
    // A saved outcome settles the frame before the picture load, whose pictures it would hand
    // nobody. A Stop's withdrawal settles nothing here: the bridge queue's guard (`guardWrite`),
    // or else the write's own read (`begin`), answers it.
    const early = await actOnAttempt(key, () =>
      state.withdrawal(key) === undefined ? settleSaved() : undefined,
    )
    if (early === "written") await savedWritten()
    if (early !== undefined) return "taken"
    const pictures = await withDeliveredPictures(
      turn.body,
      pictureAddresses(turn.body),
      () => options.dispatch(PICTURES_TIMEOUT_MS),
      false,
      shownPictures,
    )
    const blocks = claudeContentBlocks(pictures.content)
    /** Starts the write as one action on the attempt (`actOnAttempt`), which first reads this
     *  session's record of a Stop's withdrawal (`state.withdrawal`), which keeps the Send
     *  unwritten, then the attempt's record and this session's hold of it as they stand once the
     *  pictures loaded (`settleSaved`, `decisionOf`). The mod writes one Envoy event id once, so
     *  only these reads keep a frame under another event id from writing the Send again. A Send
     *  the record gives any answer but a hand-over meanwhile, as one whose write turned unknown by
     *  a row or answer under its message's id alone or by a guarded bridge's hold of its line, is
     *  not written: the frame returns to the listener. Before a hand-over, and wherever its handoff
     *  record is owed (`UserTurnState.handoffOwed`), Dispatch records the handoff first
     *  (`owedHandoffRecord`), after any clear this session still owes of an earlier offer's record
     *  (`clearHandoff`), so a record that cannot be made leaves the record reserved with nothing
     *  written. A record that waits holds the frame in place, so no later frame overtakes it: the
     *  wait runs outside the action, and each try reads the withdrawal and the record again. A
     *  record Dispatch refused for good retires the reservation, owing no reply, and nothing is
     *  handed over. The record is saved `handed` before the Send is (`RecordTurnState.handOver`),
     *  and a save that fails rejects with nothing handed over.
     *  A Stop may withdraw the Send while that save runs, since nothing holds it yet: the
     *  withdrawal, read again once the save is done, then stands, and nothing is handed over.
     *  The write's answer is awaited once the attempt is free again, since the session takes the
     *  message in its own time and nothing may wait on the attempt for that. */
    const beginByRecords = async <T>(
      records: RecordTurnState,
      start: (expected: AwaitedRow) => Promise<T>,
    ): Promise<
      { readonly expected: AwaitedRow; readonly writing: Promise<T> } | PersonWriteOutcome
    > => {
      const record = owedHandoffRecord(
        { messageId: delivery.id, attempt: delivery.attempt },
        key,
        () => state.handoffOwed(key),
      )
      for (;;) {
        const started = await actOnAttempt(key, async () => {
          const withdrawal = state.withdrawal(key)
          if (withdrawal !== undefined) return withdrawnOutcome(withdrawal)
          const saved = await settleSavedByRecords(records)
          if (saved !== undefined) return saved
          // A card this session keeps is an attempt Dispatch accepted with no write receipt, which
          // its frame hands over as it accepted it.
          const frame = decisionOf(records, key, undefined, eventFrame(envelope)).frame
          if (frame !== "hand-over" && frame !== "card") {
            throw new UserTurnAcceptanceUnresolvedError(delivery, nativeUnknownReason(state, key))
          }
          // A card makes no record unless its accept owes one: Dispatch shows it as a card.
          if (frame === "hand-over" || state.handoffOwed(key)) {
            if (records.owedHandoffClears().includes(key) && !(await clearHandoff(records, key))) {
              throw new Error(
                `the handoff record of attempt ${delivery.attempt} of message ${delivery.id} still owes Dispatch its clear, so no new record is made`,
              )
            }
            const recorded = await record.step()
            if (recorded === "held") return RECORD_HELD
            if (recorded === "refused") {
              await state.retireReservation(key)
              return "refused" as const
            }
          }
          // Where only its words tie a row to the Send, the handed record keeps their digest, so a
          // restart still counts the Send among the Sends of those words in flight (`lateAnswered`).
          await records.handOver(
            key,
            waitSince,
            inboxRows === undefined || paneWordsTake ? wordsKey(turn.body) : undefined,
            envelope?.event_id,
          )
          const withdrawnMeanwhile = state.withdrawal(key)
          if (withdrawnMeanwhile !== undefined) return withdrawnOutcome(withdrawnMeanwhile)
          // A Stop that named nothing of the Send while that save ran left it unknown.
          const handed = records.record(key)
          if (handed !== undefined && handed.state !== "handed") {
            throw new UserTurnAcceptanceUnresolvedError(delivery, nativeUnknownReason(state, key))
          }
          startHandoff()
          // Set the match before handing the message over: its transcript event may arrive before
          // the delivery answers. A Stop can still withdraw it before this callback runs. In a
          // pane, the bridge writes it under the line's own row id, the one the inbox notifier
          // writes the line under (`inboxLineUUID`).
          const expected = expectRow(
            turn.body,
            turn.messageId,
            key,
            inboxRows === undefined
              ? undefined
              : inboxLineUUID({ messageId: delivery.id, attempt: delivery.attempt }, inboxRows),
            bridgeWritten,
            waitSince,
          )
          const writing = start(expected)
          void writing.catch(() => undefined)
          return { expected, writing }
        })
        if (started === RECORD_HELD) {
          await record.pause()
          continue
        }
        if (started !== "written") return started
        await savedWritten()
        return "taken"
      }
    }
    /** Starts the write as one action on the attempt (`actOnAttempt`), which first reads this
     *  session's record of a Stop's withdrawal (`state.withdrawal`), which keeps the Send
     *  unwritten, then what a frame of the attempt does as it stands once the pictures loaded
     *  (`settleSaved`, `frameOf`). The mod writes one Envoy event id once, so only these reads keep
     *  a frame under another event id from writing the Send again. A Send whose write turned
     *  unknown meanwhile, by a row or answer under its message's id alone, or by a guarded bridge's
     *  hold of its line, is not written, also while this process holds it: the frame returns to
     *  the listener. The write's answer is awaited once the attempt is free again, since the
     *  session takes the message in its own time and nothing may wait on the attempt for that. */
    const beginByReceipts = async <T>(
      start: (expected: AwaitedRow) => Promise<T>,
    ): Promise<
      { readonly expected: AwaitedRow; readonly writing: Promise<T> } | PersonWriteOutcome
    > => {
      const started = await actOnAttempt(key, async () => {
        const withdrawal = state.withdrawal(key)
        if (withdrawal !== undefined) return withdrawnOutcome(withdrawal)
        const saved = settleSavedByReceipts()
        if (saved !== undefined) return saved
        if (frameOf(key, eventFrame(envelope)) !== "hand-over") {
          throw new UserTurnAcceptanceUnresolvedError(delivery, nativeUnknownReason(state, key))
        }
        // A restarted process bounds the Send's cannot-tell reply by this start
        // (`ReceiptTurnState.handedSince`), so it is on disk before the line can reach the bridge.
        await state.handOver(key, waitSince)
        const withdrawnMeanwhile = state.withdrawal(key)
        if (withdrawnMeanwhile !== undefined) return withdrawnOutcome(withdrawnMeanwhile)
        startHandoff()
        // Set the match before handing the message over: its transcript event may arrive before
        // the delivery answers. A Stop can still withdraw it before this callback runs. In a
        // pane, the bridge writes it under the line's own row id, the one the inbox notifier
        // writes the line under (`inboxLineUUID`).
        const expected = expectRow(
          turn.body,
          turn.messageId,
          key,
          inboxRows === undefined
            ? undefined
            : inboxLineUUID({ messageId: delivery.id, attempt: delivery.attempt }, inboxRows),
          bridgeWritten,
          waitSince,
        )
        const writing = start(expected)
        void writing.catch(() => undefined)
        return { expected, writing }
      })
      if (started !== "written") return started
      await savedWritten()
      return "taken"
    }
    const begin = <T>(start: (expected: AwaitedRow) => Promise<T>) =>
      receiptBridge
        ? beginByReceipts(start)
        : beginByRecords(state, (expected) => {
            const writing = start(expected)
            if (confirm === undefined) return writing
            const answering = () =>
              actOnAttempt(key, () => answerByRecord(delivery, "pass", { confirmWrite: confirm }))
            frameAnswers.set(key, answering)
            const end = (): void => {
              if (frameAnswers.get(key) === answering) frameAnswers.delete(key)
            }
            void writing.then(end, end)
            return writing
          })
    const write = async (): Promise<PersonWriteOutcome> => {
      const { inbox } = options
      if (inbox === undefined) {
        // A terminal session has no bridge that takes receipts (`createUserTurnRouter`'s check).
        if (state.kind !== "record") throw new Error("a terminal session keeps records")
        let recovered = false
        /** The reason of a prompt the session dropped having written nothing. */
        let dropped = undefined as string | undefined
        /** A drop after which something of the Send may have been written. */
        let keptDrop = undefined as { readonly error: unknown } | undefined
        const started = await begin((expected) => {
          writingSends.add(expected)
          return session.deliver({
            content: blocks,
            ...(envelope?.event_id === undefined ? {} : { eventId: envelope.event_id }),
            messageId: turn.messageId,
            text: turn.body,
            recorded: (modRecord) => state.modRecorded(key, modRecord),
            recordRecovered: async (uuid) => {
              forgetRow(expected)
              recovered = true
              const landed = state.delivered(uuid, turn.messageId, "identity", key)
              // The record and the take after it are one write the router keeps (`idle`).
              void writes.track(
                landed.then(
                  () =>
                    syncedWrite({
                      taken: { sessionId: acceptingSessionId, messageId: turn.messageId },
                      key,
                    }),
                  () => undefined,
                ),
              )
              await landed
            },
            failed: (error) => {
              const wrote = modWriteClass(error)
              if (!nothingWritten(state.record(key), wrote)) {
                forgetRow(expected)
                keptDrop = { error }
                return
              }
              dropped = messageFor(error)
            },
          })
        })
        if (typeof started !== "object" || !("writing" in started)) return started
        let row: string | undefined
        try {
          row = await started.writing
        } catch (error) {
          // A mod that answered late may have written the row, so the Send stays handed, saved as
          // one whose write ended unanswered (`RecordTurnState.writeUnanswered`), and no Stop
          // withdraws it by this session's own record. One a Stop covered while it wrote is
          // left unknown, and stays awaiting a row of its words as a prompt the mod took does, so a
          // row of them held while it wrote can still go to it; any other stays among the Sends of
          // its words in flight, late, before its write's end decides the rows held for them, and
          // one a later Stop leaves unknown awaits a row of them from then (`coverHanded`).
          const late = error instanceof ModRequestUnansweredError
          if (late && state.coveredByStop(key)) {
            const marking = state.coverUnanswered(key).catch((saveError: unknown) => {
              warn(`could not save attempt ${key} unknown after a Stop: ${messageFor(saveError)}`)
            })
            endWrite(started.expected)
            await marking
            throw error
          }
          if (late) {
            forgetRow(started.expected)
            rememberBoundedEntry(lateAnswered, key, started.expected, AWAITED_ROWS_MAX)
            endWrite(started.expected)
            await state.writeUnanswered(key).catch((saveError: unknown) => {
              warn(`could not save attempt ${key} unanswered: ${messageFor(saveError)}`)
            })
            throw error
          }
          const wrote = modWriteClass(error)
          const nothing = nothingWritten(state.record(key), wrote)
          const covered = wrote === "nothing" && (await refusalCovered(state, nothing))
          forgetRow(started.expected)
          endWrite(started.expected)
          if (!nothing) {
            await keepHanded(state)
            throw error
          }
          if (covered) {
            await settleCovered(state)
            return "refused"
          }
          state.uncover(key)
          if (!(error instanceof ComposerSendRefused)) {
            await unhand(state)
            throw error
          }
          await state.oweRefusal(key)
          const message = error.message
          await postRefusal(state, () => postErrorReply(delivery, message))
          return "refused"
        }
        if (keptDrop !== undefined) {
          endWrite(started.expected)
          await keepHanded(state)
          throw keptDrop.error
        }
        if (dropped !== undefined) {
          const covered = await refusalCovered(state, true)
          forgetRow(started.expected)
          if (covered) {
            endWrite(started.expected)
            await settleCovered(state)
            return "refused"
          }
        }
        state.uncover(key)
        lateAnswered.delete(key)
        // The mod named the Send's row, so the Send waits for no row of its words any more.
        if (row !== undefined) {
          forgetRow(started.expected)
          record(row, turn.messageId, "identity", key)
        }
        // A Send the mod took as a prompt names no row: its mark is saved before the frame is
        // acknowledged (`RecordTurnState.promptTaken`), so that a restart before its row comes
        // answers it cannot-tell and hands nothing over. A save that fails rejects the frame,
        // which comes back to this process's take of the Send and saves the mark again. A prompt
        // the session dropped wrote nothing: its refusal is saved owed before its reply posts.
        const reason = dropped
        const prompted =
          row !== undefined || recovered
            ? undefined
            : reason !== undefined
              ? state.oweRefusal(key).then(() => {
                  const body = typedInputReply(turn.body, { error: reason })
                  if (body === undefined) return
                  void writes.track(
                    postRefusal(state, () => postHeld(delivery, { body })).catch(
                      (error: unknown) => {
                        warn(replyWarning(delivery.id, error))
                      },
                    ),
                  )
                })
              : state.promptTaken(key)
        // The answer ends the write: the row it named is the Send's, and a Send the mod took as a
        // prompt, which names no row, takes a row of its words from now on, and a row held for
        // those words can go to it.
        endWrite(started.expected, row)
        // A recovered composer prompt is a native row too, recorded by its own uuid.
        if (row !== undefined || recovered) await written?.()
        await prompted
      } else {
        const started = await begin((expected) => {
          if (paneWordsTake) writingSends.add(expected)
          return inbox.notification({
            content: turn.body,
            eventId: turn.messageId,
            messageId: turn.messageId,
            nativeAttempt: { messageId: delivery.id, attempt: delivery.attempt },
            ...(envelope?.issued_at === undefined
              ? {}
              : { publishedAt: inboundTimestamp(envelope.issued_at) }),
            ...(blocks.length > 1 ? { blocks } : {}),
            ...(waitStart === undefined ? {} : { waitStart }),
          })
        })
        if (typeof started !== "object" || !("writing" in started)) return started
        let outcome: ChannelNotificationOutcome
        try {
          outcome = await started.writing
        } catch (error) {
          // The bridge took the line, so Claude Code has the Send: its take stands, the write
          // still holds it so no Stop withdraws it, and until the bridge's settled line saves its
          // row the Send shows taken with its row unsaved, whose written receipt then replaces it.
          if (error instanceof InboxRowUnsavedError && state.kind === "receipt") {
            warn(messageFor(error))
            state.uncover(key)
            takeByAnswer()
            await bridgeTake(state, key, bridgeWritten)
            void syncedWrite({
              report: { reason: "row_unsaved" },
              delivery,
              actor: acceptingSessionId,
            }).catch((reportError: unknown) => warn(replyWarning(delivery.id, reportError)))
            for (const address of pictures.shown) shownPictures.add(address)
            return "taken"
          }
          // The bridge gave no native-write proof: it held the Send back for an earlier release's
          // row or line of its message, refused it unwritten at the pre-snapshot bound, or wrote
          // it without a confirming transcript read. No frame of the attempt hands it over again,
          // and recovery answers it (`UserTurnState.legacyConflict`). A connection that ended
          // before the bridge answered left the line with the bridge, which may still hand it to
          // Claude Code, and a released bridge's not-taken answer leaves its line so too: it
          // follows a write whose step ended before Claude Code echoed the line, which may still
          // have run. Otherwise the inbox did not take the Send, so no row of it is held: a frame
          // of the attempt sent again hands it over again.
          if (error instanceof InboxLegacyConflictError) {
            // Beside a bridge that takes receipts this process syncs no row, so a Send's own row
            // it recorded is no durable write, and the bridge's transcript_unread leaves it
            // unknown too; its later settled line then posts the write receipt (`LateWatch`).
            const row =
              receiptBridge && error.code === "transcript_unread" && state.nativeWritten(key)
            if (row) {
              void state.rowUnsyncedAtBridge(key).catch((saveError: unknown) => {
                warn(`could not save attempt ${key} unknown: ${messageFor(saveError)}`)
              })
            }
            state.legacyConflict(key)
            if (
              receiptBridge &&
              (error.code === "transcript_unread" || error.code === "legacy_unknown")
            ) {
              rememberBounded(cannotTell, key, ANSWERED_DELIVERIES_MAX)
            }
            if (receiptBridge && error.code === "transcript_unread" && error.taken !== undefined) {
              takenReports.set(key, error.taken)
            }
            const uuid = started.expected.uuid
            if (
              error.code === "transcript_unread" &&
              receiptBridge &&
              inboxRows === "attempt" &&
              uuid !== undefined &&
              confirm !== undefined &&
              !state.nativeWritten(key)
            ) {
              lateWrites.set(uuid, {
                key,
                messageId: turn.messageId,
                confirm,
                restored: false,
                actor: acceptingSessionId,
                row,
                take: false,
              })
              saveLateWrites()
            }
          }
          const unanswered =
            error instanceof InboxUnansweredError ||
            (paneWordsTake && error instanceof InboxNotTakenError)
          // A bridge's refusal wrote nothing of this offer, but an earlier one may have.
          const drop = error instanceof InboxDropError ? error.drop : undefined
          let refused = false
          let nothing = false
          let covered = false
          if (
            state.kind === "record" &&
            !unanswered &&
            !(error instanceof InboxLegacyConflictError)
          ) {
            refused = true
            nothing = nothingWritten(state.record(key), "nothing")
            covered = await refusalCovered(state, nothing, drop)
          }
          forgetRow(started.expected)
          // Where only its words tie a row to the Send, any row of those words may be its while the
          // bridge may still write it: it stays among the Sends of those words in flight, late,
          // before its write's end decides the rows held for them.
          if (paneWordsTake && unanswered && !state.coveredByStop(key)) {
            rememberBoundedEntry(lateAnswered, key, started.expected, AWAITED_ROWS_MAX)
          }
          endWrite(started.expected)
          if (unanswered) {
            // No Stop may withdraw the Send by this session's own record: a record stays handed,
            // saved as one whose write ended unanswered, and beside a bridge that takes receipts
            // the state notes the line as written. One a Stop covered while its line waited is
            // left unknown, resting on its line's own row where the bridge writes it under the
            // attempt's id.
            if (state.coveredByStop(key)) {
              await state
                .coverUnanswered(key, inboxRows === "attempt" ? started.expected.uuid : undefined)
                .catch((saveError: unknown) => {
                  warn(
                    `could not save attempt ${key} unknown after a Stop: ${messageFor(saveError)}`,
                  )
                })
            } else if (state.kind === "receipt") state.lineUnanswered(key, waitSince)
            else {
              await state.writeUnanswered(key).catch((saveError: unknown) => {
                warn(`could not save attempt ${key} unanswered: ${messageFor(saveError)}`)
              })
            }
          } else if (state.kind === "record" && refused && !nothing) {
            await keepHanded(state)
          } else if (state.kind === "record" && covered) {
            await settleCovered(state, drop)
            return "refused"
          } else {
            state.uncover(key)
            // Only a record was saved handed before the line went out (`beginByRecords`).
            if (!receiptBridge && !(error instanceof InboxLegacyConflictError)) await unhand(state)
          }
          throw error
        }
        if (typeof outcome === "object" && outcome.outcome === "held") {
          const decided = outcome.decided.then(
            async () => {
              state.uncover(key)
              takeByAnswer()
              for (const address of pictures.shown) shownPictures.add(address)
              // Only the bridge's settled line ends a person's Send's hold taken, and the bridge
              // sends it only once a read of the transcript found the Send's row and an fsync
              // covered it: that line is the native write, whether or not the mod reports the
              // row. A row event before or after it posts no second receipt
              // (`UserTurnState.settleNativeWrite`).
              if (receiptBridge) await state.confirmTake(key)
              await bridgeWritten?.()
              return "taken" as const
            },
            (error: unknown) => {
              state.uncover(key)
              // The bridge's transcript_unread line ended the hold: as that answer of the line
              // does, it leaves the Send unknown before any frame of it can come back.
              if (error instanceof InboxLegacyConflictError) {
                state.legacyConflict(key)
                if (receiptBridge) rememberBounded(cannotTell, key, ANSWERED_DELIVERIES_MAX)
              }
              forgetRow(started.expected)
              throw error
            },
          )
          return { ...outcome, decided }
        }
        state.uncover(key)
        if (outcome !== "taken") {
          forgetRow(started.expected)
          endWrite(started.expected)
          return outcome
        }
        takeByAnswer()
        // A taken answer records the take alone: the write receipt posts beside the Send's own
        // row, or at the settled line the bridge sends of the take, which the inbox watches for.
        // Where only its words tie a row to the Send (`paneWordsTake`), the answer ends the write
        // as the mod's answer "prompt" does: the Send takes a row of its words held for it or
        // still to come, and the row it takes is what the sync of its write waits for. While it
        // waits it shows the taken status, saved with its record before the frame's
        // acknowledgement so that a restart shows it so too.
        if (receiptBridge) await bridgeTake(state, key, bridgeWritten)
        else {
          const records = paneWordsTake && state.kind === "record" ? state : undefined
          const taking = records?.takenByHost(key, { reason: "row_unsaved" })
          endWrite(started.expected)
          if (records !== undefined) {
            await taking
            void writes.track(
              actOnAttempt(key, async () => {
                const decision = decisionOf(records, key)
                if (decision.pass === "taken-status") {
                  await postTakenStatus(records, delivery, decision.taken)
                }
              }).catch((error: unknown) => warn(replyWarning(delivery.id, error))),
            )
          }
          await bridgeWritten?.()
        }
      }
      for (const address of pictures.shown) shownPictures.add(address)
      return "taken"
    }
    return guardWrite === undefined ? write() : guardWrite(write)
  }

  /** Whether a Stop withdrew the attempt `key` names, which that Stop answers: this session posts
   *  it no answer, a first one or a follow-up, and `log` says so. It reads this session's record of
   *  the withdrawal (`UserTurnState.withdrawal`). Dispatch stores no reply on an attempt a Stop
   *  withdrew, and moves a follow-up body that names a withdrawn attempt 1 to this session's later
   *  attempt of the message, where it would answer a Send the session may run. */
  const answeredByStop = (key: string): boolean => {
    if (state.withdrawal(key) === undefined) return false
    options.log?.(`a Stop withdrew attempt ${key}, so this session posts no answer to it`)
    return true
  }

  /**
   * Posts one answer to a delivery, and asks Dispatch to post it when this session has answered
   * that delivery before. Dispatch settles a delivery attempt with the first reply it takes and
   * answers a later POST to the same attempt by handing the stored reply back, posting nothing
   * unless the request asks for a follow-up (`replyAfterAnswer`,
   * `packages/envoy/internal/dispatch/api/message_delivery.go`) - so without the ask the output
   * a waiting reply promised never reaches the person. Each answer is one action on the attempt
   * (`actOnAttempt`), and the ask is decided inside it (`postHeld`), so a waiting reply and the
   * output racing it cannot both be the first.
   *
   * The same action first asks whether a Stop answers the attempt (`answeredByStop`), and posts
   * nothing where one does. The Stop's own error reply on a withdrawn attempt
   * (`STOP_WITHDREW_SEND`) goes through `postHeld` itself (`withdrawals`).
   * An answer posted whose record then cannot be saved rejects with `ReplyNotRecordedError`,
   * which says it was posted. `recordTake`, which a command's final reply gives (`answer`),
   * records the take of its message once the answer posted or landed (`postHeld`), so an attempt
   * a Stop withdrew, which gets no answer here, records none.
   */
  const post = (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
    recordTake?: () => void,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    return actOnAttempt(key, async () => {
      if (answeredByStop(key)) return
      await postHeld(delivery, result, acceptingSessionId, recordTake)
      // Dispatch has the attempt's outcome before this owned action lets a Stop or recovery
      // read it.
      try {
        await recordReply(key)
      } catch (error) {
        throw new ReplyNotRecordedError(delivery.id, error)
      }
    })
  }

  /** Posts one answer on the attempt `target` names as an action on it that the caller holds
   *  (`post`), and saves no record of it (`recordReply`). `recordTake` records the take of its
   *  message as `postThenRecordTake` does: once the answer posted, or landed on Dispatch with no
   *  copy of its answer (`DispatchWriteLandedError`). A post that fails rejects with its own
   *  error. It answers what Dispatch's answer carries, undefined where it gave none to read. */
  const postHeld = async (
    target: DeliveryReplyTarget,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
    recordTake?: () => void,
  ): Promise<DeliveryReplyAnswer | undefined> => {
    const key = handledAttemptKey(target.id, target.attempt)
    const followUp = answered.has(key)
    if (!followUp) {
      // A reply Dispatch refused leaves the attempt unsettled, and a follow-up on an unsettled
      // attempt is inserted as the first reply anyway, so the record is kept either way.
      rememberBounded(answered, key, ANSWERED_DELIVERIES_MAX)
    }
    const posting = async (): Promise<DeliveryReplyAnswer | undefined> => {
      const answer = await reply(target, { ...result, followUp }, acceptingSessionId)
      return typeof answer === "object" ? answer : undefined
    }
    if (recordTake === undefined) return posted(target, posting())
    await posted(target, postThenRecordTake(posting, recordTake))
    return undefined
  }

  /** Saves that Dispatch holds the outcome of the attempt `key` names, which an answer posted on
   *  it gave: its command answered, or else its receipt confirmed. */
  const recordReply = (key: string): Promise<void> =>
    state.command(key) === "started" ? state.confirmCommand(key) : state.confirmReceipt(key)

  /** Saves the cannot-tell reply posted on the attempt `key` names, as `recordReply` does. Beside
   *  a bridge that takes receipts and writes each line under its attempt's own id, the reply of a
   *  Send a Stop left unknown stays one the Send's own row can supersede
   *  (`ReceiptTurnState.confirmCannotTell`), as it stays where records are kept: that row, or the
   *  bridge's settled line of the Send's line, shows the Send written (`supersedeByOwnRow`). Not
   *  so the reply of a Send the bridge answered `transcript_unread` or a watch follows, whose row
   *  the bridge said no sync covered, so only its settled line proves the write (`LateWatch`),
   *  nor one whose row a failed fsync may have dropped. */
  const recordCannotTell = (key: string): Promise<void> =>
    state.kind === "receipt" &&
    inboxRows === "attempt" &&
    state.command(key) === undefined &&
    state.leftUnknownByStop(key) &&
    !cannotTell.has(key) &&
    !state.rowUnsynced(key) &&
    ![...lateWrites.values()].some((late) => late.key === key)
      ? state.confirmCannotTell(key)
      : recordReply(key)

  /** Saves, in a session that keeps records, the error reply `posted` posted on the attempt `key`
   *  names: its command answered where it started, and otherwise that answer from the record
   *  standing then (`RecordTurnState.answerPosted`). A posted cannot-tell answer that rests on its
   *  own row then, as one does that a row of its own landing during the post moved there, starts
   *  the sync that supersedes it (`supersedeCannotTell`). */
  const recordAnswerPosted = async (
    records: RecordTurnState,
    key: string,
    posted: PostedAnswer,
  ): Promise<void> => {
    if (records.command(key) === "started") return records.confirmCommand(key)
    await records.answerPosted(key, posted)
    void supersedeCannotTell(records, key)
  }

  /** The syncs superseding a posted cannot-tell answer that run (`supersedeCannotTell`), by
   *  attempt key. */
  const superseding = new Map<string, Promise<void>>()
  /** The attempts whose last sync superseding a posted cannot-tell answer found their own row
   *  missing from the transcript (`TranscriptRowMissingError`). A recovery pass syncs none of them
   *  again, since each sync would wait out `ROW_SYNC_WAIT_MS` again for a row nothing has written
   *  yet: the row's own append starts the sync again (`observe`), and a pass that finds the row with
   *  one read and no wait lifts the mark (`readLandedRows`). This set holds that rule, not
   *  `RecordTurnState.supersedable`. */
  const rowMissing = new Set<string>()

  /** Reads Claude Code's transcript once, with no wait, for the rows no live event may report to
   *  the record resting on them. An attempt in `rowMissing` whose row the read finds leaves it, so
   *  the pass's sync supersedes its answer: a Send taken into a running turn lands as a fold whose
   *  append carries the fold's own id and names the Send's row only by `source_uuid`, a row that
   *  merged earlier frames names them only by `mergedSendUuids`, and the mod reports a terminal
   *  Send's row before it answers the write, while the record is no cannot-tell yet, so `observe`
   *  matches none of them. A Send saved written while its receipt waited for the bridge's take that
   *  no read has counted is counted where the read finds its row
   *  (`RecordTurnState.readTakesPending`), as in a terminal session, whose restore reads no
   *  transcript. A read that fails is a warning, and the next pass reads again, so a transcript
   *  that cannot be read warns at each pass while a row waits on it. */
  const readLandedRows = async (records: RecordTurnState): Promise<void> => {
    try {
      // The walk's settle can wait on Dispatch, and a process that ends there would lose a take
      // this read kept for a withdrawn record, which no read after a restart counts again; a read
      // that rejects after it counted one has kept that take too. The drain is inline, not
      // `syncedWrite`: that call's extra turn would move the startup recovery pass behind the
      // first frame's accept, so its walk would ask Dispatch about that frame's reservation too.
      try {
        await records.readTakesPending()
      } finally {
        takeWrittenEvidence()
      }
      for (const key of records.supersedable()) {
        if (rowMissing.has(key) && (await records.rowLanded(key))) rowMissing.delete(key)
      }
    } catch (error) {
      warn(
        `could not read this session's transcript for the rows recovery waits on: ${messageFor(error)}`,
      )
    }
  }

  /** Starts, as an action on the attempt `key` names, after any its caller holds, the sync that
   *  supersedes its posted cannot-tell answer resting on its own row (`supersedesCannotTell`): one
   *  that finds the row durable moves the record to written, which proves Claude Code has the
   *  Send, records the take of its message (`syncedWrite`), and the next frame or pass posts its
   *  receipt once. A sync that finds the row missing leaves the answer as it was until a read or
   *  the row's append finds that row (`rowMissing`); one that rejects otherwise, or that the end of
   *  the process cut off, leaves it as it was too, and each recovery pass starts it again
   *  (`RecordTurnState.supersedable`). One that runs already answers a second call. */
  const supersedeCannotTell = (records: RecordTurnState, key: string): Promise<void> => {
    const running = superseding.get(key)
    if (running !== undefined) return running
    const supersedes = (): boolean => {
      const record = records.record(key)
      return record?.row !== undefined && supersedesCannotTell(record, record.row)
    }
    if (!supersedes()) return Promise.resolve()
    const sync = writes.track(
      actOnAttempt(key, async () => {
        if (!supersedes()) return
        rowMissing.delete(key)
        await syncedWrite(records.recordNativeWrite(key))
      })
        .catch((error: unknown) => {
          if (error instanceof TranscriptRowMissingError) {
            rememberBounded(rowMissing, key, HANDLED_ATTEMPTS_MAX)
          }
          warn(`could not record the write of attempt ${key}: ${messageFor(error)}`)
        })
        .finally(() => superseding.delete(key)),
    )
    superseding.set(key, sync)
    return sync
  }

  /** Supersedes, beside a bridge that takes receipts, the posted cannot-tell reply of the attempt
   *  `key` names with its own row, which a live event or a read found
   *  (`ReceiptTurnState.cannotTellRow`, `supersedable`): the row is the Send's message, with its
   *  take, and its write is recorded. This process syncs no row there, so the write receipt waits
   *  for the bridge's durable take, which the line marked `row_seen` asks for (`handSeenAgain`),
   *  and posts once. */
  const supersedeByOwnRow = (receipts: ReceiptTurnState, key: string): void => {
    const attempt = parseAttemptKey(key)
    if (attempt === undefined || inboxRows === undefined) return
    record(
      receipts.rowUuid(key) ?? inboxLineUUID(attempt, inboxRows),
      attempt.messageId,
      "identity",
      key,
    )
    const confirm = (): Promise<void> =>
      confirmWrite(
        () => options.dispatch(ACCEPT_TIMEOUT_MS),
        options.sessionId(),
        attempt.messageId,
        attempt.attempt,
      )
    void nativeWrite(key, confirm)
      .then(() => handSeenAgain(key, confirm))
      .catch((error: unknown) =>
        warn(`could not record the write of attempt ${key} on its own row: ${messageFor(error)}`),
      )
  }

  /** Reads Claude Code's transcript once, with no wait and no fsync, for the own row of each
   *  posted cannot-tell reply its own row can supersede beside a bridge that takes receipts
   *  (`ReceiptTurnState.supersedable`), which no live event may report: one written while no
   *  process of this plugin watched, as before a restart, or a fold that names the Send's row
   *  only by `source_uuid`. Each row found supersedes its reply (`supersedeByOwnRow`). A read that
   *  fails is a warning, and the next pass reads again. */
  const supersedeOnReadRows = async (receipts: ReceiptTurnState): Promise<void> => {
    try {
      for (const key of receipts.supersedable()) {
        if (await receipts.rowLanded(key)) supersedeByOwnRow(receipts, key)
      }
    } catch (error) {
      warn(
        `could not read this session's transcript for the rows of its cannot-tell replies: ${messageFor(error)}`,
      )
    }
  }

  /** Saves the Stop's posted error without confirming a native write observed during its post.
   *  That write owes its own receipt, and the error just posted settles its separate Stop duty. */
  const recordStopReply = (key: string): Promise<void> =>
    state.nativeWritten(key) ? state.confirmRefusal(key) : recordReply(key)

  /** Waits for `posting`, a reply to `delivery`: one Dispatch made and gave no copy of its answer
   *  for (`DispatchWriteLandedError`) is posted, and stderr says so (`replyWarning`); any other
   *  failure rejects. */
  const posted = async <T>(
    delivery: Pick<DispatchDelivery, "id">,
    posting: Promise<T>,
  ): Promise<T | undefined> => {
    try {
      return await posting
    } catch (error) {
      if (!(error instanceof DispatchWriteLandedError)) throw error
      warn(replyWarning(delivery.id, error))
      return undefined
    }
  }

  /** The error replies this session posted on an attempt whose record in the turn file did not
   *  then save, by attempt key: the Stop's error reply of a withdrawn Send (`STOP_WITHDREW_SEND`)
   *  and the error reply of a Send whose write cannot be told (`NATIVE_WRITE_UNKNOWN_REPLY`). The
   *  two never share an attempt, since no Stop withdraws a Send whose write cannot be told. A key
   *  stays until its record saves, so a failed save never causes another visible reply. */
  const unrecordedReplies = new Set<string>()

  /**
   * Posts one error reply on the attempt `key` names, then saves its record (`record`), as the
   * attempt's action its caller holds. Where a reply an earlier step posted still waits for its
   * record (`unrecordedReplies`), only the record is saved, so a failed save never causes another
   * visible reply. `post` answers "posted" once it posted the reply; "settled" where Dispatch
   * already holds the attempt's outcome, so it posted nothing and the record is saved all the
   * same; and "stopped" where the step ends with nothing posted or saved. A post that fails
   * rejects with its own error. A record that fails rejects with `ReplyNotRecordedError`, which
   * says the reply was posted, where a reply waits for it, and with its own error where none does.
   */
  const replyRecorded = async (
    key: string,
    messageId: string,
    post: () => Promise<"posted" | "settled" | "stopped">,
    record: () => Promise<void>,
  ): Promise<void> => {
    if (!unrecordedReplies.has(key)) {
      const outcome = await post()
      if (outcome === "stopped") return
      if (outcome === "posted") unrecordedReplies.add(key)
    }
    try {
      await record()
    } catch (error) {
      throw unrecordedReplies.has(key) ? new ReplyNotRecordedError(messageId, error) : error
    }
    unrecordedReplies.delete(key)
  }

  /** Posts the error reply `error` on the attempt `target` names, with its `reason` where it has
   *  one, as the attempt's action its caller holds (`postHeld`). An answer that does not
   *  acknowledge the reason is taken all the same, and stderr says so where it is not of an attempt
   *  settled before the reply (`replyReasonUnacknowledged`, `settledBefore`). */
  const postErrorReply = async (
    target: DeliveryReplyTarget,
    error: string,
    reason?: DeliveryReplyArgs["reason"],
  ): Promise<void> => {
    const answer = await postHeld(target, reason === undefined ? { error } : { error, reason })
    if (
      reason !== undefined &&
      answer !== undefined &&
      answer.reply_reason !== reason &&
      !settledBefore(answer, error)
    ) {
      warn(replyReasonUnacknowledged(handledAttemptKey(target.id, target.attempt), reason))
    }
  }

  /** Posts the error reply `error` on the attempt `target` names, with its `reason` where it has
   *  one (`postErrorReply`), then saves its outcome through `record`, once in this process
   *  (`replyRecorded`), as the attempt's action its caller holds. */
  const errorReplyRecorded = (
    target: DeliveryReplyTarget,
    error: string,
    record: (key: string) => Promise<void>,
    reason?: DeliveryReplyArgs["reason"],
  ): Promise<void> => {
    const key = handledAttemptKey(target.id, target.attempt)
    return replyRecorded(
      key,
      target.id,
      async () => {
        await postErrorReply(target, error, reason)
        return "posted"
      },
      () => record(key),
    )
  }

  /** This session's record of its Stops' withdrawals, as the shared accept step and recovery read
   *  it. A withdrawal whose Stop answer Dispatch never recorded, from a process before this one or
   *  from this one once Dispatch can no longer record it, is answered, where Dispatch answers the
   *  attempt accepted and unsettled or refuses its accept as stale, with the error reply a Stop
   *  posts where no answer of it names the Send, `STOP_WITHDREW_SEND` (`errorReplyRecorded`). */
  const withdrawals: UserTurnWithdrawals = {
    withdrawn: (key) => state.withdrawal(key) !== undefined,
    now: state.now,
    // A written or confirmed row may owe its Stop outcome (`withdrawn_after_write`) apart from
    // the write receipt. The owned thread check below settles it (`refuseWithdrawal`), so this
    // shared adapter hides it.
    stopAnswerDue: (key) =>
      state.nativeWritten(key) || state.receiptConfirmed(key)
        ? undefined
        : state.stopAnswerDue(key),
    answer: (target) => errorReplyRecorded(target, STOP_WITHDREW_SEND, recordStopReply),
    async answered(key) {
      // The post may have observed a native write after the due check. Its queued settlement,
      // not the Stop's outcome, must post and confirm that receipt.
      if (!state.nativeWritten(key)) await state.confirmReceipt(key)
      unrecordedReplies.delete(key)
    },
  }

  /**
   * Refuses the Send of the attempt `key` names, `attempt` of `messageId`, which a Stop withdrew
   * before prepare or after its native write, as a recovery pass's action on the attempt's owner
   * (`recover`). Before prepare, it holds no reservation or accept to recover: it is refused once
   * its answer is owed, and never given a reservation or an accept. A terminal row whose write
   * is recorded or confirmed owes its answer apart from that receipt
   * (`UserTurnState.stopAnswerDue`).
   * Until the refusal is confirmed, the saved withdrawal keeps both frames and later passes from
   * handing the Send over. The answer is owed once Dispatch can no longer record the Stop's answer
   * (`stopAnswerDue`), and the error reply posts only where Dispatch holds no outcome of the
   * attempt: a read of the message, inside the step, that shows it withdrawn or settled settles
   * the refusal with no post, and a read that fails leaves the withdrawal for a later pass
   * (`threadAttempt`, `deliverySettled`). A failure is a warning, and the next pass tries again.
   */
  const refuseWithdrawal = async (
    key: string,
    { messageId, attempt }: { readonly messageId: string; readonly attempt: number },
    actorId: string,
  ): Promise<void> => {
    if (
      options.sessionId() !== actorId ||
      state.withdrawal(key) === undefined ||
      (state.canRecover(key) && !state.nativeWritten(key)) ||
      !stopAnswerOwed(state.stopAnswerDue(key), state.now())
    )
      return
    try {
      await replyRecorded(
        key,
        messageId,
        async () => {
          const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
          if (dispatch === undefined || options.sessionId() !== actorId) return "stopped"
          const settledThere = deliverySettled(
            await threadAttempt(dispatch, messageId, attempt, actorId),
          )
          if (options.sessionId() !== actorId) return "stopped"
          if (settledThere) {
            options.log?.(
              `Dispatch holds the outcome of attempt ${key}, which a Stop withdrew, so its error reply is not posted`,
            )
            return "settled"
          }
          await posted(
            { id: messageId },
            dispatch.deliveryReply("message", messageId, {
              actor: { kind: "session", id: actorId },
              attempt,
              error: STOP_WITHDREW_SEND,
            }),
          )
          return "posted"
        },
        () => state.confirmRefusal(key),
      )
    } catch (error) {
      warn(`could not recover Claude message ${key}: ${messageFor(error)}`)
    }
  }

  /** The reservations a recovery pass walks: every one but a Send whose native write is unknown
   *  (`UserTurnState.nativeUnknown`), since Dispatch's answer alone cannot say whether to confirm
   *  its write or leave it for its frame: one a read of the transcript settles, and one the
   *  bridge's evidence cannot tie to its attempt, which `recoverUnknownWrites` settles. */
  const reconciled: UserTurnReservations = {
    receiptAttempts: () => state.receiptAttempts().filter((key) => !state.nativeUnknown(key)),
    retireReservation: state.retireReservation,
    lateAccept: state.lateAccept,
    confirmReceipt: state.confirmReceipt,
    nativeWritten: state.nativeWritten,
    settleNativeWrite: (key, confirm) => syncedWrite(state.settleNativeWrite(key, confirm)),
  }

  /** Saves the attempt `delivery` names as cannot-tell, owed for `cause`, before its cannot-tell
   *  reply posts once and is recorded posted (`errorReplyRecorded`, `recordAnswerPosted`): a save
   *  or a post that fails rejects, and a later frame or pass answers it. */
  const answerCannotTell = async (
    records: RecordTurnState,
    delivery: DispatchDelivery,
    cause: CannotTellCause,
  ): Promise<void> => {
    await records.oweCannotTell(handledAttemptKey(delivery.id, delivery.attempt), cause)
    await errorReplyRecorded(
      delivery,
      NATIVE_WRITE_UNKNOWN_REPLY,
      (key) => recordAnswerPosted(records, key, { state: "cannot-tell", cause }),
      "transcript_unread",
    )
  }

  /** Posts the reply a refusal or a give-up owes the attempt `delivery` names (`decision`), once
   *  its answer is saved owed again, as `answerCannotTell` posts its reply, and records it posted
   *  (`recordAnswerPosted`): the refusal reply of a write refused with one whose post did not land,
   *  or the give-up reply of the lasting drop the decision names (`postGivenUpReply`). A save that
   *  fails posts nothing and rejects, and a later pass answers it. */
  const postOwedReply = async (
    records: RecordTurnState,
    delivery: DispatchDelivery,
    decision: Decision,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (decision.pass === "refusal-reply") {
      await records.oweRefusal(key)
      await errorReplyRecorded(delivery, NATIVE_WRITE_REFUSED_REPLY, () =>
        recordAnswerPosted(records, key, { state: "refused" }),
      )
    } else if (decision.pass === "give-up-reply") {
      await records.oweGivenUpReply(key, decision.drop)
      await postGivenUpReply(records, delivery, decision.drop)
    }
  }

  /** Posts the give-up reply of the lasting drop `drop` (`GIVEN_UP_REPLIES`) on the attempt
   *  `delivery` names, whose give-up is saved owed, and records it posted (`recordAnswerPosted`). */
  const postGivenUpReply = (
    records: RecordTurnState,
    delivery: DispatchDelivery,
    drop: InboxDrop,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    return errorReplyRecorded(delivery, GIVEN_UP_REPLIES[drop], () =>
      recordAnswerPosted(records, key, { state: "given-up", drop }),
    )
  }

  /** Posts the taken status a host's take owes the attempt `delivery` names (`AttemptRecord.taken`),
   *  carrying that take's `report`, and saves it posted, as the session that accepted the Send
   *  where this process accepted it (`acceptedBy`), and otherwise as this one. Dispatch shows it
   *  over a cannot-tell reply, and a written receipt of the Send's row replaces it. */
  const postTakenStatus = async (
    records: RecordTurnState,
    delivery: Pick<DispatchDelivery, "id" | "attempt">,
    report: InboxTakenReport,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    await syncedWrite({ report, delivery, actor: acceptedBy.get(key) ?? options.sessionId() })
    await records.takenStatusPosted(key)
  }

  /** The answer a frame or a recovery pass (`caller`) gives the Send of the attempt `delivery`
   *  names, which Dispatch holds accepted with its write receipt still to post (`confirmWrite`),
   *  in either kind of session, read inside an action on the attempt so that a frame and a pass
   *  reach one answer for one file. Nothing is handed over here. Undefined where the caller does
   *  nothing.
   *
   *  Where records are kept, the attempt's decision (`decisionOf`) gives it, for the frame `frame`
   *  where a frame asks, each case as it says:
   *  - `take` settles its write on its record's row: its receipt posts once the sync finds the row
   *    durable, and a sync that finds the row missing from the transcript, as a machine crash
   *    before the transcript's fsync leaves it, gives the cannot-tell reply;
   *  - `cannot-tell` posts that reply once its answer is saved owed for the decision's cause
   *    (`answerCannotTell`), whether a sync, the end of a words wait (`endUntold`), a Stop or a
   *    restart owed it;
   *  - `wait` rejects unresolved, for a later frame or pass;
   *  - `refuse` hands nothing over, and a refusal or a give-up posts the reply it owes;
   *  - a taken status a host's take owes posts once, for a frame and a pass alike
   *    (`postTakenStatus`).
   *
   *  Beside a bridge that takes receipts, what the turn file holds of the Send gives it:
   *  - a pass answers a Send whose write cannot be told (`UserTurnState.writeUnknown`) with one
   *    error reply, `NATIVE_WRITE_UNKNOWN_REPLY`, then its record (`errorReplyRecorded`). The reply
   *    gives reason `transcript_unread`, which keeps the attempt held at Dispatch rather than
   *    failed, where the bridge answered its line so (`cannotTell`), a failed fsync may have
   *    dropped its row (`rowUnsynced`), or a Stop left it unknown (`leftUnknownByStop`), so the
   *    person reads it as not yet known. A watch of the Send whose settled line came before the
   *    reply was recorded posts its write receipt now, after the reply (`postLateWrite`);
   *  - otherwise, where no Stop withdrew it and no outcome is saved (`savedOutcome`), its own row
   *    recorded by identity (`ReceiptTurnState.identityRowOf`) shows it reached Claude Code, so it
   *    is taken: its write is recorded once the row sync finds the row, and its receipt waits for
   *    the bridge's take (`handSeenAgain`). Where the row sync finds the row missing from the
   *    transcript, that write is undone and the Send gets the cannot-tell reply;
   *  - a row of its message recorded by identity with no attempt decides nothing: the only such
   *    row a released writer leaves is a card's, which is always another attempt's, and the
   *    bridge's journal guards its own lines;
   *  - otherwise a row held while it wrote that a restart found linked to it
   *    (`ReceiptTurnState.restoredRowLinks`), or another row `linked` reads, leaves whether Claude
   *    Code has it untold: it gets the cannot-tell reply, as it does where no frame of it comes
   *    back, since the process before may have settled the frame once the mod took it as a prompt.
   *    That reply posts once, then its record, which confirms the attempt and so ends its links; a
   *    post that fails records nothing, and the links stand for a later pass.
   *  A reply that fails rejects and leaves the reservation to the next step. */
  const answerByRecord = async (
    delivery: DispatchDelivery,
    caller: "frame" | "pass",
    {
      confirmWrite,
      linked = () => false,
      frame,
    }: {
      readonly confirmWrite: () => Promise<void>
      readonly linked?: () => boolean
      readonly frame?: DecideInput["frame"]
    },
  ): Promise<"hand-over" | "taken" | "cannot-tell" | "refused" | undefined> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (state.kind === "receipt") {
      if (caller === "pass" && state.writeUnknown(key)) {
        // The bridge's own transcript_unread answer, a failed fsync and a guarded bridge's hold of
        // the line leave nothing a host may still start; only a Stop's mark waits for its bound.
        const cause: CannotTellCause =
          cannotTell.has(key) || state.rowUnsynced(key)
            ? "unsynced"
            : state.leftUnknownByStop(key)
              ? "unknown"
              : "conflict"
        if (replyWaits(key, cause)) return undefined
        const taken = takenReports.get(key)
        if (taken === undefined) {
          await errorReplyRecorded(
            delivery,
            NATIVE_WRITE_UNKNOWN_REPLY,
            recordCannotTell,
            cannotTell.has(key) || state.rowUnsynced(key) || state.leftUnknownByStop(key)
              ? "transcript_unread"
              : undefined,
          )
        } else {
          // Evidence other than the Send's row proves the take, so the person reads that the
          // session took it, in the bridge's report, and never that it cannot be told.
          await syncedWrite({ report: taken, delivery, actor: options.sessionId() })
          rememberBounded(takenPosted, key, ANSWERED_DELIVERIES_MAX)
          await recordReply(key)
          takenReports.delete(key)
        }
        cannotTell.delete(key)
        for (const [uuid, late] of [...lateWrites]) {
          if (late.key === key) postLateWrite(uuid, late)
        }
        return taken === undefined ? "cannot-tell" : "taken"
      }
      if (state.withdrawal(key) !== undefined || savedOutcome(key) !== undefined) return undefined
      if (state.identityRowOf(key) !== undefined) {
        try {
          await syncedWrite(state.settleNativeWrite(key, confirmWrite))
          void handSeenAgain(key, confirmWrite)
          return "taken"
        } catch (error) {
          if (!(error instanceof TranscriptRowMissingError)) throw error
          state.unrecordNativeWrite(key)
        }
      } else if (!state.restoredRowLinks().some(([held]) => held === key) && !linked()) {
        return undefined
      }
      await errorReplyRecorded(
        delivery,
        NATIVE_WRITE_UNKNOWN_REPLY,
        recordReply,
        "transcript_unread",
      )
      return "cannot-tell"
    }
    const decision = decisionOf(state, key, undefined, frame)
    // A frame's cannot-tell answer is a pass's too, so the pass answer carries the cause for both.
    if (
      decision.pass === "cannot-tell" &&
      (caller === "pass" || decision.frame === "cannot-tell")
    ) {
      await answerCannotTell(state, delivery, decision.cannotTell)
      return "cannot-tell"
    }
    if (decision.pass === "taken-status") {
      await savePromptTaken(state, key)
      await postTakenStatus(state, delivery, decision.taken)
      return "taken"
    }
    switch (caller === "frame" ? decision.frame : decision.pass) {
      case "hand-over":
        return "hand-over"
      case "taken":
        await savePromptTaken(state, key)
        return "taken"
      case "take":
        try {
          await syncedWrite(state.settleNativeWrite(key, confirmWrite))
          return "taken"
        } catch (error) {
          if (!(error instanceof TranscriptRowMissingError)) throw error
        }
        await answerCannotTell(state, delivery, "missing")
        return "cannot-tell"
      case "wait":
        throw new UserTurnAcceptanceUnresolvedError(delivery, nativeUnknownReason(state, key))
      case "refuse":
      case "refusal-reply":
      case "give-up-reply":
        await postOwedReply(state, delivery, decision)
        return "refused"
      default:
        return undefined
    }
  }

  /** A recovery pass, as the session `actorId`, over the reservations `attempts` names, which
   *  hands nothing over: it confirms each native write Dispatch's answer shows still pending,
   *  answers a Send from its record as its frame would (`answerByRecord`), and leaves to its frame
   *  a Send whose recovery names a reply on an acceptance a release before write receipts made,
   *  recorded handled by such a release (`recordBeforeReceipts`): that frame, whose accept never
   *  decided the Send, comes back, since the listener delivers it again until this session
   *  acknowledges it. The walk of reservations and the walk of the Sends whose write cannot be
   *  told are both this pass, over their own keys. A write counted on other evidence
   *  (`UserTurnState.nativeWritten`) whose sync finds its own row missing from the transcript is
   *  saved as the owed cannot-tell answer of cause `missing`, which drops that count, in place of
   *  the warning recovery would give it, and once the walk ends this pass walks those attempts
   *  again. Recovery asks Dispatch of each once more, except where it asks of none (a frame's
   *  handoff holds the attempt, or this process settled its unaccepted path), whose owed answer
   *  is then its frame's to post: one still unwritten at Dispatch gets that reply, whose
   *  record starts the sync that would supersede it (`recordAnswerPosted`), which finds the row
   *  missing again and warns once; one something else settled is confirmed with nothing posted. */
  const recoverReservedByRecords = async (
    records: RecordTurnState,
    actorId: string,
    attempts: () => readonly string[],
  ): Promise<void> => {
    // A clear a refusal's own call left owed is asked again until Dispatch has it.
    for (const key of records.owedHandoffClears()) {
      await actOnAttempt(key, () => clearHandoff(records, key))
    }
    const missing = new Set<string>()
    const walk = (keys: () => readonly string[]): Promise<void> =>
      recoverReservations({
        actorId,
        dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
        state: {
          ...reconciled,
          receiptAttempts: keys,
          settleNativeWrite: (key, confirm) =>
            syncedWrite(records.settleNativeWrite(key, confirm)).catch(async (error: unknown) => {
              if (!(error instanceof TranscriptRowMissingError)) throw error
              await records.oweCannotTell(key, "missing")
              missing.add(key)
            }),
        },
        recovery: {
          kind: "handoff",
          handoff: async ({ delivery, confirmWrite }) => {
            await answerByRecord(delivery, "pass", { confirmWrite })
          },
        },
        withdrawals,
        recordsHandoff,
        recordBeforeReceipts: state.recordBeforeReceipts,
        commandRunning: (key) => state.command(key) === "started",
        warn: (id, error) => warn(`could not recover Claude message ${id}: ${messageFor(error)}`),
        queued: (step) => logQueuedRecovery(options.log, step),
      })
    await walk(attempts)
    if (missing.size > 0) await walk(() => attempts().filter((key) => missing.has(key)))
  }

  /** A recovery pass, as the session `actorId`, over the reservations `attempts` names, which
   *  hands nothing over: it confirms each native write Dispatch's answer shows still pending,
   *  answers a Send from the rows the turn file holds of it as its frame would (`answerByRecord`),
   *  and leaves to its frame a Send whose recovery names a reply on an acceptance a release before
   *  write receipts made, recorded handled by such a release (`recordBeforeReceipts`): that frame,
   *  whose accept never decided the Send, comes back, since the listener delivers it again until
   *  this session acknowledges it. */
  const recoverReservedByReceipts = (
    actorId: string,
    attempts: () => readonly string[],
  ): Promise<void> =>
    recoverReservations({
      actorId,
      dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
      state: { ...reconciled, receiptAttempts: attempts },
      recovery: {
        kind: "handoff",
        handoff: async ({ delivery, confirmWrite }) => {
          await answerByRecord(delivery, "pass", { confirmWrite })
        },
      },
      withdrawals,
      recordsHandoff,
      recordBeforeReceipts: state.recordBeforeReceipts,
      commandRunning: (key) => state.command(key) === "started",
      warn: (id, error) => warn(`could not recover Claude message ${id}: ${messageFor(error)}`),
      queued: (step) => logQueuedRecovery(options.log, step),
    })

  const recoverReserved = (actorId: string, attempts: () => readonly string[]): Promise<void> =>
    receiptBridge
      ? recoverReservedByReceipts(actorId, attempts)
      : recoverReservedByRecords(state, actorId, attempts)

  /** Whether Dispatch's thread of the message `messageId` holds its attempt `attempt` and no
   *  other (`threadHoldsOnly`), as the session `actorId` reads it: undefined where it cannot be
   *  read, which stderr says. */
  const threadProves = async (
    messageId: string,
    attempt: number,
    actorId: string,
  ): Promise<boolean | undefined> => {
    try {
      const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
      if (dispatch === undefined) return undefined
      const thread = await dispatch.getMessageThread(messageId, actorId)
      return threadHoldsOnly(thread, { messageId, attempt })
    } catch (error) {
      warn(
        `could not read Dispatch's thread of Claude message ${messageId}, so a row or answer under its message's id proves no write of attempt ${attempt}: ${messageFor(error)}`,
      )
      return undefined
    }
  }

  /** In a session that keeps records, the pass answers each Send whose write cannot be told
   *  (`UserTurnState.writeUnknown`), which the walk of reservations leaves out (`reconciled`), as
   *  its frame would (`recoverReservedByRecords` over these keys). */
  const recoverUnknownWritesByRecords = async (
    records: RecordTurnState,
    actorId: string,
  ): Promise<void> => {
    const unknown = (): readonly string[] =>
      records.receiptAttempts().filter((key) => records.writeUnknown(key))
    if (unknown().length > 0) await recoverReservedByRecords(records, actorId, unknown)
  }

  /**
   * Settles the Sends whose write cannot be told from what the bridge gave of them
   * (`UserTurnState.writeUnknown`). Where the evidence is a row or answer under the message's tag
   * alone (`legacyUnknown`) and Dispatch's thread of the message holds this one attempt, the row
   * is this attempt's own write (`acceptLegacyRow`), which the walk of reservations confirms once
   * Dispatch authorizes the attempt, and nothing is handed to Claude Code. Otherwise, a guarded
   * bridge's hold of the line among them (`legacyConflict`), or a Stop's mark with no row or
   * answer under the message's tag beside it (`stopLeftUnknown`), whether Claude Code has the Send
   * cannot be told: it is never handed over again, no Stop withdraws or names it, Dispatch's final
   * refusal retires its reservation, and where Dispatch holds it accepted and unsettled it is
   * answered with an error that says so (`answerByRecord`).
   */
  const recoverUnknownWritesByReceipts = async (
    receipts: ReceiptTurnState,
    actorId: string,
  ): Promise<void> => {
    for (const key of receipts.receiptAttempts().filter((key) => receipts.legacyUnknown(key))) {
      const parsed = parseAttemptKey(key)
      if (parsed !== undefined && (await threadProves(parsed.messageId, parsed.attempt, actorId))) {
        await acceptThreadProof(receipts, key, actorId)
      }
    }
    if (options.sessionId() !== actorId) return
    if (!state.receiptAttempts().some((key) => state.writeUnknown(key))) return
    await recoverReservations({
      actorId,
      dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
      state: {
        ...reconciled,
        receiptAttempts: () => state.receiptAttempts().filter((key) => state.writeUnknown(key)),
      },
      recovery: {
        kind: "handoff",
        handoff: async ({ delivery, confirmWrite }) => {
          await answerByRecord(delivery, "pass", { confirmWrite })
        },
      },
      withdrawals,
      recordsHandoff,
      commandRunning: (key) => state.command(key) === "started",
      warn: (id, error) => warn(`could not recover Claude message ${id}: ${messageFor(error)}`),
      queued: (step) => logQueuedRecovery(options.log, step),
    })
  }

  const recoverUnknownWrites = (actorId: string): Promise<void> =>
    receiptBridge
      ? recoverUnknownWritesByReceipts(state, actorId)
      : recoverUnknownWritesByRecords(state, actorId)

  /** Whether the walk of give-ups answers the reservation `key` names apart from the walk of
   *  reservations: beside a Legion bridge that takes receipts, an owed give-up error reply
   *  (`UserTurnState.givenUpReply`). A session that keeps records posts it from the record, in the
   *  walk of reservations (`answerByRecord`). */
  const givenUpApart = (key: string): boolean =>
    receiptBridge && state.givenUpReply(key) !== undefined

  /** Posts the owed give-up error reply of each reservation whose post failed past the reply
   *  route's retries (`givenUpApart`), as the cannot-tell reply is posted
   *  (`recoverUnknownWrites`): one error reply, then its record, only where Dispatch answers the
   *  attempt accepted and unsettled, so a written receipt or a reply Dispatch holds settles the
   *  reservation instead and nothing is posted. A reply that fails again stays owed for the next
   *  pass and the next start. */
  const recoverGivenUpReplies = async (actorId: string): Promise<void> => {
    const owed = (): readonly string[] => reconciled.receiptAttempts().filter(givenUpApart)
    if (owed().length === 0) return
    await recoverReservations({
      actorId,
      dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
      state: { ...reconciled, receiptAttempts: owed },
      recovery: {
        kind: "handoff",
        handoff: async ({ delivery }) => {
          const drop = state.givenUpReply(handledAttemptKey(delivery.id, delivery.attempt))
          if (drop !== undefined)
            await errorReplyRecorded(delivery, GIVEN_UP_REPLIES[drop], recordReply)
        },
      },
      withdrawals,
      recordsHandoff,
      commandRunning: (key) => state.command(key) === "started",
      warn: (id, error) => warn(`could not recover Claude message ${id}: ${messageFor(error)}`),
      queued: (step) => logQueuedRecovery(options.log, step),
    })
  }

  /** Whether this session kept the attempt `key` names as its card: it handled the attempt, holds
   *  no reservation of it and no record that Dispatch holds its outcome, no Stop withdrew it, and
   *  the host holds no Send of it unwritten. */
  const keptAsCard = (key: string): boolean =>
    state.handled(key) &&
    !state.canRecover(key) &&
    !state.receiptConfirmed(key) &&
    state.withdrawal(key) === undefined &&
    !holdsAttempt(key)

  /** Whether a Stop may withdraw the attempt `key` names by this session's own record
   *  (`UserTurnRouter.canWithdraw`): beside a Legion bridge that takes receipts, by the facts
   *  beside its receipt (`canWithdrawByReceipts`); elsewhere by its record's decision (`decide`,
   *  `stopMayWithdraw`). The host's own answer that it removed a Send untaken, the bridge's
   *  withdrawn lines and the mod's withdrawn rows, withdraws a Send apart from this (`finish`).
   *  Asked for a restored reservation, it also leaves alone one whose withdrawal stands already,
   *  and one a frame accepted after the Stop's snapshot still owns the handoff of
   *  (`frameOwnsHandoff`): that frame settles the attempt itself, its relay may close and post
   *  the moved Send's reply, which says the Send can reach the agent, and a withdrawal recorded
   *  now would then show it Not run. One whose frame's closed relay posted that reply already
   *  (`movedReply`) is never withdrawn so, whatever frames of other attempts came since: that
   *  reply is its outcome. */
  const canWithdraw = (key: string, asked?: WithdrawalAsk): boolean => {
    const byRecord = receiptBridge
      ? canWithdrawByReceipts(state, key)
      : decisionOf(state, key).canWithdraw
    if (asked === undefined) return byRecord
    return (
      byRecord &&
      state.withdrawal(key) === undefined &&
      !frameOwnsHandoff(key) &&
      !asked.restored.movedReply
    )
  }

  /** Covers the handed Sends a Stop named nothing of (`UserTurnRouter.coverHanded`): in a session
   *  that keeps records, each record still handed that a frame would hand over again, or that this
   *  process's write still holds; beside a bridge that takes receipts, each reservation whose line
   *  this process's write holds or the bridge may hold (`bridgeMayHold`). A Send whose write is
   *  already unknown (`UserTurnState.writeUnknown`) is never handed over again, so it needs no
   *  cover. One whose restore read is still pending is covered as a frame would answer it once
   *  that read finds no row of it, so that no frame hands it over after the Stop then. One this
   *  process's write holds is covered with its person's wait start; any other is left unknown,
   *  resting on its line's own row where the bridge writes it under the attempt's id, and a
   *  terminal Send whose write the mod answered late awaits a row of its words from now on
   *  (`awaitWordsOf`). Each that awaits a row of its words keeps their digest in the same save
   *  (`wordsKey`), so a restart waits for that row again. */
  const coverHanded = (): Promise<void> => {
    const unknown: {
      readonly key: string
      readonly row?: string
      readonly since?: number
      readonly words?: string
    }[] = []
    const covered: { readonly key: string; readonly since: number; readonly words?: string }[] = []
    for (const key of state.receiptAttempts()) {
      if (state.withdrawal(key) !== undefined || state.writeUnknown(key)) continue
      const writing = awaited.find((row) => row.key === key)
      const words = writing !== undefined && awaitedByWords(writing) ? writing.words : undefined
      if (state.kind === "record") {
        const record = state.record(key)
        if (record?.state !== "handed") continue
        const live = liveOf(state, key)
        if (live.holds) {
          covered.push({
            key,
            since: writing?.since ?? record.since ?? state.now(),
            ...(words === undefined ? {} : { words }),
          })
          continue
        }
        if (decisionOf(state, key, { ...live, restoreReadPending: false }).frame !== "hand-over") {
          continue
        }
        const parsed = parseAttemptKey(key)
        const late = lateAnswered.get(key)?.words
        unknown.push({
          key,
          ...(inboxRows === "attempt" && parsed !== undefined
            ? { row: inboxLineUUID(parsed, inboxRows) }
            : {}),
          ...(record.since === undefined ? {} : { since: record.since }),
          ...(late === undefined ? {} : { words: late }),
        })
      } else if (writing !== undefined) {
        covered.push({ key, since: writing.since })
      } else if (state.bridgeMayHold(key)) {
        const since = state.handedSince(key)
        unknown.push({ key, ...(since === undefined ? {} : { since }) })
      }
    }
    const saving = state.stopCovered(unknown, covered)
    for (const { key } of unknown) awaitWordsOf(key)
    return saving
  }

  // A Stop can add its withdrawal while an accept owns the attempt. Read these facts without
  // yielding before recording it, just as the native handoff reads the withdrawal under its owner.
  // A restored Send whose native write is unknown until a read of the transcript succeeds is no
  // Stop's to withdraw: Claude Code may have it (`UserTurnState.nativeUnknown`), as it may have a
  // terminal Send whose row the router held when a restart cut its write short
  // (`ReceiptTurnState.rowHeldFor`). Once the cannot-tell reply of such a Send is recorded, which
  // drops its link, that record keeps the Stop off it (`receiptConfirmed`). Nor is a reservation
  // whose line the bridge may still hold: the bridge journals its lines across a restart, and it
  // keeps a line whose connection ended unanswered (`ReceiptTurnState.bridgeMayHold`). Only a line
  // the Legion bridge withdrew that can be no other attempt's withdraws either (`finish`).
  const canWithdrawByReceipts = (receipts: ReceiptTurnState, key: string): boolean => {
    const command = receipts.command(key)
    return (
      !receipts.nativeWritten(key) &&
      !receipts.nativeUnknown(key) &&
      !receipts.rowHeldFor(key) &&
      !receipts.bridgeMayHold(key) &&
      !receipts.receiptConfirmed(key) &&
      (command === undefined || command === "queued") &&
      !receipts.commandReplyPending(key) &&
      !holdsAttempt(key)
    )
  }

  /**
   * Answers the attempt `target` names, which this session kept as its card (`keptAsCard`), with
   * the error reply it is owed (`CardReply`): its give-up's, which names the lasting drop
   * (`GIVEN_UP_REPLIES`) and fails the attempt, or the cannot-tell reply of a card the Legion
   * bridge answered `transcript_unread` or held back `legacy_unknown` (`NATIVE_WRITE_UNKNOWN_REPLY`
   * with reason `transcript_unread`, as a Send's line answered either way gets), which
   * leaves the attempt's state as it is. It posts as the session `actorId` and as the attempt's
   * action its caller holds: one error reply, then its record (`UserTurnState.confirmRefusal`),
   * only where Dispatch's thread of the message shows the attempt unanswered and never accepted.
   * An error reply without a reason fails an attempt whatever acceptance it holds, and an attempt
   * a process of this session accepted, as an earlier release's accept that kept no reservation,
   * may have run: where the thread does not show it never accepted, the give-up reply is not
   * posted and is owed no more. The cannot-tell reply, whose reason fails nothing, posts too where
   * the thread shows the attempt accepted as a user turn with no write receipt, as only such a
   * release accepts one: that acceptance reads delivered to the person while nothing has told
   * whether Claude Code has the Send.
   * Where the thread shows the attempt settled, or answered with a reason (`reply_reason`), which
   * Dispatch counts answered too, that answer is recorded with nothing posted, but for this
   * session's own moved-Send reply, which the cannot-tell reply replaces and so is posted over
   * (`answeredByOwnMovedReply`). Dispatch is never asked to recover or accept the attempt, which
   * could take the card's attempt as a turn.
   * Answers whether Dispatch holds the attempt's answer. A read of the thread or a post that fails
   * rejects.
   */
  const answerCard = async (
    key: string,
    target: DeliveryReplyTarget,
    reply: CardReply,
    actorId: string,
  ): Promise<boolean> => {
    let accepted = false
    let held = false
    await replyRecorded(
      key,
      target.id,
      async () => {
        const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
        if (dispatch === undefined || options.sessionId() !== actorId) return "stopped"
        const thread = await dispatch.getMessageThread(target.id, actorId)
        if (options.sessionId() !== actorId) return "stopped"
        const delivery = threadAttemptOf(thread, target.id, target.attempt)
        if (
          !(reply === "transcript_unread" && answeredByOwnMovedReply(thread, delivery, actorId)) &&
          (deliverySettled(delivery) ||
            (delivery.reply_reason !== undefined && delivery.reply_reason !== null))
        ) {
          return "settled"
        }
        const acceptedWithoutReceipt =
          delivery.accepted_as === "user_turn" && delivery.write_receipt == null
        if (
          delivery.accepted_at !== null &&
          !(reply === "transcript_unread" && acceptedWithoutReceipt)
        ) {
          accepted = true
          return "stopped"
        }
        if (reply === "transcript_unread") {
          await postErrorReply(target, NATIVE_WRITE_UNKNOWN_REPLY, "transcript_unread")
        } else {
          await postErrorReply(target, GIVEN_UP_REPLIES[reply])
        }
        return "posted"
      },
      async () => {
        await state.confirmRefusal(key)
        held = true
      },
    )
    if (accepted) {
      options.log?.(
        `Dispatch's thread does not show attempt ${key} never accepted, so the error reply of its card is not posted`,
      )
      await state.forgoCardReply(key)
    }
    return held
  }

  /** Answers the card of the attempt `key` names, which this session kept as its card
   *  (`keptAsCard`), with the reply `reply` (`answerCard`), as the attempt's action its caller
   *  holds. A read or a post that fails is a warning, and the reply is saved owed
   *  (`UserTurnState.oweCardReply`), which each recovery pass answers (`recoverCardReplies`). */
  const answerCardOrOwe = async (
    key: string,
    target: DeliveryReplyTarget,
    reply: CardReply,
  ): Promise<boolean> => {
    try {
      return await answerCard(key, target, reply, options.sessionId())
    } catch (error) {
      warn(replyWarning(target.id, error))
      if (error instanceof ReplyNotRecordedError) return true
      await state.oweCardReply(key, reply).catch((saveError: unknown) => {
        warn(
          `could not save the owed reply of the card of attempt ${key}: ${messageFor(saveError)}`,
        )
      })
      return false
    }
  }

  /** Answers the owed error reply of each card (`UserTurnState.owedCardReplies`) as the session
   *  `actorId`, each as one action on its attempt's owner (`recoverOnAttempt`), as the card's first
   *  answer does (`answerCard`): Dispatch's thread is read again, and the reply posts once, on the
   *  terms of that first answer. An attempt this session no longer
   *  keeps as its card owes nothing more. A reply that fails again stays owed for the next pass
   *  and the next start. */
  const recoverCardReplies = async (actorId: string): Promise<void> => {
    for (const key of state.owedCardReplies()) {
      const parsed = parseAttemptKey(key)
      if (parsed === undefined) continue
      await recoverOnAttempt(
        key,
        async () => {
          const reply = state.cardReply(key)
          if (reply === undefined || options.sessionId() !== actorId) return
          try {
            if (keptAsCard(key)) {
              await answerCard(
                key,
                messageReplyTarget({ id: parsed.messageId, attempt: parsed.attempt }),
                reply,
                actorId,
              )
            } else {
              await state.forgoCardReply(key)
            }
          } catch (error) {
            warn(`could not recover Claude message ${key}: ${messageFor(error)}`)
          }
        },
        (step) => logQueuedRecovery(options.log, step),
      )
    }
  }

  /** The reads of Dispatch's thread under way for an answer `taken` of a bridge without the guard
   *  (`messageTagWrite`), by attempt key, which overlapping calls for one attempt share. */
  const messageTagWrites = new Map<string, Promise<void>>()

  /** Takes Dispatch's thread, which the session `actorId` read holding the attempt `key` names
   *  alone, as proof that the attempt's message-scoped evidence is its write (`acceptLegacyRow`),
   *  as one action on the attempt (`actOnAttempt`), and records the take of a Send it proves whose
   *  take no answer of the bridge is sure to have recorded (`takeWrittenEvidence`). The read waited
   *  outside it, so the evidence, the session and every outcome saved meanwhile are read again
   *  first. Answers whether it took the proof: a Stop's mark with no row or answer under the
   *  message's tag beside it is no evidence the thread can prove. */
  const acceptThreadProof = (
    receipts: ReceiptTurnState,
    key: string,
    actorId: string,
  ): Promise<boolean> =>
    actOnAttempt(key, () => {
      if (
        options.sessionId() !== actorId ||
        receipts.withdrawal(key) !== undefined ||
        !receipts.legacyUnknown(key)
      ) {
        return false
      }
      if (!receipts.acceptLegacyRow(key)) return false
      takeWrittenEvidence()
      return true
    })

  /** Takes the answer `taken` to a line of the Send `delivery` names, or its row, on a bridge
   *  that writes each line under its message's tag alone (`InboxRows` `message`). That bridge
   *  matches the tag against every row and queued line of the message, another attempt's
   *  included, so the answer is message-scoped evidence (`ReceiptTurnState.legacyAnswer`). It is
   *  this attempt's write only where Dispatch's thread of the message holds this one attempt
   *  (`acceptThreadProof`); `write` then records and confirms it under the attempt's owner, and
   *  otherwise the attempt stays unknown, and recovery answers it (`recoverUnknownWrites`). */
  const messageTagWrite = (
    receipts: ReceiptTurnState,
    delivery: DispatchDelivery,
    write: () => Promise<void>,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    const pending = messageTagWrites.get(key)
    if (pending !== undefined) return pending
    receipts.legacyAnswer(key)
    const settling = (async () => {
      const actorId = options.sessionId()
      if (!(await threadProves(delivery.id, delivery.attempt, actorId))) return
      if (await acceptThreadProof(receipts, key, actorId)) await write()
    })().finally(() => messageTagWrites.delete(key))
    messageTagWrites.set(key, settling)
    return settling
  }

  /** Posts one reply to a delivery, naming on stderr how it ended (`replyWarning`): posted, where
   *  only its record in the turn state failed (`ReplyNotRecordedError`), whose reservation a later
   *  recovery settles; still running on Dispatch under its key, where a named deadline ended it
   *  (`writeStillRunning`); posted, where Dispatch made it and gave no copy of its answer
   *  (`DispatchWriteLandedError`), and the error's message says what was made; may or may not
   *  have been posted, where `mayHaveBeenPosted` says an attempt may have reached Dispatch; and
   *  not posted otherwise, which Dispatch refused or never received. An attempt a Stop withdrew
   *  gets no reply at all (`post`). A reply that ends the command, with `final`, records the
   *  command's take as `postThenRecordTake` does, once that reply posted or landed (`post`). */
  const answer = async (
    delivery: DispatchDelivery,
    body: string | undefined,
    final?: {
      readonly acceptingSessionId: string
      readonly outcome?: DeliveryReplyArgs["command_outcome"] | undefined
    },
  ): Promise<void> => {
    if (body === undefined) return
    const outcome = final?.outcome
    await post(
      delivery,
      { body, ...(outcome === undefined ? {} : { command_outcome: outcome }) },
      final?.acceptingSessionId,
      final === undefined
        ? undefined
        : () => writes.take({ sessionId: final.acceptingSessionId, messageId: delivery.id }),
    ).catch((error: unknown) => {
      warn(replyWarning(delivery.id, error))
    })
  }

  /**
   * A person's pick of a model, which is their own `/model` message. Nothing of the run is
   * expected back as a row of theirs (`runsCommandRow`), so their own line reaches the page as
   * the message Dispatch stored.
   *
   * Which names a session can use is Claude Code's to say, and it says so before any turn.
   */
  const pickModel = async (value: string): Promise<string> => {
    const model = value.startsWith(`${CLAUDE_PROVIDER}/`)
      ? value.slice(CLAUDE_PROVIDER.length + 1)
      : value
    // A pane's Claude Code runs in print mode, where the model is the command's to change and
    // what the command printed says whether it did (`CLAUDE_MODEL_SET`); a terminal session's is
    // a `/config` row, which takes only one of the models the row lists and denies every other
    // value with its reason (`$.config.set`, measured on 2.1.310).
    let refused: string
    if (inPane) {
      const printed = (await session.runCommand("model", model)).trim()
      const lines = printed.split("\n")
      const successAt = CLAUDE_MODEL_SUBSTITUTED.test(lines[0] ?? "") ? 1 : 0
      if (lines[successAt]?.startsWith(CLAUDE_MODEL_SET) === true) {
        // Any line beside the success line is Claude Code's own (`CLAUDE_MODEL_SET`): the model
        // it put in force instead, a settings pin, a hook's messages. Its words are then the reply.
        return lines.length === 1 ? modelPicked(`${CLAUDE_PROVIDER}/${model}`) : printed
      }
      refused = printed
    } else {
      const set = await session.setModel(model)
      if (set.deny === undefined) return modelPicked(`${CLAUDE_PROVIDER}/${String(set.value)}`)
      refused = set.deny
    }
    // The models the live view's picker lists, bounded as the live view bounds the same read.
    const offered = await session
      .listConfig(AGENT_STREAM_CALL_TIMEOUT_MS)
      .then(listedModels)
      .catch((error: unknown) => ({ error: messageFor(error) }))
    throw new Error(modelNotSet(`${CLAUDE_PROVIDER}/${model}`, refused, offered))
  }

  /**
   * A `/` message: a pick of the model or the thinking level, or the command itself. Its output
   * is the reply; a command still running after `waitingMs` is answered twice, the waiting reply
   * first.
   */
  const runTyped = async (
    delivery: DispatchDelivery,
    body: string,
    acceptingSessionId: string,
  ): Promise<void> => {
    const typed = /^\/(\S+)/.exec(body)
    const name = typed?.[1] ?? ""
    const value = body.slice(typed?.[0].length ?? 0).trim()
    const effort = name === "effort" ? pickedEffort(value) : undefined
    if (!session.connected()) {
      await answer(
        delivery,
        typedInputReply(body, { error: "this session has no link to Claude Code" }),
        { acceptingSessionId, outcome: "refused" },
      )
      return
    }
    let running = true
    const waiting = setTimeout(() => {
      if (!running) return
      void answer(
        delivery,
        typedInputReply(body, {
          handled: "command",
          output: commandStillRunning(`/${name}`),
        }),
      )
    }, waitingMs)
    waiting.unref()
    let said: string | undefined
    let outcome: DeliveryReplyArgs["command_outcome"] = "ran"
    try {
      if (name === "model" && value !== "") said = await pickModel(value)
      else if (effort !== undefined) {
        const inForce = (await session.setEffort(effort)) ?? effort
        // The mod puts this effort on every later request from here on, so the header can say
        // so now rather than at the session's next turn.
        options.effortPicked(inForce)
        said = thinkingPicked(inForce)
      } else {
        // The person sees this command as the message Dispatch stored: the row Claude Code
        // echoes the run in is the run's own (`runsCommandRow`), so no row is expected for it.
        const output = await session.runCommand(name, value, body)
        if (
          name === "effort" &&
          /^Invalid argument: [^\r\n]+\. Valid options are: [^\r\n]+$/.test(output)
        ) {
          outcome = "refused"
        }
        // A command that printed nothing is answered all the same: `typedInputReply` has
        // nothing to say for an empty output, and silence is what the person was left with.
        const printed = typedInputReply(body, { handled: "command", output })
        said = printed ?? commandPrintedNothing(`/${name}`)
      }
    } catch (error) {
      said = typedInputReply(body, { error: messageFor(error) })
      // A missing acknowledgment proves neither execution nor refusal.
      outcome =
        error instanceof ModRequestNotSentError
          ? "not_sent"
          : error instanceof ModRequestUnansweredError
            ? undefined
            : "refused"
    } finally {
      running = false
      clearTimeout(waiting)
    }
    // A pick has run by now: the header shows its new value before the reply that names it
    // reaches the page.
    options.refreshSettings()
    await answer(delivery, said, { acceptingSessionId, outcome })
  }

  /** A BTW: one question of the model with the conversation as its context, answered on Dispatch.
   *  It adds nothing to the conversation, and the frame is answered without waiting for it. Its
   *  answer never asks for a follow-up: a BTW is answered one time, and the rule that a frame
   *  this session is handed twice posts no second answer is what Dispatch leans on for it
   *  (`replyAfterAnswer`, `packages/envoy/internal/dispatch/api/message_delivery.go`), since
   *  nothing here guards a redelivered BTW and the fork would answer it afresh. A session with
   *  no link to Claude Code cannot ask the model, which is the error its BTW is answered with
   *  (`answerBtw`). */
  const runBtw = (delivery: DispatchDelivery, acceptingSessionId: string): void => {
    answerBtw(
      delivery,
      async (question) => {
        if (!session.connected()) throw new Error("this session has no link to Claude Code")
        return session.fork(question)
      },
      (target, result) => reply(target, result, acceptingSessionId),
      warn,
      () => writes.take({ sessionId: acceptingSessionId, messageId: delivery.id }),
    )
  }

  /** The handoff of a frame of an attempt a Stop withdrew (`UserTurnState.withdrawal`), in this
   *  process or before its restart, that hands the session nothing: the frame answers the
   *  withdrawal again, so the Send is never written after its Stop. A write the Stop held back
   *  settles in silence, and a bridge's withdrawal this process recorded posts its reason as the
   *  refusal, while one the restore read back waits for the recovery's answer (`bridgeWithdrew`).
   *  A withdrawal whose answer was owed got its error reply from the accept step
   *  (`withdrawals`). Undefined for an attempt no Stop withdrew. */
  const withdrawnHandoff = (
    key: string,
    startHandoff: () => void,
  ): (() => Promise<PersonWriteOutcome>) | undefined => {
    const withdrawal = state.withdrawal(key)
    if (withdrawal === undefined) return undefined
    return async () => {
      startHandoff()
      return withdrawnOutcome(withdrawal)
    }
  }

  /**
   * What the channel hands off for a frame Dispatch accepted (`prepare`). The frame owns the
   * attempt's handoff until the frame ends (`preparedFrame`), whatever it hands off.
   */
  const preparedTurn = async (
    accept: AcceptedUserTurnDelivery,
    rendered: RenderInboundResult,
    startHandoff: () => void,
    guardWrite: GuardPersonWrite | undefined,
    acceptingSessionId: string,
    waitStart: string | undefined,
  ): Promise<PreparedUserTurn> => {
    const { delivery, turn } = accept
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (accept.receipt === "settled" || accept.receipt === "written") {
      // The accept step saved the settled answer before releasing the attempt's owner.
      return { handoff: startHandoff }
    }
    const plain = (handoff: () => Promise<PersonWriteOutcome>): PreparedUserTurn => ({
      acceptedKind: "plain",
      ...(accept.receipt === "unwritten" ? { unconfirmedWrite: true } : {}),
      handoff,
    })
    // A Stop withdrew the attempt, and Dispatch's answer does not settle it yet.
    const withdrawn = withdrawnHandoff(key, startHandoff)
    if (withdrawn !== undefined) return plain(withdrawn)
    if (turn.body.startsWith("/")) {
      // The command starts in order but does not hold the queue until its reply.
      return {
        acceptedKind: "command",
        handoff: () => {
          void runTyped(delivery, turn.body, acceptingSessionId).catch((error: unknown) => {
            warn(`a command from Dispatch failed — ${messageFor(error)}`)
          })
        },
      }
    }
    const confirmWrite = accept.receipt === "unwritten" ? accept.confirmWrite : undefined
    if (receiptBridge) {
      const savedWrite = await actOnAttempt(key, async () => {
        if (state.withdrawal(key) !== undefined || !state.nativeWritten(key)) return false
        if (confirmWrite !== undefined)
          await syncedWrite(state.settleNativeWrite(key, confirmWrite))
        return true
      })
      if (savedWrite) {
        if (confirmWrite !== undefined) void handSeenAgain(key, confirmWrite)
        return { handoff: startHandoff }
      }
      // The rows the turn file holds of the Send decide it as a pass decides it (`answerByRecord`),
      // which the accept step never asks `sendWords` about. A frame reads, besides the Send's own
      // held row, `sendWords`' test of a words link ("row"): a row of the message recorded by its
      // words alone, or held linked to another of its attempts, which leaves whether Claude Code has
      // the Send untold, as a card that cannot be told is (`answerCardOrOwe`).
      const byRows =
        confirmWrite === undefined
          ? undefined
          : await actOnAttempt(key, () =>
              answerByRecord(delivery, "frame", {
                confirmWrite,
                linked: () => state.deliveredRowLink(turn.messageId) === "words",
              }),
            )
      if (byRows === "taken") return { handoff: startHandoff }
      if (byRows === "cannot-tell") return handsNothing(startHandoff)
    } else if (confirmWrite === undefined) {
      // An acceptance without write receipts keeps no reservation, so no record decides it.
      const savedWrite = await actOnAttempt(
        key,
        () => state.withdrawal(key) === undefined && state.nativeWritten(key),
      )
      if (savedWrite) return { handoff: startHandoff }
    } else {
      // The attempt's record decides the frame as it decides a pass (`answerByRecord`).
      const byRecord = await actOnAttempt(key, () =>
        answerByRecord(delivery, "frame", { confirmWrite, frame: eventFrame(rendered.envelope) }),
      )
      if (byRecord === "taken") return { handoff: startHandoff }
      if (byRecord === "cannot-tell" || byRecord === "refused") return handsNothing(startHandoff)
    }
    // An accept that reserved a write receipt owes its Send's handoff record beside a bridge that
    // asks for it, whatever Dispatch's router answered before (`recordHandoff`); in a session that
    // keeps records, only one Dispatch answered with its handoff pending does (`beginByRecords`).
    // That answer shows Dispatch serves the handoff route (`handoffRouteRefusedSince`). The debt is
    // saved before the bridge has the line, whose handoff record it may ask for after a restart.
    if (accept.receipt === "unwritten" && (receiptBridge || accept.handoffPending === true)) {
      if (accept.handoffPending === true) handoffRouteRefusedSince = undefined
      await state.oweHandoff(key)
    }
    return plain(async () => {
      let outcome: PersonWriteOutcome
      try {
        outcome = await inject(
          delivery,
          turn,
          rendered.envelope,
          startHandoff,
          acceptingSessionId,
          guardWrite,
          waitStart,
          confirmWrite,
        )
      } catch (error) {
        // An acceptance without write receipts keeps no reservation that recovery could answer,
        // so where the bridge cannot tell whether Claude Code has the Send, as its first start
        // after a bridge that kept no journal answers a line whose words a restored row holds,
        // the attempt gets the cannot-tell reply here, as the Send's card would.
        if (
          accept.receipt === "legacy" &&
          error instanceof InboxLegacyConflictError &&
          (error.code === "transcript_unread" || error.code === "legacy_unknown") &&
          (await actOnAttempt(
            key,
            async () =>
              keptAsCard(key) && (await answerCardOrOwe(key, delivery, "transcript_unread")),
          ))
        ) {
          return "refused"
        }
        throw error
      }
      if (typeof outcome === "object" && outcome.outcome === "withdrawn") {
        // A bridge's withdrawal is recorded before this handoff answers, so before the relay
        // settles the frame. A write the Stop held back answers "withdrawn": the Stop recorded
        // its withdrawal when it came (`markWaitingPersonMessages`).
        await recordWithdrawal(key, outcome.reason)
      }
      return outcome
    })
  }

  const withdrawalCandidateByReceipts = (
    rendered: RenderInboundResult,
  ): DispatchDelivery | undefined => {
    if (!isUserTurnCandidate(rendered)) return undefined
    const { delivery } = rendered
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (
      state.withdrawal(key) !== undefined ||
      state.nativeWritten(key) ||
      state.nativeUnknown(key) ||
      state.receiptConfirmed(key) ||
      state.command(key) !== undefined ||
      holdsAttempt(key) ||
      (state.handled(key) && !state.canRecover(key))
    )
      return undefined
    return delivery
  }

  const answerGivenUpByReceipts = (
    delivery: DispatchDelivery,
    drop: InboxDrop,
  ): Promise<boolean> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    return actOnAttempt(key, async () => {
      if (keptAsCard(key)) return await answerCardOrOwe(key, delivery, drop)
      if (
        !state.canRecover(key) ||
        state.nativeWritten(key) ||
        state.nativeUnknown(key) ||
        state.withdrawal(key) !== undefined ||
        holdsAttempt(key)
      ) {
        return false
      }
      try {
        await errorReplyRecorded(delivery, GIVEN_UP_REPLIES[drop], recordReply)
        return true
      } catch (error) {
        warn(replyWarning(delivery.id, error))
        if (error instanceof ReplyNotRecordedError) return true
        // Each recovery pass posts it again while Dispatch holds the attempt unsettled.
        await state.oweGivenUpReply(key, drop).catch((saveError: unknown) => {
          warn(`could not save the owed give-up reply of attempt ${key}: ${messageFor(saveError)}`)
        })
        return false
      }
    })
  }

  // A terminal Send a Stop left unknown before a restart awaits a row of its words again, by the
  // digest its mark kept, with the wait the process that marked it gave it (`waitEnds`), once
  // Dispatch says its cannot-tell reply does not stand yet (`checkRestoredMarks`). Its row is
  // synced once one is taken, and the next frame or pass posts its receipt.
  if (state.kind === "record") {
    for (const { key, words, since } of state.restoredWordWaits()) {
      const messageId = parseAttemptKey(key)?.messageId
      if (messageId === undefined) continue
      uncheckedMarks.add({
        body: "",
        words,
        messageId,
        key,
        written: () => syncedWrite(state.recordNativeWrite(key)),
        order: ++expectations,
        since,
        answeredAt: since,
      })
    }
    for (const mark of [...uncheckedMarks].slice(0, -AWAITED_ROWS_MAX)) uncheckedMarks.delete(mark)
    // A Send handed over before the restart, whose handed record kept the digest of its words,
    // may still be written by its host: it counts among the Sends of those words in flight, late,
    // until its frame or a Stop decides it. A Stop that leaves it unknown sets it awaiting a row of
    // its words (`awaitWordsOf`), whose take is synced as a restored mark's is.
    for (const key of state.receiptAttempts()) {
      const record = state.record(key)
      const messageId = parseAttemptKey(key)?.messageId
      if (
        record?.state !== "handed" ||
        record.wordsDigest === undefined ||
        record.since === undefined ||
        messageId === undefined
      ) {
        continue
      }
      rememberBoundedEntry(
        lateAnswered,
        key,
        {
          body: "",
          words: record.wordsDigest,
          messageId,
          key,
          written: () => syncedWrite(state.recordNativeWrite(key)),
          order: ++expectations,
          since: record.since,
        },
        AWAITED_ROWS_MAX,
      )
    }
  }

  return {
    recover() {
      // Coalesce overlapping heartbeats unless a withdrawal became due while the pass waited:
      // its older recovery snapshot cannot answer that withdrawal, but the new heartbeat must.
      recoverAgain = true
      recovering ??= (async () => {
        for (;;) {
          recoverAgain = false
          const actorId = options.sessionId()
          // A restore whose read of Claude Code's transcript failed reads it again first; until a
          // read succeeds, the walk below leaves alone the restored Sends it would settle
          // (`nativeUnknown`), and every other recovery goes on.
          const reading = state.readNativeWrites()
          if (reading !== undefined) {
            await reading.catch((error: unknown) => {
              warn(nativeWritesUnread(error))
            })
          }
          // Each restored Send that read, or the restore's own, counted written gets its take, and
          // each watched Send whose row it found takes that row.
          takeWrittenEvidence()
          takeLateRows()
          handRestoredTakes()
          if (options.sessionId() !== actorId) return
          await checkRestoredMarks(actorId)
          // A Stop's withdrawal the server recorded leaves its Send's group of Sends of the same
          // words: their held rows are decided again here, then each wait past its end ends.
          for (const words of new Set(held.map((entry) => entry.words))) settleHeld(words)
          await endUntold()
          await answerCoversAtBound()
          const began = state.now()
          const owed = new Set(
            state
              .withdrawnAttempts()
              .filter((key) => stopAnswerOwed(state.stopAnswerDue(key), began)),
          )
          // Withdrawals before prepare and after a native write owe their Stop outcome apart from
          // acceptance recovery: the owned thread check refuses them (`refuseWithdrawal`).
          for (const key of state.withdrawnAttempts()) {
            if (
              (state.canRecover(key) && !state.nativeWritten(key)) ||
              !stopAnswerOwed(state.stopAnswerDue(key), began)
            )
              continue
            const parsed = parseAttemptKey(key)
            if (parsed === undefined) continue
            await recoverOnAttempt(
              key,
              () => refuseWithdrawal(key, parsed, actorId),
              (step) => logQueuedRecovery(options.log, step),
            )
          }
          if (options.sessionId() !== actorId) return
          await recoverCommandReplies({ ...options, taken: writes.take }, undefined, actorId)
          await recoverUnknownWrites(actorId)
          await recoverGivenUpReplies(actorId)
          await recoverCardReplies(actorId)
          if (options.sessionId() !== actorId) return
          // A sync superseding a posted cannot-tell answer on its own row that rejected, or that a
          // process end cut off, runs again and records the take as the live path does, so the
          // walk below posts the receipt it gives. One that found the row missing runs again only
          // once a read finds that row (`readLandedRows`). Beside a bridge that takes receipts, the
          // pass reads the transcript for the rows that supersede such a reply
          // (`supersedeOnReadRows`).
          if (state.kind === "record") {
            await readLandedRows(state)
            await Promise.all(
              state
                .supersedable()
                .filter((key) => !rowMissing.has(key))
                .map((key) => supersedeCannotTell(state, key)),
            )
          } else await supersedeOnReadRows(state)
          // Beside a bridge that takes receipts, an owed give-up reply has a pass of its own
          // (`recoverGivenUpReplies`); a record posts it in this walk.
          const asked = reconciled
            .receiptAttempts()
            .filter((key) => !givenUpApart(key) && passRecovers(key))
          await recoverReserved(actorId, () =>
            reconciled.receiptAttempts().filter((key) => asked.includes(key)),
          )
          if (!recoverAgain) break
          const now = state.now()
          if (
            !state
              .withdrawnAttempts()
              .some((key) => !owed.has(key) && stopAnswerOwed(state.stopAnswerDue(key), now))
          ) {
            break
          }
        }
      })().finally(() => {
        recovering = undefined
      })
      return recovering
    },
    commandRefusal: undefined,
    holdsAttempt,
    canWithdraw,
    coverHanded,
    withdrawalCandidate(rendered) {
      if (receiptBridge) return withdrawalCandidateByReceipts(rendered)
      if (!isUserTurnCandidate(rendered)) return undefined
      const { delivery } = rendered
      const key = handledAttemptKey(delivery.id, delivery.attempt)
      const { frame } = decisionOf(state, key)
      // A command's attempt is a candidate only once its frame starts it (`prepare`), and a
      // card's frame that comes back never is.
      return frame !== "command" && frame !== "card" && canWithdraw(key) ? delivery : undefined
    },
    lateWatched(messageId) {
      return [...lateWrites.values()]
        .filter((late) => late.messageId === messageId && !late.row && !late.take)
        .map((late) => late.key)
    },
    withdrawnLate(messageId, reason) {
      if (state.kind !== "record") return false
      const marked = state.attemptsOf(messageId).filter((key) => {
        const record = state.record(key)
        return record?.state === "cannot-tell" && record.cause === "unknown" && record.posted
      })
      const [key] = marked
      const attempt = key === undefined ? undefined : parseAttemptKey(key)
      if (marked.length !== 1 || key === undefined || attempt === undefined) return false
      const target = messageReplyTarget({ id: attempt.messageId, attempt: attempt.attempt })
      void writes.track(
        actOnAttempt(key, async () => {
          await state.oweWithdrawnLate(key)
          await errorReplyRecorded(target, bridgeWithdrewReply(reason), () =>
            recordAnswerPosted(state, key, { state: "refused" }),
          )
        }).catch((error: unknown) => {
          warn(replyWarning(attempt.messageId, error))
        }),
      )
      return true
    },
    answerGivenUp(delivery, drop) {
      if (receiptBridge) return answerGivenUpByReceipts(delivery, drop)
      const key = handledAttemptKey(delivery.id, delivery.attempt)
      return actOnAttempt(key, async () => {
        const decision = decisionOf(state, key)
        if (decision.frame === "card") {
          return decision.answerGivenUp && (await answerCardOrOwe(key, delivery, drop))
        }
        if (!decision.answerGivenUp) return false
        // Saved before its reply posts: a save that fails posts nothing, and a reply that fails
        // stays owed, which the next pass posts from the record (`answerByRecord`).
        try {
          await state.oweGivenUpReply(key, drop)
        } catch (error) {
          warn(`could not save the give-up of attempt ${key}: ${messageFor(error)}`)
          return false
        }
        try {
          await postGivenUpReply(state, delivery, drop)
          return true
        } catch (error) {
          warn(replyWarning(delivery.id, error))
          return error instanceof ReplyNotRecordedError
        }
      })
    },
    answerCardCannotTell(delivery) {
      const key = handledAttemptKey(delivery.id, delivery.attempt)
      return actOnAttempt(
        key,
        async () => keptAsCard(key) && (await answerCardOrOwe(key, delivery, "transcript_unread")),
      )
    },
    async prepare(rendered, checkRecipient, startHandoff, frameOptions) {
      const acceptingSessionId = options.sessionId()
      const btw = rendered.delivery
      if (btw?.mode === "btw") {
        return {
          handoff: () => {
            startHandoff()
            runBtw(btw, acceptingSessionId)
          },
        }
      }
      if (!isUserTurnCandidate(rendered)) return undefined
      const { delivery } = rendered
      const key = handledAttemptKey(delivery.id, delivery.attempt)
      // A Send whose frame gets no answer yet neither hands the Send over again nor becomes a card,
      // and returns to the listener: a restored Send until a read of its transcript succeeds, one
      // whose write cannot be told, as where a failed fsync may have dropped its row or a guarded
      // bridge held its line back, and one handed over before a restart that the mod's write-once
      // record cannot be shown to cover, until its bound (`decide` answers `wait`).
      if (frameOf(key, eventFrame(rendered.envelope)) === "wait") {
        if (state.kind === "record") awaitWordsOfUncovered(state, key)
        throw new UserTurnAcceptanceUnresolvedError(
          rendered.delivery,
          nativeUnknownReason(state, key),
        )
      }
      return preparedFrame(frameOptions?.handoffEnds, async (frameEnds) => {
        const accept = await accepted(
          rendered,
          acceptingSessionId,
          checkRecipient,
          frameOptions?.frame,
          frameEnds,
        ).catch((error: unknown) => {
          // A frame whose words cannot be read yet stays unresolved, and the bridge holds it
          // undecided_input for the person until a redelivery decides it; any other unresolved
          // accept is no longer that.
          if (error instanceof UserTurnUndecidedError) {
            announceUndecided(delivery, frameOptions?.waitStart)
          } else takeUndecided(key)()
          throw error
        })
        // The bridge's hold of an undecided frame ends once it is decided: as Dispatch takes the
        // accept, before the Send's line goes, or once its cannot-tell reply is posted or owed.
        const decided = takeUndecided(key)
        if (accept === "cannot-tell") void frameEnds.then(decided, decided)
        else decided()
        if (accept === "withdrawn") {
          const handoff = withdrawnHandoff(key, startHandoff)
          if (handoff === undefined) {
            throw new Error(
              `the accept step answered attempt ${key} withdrawn, but this session holds no record of its withdrawal`,
            )
          }
          return { handoff }
        }
        if (accept === undefined) return undefined
        if (accept === "taken") return { handoff: startHandoff }
        // Dispatch shows the outcome of a Send an earlier release handled already reached the
        // person, or holds its attempt as another session's: the frame hands Claude Code nothing,
        // as a turn or as a card, and posts nothing.
        if (accept === "settled") return handsNothing(startHandoff)
        if (accept === "cannot-tell") {
          // A transcript row that nothing but its words ties to a Send an earlier release
          // handled, or the cannot-tell reason Dispatch already holds of its attempt, leaves
          // whether Claude Code has the Send untold: the frame hands Claude Code nothing, as a
          // turn or as a card, and records no write or take. The attempt gets the
          // cannot-tell reply, as the Send's card would (`answerCardOrOwe`), recorded once posted
          // so that neither a recovery pass nor a later frame posts it again, or owed to the next
          // pass where its post fails; then the frame settles refused.
          return {
            handoff: async (): Promise<PersonWriteOutcome> => {
              startHandoff()
              await actOnAttempt(key, async () => {
                if (keptAsCard(key)) await answerCardOrOwe(key, delivery, "transcript_unread")
              })
              return "refused"
            },
          }
        }
        return preparedTurn(
          accept,
          rendered,
          startHandoff,
          frameOptions?.guardWrite,
          acceptingSessionId,
          frameOptions?.waitStart,
        )
      })
    },
    idle: writes.idle,
    observe(event) {
      // The Claude Code session was handed this event before the router was (`startAgentStream`,
      // `./envoy-channel-server`): its turn tracking must not depend on a router existing.
      if (event.kind !== "append") return
      const line = lineOf(event.uuid)
      if (event.message.type === "user") takeUserRow(line)
      // A cannot-tell answer resting on the attempt's own row, as where a sync found that row
      // missing when its write settled and it lands later, or where the row landing rested a
      // posted answer on it (`UserTurnState.nativeRow`), is superseded by a sync that finds the
      // row durable (`supersedeCannotTell`), which proves Claude Code has the Send, so its take is
      // recorded as the live path records it. Beside a bridge that takes receipts, which syncs the
      // rows itself, the Send's own row supersedes such an answer, and the bridge's take then
      // posts the write receipt (`supersedeByOwnRow`); a watched Send's row proves no write, and
      // only its settled line does (`settledWatch`).
      if (state.kind === "record") {
        const superseded = state.cannotTellRow(event.uuid)
        if (superseded !== undefined) void supersedeCannotTell(state, superseded)
      } else if (event.message.type === "user") {
        const superseded = state.cannotTellRow(line)
        if (superseded !== undefined) supersedeByOwnRow(state, superseded)
      }
      // A row its writer names as a Dispatch message is that message: the prompt the composer
      // took for a person's Send, and the card a person's Send arrived as, which the mod stamps
      // in a terminal session and the pane's inbox names in a pane, from the card's delivery
      // and never from its words (`../hooks/mod-protocol.ts`, `ModEvent`'s `dispatchMessageId`).
      if (event.dispatchMessageId !== undefined) {
        record(event.uuid, event.dispatchMessageId, "identity")
        return
      }
      // A composer row belongs to Dispatch only when the mod matched the armed marker.
      if (!inPane && event.origin.kind === "composer") return
      const { message } = event
      if (message.type !== "user" && message.role !== "user") return
      // Every row is read as the text it carries. A command a person sent writes no row that
      // is theirs - Claude Code echoes the command it ran, in a row the live view draws
      // nothing of (`./agent-stream-claude`, `runsCommandRow`) - so nothing here waits for one
      // and nothing tags one.
      //
      // A row and a body are compared by the shared line rule (`comparableLines`,
      // `@legion/contracts`), each side joined back into one string to match on. A message
      // carrying a picture reaches the session as its text and one image block per picture
      // (`claudeContentBlocks`), and the row it becomes holds the text alone - either as the
      // person wrote it, markdown and all (measured on 2.1.310:
      // `/legion/scratch/tmp/i3-k5-pane/config/projects/-legion-scratch-tmp-i3-k5-pane-cwd/f376a3a9-6e75-461b-806b-22dea4e83ddf.jsonl:121`),
      // or with the markdown gone, as the live view measured it, since the picture is a block
      // of its own and no longer a word of the text. Taking the markdown off both sides
      // recognises the row either way, so the message is tagged with its Dispatch id and the
      // page shows it once. Both sides here are this session's own, which is why both are read
      // by the rule alone: the page reads a stored body by this same rule and so must not
      // drift from it, but it reads the streamed row - a frame any client of the bus can
      // publish - by a check of its own first (`turnSaysBody` and `rowLines`,
      // `packages/dispatch/web/src/features/agent-view/conversation.ts`).
      // In a Legion pane whose bridge writes a Send's line under the line's own row id
      // (`AwaitedRow.uuid`), or hands it over again under one of its own (`lineOf`), only a row of
      // that id is that Send's row, tagged as its message and the bridge's evidence of its write,
      // which `written` weighs, whatever the row says. A row of another id that says the same
      // words is not that Send's, and the same words do not make it the same message: it can be
      // another attempt's, or another message's, which the session tags by its own record
      // (`UserTurnState.messageOf`). A released bridge, which takes no receipts, writes each line
      // under an id of its own, so in its pane (`paneWordsTake`), as where the mod wrote the row,
      // the words decide, only for a row not recorded as a message already, and only for a Send
      // whose write's answer named no row: the mod's "prompt", or the bridge's taken
      // (`takeByWords`).
      const recorded = state.messageOf(event.uuid) !== undefined
      const index = awaited.findIndex((row) => row.uuid === line)
      if (index >= 0) takeAwaited(index, event.uuid, "identity")
      // A user row no line matched can be one the bridge handed over again under a row id of its
      // own, which the line's take names only later (`rehanded`).
      else if (
        receiptBridge &&
        line === event.uuid &&
        message.type === "user" &&
        event.door !== "tool-result"
      ) {
        rememberUnmatched(event.uuid)
      } else if (!recorded) {
        takeByWords(event.uuid, () => wordsKey(rowText(message.content)))
      }
    },
    heldRow: (row) => held.find((entry) => entry.row === row)?.decided.promise,
  }
}

/** Whether a Stop may withdraw the attempt `key` names in a Codex session, by the facts its turn
 *  state keeps (`UserTurnRouter.canWithdraw`): no native write recorded or unknown, no receipt
 *  confirmed, no command past queued or with its reply pending, and no Send of it the host
 *  `holds`. */
export function stateMayWithdraw(state: UserTurnState, key: string, holds: boolean): boolean {
  const command = state.command(key)
  return (
    !state.nativeWritten(key) &&
    !state.nativeUnknown(key) &&
    !state.receiptConfirmed(key) &&
    (command === undefined || command === "queued") &&
    !state.commandReplyPending(key) &&
    !holds
  )
}

/** Why the frame of the Send `key` names hands nothing to Claude Code
 *  (`UserTurnState.nativeUnknown`). */
function nativeUnknownReason(state: UserTurnState, key: string): Error {
  if (state.leftUnknownByStop(key)) {
    return new Error(
      "a Stop left this attempt unknown: this session's transcript read failed, and the line the Legion bridge withdrew may be another attempt's of this message",
    )
  }
  if (state.kind === "receipt" && state.legacyUnknown(key)) {
    return new Error(
      "the Legion bridge's row or answer of this message carries only the message's id, which cannot be tied to this attempt",
    )
  }
  // A record whose write is neither unknown nor unread waits only for its cannot-tell bound.
  if (!state.nativeUnknown(key)) {
    return new Error(
      "whether Claude Code has this Send cannot be told, and its cannot-tell reply waits for the Send's bound",
    )
  }
  return new Error(
    state.writeUnknown(key)
      ? "the Legion bridge's answer to this attempt's line provides no native-write proof: it held the line back for a row or line of this message an earlier release wrote, explicitly never wrote the Send because its pre-snapshot transcript read reached its bound, or wrote it and no read of the transcript has confirmed it"
      : "this session's transcript has not been read since the restore",
  )
}

/** Whether Dispatch's `thread` of the message `messageId` holds that one attempt of it and no
 *  other, to every session. A thread that does not hold the message, holds no attempt of it, or
 *  holds another attempt alone proves nothing. */
function threadHoldsOnly(
  thread: MessageRead,
  { messageId, attempt }: { readonly messageId: string; readonly attempt: number },
): boolean {
  const message = threadMessage(thread, messageId)
  const attempts = new Set((message?.deliveries ?? []).map((delivery) => delivery.attempt))
  return attempts.size === 1 && attempts.has(attempt)
}

/** The answer to a returned command, which never runs again. A host that never runs a `/` Send
 *  answers with its refusal (`UserTurnRouter.commandRefusal`), whatever the command's state. On
 *  any other host, one that never started was not sent, and one a restart interrupted has no
 *  known outcome. A closed relay (`./envoy-channel-server`) and a restart
 *  (`recoverCommandReplies`) answer in these words. */
export function commandRecoveryAnswer(
  status: ReturnType<UserTurnState["command"]>,
  refusal: CommandRefusalReply | undefined,
): DeliveryReplyArgs {
  if (refusal !== undefined) return refusal
  return status === "interrupted"
    ? { body: INTERRUPTED_COMMAND_REPLY }
    : { body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" }
}

/** Whether a recovered command answer records the take of its message. A recovered answer records
 *  the take its live final reply would, so the host's refusal and the interrupted answer record
 *  it, and the not-sent answer records none because its `not_sent` outcome lists the message. */
export function commandRecoveryTakes(answer: DeliveryReplyArgs): boolean {
  return answer.command_outcome !== "not_sent"
}

/** A restart retries missing command replies, never the command itself. Stored replies win, and
 *  a command a Stop withdrew settles with no reply (`UserTurnState.settleCommand`). Each reply is
 *  one action on its attempt's owner (`recoverOnAttempt`): one whose attempt another action holds
 *  waits its turn without holding up the pass, `log` says so (`logQueuedRecovery`), and it reads
 *  the command's state when its turn comes. Once the reply posted or landed (`postThenRecordTake`),
 *  it records the take of the message under `actorId`, the session that accepted the attempt,
 *  where `commandRecoveryTakes` says the reply records one. */
export async function recoverCommandReplies(
  options: Pick<UserTurnRouterOptions, "state" | "dispatch" | "taken" | "warn" | "log">,
  refusal: CommandRefusalReply | undefined,
  actorId: string,
): Promise<void> {
  for (const [key] of options.state.unansweredCommands()) {
    // A withdrawn command has no command reply. Leave its reservation to the withdrawal's
    // recovery below rather than coalescing that recovery behind a command-only no-op.
    if (options.state.withdrawal(key) !== undefined) continue
    const parsed = parseAttemptKey(key)
    if (parsed === undefined) continue
    const { messageId: id, attempt } = parsed
    await recoverOnAttempt(
      key,
      async () => {
        try {
          await options.state.settleCommand(key, async () => {
            const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
            if (dispatch === undefined) return false
            const answer = commandRecoveryAnswer(options.state.command(key), refusal)
            await postThenRecordTake(
              () =>
                dispatch.deliveryReply("message", id, {
                  actor: { kind: "session", id: actorId },
                  attempt,
                  ...answer,
                }),
              () => {
                if (commandRecoveryTakes(answer)) {
                  void options.taken({ sessionId: actorId, messageId: id })
                }
              },
            )
            return true
          })
        } catch (error) {
          options.warn(`could not recover a command reply: ${messageFor(error)}`)
        }
      },
      (step) => logQueuedRecovery(options.log, step),
    )
  }
}
