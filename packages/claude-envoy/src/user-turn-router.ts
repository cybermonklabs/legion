import { comparableLines } from "@legion/contracts"
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery"
import type {
  DeliveryReplyArgs,
  DispatchDelivery,
  RenderInboundResult,
} from "@legion/envoy-client/delivery"
import {
  type DispatchClient,
  type DispatchClientOptions,
  DispatchWriteLandedError,
  stillRunningText,
  writeOutcomeUnknown,
  writeStillRunning,
} from "@legion/envoy-client/dispatch-http"
import { pictureAddresses } from "@legion/envoy-client/dispatch-pictures"
import { messageFor } from "@legion/envoy-client/errors"
import { personInputUuid } from "@legion/envoy-client/host/card-correlation"
import { deliveryTarget } from "@legion/envoy-client/host/frame-identity"
import { attemptKey, type HandledIdentity, wordsKey } from "@legion/envoy-client/host/identity"
import { decideCommand } from "@legion/envoy-client/host/legacy-takeover"
import {
  COMMAND_LATE_REPLY,
  COMMAND_START_LIMIT_MS,
} from "@legion/envoy-client/host/record-delivery"
import {
  type ConfirmedOutcome,
  type DeliveryWork,
  type DurableEffect,
  type RecordView,
  showsAgain,
} from "@legion/envoy-client/host/records"
import { lostAnswers } from "@legion/envoy-client/lost-answer"
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  isUserTurnCandidate,
  type UserTurnAcceptFrame,
} from "@legion/pi-shared/accept-user-turn"
import { withDeliveredPictures } from "@legion/pi-shared/delivery-pictures"
import {
  type AcceptedUserTurn,
  handledAttemptKey,
  isTargetedPost,
  typedInputReply,
} from "@legion/pi-shared/dispatch-user-turn"
import type { ContentBlock } from "@legion/pi-shared/pi-types"
import {
  acceptUnlessStopped,
  CLAUDE_STOP_NOT_KNOWN,
  readAttempt,
  readStopOutcome,
  type StopOutcome,
  stopOutcome as stopShownBy,
} from "@legion/pi-shared/stop-told"
import {
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import { CLAUDE_EFFORT_LEVELS, CLAUDE_PROVIDER, listedModels } from "./agent-stream-claude"
import { AGENT_STREAM_CALL_TIMEOUT_MS } from "./agent-stream-runner"
import { rememberBounded } from "./bounded-set"
import { ChangedWordsError, type ClaudeRecordRuntime } from "./claude-record-delivery"
import { claudeMidTurnMessage } from "./claude-rows"
import type { ChannelNotification, ChannelNotificationOutcome } from "./envoy-channel-server"
import { ModRequestNotSentError, ModRequestUnansweredError } from "./mod-link"
import {
  ComposerSendRefused,
  type DeliveredMessage,
  type MessageEnd,
  MessageWithdrawn,
  type ModSession,
  NoteRefused,
  PromptDropped,
} from "./mod-session"
import { StartupDeferral } from "./startup-deferral"
import type { TakenMessage } from "./taken-messages"
import type { UserTurnState } from "./user-turn-state"

const PICTURES_TIMEOUT_MS = 20_000

export const COMMAND_WAITING_MS = 10_000

export const COMMAND_WAITING_VARIABLE = "CLAUDE_ENVOY_COMMAND_WAITING_MS"

const AWAITED_ROWS_MAX = WITHDRAWABLE_MESSAGE_LIMIT + 1

const ANSWERED_DELIVERIES_MAX = 64

const LATE_ROW_MS = 2_000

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
  return `Dispatch recorded this session's accept of message ${messageId} and gave no copy of its answer (${error.message}), so no turn follows; it arrives as a card`
}

export function takeWithdrawn(messageId: string): string {
  return `Dispatch refused the take of message ${messageId} because a Stop of this session withdrew it; it is dropped, neither a turn nor a card`
}

export function answeredCommand(
  sessionId: string,
  delivery: DispatchDelivery,
  confirmedAt: number,
): ConfirmedOutcome {
  const { resource, id, attempt, mode } = delivery
  const target = deliveryTarget(sessionId, delivery)
  return {
    kind: "answered-command",
    shown: false,
    answer: {
      kind: "dispatch-answer",
      resource,
      id,
      attempt,
      target,
      mode,
      confirmedAt,
    },
  }
}

function withdrawnTurn(startHandoff: () => void): PreparedUserTurn {
  return {
    handoff: () => {
      startHandoff()
      return Promise.resolve("withdrawn" as const)
    },
  }
}

export function replyWarning(messageId: string, error: unknown): string {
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

async function postThenRecordTake(
  post: () => Promise<void>,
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

function answerBtw(
  delivery: DispatchDelivery,
  ask: (question: string) => Promise<string>,
  reply: (
    delivery: DispatchDelivery,
    result: { readonly body?: string; readonly error?: string },
  ) => Promise<void>,
  warn: (text: string) => void,
  writes: Pick<RouterWrites, "answer" | "take">,
  acceptingSessionId: string,
): void {
  const post = async (body: string): Promise<void> => {
    let answerPosted = false
    try {
      await postThenRecordTake(
        () => reply(delivery, { body }),
        () => {
          answerPosted = true
          void writes.take({ sessionId: acceptingSessionId, messageId: delivery.id })
        },
      )
    } catch (error) {
      if (answerPosted || writeStillRunning(error)) throw error
      await reply(delivery, { error: messageFor(error) })
    }
  }
  void (async () => {
    let body: string
    try {
      body = await ask(delivery.body)
    } catch (error) {
      return writes.answer(() => reply(delivery, { error: messageFor(error) }))
    }
    await writes.answer(() => post(body))
  })().catch((error: unknown) => {
    warn(btwAnswerWarning(delivery.id, error))
  })
}

interface AwaitedRow {
  readonly body: string
  readonly messageId: string
}

export type TellSession = (notice: string, sessionId: string) => void

export interface UserTurnRouterOptions {
  readonly sessionId: () => string
  readonly taken: (take: TakenMessage) => Promise<void>
  readonly state: UserTurnState
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
    client?: DispatchClientOptions,
  ) => Promise<void>
  readonly inbox?: (input: ChannelNotification) => Promise<ChannelNotificationOutcome>
  readonly refreshSettings: () => void
  readonly warn: (text: string) => void
  readonly tell?: TellSession
  readonly commandWaitingMs?: number
  readonly records?: ClaudeRecordRuntime
  readonly lateRowMs?: number
}

export interface UserTurnMod<Effort> {
  readonly connected: () => boolean
  readonly deliver: (turn: {
    readonly text: string
    readonly messageId: string
    readonly attempt: number
    readonly content: readonly ModContentBlock[]
    readonly eventId?: string
    readonly failed?: (error: unknown) => void
    readonly saveAttempt?: () => Promise<void>
    readonly attribute?: (uuid: string) => Promise<void>
    readonly recordRecovered: (uuid: string) => Promise<void>
  }) => Promise<DeliveredMessage>
  readonly recordedRow: (eventId: string) => Promise<string | undefined>
  readonly waitingEnd: (messageId: string) => Promise<MessageEnd> | undefined
  readonly holdsRow: (sessionId: string, rows: readonly string[]) => Promise<boolean>
  readonly rowOnDisk: (sessionId: string, rows: readonly string[]) => Promise<void>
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

type PersonWriteOutcome = ChannelNotificationOutcome | "withdrawn" | "refused"

type GuardPersonWrite = (write: () => Promise<PersonWriteOutcome>) => Promise<PersonWriteOutcome>

export type PreparedUserTurn =
  | { readonly acceptedKind: "command"; readonly handoff: () => void }
  | {
      readonly acceptedKind?: "plain"
      readonly handoff: () => void | Promise<void> | Promise<PersonWriteOutcome>
    }

export interface RecordedTurnInput {
  readonly rendered: RenderInboundResult
  readonly identity: HandledIdentity
  readonly view: RecordView
  readonly check: () => void
  readonly start: () => void
  readonly guard: <T>(write: () => Promise<T>) => Promise<T | "withdrawn">
  readonly stopped: Promise<"withdrawn" | "not-known">
  readonly frame?: UserTurnAcceptFrame & Pick<ConsumerFrame, "late">
}

export interface PreparedRecordedTurn {
  readonly kind: "plain" | "command" | "side-question" | "refused" | "recovered" | "stopped"
  readonly command?: {
    readonly text: string
    readonly authoritativeCreatedAt: number | undefined
    readonly withStart?: (
      reserve: () => Promise<void>,
      start: () => DeliveryWork<ConfirmedOutcome>,
    ) => Promise<DeliveryWork<ConfirmedOutcome>>
  }
  /** What ends a command that a dead process or a silent store kept from its start for too long. */
  readonly late?: { isDue(): boolean; work(): DeliveryWork<ConfirmedOutcome> }
  work(): DeliveryWork<ConfirmedOutcome>
}

export interface UserTurnRouter {
  prepareRecorded(input: RecordedTurnInput): Promise<PreparedRecordedTurn | undefined>
  stopOutcome?(identity: HandledIdentity, view: RecordView): Promise<StopOutcome | undefined>
  observe(event: ModEvent): void
  idle(): Promise<void>
}

export interface UnrecordedTurnRouter extends Pick<UserTurnRouter, "observe" | "idle"> {
  prepare(
    rendered: RenderInboundResult,
    checkRecipient: () => void,
    startHandoff: () => void,
    frame?: UserTurnAcceptFrame,
    guardWrite?: GuardPersonWrite,
  ): Promise<PreparedUserTurn | undefined>
  withdrawalCandidate?(rendered: RenderInboundResult): DispatchDelivery | undefined
  answersPosted(): Promise<void>
}

export type ClaudeUserTurnRouter = UserTurnRouter & UnrecordedTurnRouter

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

interface RouterWrites {
  readonly track: (write: Promise<void>) => Promise<void>
  readonly take: (take: TakenMessage) => Promise<void>
  readonly answer: (post: () => Promise<void>, takes?: TakenMessage) => Promise<void>
  readonly answersPosted: () => Promise<void>
  readonly idle: () => Promise<void>
}

function routerWrites(
  taken: UserTurnRouterOptions["taken"],
  state: UserTurnState,
  warn: (text: string) => void,
): RouterWrites {
  const writes = pendingWrites()
  const answers = pendingWrites()
  const take = (message: TakenMessage): Promise<void> =>
    writes.track(
      taken(message).catch((error: unknown) => {
        warn(
          `could not record the take of Dispatch message ${message.messageId} — ${messageFor(error)}`,
        )
      }),
    )
  return {
    track: writes.track,
    take,
    answer: (post, takes) =>
      answers.track(
        takes === undefined ? post() : postThenRecordTake(post, () => void take(takes)),
      ),
    async answersPosted() {
      await Promise.all([answers.idle(), state.refusalsSettled()])
    },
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
  return `could not keep a Dispatch message that waits for the running turn; if the session ends before it reads the message, it comes again as a card — ${messageFor(error)}`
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

export function createModUserTurnRouter<Effort>(
  options: UserTurnRouterOptions,
  mod: UserTurnMod<Effort>,
): ClaudeUserTurnRouter {
  const { reply, state, warn } = options
  const rowRecipient = options.sessionId()
  const inPane = options.inbox !== undefined
  const waitingMs = options.commandWaitingMs ?? COMMAND_WAITING_MS
  const shownPictures = new Set<string>()
  const awaited: AwaitedRow[] = []
  const answered = new Set<string>()
  const lost = lostAnswers((notice, sessionId) => options.tell?.(notice, sessionId))

  const expectRow = (body: string, messageId: string): AwaitedRow => {
    const row = { body, messageId }
    awaited.push(row)
    while (awaited.length > AWAITED_ROWS_MAX) awaited.shift()
    return row
  }

  const forgetMessage = (id: string): void => {
    const row = awaited.find(({ messageId }) => messageId === id)
    if (row !== undefined) forgetRow(row)
  }

  const forgetRow = (row: AwaitedRow): void => {
    const index = awaited.indexOf(row)
    if (index >= 0) awaited.splice(index, 1)
  }

  const writes = routerWrites(options.taken, state, warn)
  const record = (row: string, messageId: string): void => {
    void writes.track(
      state.delivered(row, messageId).then(
        () => writes.take({ sessionId: rowRecipient, messageId }),
        (error: unknown) =>
          warn(
            `could not record which Dispatch message a row of this session is — ${messageFor(error)}`,
          ),
      ),
    )
  }

  const endWait = (messageId: string): void => {
    void writes.track(
      state
        .endWait(messageId)
        .catch((error: unknown) =>
          warn(
            `could not drop the kept text of Dispatch message ${messageId}, which may come again — ${messageFor(error)}`,
          ),
        ),
    )
  }

  const onDisk = async (
    end: Promise<MessageEnd>,
    sessionId: string,
    messageId: string,
  ): Promise<MessageEnd> => {
    const as = await end
    if (as === "taken") await mod.rowOnDisk(sessionId, state.rowsOf(messageId))
    return as
  }

  const waitingPost = (rendered: RenderInboundResult): AcceptedUserTurnDelivery | undefined => {
    if (!isUserTurnCandidate(rendered)) return undefined
    const { delivery } = rendered
    const turn = state.waiting(handledAttemptKey(delivery.id, delivery.attempt))
    return turn === undefined ? undefined : { delivery, turn }
  }

  const accepted = async (
    rendered: RenderInboundResult,
    actorId: string,
    checkRecipient: () => void,
    frame: UserTurnAcceptFrame | undefined,
  ): Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined> =>
    waitingPost(rendered) ??
    (await acceptUserTurn({
      actorId,
      checkRecipient,
      dispatch: options.dispatch,
      frame,
      handle: state.handle,
      handled: state.handled,
      rendered,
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
            `Dispatch accepted message ${delivery.id} without the stored body to inject; it arrives as a card`,
          )
          return
        }
        if (refusal.reason === "landed") {
          warn(acceptLanded(delivery.id, refusal.error))
          return
        }
        warn(
          `Dispatch did not accept message ${delivery.id} as this session's turn (${messageFor(refusal.error)}); it arrives as a card`,
        )
      },
    }))

  const inject = async (
    comesAgain: boolean,
    delivery: DispatchDelivery,
    turn: AcceptedUserTurn,
    eventId: string | undefined,
    startHandoff: () => void,
    acceptingSessionId: string,
    guardWrite: GuardPersonWrite | undefined,
  ): Promise<PersonWriteOutcome> => {
    const pictures = await withDeliveredPictures(
      turn.body,
      pictureAddresses(turn.body),
      () => options.dispatch(PICTURES_TIMEOUT_MS),
      false,
      shownPictures,
    )
    const write = async (): Promise<PersonWriteOutcome> => {
      startHandoff()
      const blocks = claudeContentBlocks(pictures.content)
      const expected = expectRow(turn.body, turn.messageId)
      let delivered: DeliveredMessage = {}
      let settlement: DeliveredMessage["end"]
      if (!inPane) {
        try {
          delivered = await mod.deliver({
            content: blocks,
            ...(eventId === undefined ? {} : { eventId }),
            ...(comesAgain ? { serverVerifiedAbsent: true as const } : {}),
            messageId: turn.messageId,
            attempt: delivery.attempt,
            text: turn.body,
            recordRecovered: async (uuid) => {
              forgetRow(expected)
              const landed = state.delivered(uuid, turn.messageId)
              void writes.track(
                landed.then(
                  () => writes.take({ sessionId: acceptingSessionId, messageId: turn.messageId }),
                  () => undefined,
                ),
              )
              await landed
            },
            failed: (error) => {
              forgetRow(expected)
              endWait(turn.messageId)
              void answer(delivery, typedInputReply(turn.body, { error: messageFor(error) }))
            },
          })
        } catch (error) {
          forgetRow(expected)
          if (error instanceof MessageWithdrawn) {
            return { outcome: "withdrawn", reason: error.message }
          }
          if (!mod.turnRefused(error)) throw error
          endWait(turn.messageId)
          try {
            await writes.answer(() => post(delivery, { error: error.message }))
          } catch (replyError) {
            if (!(replyError instanceof DispatchWriteLandedError)) throw replyError
            warn(replyWarning(delivery.id, replyError))
          }
          return "refused"
        }
        const { end, row } = delivered
        if (row !== undefined) record(row, turn.messageId)
        if (end === undefined) endWait(turn.messageId)
        else {
          const key = handledAttemptKey(delivery.id, delivery.attempt)
          void writes.track(state.wait(key, turn).catch((error: unknown) => warn(notKept(error))))
          settlement = onDisk(end, acceptingSessionId, turn.messageId).then((as) => {
            endWait(turn.messageId)
            return as
          })
        }
      } else {
        const outcome = await options.inbox({
          content: turn.body,
          eventId: turn.messageId,
          messageId: turn.messageId,
          ...(blocks.length > 1 ? { blocks } : {}),
        })
        if (outcome !== "taken") {
          forgetRow(expected)
          return outcome
        }
        void writes.take({ sessionId: acceptingSessionId, messageId: turn.messageId })
      }
      for (const address of pictures.shown) shownPictures.add(address)
      return settlement === undefined ? "taken" : { settlement }
    }
    return guardWrite === undefined ? write() : guardWrite(write)
  }

  const post = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    const followUp = answered.has(key)
    if (!followUp) {
      rememberBounded(answered, key, ANSWERED_DELIVERIES_MAX)
    }
    await reply(delivery, { ...result, followUp }, acceptingSessionId)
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
    const posting = () =>
      post(
        delivery,
        { body, ...(outcome === undefined ? {} : { command_outcome: outcome }) },
        final?.acceptingSessionId,
      )
    try {
      await writes.answer(
        posting,
        final === undefined
          ? undefined
          : { sessionId: final.acceptingSessionId, messageId: delivery.id },
      )
    } catch (error) {
      warn(replyWarning(delivery.id, error))
      if (final !== undefined) lost.tell(delivery, { body }, final.acceptingSessionId, error)
    }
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
      writes,
      acceptingSessionId,
    )
  }

  const stopOutcome: NonNullable<UserTurnRouter["stopOutcome"]> = async (identity, view) => {
    const key = attemptKey(identity)
    const { person, sessionId } = identity
    if (key === undefined || !isTargetedPost(person) || !view.attempts.has(key)) {
      return undefined
    }
    return await readStopOutcome(options.dispatch, sessionId, person)
  }

  return {
    async prepareRecorded({ rendered, identity, view, check, start, guard, stopped, frame }) {
      const runtime = options.records
      if (runtime === undefined) throw new Error("Claude recorded turns require HostRecords")
      const acceptingSessionId = options.sessionId()
      const delivery = rendered.delivery
      if (delivery === undefined) return undefined
      const checked = (): void => {
        check()
        if (options.sessionId() !== acceptingSessionId) {
          throw new Error("the original Dispatch recipient visit ended")
        }
      }
      const postFinal = (result: DeliveryReplyArgs) =>
        runtime.answer(delivery, result, (client) =>
          reply(delivery, result, acceptingSessionId, client),
        )
      const answerOnce = (result: DeliveryReplyArgs): Promise<ConfirmedOutcome> =>
        runtime.answerOnce(identity, delivery, result, (sent, client) =>
          reply(delivery, sent, acceptingSessionId, client),
        )
      const withdrawn = (): ConfirmedOutcome => ({
        kind: "withdrawn",
        shown: false,
        reason: "withdrawn before Claude Code got the message",
      })
      const work = (
        effect: (admit: () => void) => Promise<ConfirmedOutcome>,
      ): DeliveryWork<ConfirmedOutcome> => {
        const admitted = Promise.withResolvers<void>()
        const completion = effect(admitted.resolve)
        completion.then(() => admitted.resolve(), admitted.reject)
        return { admitted: admitted.promise, effect: completion }
      }
      const pickEffort = async (effort: Effort): Promise<string> =>
        mod.effortSet((await mod.setEffort(effort)) ?? effort)
      if (delivery.mode === "btw") {
        return {
          kind: "side-question",
          work: () =>
            work(async (admit) => {
              checked()
              start()
              const asking = mod.connected()
                ? mod.fork(delivery.body)
                : Promise.reject(new Error("this session has no link to Claude Code"))
              admit()
              return await answerOnce(
                await asking.then(
                  (body) => ({ body }),
                  (error: unknown) => ({ error: messageFor(error) }),
                ),
              )
            }),
        }
      }
      if (!isUserTurnCandidate(rendered)) return undefined
      const authoritativeCreatedAt = rendered.envelope?.issued_at
      let body = delivery.body
      let turn: AcceptedUserTurn | undefined
      let losesRow = false
      const key = attemptKey(identity)
      const words = wordsKey(identity)
      const takenAt = key === undefined ? undefined : view.attempts.get(key)?.payload.acceptedAt
      const waitedMs = takenAt === undefined ? 0 : runtime.now() - takenAt
      const silentBefore = runtime.silentMs()
      const isLate = (): boolean =>
        waitedMs + runtime.silentMs() - silentBefore >= COMMAND_START_LIMIT_MS
      if (body.startsWith("/")) {
        const decision = decideCommand(view, identity, authoritativeCreatedAt)
        if (decision.kind !== "launch") {
          return {
            kind: "recovered",
            command: { text: body, authoritativeCreatedAt },
            work: () => {
              throw new Error("the coordinator must recover this command")
            },
          }
        }
        const queued = [...view.commands.values()].find(
          (command) =>
            command.state === "queued" &&
            words !== undefined &&
            wordsKey(command.identity) === words,
        )
        if (queued !== undefined) {
          body = queued.command
          turn = { messageId: delivery.id, body, mode: delivery.mode }
        }
      }
      const endStopped = (outcome: ConfirmedOutcome): PreparedRecordedTurn => ({
        kind: "stopped",
        work: () => work(() => Promise.resolve(outcome)),
      })
      if (key !== undefined && view.attempts.has(key)) {
        const eventId = rendered.envelope?.event_id
        if (
          turn === undefined &&
          !inPane &&
          eventId !== undefined &&
          words !== undefined &&
          !view.personAttributions.has(words) &&
          mod.connected()
        ) {
          const row = await mod.recordedRow(eventId)
          checked()
          if (row !== undefined && (await runtime.names(identity, row))) {
            await runtime.attribute(identity, row)
            if ((await runtime.find(identity)) !== undefined) return undefined
          }
        }
        const shown = await readAttempt(options.dispatch, acceptingSessionId, delivery)
        checked()
        const told = shown && stopShownBy(shown, acceptingSessionId, delivery)
        if (told !== undefined) return endStopped(told)
        const isAnswered = shown?.delivery.reply_id != null
        if (turn !== undefined) {
          if (isAnswered) {
            return endStopped(answeredCommand(acceptingSessionId, delivery, runtime.now()))
          }
        } else {
          if (inPane || isAnswered || isLate() || showsAgain(view, delivery)) return undefined
          if (shown?.delivery.accepted_at == null) return undefined
          if (shown.body.startsWith("/")) return undefined
          turn = { messageId: delivery.id, body: shown.body, mode: delivery.mode }
          body = turn.body
          losesRow = words !== undefined && view.personAttributions.has(words)
        }
      }
      if (turn === undefined) {
        checked()
        const accepted = await acceptUnlessStopped({
          rendered,
          frame,
          actorId: acceptingSessionId,
          checkRecipient: checked,
          handled: () => showsAgain(view, delivery),
          stoppedAt: runtime.stoppedAt,
          handle: async () => {
            checked()
            await runtime.append([
              runtime.record("acceptance-attempt", { identity, acceptedAt: runtime.now() }),
            ])
            checked()
          },
          dispatch: options.dispatch,
          warn: (refusal) =>
            warn(
              refusal.reason === "withdrawn"
                ? takeWithdrawn(delivery.id)
                : `Dispatch message ${delivery.id} arrives as a card (${refusal.reason === "failed" ? messageFor(refusal.error) : refusal.reason})`,
            ),
        })
        if (accepted === undefined) return undefined
        if ("stopped" in accepted) return endStopped(accepted.stopped)
        turn = accepted.turn
        body = turn.body
      }
      if (body.startsWith("/")) {
        await runtime.append([
          runtime.record("command-state", { identity, command: body, state: "queued" }),
        ])
        const late = {
          isDue: isLate,
          work: () =>
            work(() => answerOnce({ body: COMMAND_LATE_REPLY, command_outcome: "not_sent" })),
        }
        if (isLate()) return { kind: "stopped", work: late.work }
        return {
          kind: "command",
          command: { text: body, authoritativeCreatedAt },
          late,
          work: () =>
            work(async (admit) => {
              checked()
              start()
              const typed = /^\/(\S+)/.exec(body)
              const name = typed?.[1] ?? ""
              const value = body.slice(typed?.[0].length ?? 0).trim()
              const effort = name === "effort" ? mod.effort(value) : undefined
              const launched = !mod.connected()
                ? Promise.reject(new Error("this session has no link to Claude Code"))
                : name === "model" && value !== ""
                  ? mod.pickModel(value, inPane)
                  : effort !== undefined
                    ? pickEffort(effort)
                    : mod.runCommand(name, value, body)
              admit()
              let running = true
              const waiting = setTimeout(() => {
                if (!running) return
                void reply(
                  delivery,
                  { body: commandStillRunning(`/${name}`) },
                  acceptingSessionId,
                ).catch((error: unknown) => warn(replyWarning(delivery.id, error)))
              }, waitingMs)
              waiting.unref()
              let said: string
              let told: DeliveryReplyArgs["command_outcome"]
              try {
                const output = await launched
                const invalid = mod.commandRefused(name, output)
                said = output.trim() === "" ? commandPrintedNothing(`/${name}`) : output
                told = invalid ? "refused" : "ran"
              } catch (error) {
                told = mod.errorOutcome(error)
                said =
                  told === undefined
                    ? `The outcome of /${name} is not known: ${messageFor(error)}`
                    : (typedInputReply(body, { error: messageFor(error) }) ?? messageFor(error))
              } finally {
                running = false
                clearTimeout(waiting)
                options.refreshSettings()
              }
              return await answerOnce({
                body: said,
                followUp: true,
                ...(told === undefined ? {} : { command_outcome: told }),
              })
            }),
        }
      }
      const acceptedTurn = turn
      const inTime = (): void => {
        checked()
        if (isLate()) throw new StartupDeferral("the store kept the message for a minute")
      }
      return {
        kind: "plain",
        work: () =>
          work(async (admit) => {
            const pictures = await withDeliveredPictures(
              acceptedTurn.body,
              pictureAddresses(acceptedTurn.body),
              () => options.dispatch(PICTURES_TIMEOUT_MS),
              false,
              shownPictures,
            )
            const isHeld = await runtime.isHeld(identity)
            checked()
            const blocks = claudeContentBlocks(pictures.content)
            const uuid = personInputUuid(identity)
            let end: DeliveredMessage["end"]
            if (options.inbox !== undefined) {
              await runtime.attribute(identity, uuid, acceptedTurn.body)
            } else if (losesRow && !isHeld) await runtime.attempt(identity, acceptedTurn.body)
            const sent = await guard(async (): Promise<PersonWriteOutcome> => {
              if (isHeld) checked()
              else inTime()
              if (options.inbox !== undefined) {
                start()
                const sending = options.inbox({
                  content: acceptedTurn.body,
                  eventId: rendered.envelope?.event_id ?? delivery.id,
                  messageId: delivery.id,
                  inputUuid: uuid,
                  ...(blocks.length > 1 ? { blocks } : {}),
                })
                admit()
                return await sending
              }
              start()
              if (isHeld) {
                admit()
                return "taken"
              }
              let attempted = false
              try {
                const delivered = await mod.deliver({
                  text: acceptedTurn.body,
                  messageId: delivery.id,
                  attempt: delivery.attempt,
                  content: blocks,
                  eventId: rendered.envelope?.event_id ?? delivery.id,
                  saveAttempt: async () => {
                    inTime()
                    await runtime.attempt(identity, acceptedTurn.body)
                    attempted = true
                    inTime()
                  },
                  attribute: async (row) => {
                    checked()
                    await runtime.attribute(identity, row, acceptedTurn.body)
                    checked()
                  },
                  recordRecovered: (row) => runtime.attribute(identity, row, acceptedTurn.body),
                })
                end = delivered.end
                if (end === undefined) runtime.carried(identity)
              } catch (error) {
                if (error instanceof MessageWithdrawn) {
                  admit()
                  return { outcome: "withdrawn", reason: error.message }
                }
                if (error instanceof ModRequestUnansweredError) {
                  admit()
                  return "taken"
                }
                if (mod.turnRefused(error) || error instanceof PromptDropped) {
                  admit()
                  await postFinal({ error: error.message })
                  return "refused"
                }
                if (error instanceof StartupDeferral) throw error
                if (!attempted) throw error
                if (error instanceof NoteRefused) {
                  await runtime.attemptRefused(identity)
                  throw error
                }
                const late = AbortSignal.timeout(options.lateRowMs ?? LATE_ROW_MS)
                const isWritten = await runtime.row(identity, checked, late).then(
                  () => true,
                  () => !late.aborted,
                )
                if (!isWritten) throw error
                admit()
                return "taken"
              }
              admit()
              return "taken"
            })
            admit()
            if (sent === "withdrawn") return withdrawn()
            if (sent === "refused") {
              return { kind: "refused", shown: false, reason: "Claude Code refused the prompt" }
            }
            const known = end === undefined ? await runtime.find(identity) : undefined
            checked()
            if (known !== undefined) return { kind: "conversation", shown: true, effect: known }
            const unsure = typeof sent === "object" && "outcome" in sent ? sent : undefined
            if (unsure?.outcome === "withdrawn") {
              return { kind: "withdrawn", shown: false, reason: unsure.reason }
            }
            let stop: "withdrawn" | "not-known" | undefined =
              unsure?.outcome === "not-known" ? "not-known" : undefined
            if (stop === undefined) {
              const polling = new AbortController()
              const row = (async (): Promise<DurableEffect | "withdrawn"> => {
                if (
                  end !== undefined &&
                  (await runtime.carriedEnd(identity, end, checked, polling.signal)) === "withdrawn"
                ) {
                  return "withdrawn"
                }
                return await runtime.row(identity, checked, polling.signal, isHeld)
              })()
              const inDoubt = options.inbox === undefined || unsure !== undefined
              try {
                const result = await (inDoubt ? Promise.race([row, stopped]) : row)
                if (typeof result !== "string") {
                  for (const address of pictures.shown) shownPictures.add(address)
                  return { kind: "conversation", shown: true, effect: result }
                }
                stop = result
              } catch (error) {
                if (!(error instanceof ChangedWordsError)) throw error
                await postFinal({ error: error.message })
                return { kind: "refused", shown: false, reason: error.message }
              } finally {
                polling.abort()
                row.catch(() => undefined)
              }
            }
            const effect = await runtime.find(identity)
            if (effect !== undefined) return { kind: "conversation", shown: true, effect }
            if (stop === "withdrawn") return withdrawn()
            const answer = await postFinal({ error: CLAUDE_STOP_NOT_KNOWN })
            return "refused" in answer
              ? { kind: "failed", shown: false, reason: answer.refused }
              : { kind: "stop-not-known", shown: false, answer }
          }),
      }
    },
    stopOutcome,
    withdrawalCandidate(rendered) {
      if (!isUserTurnCandidate(rendered)) return undefined
      const { delivery } = rendered
      const key = handledAttemptKey(delivery.id, delivery.attempt)
      return state.handled(key) && state.waiting(key) === undefined ? undefined : delivery
    },
    async prepare(rendered, checkRecipient, startHandoff, frame, guardWrite) {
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
      const own = isUserTurnCandidate(rendered) ? rendered.delivery : undefined
      const waiting = own === undefined ? undefined : mod.waitingEnd(own.id)
      if (own !== undefined && waiting !== undefined) {
        return {
          acceptedKind: "plain",
          handoff: async () => {
            startHandoff()
            return { settlement: onDisk(waiting, acceptingSessionId, own.id) }
          },
        }
      }
      const comesAgain = waitingPost(rendered) !== undefined
      const accept = await accepted(rendered, acceptingSessionId, checkRecipient, frame)
      if (accept === undefined) return undefined
      if (accept === "withdrawn") return withdrawnTurn(startHandoff)
      const { delivery, turn } = accept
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
      return {
        acceptedKind: "plain",
        handoff: async () => {
          if (comesAgain) {
            const holds = await mod.holdsRow(acceptingSessionId, state.rowsOf(turn.messageId))
            checkRecipient()
            if (holds) {
              startHandoff()
              endWait(turn.messageId)
              void writes.take({ sessionId: acceptingSessionId, messageId: turn.messageId })
              return "taken"
            }
          }
          return await inject(
            comesAgain,
            delivery,
            turn,
            rendered.envelope?.event_id,
            startHandoff,
            acceptingSessionId,
            guardWrite,
          )
        },
      }
    },
    answersPosted: writes.answersPosted,
    idle: writes.idle,
    observe(event) {
      if (options.records !== undefined) {
        options.records.observe(event)
        return
      }
      if (event.kind === "turn-complete") {
        for (const id of event.stop?.withdrawn ?? []) {
          forgetMessage(id)
          endWait(id)
        }
      }
      if (event.kind !== "append") return
      if (event.dispatchMessageId !== undefined) {
        record(event.uuid, event.dispatchMessageId)
        forgetMessage(event.dispatchMessageId)
        return
      }
      if (awaited.length === 0 || (!inPane && event.origin.kind === "composer")) return
      const { message } = event
      if (message.type !== "user" && message.role !== "user") return
      const text = rowText(message.content)
      const said = comparableLines(claudeMidTurnMessage(text) ?? text).join("\n")
      const row = awaited.find(({ body }) => comparableLines(body).join("\n") === said)
      if (row === undefined) return
      forgetRow(row)
      record(event.uuid, row.messageId)
    },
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
  readonly holdsRow: UserTurnMod<ModEffort>["holdsRow"]
  readonly rowOnDisk: UserTurnMod<ModEffort>["rowOnDisk"]
  readonly effortPicked: (effort: ModEffort) => void
}

function claudeUserTurnMod(options: ClaudeUserTurnRouterOptions): UserTurnMod<ModEffort> {
  const { session } = options
  return {
    connected: () => session.connected(),
    deliver: (turn) => session.deliver(turn),
    waitingEnd: (messageId) => session.waitingEnd(messageId),
    holdsRow: options.holdsRow,
    rowOnDisk: options.rowOnDisk,
    turnRefused: (error): error is ComposerSendRefused => error instanceof ComposerSendRefused,
    recordedRow: (eventId) => session.recordedRow(eventId),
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

export function createUserTurnRouter(options: ClaudeUserTurnRouterOptions): ClaudeUserTurnRouter {
  return createModUserTurnRouter(options, claudeUserTurnMod(options))
}
