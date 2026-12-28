import { createHash } from "node:crypto"
import { comparableLines, type MessageDelivery, type MessageRead } from "@legion/contracts"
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
  DispatchWriteLandedError,
  stillRunningText,
  writeOutcomeUnknown,
  writeStillRunning,
} from "@legion/envoy-client/dispatch-http"
import { pictureAddresses } from "@legion/envoy-client/dispatch-pictures"
import { messageFor } from "@legion/envoy-client/errors"
import { readInboundCard } from "@legion/envoy-client/inbound-card"
import { lostAnswers } from "@legion/envoy-client/lost-answer"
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
import {
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
  type ModRecordState,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import { CLAUDE_EFFORT_LEVELS, CLAUDE_PROVIDER, listedModels } from "./agent-stream-claude"
import { AGENT_STREAM_CALL_TIMEOUT_MS } from "./agent-stream-runner"
import {
  type CannotTellCause,
  type CardInput,
  type CommandInput,
  cannotTellWaits,
  type DecideInput,
  type Decision,
  decide,
  type FrameAnswer,
  type Live,
  nothingWritten,
  owedUnknownMark,
  postedUnknownMark,
  supersedesCannotTell,
  type WriteClass,
} from "./attempt-record"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { claudeMidTurnMessage } from "./claude-rows"
import {
  type NativeSendText,
  ROW_SYNC_WAIT_MS,
  TranscriptRowMissingError,
} from "./claude-transcript"
import type { ChannelNotificationOutcome } from "./envoy-channel-server"
import type { InboxTakenReport } from "./inbox-taken-report"
import { attemptOfInboxRow } from "./inbox-uuid"
import {
  type InboxDrop,
  InboxDropError,
  type InboxHold,
  InboxLegacyConflictError,
  type InboxNotifier,
  InboxNotTakenError,
  InboxRowUnsavedError,
  InboxUnansweredError,
  inboxLineUUID,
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

const ACCEPT_TIMEOUT_MS = 10_000

export const HANDOFF_ROUTE_RECHECK_MS = 10 * 60_000

const DISPATCH_RETRY_MS = 1_000
const DISPATCH_RETRY_MAX_MS = 30_000
const PICTURES_TIMEOUT_MS = 20_000

export const COMMAND_WAITING_MS = 10_000

export const COMMAND_WAITING_VARIABLE = "CLAUDE_ENVOY_COMMAND_WAITING_MS"

export const AWAITED_ROWS_MAX = WITHDRAWABLE_MESSAGE_LIMIT + 1

const UNMATCHED_ROWS_MAX = 64
const UNMATCHED_ROW_MS = 60 * 60_000

const ANSWERED_DELIVERIES_MAX = 64

export const TAKE_WAIT_RECOVERS = 1

const HANDLED_SEND_CLOCK_ALLOWANCE_MS = 2_000

function holdsLines(row: readonly string[], send: readonly string[]): boolean {
  for (let start = 0; start + send.length <= row.length; start++) {
    if (send.every((line, index) => row[start + index] === line)) return true
  }
  return false
}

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

export function commandPrintedNothing(command: string): string {
  return `${command} ran in this session and printed nothing.`
}

export function modelPicked(model: string): string {
  return `The session's model is now ${model}.`
}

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

const CLAUDE_MODEL_SET = "Set model to "

const NOTICE_NAME = String.raw`(?:[A-Za-z0-9._:/@[\]-]+…?|\(unrecognized model name\))`

const CLAUDE_MODEL_SUBSTITUTED = new RegExp(
  String.raw`^Model "${NOTICE_NAME}" is restricted by your organization's settings\. Using ${NOTICE_NAME} instead\.$`,
)

export function thinkingPicked(effort: ModEffort): string {
  return `The session's thinking level is now ${effort}.`
}

export function acceptLanded(messageId: string, error: DispatchWriteLandedError): string {
  return `Dispatch recorded this session's accept of message ${messageId} and gave no copy of its answer (${error.message}), so no turn or card follows; the delivery waits for recovery`
}

export function nativeWritesUnread(error: unknown): string {
  return `could not read native writes from this session's transcript (${messageFor(error)}); its restored messages wait for a later read`
}

export const STOP_WITHDREW_SEND =
  "Claude Code did not run this message: a Stop withdrew it before it reached the session. Send it again to run it."

export const NATIVE_WRITE_UNKNOWN_REPLY =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice."

export const NATIVE_WRITE_REFUSED_REPLY =
  "Claude Code did not run this message: the session never took it. Send it again to run it."

export const GIVEN_UP_REPLIES: Readonly<Record<InboxDrop, string>> = {
  hook: "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it.",
  prompt_check:
    "Claude Code did not run this message: it refused it before the turn began. Send it again to run it.",
}

export function bridgeWithdrewReply(reason: string): string {
  return `Claude Code did not run this message: the Legion bridge withdrew it (${reason}). Send it again to run it.`
}

export function replyReasonUnacknowledged(key: string, reason: string): string {
  return `Dispatch's answer to the error reply of attempt ${key} does not acknowledge its reason ${reason}: that Dispatch settled the attempt failed, as it settles every error reply`
}

function settledBefore(answer: DeliveryReplyAnswer, error: string): boolean {
  return (
    answer.state === undefined ||
    answer.reply_id != null ||
    answer.withdrawn_at != null ||
    (answer.state === "failed" && answer.write_receipt_expired_at == null && answer.error !== error)
  )
}

function waitSinceOf(waitStart: string | undefined, fallback: number): number {
  const since = waitStart === undefined ? Number.NaN : Date.parse(waitStart)
  return Number.isNaN(since) ? fallback : since
}

export function recoveryQueuedLine(step: Pick<QueuedRecovery, "key">): string {
  return `the recovery of attempt ${step.key} waits behind another action on that attempt`
}

export function recoveryEndedLine(step: Pick<QueuedRecovery, "key">): string {
  return `the recovery of attempt ${step.key} that waited has ended`
}

export function logQueuedRecovery(
  log: ((text: string) => void) | undefined,
  step: QueuedRecovery,
): void {
  log?.(recoveryQueuedLine(step))
  void step.ended.then(() => log?.(recoveryEndedLine(step)))
}

class ReplyNotRecordedError extends Error {
  override readonly name = "ReplyNotRecordedError"

  constructor(messageId: string, cause: unknown) {
    super(
      `a reply to message ${messageId} was posted, and this session could not record that Dispatch holds it — ${messageFor(cause)}`,
      { cause },
    )
  }
}

function eventFrame(envelope: RenderInboundResult["envelope"]): NonNullable<DecideInput["frame"]> {
  return envelope?.event_id === undefined ? {} : { eventId: envelope.event_id }
}

function threadMessage(thread: MessageRead, messageId: string): MessageRead["message"] | undefined {
  return thread.message.id === messageId
    ? thread.message
    : thread.replies?.find((reply) => reply.id === messageId)
}

function threadAttemptOf(thread: MessageRead, messageId: string, attempt: number): MessageDelivery {
  const delivery = threadMessage(thread, messageId)?.deliveries?.find(
    (each) => each.attempt === attempt,
  )
  if (delivery === undefined) {
    throw new Error(`Dispatch's read of message ${messageId} holds no attempt ${attempt}`)
  }
  return delivery
}

async function threadAttempt(
  dispatch: DispatchClient,
  messageId: string,
  attempt: number,
  actorId: string,
): Promise<MessageDelivery> {
  return threadAttemptOf(await dispatch.getMessageThread(messageId, actorId), messageId, attempt)
}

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

function deliverySettled(delivery: MessageDelivery): boolean {
  const present = (value: string | null | undefined): boolean =>
    value !== undefined && value !== null
  return (
    present(delivery.withdrawn_at) ||
    present(delivery.reply_id) ||
    (delivery.state === "failed" && !present(delivery.write_receipt_expired_at))
  )
}

export function takeWithdrawn(messageId: string): string {
  return `Dispatch refused the take of message ${messageId} because a Stop of this session withdrew it; it is dropped, neither a turn nor a card`
}

/** The handoff of a post whose take Dispatch refused because a Stop of this session withdrew it:
 *  the session dropped the post at that Stop, so nothing reaches Claude Code or Codex. */
export function withdrawnTurn(startHandoff: () => void): PreparedUserTurn {
  return {
    handoff: () => {
      startHandoff()
      return Promise.resolve("withdrawn" as const)
    },
  }
}

function routeAbsent(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    error.status === 404 &&
    error.code === "NO_ROUTE"
  )
}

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
  if (writeOutcomeUnknown(error)) {
    return `a reply to message ${messageId} may or may not have been posted — ${messageFor(error)}`
  }
  return `a reply to message ${messageId} was not posted — ${messageFor(error)}`
}

export function btwAnswerWarning(messageId: string, error: unknown): string {
  if (writeStillRunning(error)) {
    return `a BTW answer to message ${messageId} ${stillRunningText(error.running.told)} on Dispatch under key ${error.key}; nothing more is posted`
  }
  if (error instanceof DispatchWriteLandedError) {
    return `a BTW answer to message ${messageId} landed on Dispatch, which gave no copy of its answer — ${error.message}`
  }
  if (writeOutcomeUnknown(error)) {
    return `a BTW answer to message ${messageId} may or may not have been posted — ${messageFor(error)}`
  }
  return `a BTW answer to message ${messageId} was not posted — ${messageFor(error)}`
}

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

interface AwaitedRow {
  readonly body: string
  readonly messageId: string
  readonly end: PromiseWithResolvers<PersonWriteEnd>
  readonly key: string
  readonly uuid?: string
  readonly written?: () => Promise<void>
  readonly order: number
  readonly words: string
  readonly since: number
  answeredAt?: number
}

interface HeldRow {
  readonly row: string
  readonly words: string
  readonly expected: number
  readonly decided: PromiseWithResolvers<void>
}

export type TellSession = (notice: string, sessionId: string) => void

export interface UserTurnRouterOptions {
  readonly sessionId: () => string
  readonly taken: (take: TakenMessage) => Promise<void>
  readonly state: UserTurnState
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: (
    target: DeliveryReplyTarget,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
  ) => Promise<DeliveryReplyAnswer | undefined>
  readonly inbox?: InboxNotifier
  readonly refreshSettings: () => void
  readonly warn: (text: string) => void
  readonly log?: (text: string) => void
  readonly stopsSettled?: () => Promise<void>
  readonly tell?: TellSession
  readonly commandWaitingMs?: number
  readonly nativeSends?: () => Promise<readonly NativeSendText[]>
  readonly retryAfter?: (retry: () => void, ms: number) => void
  readonly signal?: AbortSignal
}

export interface UserTurnMod<Effort> {
  readonly connected: () => boolean
  readonly deliver: (turn: {
    readonly text: string
    readonly messageId: string
    readonly attempt: number
    readonly content: readonly ModContentBlock[]
    readonly eventId?: string
    readonly failed: (error: unknown) => void
    readonly recordRecovered: (uuid: string) => Promise<void>
    readonly recorded: (record: ModRecordState) => void
    readonly waits: () => void
  }) => Promise<string | undefined>
  readonly turnRefused: (error: unknown) => error is Error
  readonly fork: (question: string) => Promise<string>
  readonly pickModel: (value: string, inPane: boolean) => Promise<string>
  readonly effort: (value: string) => Effort | undefined
  readonly setEffort: (effort: Effort) => Promise<Effort | null>
  readonly effortSet: (effort: Effort) => string
  readonly runCommand: (name: string, value: string, body: string) => Promise<string>
  readonly commandRefused: (name: string, output: string) => boolean
  readonly errorOutcome: (error: unknown) => DeliveryReplyArgs["command_outcome"]
}

type PersonWriteEnd = "taken" | "withdrawn" | "nak"

type PersonWriteOutcome =
  | ChannelNotificationOutcome
  | "withdrawn"
  | "refused"
  | { readonly settlement: Promise<PersonWriteEnd> }

interface WriteRefusal {
  readonly nothing: boolean
  readonly covered: boolean
}

interface OwedHandoffRecord {
  step(): Promise<"handed" | "refused" | "held">
  pause(): Promise<void>
}

const RECORD_HELD: unique symbol = Symbol("the handoff record holds the frame")

const withdrawnOutcome = (reason: string): PersonWriteOutcome =>
  reason === "" ? "withdrawn" : { outcome: "withdrawn", reason }

type GuardPersonWrite = (write: () => Promise<PersonWriteOutcome>) => Promise<PersonWriteOutcome>

interface PrepareOptions {
  readonly frame?: UserTurnAcceptFrame | undefined
  readonly guardWrite?: GuardPersonWrite
  readonly waitStart?: string
  readonly handoffEnds: Promise<unknown>
}

export type PreparedUserTurn =
  | { readonly acceptedKind: "command"; readonly handoff: () => void }
  | {
      readonly acceptedKind?: "plain"
      readonly unconfirmedWrite?: boolean
      readonly handoff: () => void | Promise<void> | Promise<PersonWriteOutcome>
    }

function handsNothing(startHandoff: () => void): PreparedUserTurn {
  return {
    handoff: (): Promise<PersonWriteOutcome> => {
      startHandoff()
      return Promise.resolve("refused")
    },
  }
}

export interface CommandRefusalReply {
  readonly body: string
  readonly command_outcome: "refused"
}

export type WithdrawalAsk = { readonly restored: { readonly movedReply: boolean } }

export interface UserTurnRouter {
  recover(): Promise<void>
  readonly commandRefusal: CommandRefusalReply | undefined
  holdsAttempt(key: string): boolean
  canWithdraw(key: string, asked?: WithdrawalAsk): boolean
  coverHanded(): Promise<void>
  prepare(
    rendered: RenderInboundResult,
    checkRecipient: () => void,
    startHandoff: () => void,
    options?: PrepareOptions,
  ): Promise<PreparedUserTurn | undefined>
  withdrawalCandidate?(rendered: RenderInboundResult): DispatchDelivery | undefined
  lateWatched?(messageId: string): readonly string[]
  cannotTellPosting?(key: string): boolean
  withdrawnLate?(messageId: string, reason: string): boolean
  answerGivenUp?(delivery: DispatchDelivery, drop: InboxDrop): Promise<boolean>
  answerCardCannotTell?(delivery: DispatchDelivery): Promise<boolean>
  observe(event: ModEvent): void
  heldRow?(row: string): Promise<void> | undefined
  idle(): Promise<void>
}

export function pendingWrites(): {
  readonly track: (write: Promise<void>) => Promise<void>
  readonly idle: () => Promise<void>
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
      for (;;) {
        const queued = state.idle()
        await writes.idle()
        await queued
        if (writes.pending() === 0 && state.idle() === queued) return
      }
    },
  }
}

function notKept(error: unknown): string {
  return `could not keep a Dispatch message that waits for the running turn — ${messageFor(error)}`
}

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

function wordsKey(text: string): string {
  return createHash("sha256").update(comparableLines(text).join("\n")).digest("hex")
}

function rowText(content: readonly ModContentBlock[]): string {
  const pieces: string[] = []
  for (const block of content) {
    const text = block["text"]
    if (block.type === "text" && typeof text === "string") pieces.push(text)
  }
  return pieces.join("\n")
}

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

function pickedEffort(value: string): ModEffort | undefined {
  const named = CLAUDE_EFFORT_LEVELS.find((level) => level === value)
  if (named !== undefined) return named
  const number = Number(value)
  return value !== "" && Number.isFinite(number) ? number : undefined
}

function modWriteClass(error: unknown): WriteClass {
  if (error instanceof ModRequestNotSentError) return "nothing"
  return error instanceof Error ? writeClass(error) : "maybe"
}

export function createModUserTurnRouter<Effort>(
  options: UserTurnRouterOptions,
  mod: UserTurnMod<Effort>,
): UserTurnRouter {
  const { reply, state, warn } = options
  const rowRecipient = options.sessionId()
  const inPane = options.inbox !== undefined
  const inboxRows = options.inbox?.rows
  const receiptBridge = state.kind === "receipt"
  if (receiptBridge) state.leaveRowSyncToBridge()
  const paneWordsTake = inPane && !receiptBridge && inboxRows === "message"
  const waitingMs = options.commandWaitingMs ?? COMMAND_WAITING_MS
  const shownPictures = new Set<string>()
  const awaited: AwaitedRow[] = []
  let expectations = 0
  const writingSends = new Set<AwaitedRow>()
  const uncheckedMarks = new Set<AwaitedRow>()
  const held: HeldRow[] = []
  const ended = new Map<AwaitedRow, CannotTellCause>()
  const unmatched = new Map<string, number>()
  const answered = new Set<string>()
  const lost = lostAnswers((notice, sessionId) => options.tell?.(notice, sessionId))
  const cannotTell = new Set<string>()
  const takenReports = new Map<string, InboxTakenReport>()
  const takenPosted = new Set<string>()
  const acceptedBy = new Map<string, string>()
  let recovering: Promise<void> | undefined
  let recoverAgain = false
  let handoffRouteAbsentAt: number | undefined
  let handoffRouteRefusedSince: number | undefined
  const handoffRouteServed = (): boolean =>
    handoffRouteAbsentAt === undefined ||
    state.now() - handoffRouteAbsentAt >= HANDOFF_ROUTE_RECHECK_MS
  const retryAfter = options.retryAfter ?? retryWithTimer
  const retrySchedule = (): (() => Promise<void>) => {
    let wait = DISPATCH_RETRY_MS
    return () => {
      const waited = Promise.withResolvers<void>()
      if (options.signal?.aborted === true) return waited.promise
      retryAfter(() => {
        if (options.signal?.aborted !== true) waited.resolve()
      }, wait)
      wait = Math.min(wait * 2, DISPATCH_RETRY_MAX_MS)
      return waited.promise
    }
  }
  const receiptActor = (key: string): string =>
    acceptedBy.get(key) ??
    [...lateWrites.values()].find((late) => late.key === key)?.actor ??
    options.sessionId()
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
            if (!state.canRecover(key) && !state.receiptConfirmed(key) && !state.handled(key)) {
              await state.handle(key)
            }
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
      handedOver: (hold) => recordHandoff(state, hold),
    })
  }

  const askHandoffRecord = async (attempt: {
    readonly messageId: string
    readonly attempt: number
  }): Promise<{ readonly refusal: unknown } | undefined> => {
    const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
    if (dispatch === undefined) throw new Error("Dispatch is not configured to record a handoff")
    const started = Date.now()
    try {
      await dispatch.recordMessageDeliveryHandoff(attempt.messageId, attempt.attempt, {
        actor: {
          kind: "session",
          id: receiptActor(handledAttemptKey(attempt.messageId, attempt.attempt)),
        },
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

  const owedHandoffRecord = (
    attempt: { readonly messageId: string; readonly attempt: number },
    key: string | undefined,
    owed: () => boolean,
  ): OwedHandoffRecord => {
    const send = `the Send of attempt ${attempt.attempt} of message ${attempt.messageId}`
    const pause = retrySchedule()
    let held = false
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
        if (routeAbsent(asked.refusal)) handoffRouteRefusedSince ??= state.now()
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
      if (routeAbsent(refusal)) {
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

  const recordHandoff = async (
    receipts: ReceiptTurnState,
    hold: InboxHold,
  ): Promise<"refused" | undefined> => {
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
    if (receipts.handoffRefused(id)) return "refused"
    const record = owedHandoffRecord(
      attempt,
      key,
      () => key !== undefined && state.handoffOwed(key),
    )
    for (;;) {
      const step = await record.step()
      if (step === "handed") return undefined
      if (step === "refused") break
      await record.pause()
    }
    await actOnAttempt(id, () => receipts.refuseHandoff(id))
    return "refused"
  }

  const clearHandoff = async (records: RecordTurnState, key: string): Promise<boolean> => {
    const attempt = parseAttemptKey(key)
    if (attempt === undefined) return true
    try {
      const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
      if (dispatch === undefined) throw new Error("Dispatch is not configured to clear a handoff")
      await dispatch.clearMessageDeliveryHandoff(attempt.messageId, attempt.attempt, {
        actor: { kind: "session", id: receiptActor(key) },
      })
    } catch (error) {
      if (!routeAbsent(error)) {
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
      const actor = receiptActor(key)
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
    const pause = retrySchedule()
    let held = false
    for (;;) {
      const ended = await actOnAttempt(key, async (): Promise<boolean> => {
        if (takenPosted.has(key) || (late !== undefined && lateWrites.get(hold[1]) !== late)) {
          return true
        }
        try {
          await syncedWrite({
            report: taken,
            delivery: { id: attempt.messageId, attempt: attempt.attempt },
          })
        } catch (error) {
          if (routeAbsent(error)) {
            if (!held) {
              held = true
              warn(
                `Dispatch has no route for the taken receipt of attempt ${key}, as a build older than this plugin's or an older replica during a rolling deploy answers, so the Legion bridge's taken line of it waits unacknowledged, with the receipts connection kept open, and the receipt is asked again until Dispatch takes it: ${messageFor(error)}`,
              )
            }
            return false
          }
          const formRefused =
            error instanceof DispatchServiceError && error.fromDispatch && error.status === 400
          if (!refusedForGood(error) && !formRefused) throw error
          warn(
            `Dispatch refused the taken receipt of attempt ${key} for good, so the Legion bridge's taken line of it is acknowledged with none posted: ${messageFor(error)}`,
          )
          return true
        }
        rememberBounded(takenPosted, key, ANSWERED_DELIVERIES_MAX)
        return true
      })
      if (ended) return
      await pause()
    }
  }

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

  const settledHold = (hold: InboxHold): void => {
    const key = settledAttempt(hold)
    const attempt = key === undefined ? undefined : parseAttemptKey(key)
    if (key === undefined || attempt === undefined) {
      throw new Error(
        `the settled line of delivery ${hold[0]} names no attempt: its uuid ${hold[1]} matches no saved reservation and carries no attempt number`,
      )
    }
    void syncedWrite({ taken: { sessionId: rowRecipient, messageId: attempt.messageId }, key })
    const actor = receiptActor(key)
    void nativeWrite(key, () => confirmAs(actor, attempt.messageId, attempt.attempt)).catch(
      (error: unknown) =>
        warn(`could not confirm the native write of attempt ${key}: ${messageFor(error)}`),
    )
  }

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

  const persistLateWrites = (): Promise<void> =>
    state.kind === "receipt"
      ? state.saveLateWrites(
          [...lateWrites].map(
            ([uuid, { key, actor, row, take }]): LateWrite => ({ key, uuid, actor, row, take }),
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

  const settledWatch = (uuid: string, late: LateWatch): void => {
    if (!late.row) {
      late.row = true
      record(state.rowUuid(late.key) ?? uuid, late.messageId, "identity", late.key)
    }
    if (state.receiptConfirmed(late.key)) postLateWrite(uuid, late)
    else saveLateWrites()
  }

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

  const lineOf = (row: string): string => {
    const key = state.rowUuidAttempt(row)
    const attempt = key === undefined ? undefined : parseAttemptKey(key)
    return attempt === undefined || inboxRows === undefined
      ? row
      : inboxLineUUID(attempt, inboxRows)
  }

  const takeUserRow = (line: string): void => {
    state.nativeRow(line)
    takeWrittenEvidence()
    lateRow(line)
  }

  const takeAwaited = (index: number, row: string, link: RowLink): void => {
    const taken = endRow(index, "taken")
    if (taken === undefined) return
    record(row, taken.messageId, link, taken.key)
    void taken
      .written?.()
      .catch((error: unknown) => warn(`could not confirm a native write: ${messageFor(error)}`))
  }

  const writersOf = (words: string): AwaitedRow[] =>
    [...writingSends, ...uncheckedMarks].filter(
      (send) => send.words === words && state.withdrawal(send.key) === undefined,
    )

  const awaitedByWords = (send: AwaitedRow): boolean => send.uuid === undefined || paneWordsTake

  const takesByWords = (send: AwaitedRow): boolean =>
    awaitedByWords(send) && !ended.has(send) && state.withdrawal(send.key) === undefined

  const takePrompted = (row: string, words: string, expected: number): boolean => {
    const index = awaited.findIndex(
      (send) => takesByWords(send) && send.order <= expected && send.words === words,
    )
    if (index < 0) return false
    takeAwaited(index, row, "words")
    return true
  }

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

  const savingLinks = (row: string, saving: Promise<void>): void => {
    void saving.catch((error: unknown) => {
      warn(`could not save the Sends the held row ${row} is linked to: ${messageFor(error)}`)
    })
  }

  const lateOf = (words: string): AwaitedRow[] =>
    [...lateAnswered.values()].filter(
      (send) =>
        send.words === words &&
        state.kind === "record" &&
        state.record(send.key)?.state === "handed",
    )

  const isLate = (send: AwaitedRow): boolean => lateAnswered.get(send.key) === send

  const inFlight = (words: string): AwaitedRow[] =>
    [
      ...new Set([
        ...awaited.filter((send) => takesByWords(send) && send.words === words),
        ...writersOf(words),
        ...lateOf(words),
      ]),
    ].sort((a, b) => a.order - b.order)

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

  const endUntold = async (): Promise<void> => {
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

  const frameAnswers = new Map<string, () => Promise<unknown>>()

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
        await state.coverPastBound(send.key)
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

  const rememberUnmatched = (row: string): void => {
    const now = state.now()
    for (const [seen, at] of unmatched) {
      if (now - at <= UNMATCHED_ROW_MS) break
      unmatched.delete(seen)
    }
    rememberBoundedEntry(unmatched, row, now, UNMATCHED_ROWS_MAX)
  }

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

  const savedOutcome = (key: string): SavedSendOutcome | undefined =>
    savedSendOutcome({
      written: state.nativeWritten(key),
      confirmed: state.receiptConfirmed(key),
      held: holdsAttempt(key),
    })

  const liveOf = (records: RecordTurnState, key: string): Live => ({
    holds:
      holdsAttempt(key) ||
      (records.record(key)?.links ?? []).some((row) => held.some((entry) => entry.row === row)),
    syncing: records.rowSyncing(key),
    restoreReadPending: records.transcriptUnread(key),
    handing: records.handing(key),
  })

  const commandOf = (key: string): CommandInput => ({
    state: state.command(key) ?? "none",
    replyPending: state.commandReplyPending(key),
  })

  const cardOf = (key: string): CardInput =>
    keptAsCard(key) ? "kept" : state.cardReply(key) === undefined ? "none" : "answer-owed"

  const replyHeld = (key: string): boolean => {
    if (awaited.some((row) => row.key === key && takesByWords(row))) return true
    if ([...uncheckedMarks].some((mark) => mark.key === key)) return true
    if (
      state.kind === "receipt" &&
      state
        .inboxHolds()
        .some((hold) => lateWrite(hold) === undefined && settledAttempt(hold) === key)
    ) {
      return true
    }
    const since = state.kind === "record" ? state.record(key)?.since : state.unknownSince(key)
    return since !== undefined && state.now() < since + UNKNOWN_SEND_BOUND_MS
  }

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
      replyHeld: replyHeld(key),
    })
  }

  const frameOf = (key: string, frame: DecideInput["frame"]): FrameAnswer =>
    state.kind === "record"
      ? decisionOf(state, key, undefined, frame).frame
      : decide({ receipts: state.receiptFacts(key), holds: holdsAttempt(key) }).frame

  const awaitWordsOfUncovered = (records: RecordTurnState, key: string): void => {
    const record = records.record(key)
    const live = liveOf(records, key)
    if (inPane || record?.state !== "handed" || (record.links?.length ?? 0) > 0) return
    if (live.holds || live.restoreReadPending || !replyHeld(key)) return
    awaitWordsOf(key)
  }

  const savePromptTaken = async (records: RecordTurnState, key: string): Promise<void> => {
    if (records.record(key)?.state === "prompt-taken") await records.promptTaken(key)
  }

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
      end: Promise.withResolvers<PersonWriteEnd>(),
      order: ++expectations,
      since,
    }
    awaited.push(row)
    while (awaited.length > AWAITED_ROWS_MAX) awaited.shift()?.end.resolve("nak")
    return row
  }

  const endRow = (index: number, end: PersonWriteEnd): AwaitedRow | undefined => {
    if (index < 0) return undefined
    const [row] = awaited.splice(index, 1)
    row?.end.resolve(end)
    return row
  }

  const forgetRow = (row: AwaitedRow): void => {
    const index = awaited.indexOf(row)
    if (index >= 0) awaited.splice(index, 1)
  }

  const lateAnswered = new Map<string, AwaitedRow>()
  const awaitWordsOf = (key: string): void => {
    const row = lateAnswered.get(key)
    if (row === undefined) return
    lateAnswered.delete(key)
    if (!awaited.includes(row)) awaited.push(row)
    while (awaited.length > AWAITED_ROWS_MAX) awaited.shift()
    row.answeredAt = state.now()
  }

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

  const endWait = (key: string): void => {
    if (state.kind !== "record") return
    void writes.track(
      state
        .endWait(key)
        .catch((error: unknown) =>
          warn(
            `could not drop the kept text of Dispatch attempt ${key} — ${messageFor(error)}`,
          ),
        ),
    )
  }

  const takeWrittenEvidence = (): void => {
    for (const key of state.newWrittenEvidence()) {
      const parsed = parseAttemptKey(key)
      if (parsed === undefined) continue
      void writes.take({ sessionId: rowRecipient, messageId: parsed.messageId })
    }
  }

  const recordWithdrawal = async (key: string, reason: string): Promise<void> => {
    await state.withdraw(key, reason)
    const send = awaited.find((each) => each.key === key)
    if (send !== undefined) settleHeld(send.words)
  }

  type ShownWrite =
    | { readonly taken: TakenMessage; readonly key: string | undefined }
    | { readonly watched: LateWatch }
    | {
        readonly report: InboxTakenReport
        readonly delivery: Pick<DispatchDelivery, "id" | "attempt">
      }

  const keepTakes = async (sync: Promise<void>): Promise<void> => {
    try {
      await sync
    } finally {
      takeWrittenEvidence()
    }
  }

  const postWatched = async (late: LateWatch): Promise<void> => {
    if (await state.rowDropped(late.key)) {
      warn(
        `the Legion bridge's settled line of attempt ${late.key} proves no write: a failed fsync may have dropped its transcript row, so no write receipt posts`,
      )
      return
    }
    await late.confirm()
  }

  const postReport = async (
    report: InboxTakenReport,
    delivery: Pick<DispatchDelivery, "id" | "attempt">,
  ): Promise<void> => {
    const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
    if (dispatch === undefined) throw new Error("Dispatch is not configured to record a take")
    await posted(
      delivery,
      dispatch.confirmMessageDeliveryWritten(delivery.id, delivery.attempt, {
        actor: {
          kind: "session",
          id: receiptActor(handledAttemptKey(delivery.id, delivery.attempt)),
        },
        taken: report,
      }),
    )
  }

  const syncedWrite = (write: Promise<void> | ShownWrite): Promise<void> => {
    if ("taken" in write) {
      const taking = writes.take(write.taken)
      if (write.key !== undefined && state.kind === "record") state.takeAnswered(write.key)
      return taking
    }
    if ("watched" in write) return postWatched(write.watched)
    if ("report" in write) return postReport(write.report, write.delivery)
    return keepTakes(write)
  }

  const nativeWrite = (key: string, confirm: () => Promise<void>): Promise<void> => {
    const recorded = state.recordNativeWrite(key)
    void syncedWrite(recorded).catch(() => undefined)
    return actOnAttempt(key, () => syncedWrite(state.settleNativeWrite(key, confirm, recorded)))
  }

  const seenLines = new Map<string, Promise<void>>()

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

  const takeLateRows = (): void => {
    if (state.kind !== "receipt") return
    for (const uuid of [...lateWrites.keys()]) {
      if (state.lateRowRead(uuid)) lateRow(uuid)
    }
  }

  const restoredActor = options.sessionId()
  for (const { key, uuid, actor = restoredActor, row, take } of state.kind === "receipt"
    ? state.lateWrites()
    : []) {
    const attempt = parseAttemptKey(key)
    if (attempt === undefined) continue
    const late: LateWatch = {
      key,
      messageId: attempt.messageId,
      confirm: () =>
        confirmWrite(
          () => options.dispatch(ACCEPT_TIMEOUT_MS),
          actor,
          attempt.messageId,
          attempt.attempt,
        ),
      restored: true,
      actor,
      row,
      take,
    }
    lateWrites.set(uuid, late)
    if (state.receiptConfirmed(key)) rememberBounded(answered, key, ANSWERED_DELIVERIES_MAX)
    postLateWrite(uuid, late)
  }
  takeLateRows()

  const restoredTakes = new Set(
    state.kind === "receipt" ? state.receiptAttempts().filter((key) => state.takePending(key)) : [],
  )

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

  const takeWaitRecovers = new Map<string, number>()

  const passRecovers = (key: string): boolean => {
    if (state.kind !== "receipt" || !state.takePending(key) || !state.nativeWritten(key)) {
      return true
    }
    const passes = takeWaitRecovers.get(key) ?? 0
    if (passes >= TAKE_WAIT_RECOVERS) return false
    takeWaitRecovers.set(key, passes + 1)
    return true
  }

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

  const undecided = new Map<string, () => void>()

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

  const takeUndecided = (key: string): (() => void) => {
    const end = undecided.get(key)
    undecided.delete(key)
    return end ?? (() => undefined)
  }

  const waitingTurn = (
    delivery: DispatchDelivery,
    checkRecipient: () => void,
  ): Promise<AcceptedUserTurnDelivery | "taken" | "withdrawn" | undefined> | undefined => {
    if (state.kind !== "record" || inPane) return undefined
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (state.waiting(key) === undefined) return undefined
    return actOnAttempt(key, async () => {
      checkRecipient()
      const turn = state.waiting(key)
      if (turn === undefined || turn.messageId !== delivery.id) return undefined
      if (state.withdrawal(key) !== undefined) return "withdrawn"
      if (state.receiptConfirmed(key) || (!state.canRecover(key) && state.nativeWritten(key))) {
        await state.endWait(key)
        return "taken"
      }
      if (state.canRecover(key) || state.nativeUnknown(key) || state.record(key) !== undefined) {
        return undefined
      }
      return { delivery, turn, receipt: "legacy" }
    })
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
    (acceptUserTurn({
      actorId,
      ...(inboxReceipts === undefined
        ? {}
        : { bridgeHeld: (from: number, to: number) => inboxReceipts.heldThrough(from, to) }),
      canRecover: state.canRecover,
      checkRecipient,
      dispatch: options.dispatch,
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
        if (refusal.reason === "withdrawn") {
          warn(takeWithdrawn(delivery.id))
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
    }))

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
    const bridgeWritten =
      written !== undefined && receiptBridge && inboxRows === "message"
        ? () => messageTagWrite(state, delivery, written)
        : written
    const takeByAnswer = (): void => {
      void syncedWrite({ taken: { sessionId: acceptingSessionId, messageId: turn.messageId }, key })
    }
    const savedWritten = async (): Promise<void> => {
      await written?.()
      if (confirm !== undefined) void handSeenAgain(key, confirm)
    }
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
    const settleSavedByReceipts = (): "written" | "taken" | undefined => {
      const frame = frameOf(key, eventFrame(envelope))
      if (frame !== "take" && frame !== "taken") return undefined
      startHandoff()
      return frame === "take" ? "written" : "taken"
    }
    const settleSaved = receiptBridge ? settleSavedByReceipts : () => settleSavedByRecords(state)
    const unhand = (records: RecordTurnState): Promise<void> =>
      records.unhand(key).catch((error: unknown) => {
        warn(`could not save attempt ${key} back to reserved: ${messageFor(error)}`)
      })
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
    const postRefusal = (
      records: RecordTurnState,
      reply: string,
      post: () => Promise<unknown>,
    ): Promise<void> =>
      actOnAttempt(key, async () => {
        if (answeredByStop(key)) return
        await replyRecorded(
          key,
          delivery.id,
          reply,
          async () => {
            await post()
            return "posted"
          },
          () => recordAnswerPosted(records, key, { state: "refused" }),
        )
      })
    const refusalOf = async (
      records: RecordTurnState,
      wrote: WriteClass,
      drop?: InboxDrop,
    ): Promise<WriteRefusal> => {
      const nothing = nothingWritten(records.record(key), wrote)
      if (wrote !== "nothing") return { nothing, covered: false }
      if (nothing) {
        await clearHandoff(records, key)
        await records.writeRefused(key, drop).catch((saveError: unknown) => {
          warn(`could not save attempt ${key} refused: ${messageFor(saveError)}`)
        })
      }
      await options.stopsSettled?.()
      return { nothing, covered: records.coveredByStop(key) }
    }
    const settleRefusal = async (
      records: RecordTurnState,
      { nothing, covered }: WriteRefusal,
      drop?: InboxDrop,
    ): Promise<"kept" | "settled" | "open"> => {
      if (!nothing) {
        await keepHanded(records)
        return "kept"
      }
      if (!covered) {
        records.uncover(key)
        return "open"
      }
      await actOnAttempt(key, async () => {
        if (drop === undefined) await records.oweRefusal(key)
        else await records.oweGivenUpReply(key, drop)
        records.uncover(key)
        if (answeredByStop(key)) return
        if (drop !== undefined) await postGivenUpReply(records, delivery, drop)
        else {
          await errorReplyRecorded(delivery, NATIVE_WRITE_REFUSED_REPLY, () =>
            recordAnswerPosted(records, key, { state: "refused" }),
          )
        }
      })
      return "settled"
    }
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
          const frame = decisionOf(records, key, undefined, eventFrame(envelope)).frame
          if (frame !== "hand-over" && frame !== "card") {
            throw new UserTurnAcceptanceUnresolvedError(delivery, nativeUnknownReason(state, key))
          }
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
          await records.handOver(
            key,
            waitSince,
            inboxRows === undefined || paneWordsTake ? wordsKey(turn.body) : undefined,
            envelope?.event_id,
          )
          const withdrawnMeanwhile = state.withdrawal(key)
          if (withdrawnMeanwhile !== undefined) return withdrawnOutcome(withdrawnMeanwhile)
          const handed = records.record(key)
          if (handed !== undefined && handed.state !== "handed") {
            throw new UserTurnAcceptanceUnresolvedError(delivery, nativeUnknownReason(state, key))
          }
          startHandoff()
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
        await state.handOver(key, waitSince)
        const withdrawnMeanwhile = state.withdrawal(key)
        if (withdrawnMeanwhile !== undefined) return withdrawnOutcome(withdrawnMeanwhile)
        startHandoff()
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
        if (state.kind !== "record") throw new Error("a terminal session keeps records")
        let recovered = false
        let waits = false
        let waitingSaved: Promise<void> | undefined
        let dropped = undefined as { readonly error: unknown } | undefined
        const started = await begin((expected) => {
          writingSends.add(expected)
          return mod.deliver({
            waits: () => {
              waits = true
              if (!awaited.includes(expected)) return
              waitingSaved = state.wait(key, turn)
              void waitingSaved.catch(() => undefined)
            },
            content: blocks,
            ...(envelope?.event_id === undefined ? {} : { eventId: envelope.event_id }),
            messageId: turn.messageId,
            attempt: delivery.attempt,
            text: turn.body,
            recorded: (modRecord) => state.modRecorded(key, modRecord),
            recordRecovered: async (uuid) => {
              forgetRow(expected)
              recovered = true
              const landed = state.delivered(uuid, turn.messageId, "identity", key)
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
              dropped = { error }
            },
          })
        })
        if (typeof started !== "object" || !("writing" in started)) return started
        let row: string | undefined
        try {
          row = await started.writing
        } catch (error) {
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
          const refusal = await refusalOf(state, modWriteClass(error))
          if (refusal.nothing) await state.endWait(key)
          forgetRow(started.expected)
          endWrite(started.expected)
          const settled = await settleRefusal(state, refusal)
          if (settled === "settled") return "refused"
          if (settled === "kept") throw error
          if (!(error instanceof ComposerSendRefused)) {
            await unhand(state)
            throw error
          }
          await state.oweRefusal(key)
          const message = error.message
          await postRefusal(state, message, () => postErrorReply(delivery, message))
          return "refused"
        }
        if (dropped !== undefined) {
          const refusal = await refusalOf(state, modWriteClass(dropped.error))
          if (refusal.nothing) await state.endWait(key)
          forgetRow(started.expected)
          endWrite(started.expected)
          const settled = await settleRefusal(state, refusal)
          if (settled === "kept") throw dropped.error
          if (settled === "settled") return "refused"
        }
        if (waits) {
          await waitingSaved?.catch((error: unknown) => {
            warn(notKept(error))
            throw error
          })
          endWrite(started.expected)
          return { settlement: started.expected.end.promise }
        }
        state.uncover(key)
        lateAnswered.delete(key)
        if (row !== undefined) {
          forgetRow(started.expected)
          record(row, turn.messageId, "identity", key)
        }
        const reason = dropped === undefined ? undefined : messageFor(dropped.error)
        const prompted =
          row !== undefined || recovered
            ? undefined
            : reason !== undefined
              ? state.oweRefusal(key).then(() => {
                  const body = typedInputReply(turn.body, { error: reason })
                  if (body === undefined) return
                  void writes.track(
                    postRefusal(state, body, () => postHeld(delivery, { body })).catch(
                      (error: unknown) => {
                        warn(replyWarning(delivery.id, error))
                      },
                    ),
                  )
                })
              : state.promptTaken(key)
        if (dropped === undefined) endWrite(started.expected, row)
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
          if (error instanceof InboxRowUnsavedError && state.kind === "receipt") {
            warn(messageFor(error))
            state.uncover(key)
            takeByAnswer()
            await bridgeTake(state, key, bridgeWritten)
            void syncedWrite({ report: { reason: "row_unsaved" }, delivery }).catch(
              (reportError: unknown) => warn(replyWarning(delivery.id, reportError)),
            )
            for (const address of pictures.shown) shownPictures.add(address)
            return "taken"
          }
          if (error instanceof InboxLegacyConflictError) {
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
                actor: receiptActor(key),
                row,
                take: false,
              })
              saveLateWrites()
            }
          }
          const unanswered =
            error instanceof InboxUnansweredError ||
            (paneWordsTake && error instanceof InboxNotTakenError)
          const drop = error instanceof InboxDropError ? error.drop : undefined
          const refusal =
            state.kind === "record" && !unanswered && !(error instanceof InboxLegacyConflictError)
              ? await refusalOf(state, "nothing", drop)
              : undefined
          forgetRow(started.expected)
          if (paneWordsTake && unanswered && !state.coveredByStop(key)) {
            rememberBoundedEntry(lateAnswered, key, started.expected, AWAITED_ROWS_MAX)
          }
          endWrite(started.expected)
          if (unanswered) {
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
          } else if (state.kind === "record" && refusal !== undefined) {
            const settled = await settleRefusal(state, refusal, drop)
            if (settled === "settled") return "refused"
            if (settled === "open") await unhand(state)
          } else {
            state.uncover(key)
            if (!receiptBridge && !(error instanceof InboxLegacyConflictError)) await unhand(state)
            if (state.kind === "receipt" && state.handoffRefused(key)) return "refused"
          }
          throw error
        }
        if (typeof outcome === "object" && outcome.outcome === "held") {
          const decided = outcome.decided.then(
            async () => {
              state.uncover(key)
              takeByAnswer()
              for (const address of pictures.shown) shownPictures.add(address)
              if (receiptBridge) await state.confirmTake(key)
              await bridgeWritten?.()
              return "taken" as const
            },
            (error: unknown) => {
              state.uncover(key)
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

  const answeredByStop = (key: string): boolean => {
    if (state.withdrawal(key) === undefined) return false
    options.log?.(`a Stop withdrew attempt ${key}, so this session posts no answer to it`)
    return true
  }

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
      try {
        await recordReply(key)
      } catch (error) {
        throw new ReplyNotRecordedError(delivery.id, error)
      }
    })
  }

  const postHeld = async (
    target: DeliveryReplyTarget,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
    recordTake?: () => void,
  ): Promise<DeliveryReplyAnswer | undefined> => {
    const key = handledAttemptKey(target.id, target.attempt)
    const followUp = answered.has(key)
    if (!followUp) {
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

  const recordReply = (key: string): Promise<void> =>
    state.command(key) === "started" ? state.confirmCommand(key) : state.confirmReceipt(key)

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

  const recordAnswerPosted = async (
    records: RecordTurnState,
    key: string,
    posted: PostedAnswer,
  ): Promise<void> => {
    if (records.command(key) === "started") return records.confirmCommand(key)
    await records.answerPosted(key, posted)
    void supersedeCannotTell(records, key)
  }

  const superseding = new Map<string, Promise<void>>()
  const rowMissing = new Set<string>()

  const readLandedRows = async (records: RecordTurnState): Promise<void> => {
    try {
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

  const recordStopReply = (key: string): Promise<void> =>
    state.nativeWritten(key) ? state.confirmRefusal(key) : recordReply(key)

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

  const unrecordedReplies = new Map<string, "cannot-tell" | "answer">()
  const cannotTellPosts = new Map<string, Promise<void>>()

  const replyRecorded = async (
    key: string,
    messageId: string,
    reply: string,
    post: () => Promise<"posted" | "settled" | "stopped">,
    record: () => Promise<void>,
  ): Promise<void> => {
    const kind = reply === NATIVE_WRITE_UNKNOWN_REPLY ? "cannot-tell" : "answer"
    const unrecorded = unrecordedReplies.get(key)
    if (unrecorded === undefined || (unrecorded === "cannot-tell" && kind === "answer")) {
      const outcome = await post()
      if (outcome === "stopped") return
      if (outcome === "posted") unrecordedReplies.set(key, kind)
    }
    try {
      await record()
    } catch (error) {
      throw unrecordedReplies.has(key) ? new ReplyNotRecordedError(messageId, error) : error
    }
    unrecordedReplies.delete(key)
  }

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
      error,
      async () => {
        await postErrorReply(target, error, reason)
        return "posted"
      },
      () => record(key),
    )
  }

  const withdrawals: UserTurnWithdrawals = {
    withdrawn: (key) => state.withdrawal(key) !== undefined,
    now: state.now,
    stopAnswerDue: (key) =>
      state.nativeWritten(key) || state.receiptConfirmed(key)
        ? undefined
        : state.stopAnswerDue(key),
    answer: (target) => errorReplyRecorded(target, STOP_WITHDREW_SEND, recordStopReply),
    async answered(key) {
      if (!state.nativeWritten(key)) await state.confirmReceipt(key)
      unrecordedReplies.delete(key)
    },
  }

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
        STOP_WITHDREW_SEND,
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

  const reconciled: UserTurnReservations = {
    receiptAttempts: () => state.receiptAttempts().filter((key) => !state.nativeUnknown(key)),
    retireReservation: state.retireReservation,
    lateAccept: state.lateAccept,
    confirmReceipt: state.confirmReceipt,
    nativeWritten: state.nativeWritten,
    settleNativeWrite: (key, confirm) => syncedWrite(state.settleNativeWrite(key, confirm)),
  }

  const answerCannotTell = async (
    records: RecordTurnState,
    delivery: DispatchDelivery,
    cause: CannotTellCause,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    const posting = (async () => {
      await records.oweCannotTell(key, cause)
      await errorReplyRecorded(
        delivery,
        NATIVE_WRITE_UNKNOWN_REPLY,
        () => recordAnswerPosted(records, key, { state: "cannot-tell", cause }),
        "transcript_unread",
      )
    })()
    cannotTellPosts.set(key, posting)
    try {
      await posting
    } finally {
      if (cannotTellPosts.get(key) === posting) cannotTellPosts.delete(key)
    }
  }

  const postOwedReply = async (
    records: RecordTurnState,
    delivery: DispatchDelivery,
    decision: Decision,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (decision.pass === "refusal-reply") {
      await records.oweRefusal(key)
      const late = records.record(key)?.withdrawnLate
      await errorReplyRecorded(
        delivery,
        late === undefined ? NATIVE_WRITE_REFUSED_REPLY : bridgeWithdrewReply(late),
        () => recordAnswerPosted(records, key, { state: "refused" }),
      )
    } else if (decision.pass === "give-up-reply") {
      await records.oweGivenUpReply(key, decision.drop)
      await postGivenUpReply(records, delivery, decision.drop)
    }
  }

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

  const postTakenStatus = async (
    records: RecordTurnState,
    delivery: Pick<DispatchDelivery, "id" | "attempt">,
    report: InboxTakenReport,
  ): Promise<void> => {
    await syncedWrite({ report, delivery })
    await records.takenStatusPosted(handledAttemptKey(delivery.id, delivery.attempt))
  }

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
        const cause: CannotTellCause =
          cannotTell.has(key) || state.rowUnsynced(key)
            ? "unsynced"
            : state.leftUnknownByStop(key)
              ? "unknown"
              : "conflict"
        if (cannotTellWaits(cause, replyHeld(key))) return undefined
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
          await syncedWrite({ report: taken, delivery })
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

  const recoverReservedByRecords = async (
    records: RecordTurnState,
    actorId: string,
    attempts: () => readonly string[],
  ): Promise<void> => {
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

  const recoverUnknownWritesByRecords = async (
    records: RecordTurnState,
    actorId: string,
  ): Promise<void> => {
    const unknown = (): readonly string[] =>
      records.receiptAttempts().filter((key) => records.writeUnknown(key))
    if (unknown().length > 0) await recoverReservedByRecords(records, actorId, unknown)
  }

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

  const givenUpApart = (key: string): boolean =>
    receiptBridge && state.givenUpReply(key) !== undefined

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

  const keptAsCard = (key: string): boolean =>
    state.handled(key) &&
    !state.canRecover(key) &&
    !state.receiptConfirmed(key) &&
    state.withdrawal(key) === undefined &&
    !holdsAttempt(key)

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
      reply === "transcript_unread" ? NATIVE_WRITE_UNKNOWN_REPLY : GIVEN_UP_REPLIES[reply],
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

  const messageTagWrites = new Map<string, Promise<void>>()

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
      if (final !== undefined) lost.tell(delivery, { body }, final.acceptingSessionId, error)
    })
  }

  const runTyped = async (
    delivery: DispatchDelivery,
    body: string,
    acceptingSessionId: string,
  ): Promise<void> => {
    const typed = /^\/(\S+)/.exec(body)
    const name = typed?.[1] ?? ""
    const value = body.slice(typed?.[0].length ?? 0).trim()
    const effort = name === "effort" ? mod.effort(value) : undefined
    if (!mod.connected()) {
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
      if (name === "model" && value !== "") said = await mod.pickModel(value, inPane)
      else if (effort !== undefined) {
        const inForce = (await mod.setEffort(effort)) ?? effort
        said = mod.effortSet(inForce)
      } else {
        const output = await mod.runCommand(name, value, body)
        if (mod.commandRefused(name, output)) {
          outcome = "refused"
        }
        const printed = typedInputReply(body, { handled: "command", output })
        said = printed ?? commandPrintedNothing(`/${name}`)
      }
    } catch (error) {
      said = typedInputReply(body, { error: messageFor(error) })
      outcome = mod.errorOutcome(error)
    } finally {
      running = false
      clearTimeout(waiting)
    }
    options.refreshSettings()
    await answer(delivery, said, { acceptingSessionId, outcome })
  }

  const runBtw = (delivery: DispatchDelivery, acceptingSessionId: string): void => {
    answerBtw(
      delivery,
      async (question) => {
        if (!mod.connected()) throw new Error("this session has no link to Claude Code")
        return mod.fork(question)
      },
      (target, result) =>
        lost.watch(target, result, acceptingSessionId, reply(target, result, acceptingSessionId)),
      warn,
      () => writes.take({ sessionId: acceptingSessionId, messageId: delivery.id }),
    )
  }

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
      return { handoff: startHandoff }
    }
    const plain = (handoff: () => Promise<PersonWriteOutcome>): PreparedUserTurn => ({
      acceptedKind: "plain",
      ...(accept.receipt === "unwritten" ? { unconfirmedWrite: true } : {}),
      handoff,
    })
    const withdrawn = withdrawnHandoff(key, startHandoff)
    if (withdrawn !== undefined) return plain(withdrawn)
    if (turn.body.startsWith("/")) {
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
      const savedWrite = await actOnAttempt(
        key,
        () => state.withdrawal(key) === undefined && state.nativeWritten(key),
      )
      if (savedWrite) return { handoff: startHandoff }
    } else {
      const byRecord = await actOnAttempt(key, () =>
        answerByRecord(delivery, "frame", { confirmWrite, frame: eventFrame(rendered.envelope) }),
      )
      if (byRecord === "taken") return { handoff: startHandoff }
      if (byRecord === "cannot-tell" || byRecord === "refused") return handsNothing(startHandoff)
    }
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
        await state.oweGivenUpReply(key, drop).catch((saveError: unknown) => {
          warn(`could not save the owed give-up reply of attempt ${key}: ${messageFor(saveError)}`)
        })
        return false
      }
    })
  }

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
      recoverAgain = true
      recovering ??= (async () => {
        for (;;) {
          recoverAgain = false
          const actorId = options.sessionId()
          const reading = state.readNativeWrites()
          if (reading !== undefined) {
            await reading.catch((error: unknown) => {
              warn(nativeWritesUnread(error))
            })
          }
          takeWrittenEvidence()
          takeLateRows()
          handRestoredTakes()
          if (options.sessionId() !== actorId) return
          await checkRestoredMarks(actorId)
          for (const words of new Set(held.map((entry) => entry.words))) settleHeld(words)
          await endUntold()
          await answerCoversAtBound()
          const began = state.now()
          const owed = new Set(
            state
              .withdrawnAttempts()
              .filter((key) => stopAnswerOwed(state.stopAnswerDue(key), began)),
          )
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
          if (state.kind === "record") {
            await readLandedRows(state)
            await Promise.all(
              state
                .supersedable()
                .filter((key) => !rowMissing.has(key))
                .map((key) => supersedeCannotTell(state, key)),
            )
          } else await supersedeOnReadRows(state)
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
      return frame !== "command" && frame !== "card" && canWithdraw(key) ? delivery : undefined
    },
    lateWatched(messageId) {
      return [...lateWrites.values()]
        .filter((late) => late.messageId === messageId && !late.row && !late.take)
        .map((late) => late.key)
    },
    cannotTellPosting: (key) => cannotTellPosts.has(key),
    withdrawnLate(messageId, reason) {
      if (state.kind !== "record") return false
      const keys = state.attemptsOf(messageId)
      const posted = keys.filter((key) => postedUnknownMark(state.record(key)))
      const marked =
        posted.length > 0
          ? posted
          : keys.filter((key) => cannotTellPosts.has(key) && owedUnknownMark(state.record(key)))
      const [key] = marked
      const attempt = key === undefined ? undefined : parseAttemptKey(key)
      if (marked.length !== 1 || key === undefined || attempt === undefined) return false
      const target = messageReplyTarget({ id: attempt.messageId, attempt: attempt.attempt })
      const posting = cannotTellPosts.get(key)
      void writes.track(
        (async () => {
          await posting?.catch(() => undefined)
          await actOnAttempt(key, async () => {
            if (!postedUnknownMark(state.record(key))) return
            await state.oweWithdrawnLate(key, reason)
            await errorReplyRecorded(target, bridgeWithdrewReply(reason), () =>
              recordAnswerPosted(state, key, { state: "refused" }),
            )
          })
        })().catch((error: unknown) => {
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
      if (frameOf(key, eventFrame(rendered.envelope)) === "wait") {
        if (state.kind === "record") awaitWordsOfUncovered(state, key)
        throw new UserTurnAcceptanceUnresolvedError(
          rendered.delivery,
          nativeUnknownReason(state, key),
        )
      }
      return preparedFrame(frameOptions?.handoffEnds, async (frameEnds) => {
        const waiting = state.kind === "record" ? state.waiting(key) : undefined
        const pendingRow = waiting === undefined ? undefined : awaited.find((row) => row.key === key)
        if (pendingRow !== undefined && state.withdrawal(key) === undefined) {
          return {
            handoff: async () => {
              checkRecipient()
              startHandoff()
              return { settlement: pendingRow.end.promise }
            },
          }
        }
        const accept = await (async () => {
          const kept = await waitingTurn(delivery, checkRecipient)
          if (kept !== undefined) return kept
          const result = await accepted(
            rendered,
            acceptingSessionId,
            checkRecipient,
            frameOptions?.frame,
            frameEnds,
          )
          if (
            waiting !== undefined && typeof result === "object" &&
            (waiting.body !== result.turn.body || waiting.mode !== result.turn.mode)
          ) {
            throw new UserTurnAcceptanceUnresolvedError(
              delivery,
              new Error("the kept text differs from Dispatch's accepted attempt"),
            )
          }
          return result
        })().catch((error: unknown) => {
          if (error instanceof UserTurnUndecidedError) {
            announceUndecided(delivery, frameOptions?.waitStart)
          } else takeUndecided(key)()
          throw error
        })
        const decided = takeUndecided(key)
        if (accept === "cannot-tell") void frameEnds.then(decided, decided)
        else decided()
        if (accept === "withdrawn") {
          if (delivery.resource !== "message") return withdrawnTurn(startHandoff)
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
        if (accept === "settled") return handsNothing(startHandoff)
        if (accept === "cannot-tell") {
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
      const awaitedAt = (id: string): number => {
        const index = awaited.findIndex(({ messageId }) => messageId === id)
        return index === awaited.findLastIndex(({ messageId }) => messageId === id) ? index : -1
      }
      if (event.kind === "turn-complete") {
        for (const id of event.stop?.withdrawn ?? []) {
          const row = endRow(awaitedAt(id), "withdrawn")
          const key = row?.key ?? (state.kind === "record" ? state.waitingAttempt(id) : undefined)
          if (key !== undefined) endWait(key)
        }
      }
      if (event.kind !== "append") return
      const line = lineOf(event.uuid)
      if (event.message.type === "user") takeUserRow(line)
      if (state.kind === "record") {
        const superseded = state.cannotTellRow(event.uuid)
        if (superseded !== undefined) void supersedeCannotTell(state, superseded)
      } else if (event.message.type === "user") {
        const superseded = state.cannotTellRow(line)
        if (superseded !== undefined) supersedeByOwnRow(state, superseded)
      }
      if (event.dispatchMessageId !== undefined) {
        const current = awaitedAt(event.dispatchMessageId)
        if (current < 0) record(event.uuid, event.dispatchMessageId, "identity")
        else takeAwaited(current, event.uuid, "identity")
        return
      }
      if (!inPane && event.origin.kind === "composer") return
      const { message } = event
      if (message.type !== "user" && message.role !== "user") return
      const recorded = state.messageOf(event.uuid) !== undefined
      const index = awaited.findIndex((row) => row.uuid === line)
      if (index >= 0) takeAwaited(index, event.uuid, "identity")
      else if (
        receiptBridge &&
        line === event.uuid &&
        message.type === "user" &&
        event.door !== "tool-result"
      ) {
        rememberUnmatched(event.uuid)
      } else if (!recorded) {
        const text = rowText(message.content)
        takeByWords(event.uuid, () => wordsKey(claudeMidTurnMessage(text) ?? text))
      }
    },
    heldRow: (row) => held.find((entry) => entry.row === row)?.decided.promise,
  }
}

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

function threadHoldsOnly(
  thread: MessageRead,
  { messageId, attempt }: { readonly messageId: string; readonly attempt: number },
): boolean {
  const message = threadMessage(thread, messageId)
  const attempts = new Set((message?.deliveries ?? []).map((delivery) => delivery.attempt))
  return attempts.size === 1 && attempts.has(attempt)
}

export function commandRecoveryAnswer(
  status: ReturnType<UserTurnState["command"]>,
  refusal: CommandRefusalReply | undefined,
): DeliveryReplyArgs {
  if (refusal !== undefined) return refusal
  return status === "interrupted"
    ? { body: INTERRUPTED_COMMAND_REPLY }
    : { body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" }
}

export function commandRecoveryTakes(answer: DeliveryReplyArgs): boolean {
  return answer.command_outcome !== "not_sent"
}

export async function recoverCommandReplies(
  options: Pick<UserTurnRouterOptions, "state" | "dispatch" | "taken" | "warn" | "log">,
  refusal: CommandRefusalReply | undefined,
  actorId: string,
): Promise<void> {
  for (const [key] of options.state.unansweredCommands()) {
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

async function pickClaudeModel(
  session: ModSession,
  inPane: boolean,
  value: string,
): Promise<string> {
  const model = value.startsWith(`${CLAUDE_PROVIDER}/`)
    ? value.slice(CLAUDE_PROVIDER.length + 1)
    : value
  let refused: string
  if (inPane) {
    const printed = (await session.runCommand("model", model)).trim()
    const lines = printed.split("\n")
    const successAt = CLAUDE_MODEL_SUBSTITUTED.test(lines[0] ?? "") ? 1 : 0
    if (lines[successAt]?.startsWith(CLAUDE_MODEL_SET) === true) {
      return lines.length === 1 ? modelPicked(`${CLAUDE_PROVIDER}/${model}`) : printed
    }
    refused = printed
  } else {
    const set = await session.setModel(model)
    if (set.deny === undefined) return modelPicked(`${CLAUDE_PROVIDER}/${String(set.value)}`)
    refused = set.deny
  }
  const offered = await session
    .listConfig(AGENT_STREAM_CALL_TIMEOUT_MS)
    .then(listedModels)
    .catch((error: unknown) => ({ error: messageFor(error) }))
  throw new Error(modelNotSet(`${CLAUDE_PROVIDER}/${model}`, refused, offered))
}

export interface ClaudeUserTurnRouterOptions extends UserTurnRouterOptions {
  readonly session: ModSession
  readonly effortPicked: (effort: ModEffort) => void
}

function claudeUserTurnMod(options: ClaudeUserTurnRouterOptions): UserTurnMod<ModEffort> {
  const { session } = options
  return {
    connected: () => session.connected(),
    deliver: (turn) => session.deliver(turn),
    turnRefused: (error): error is ComposerSendRefused => error instanceof ComposerSendRefused,
    fork: (question) => session.fork(question),
    pickModel: (value, inPane) => pickClaudeModel(session, inPane, value),
    effort: pickedEffort,
    setEffort: (effort) => session.setEffort(effort),
    effortSet: (effort) => {
      options.effortPicked(effort)
      return thinkingPicked(effort)
    },
    runCommand: (name, value, body) => session.runCommand(name, value, body),
    commandRefused: (name, output) =>
      name === "effort" &&
      /^Invalid argument: [^\r\n]+\. Valid options are: [^\r\n]+$/.test(output),
    errorOutcome: (error) =>
      error instanceof ModRequestNotSentError
        ? "not_sent"
        : error instanceof ModRequestUnansweredError
          ? undefined
          : "refused",
  }
}

export function createUserTurnRouter(options: ClaudeUserTurnRouterOptions): UserTurnRouter {
  return createModUserTurnRouter(options, claudeUserTurnMod(options))
}
