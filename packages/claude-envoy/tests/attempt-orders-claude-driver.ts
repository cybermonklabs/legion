import { jest, mock, setSystemTime } from "bun:test"
import { appendFileSync, mkdirSync, readFileSync, rmSync } from "node:fs"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamInterruptAnswer,
  parseAgentStreamInterruptAnswer,
} from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import type { DeliveryReplyArgs, DeliveryReplyTarget } from "@legion/envoy-client/delivery"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import {
  resetUserTurnAcceptsForTests,
  STOP_ANSWER_WINDOW_MS,
} from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import {
  ATTEMPT_BODY,
  ATTEMPT_FRAME_BODY,
  ATTEMPT_MESSAGE_ID,
  ATTEMPT_SESSION_ID,
  type AttemptHandoffMode,
  type AttemptKind,
  agentReplyThrough,
  answersThrough,
  FakeDispatch,
  type HostDriver,
  type SessionAnswerCommand,
} from "@legion/pi-shared/test/attempt-orders"
import { ORDER_COMMAND_OUTPUT } from "@legion/pi-shared/test/attempt-table"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import type {
  ModCallArguments,
  ModCallName,
  ModCallResults,
  ModEvent,
  ModWithdrawal,
} from "../hooks/mod-protocol"
import { type ClaudeStop, createClaudeStop } from "../src/claude-stop"
import {
  claudeTranscriptRowSync,
  type NativeRowSync,
  ROW_SYNC_WAIT_MS,
  readClaudeNativeUserRows,
} from "../src/claude-transcript"
import {
  type ChannelDelivery,
  type ChannelDeliveryPath,
  type ChannelNotification,
  type ChannelNotificationOutcome,
  CLAUDE_ENVOY_USER_AGENT,
  createChannelDelivery,
} from "../src/envoy-channel-server"
import {
  createInboxNotifier,
  type InboxNotifier,
  type InboxRows,
  InboxUnansweredError,
  inboxLineRows,
  refusal,
} from "../src/legion-inbox"
import { ModRequestNotSentError, ModRequestUnansweredError } from "../src/mod-link"
import { type ModSession, modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import * as sessionState from "../src/session-state"
import type { TmuxPaneInput } from "../src/session-title"
import { createUserTurnRouter, type UserTurnRouter } from "../src/user-turn-router"
import {
  lateRowsUnread,
  readUserTurnState,
  restoredNativeCandidates,
  STOP_SAVE_RETRY_MS,
  UNKNOWN_SEND_BOUND_MS,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import { ReceiptsBridge } from "./attempt-orders-receipts-bridge"

export interface ClaudeOrderVariant {
  readonly kind: AttemptKind
  readonly mode: Extract<AttemptHandoffMode, "bridge" | "mod-prompt" | "released" | "receipts">
}

export const CLAUDE_ORDER_VARIANTS: readonly (ClaudeOrderVariant & {
  readonly mode: "bridge" | "mod-prompt"
})[] = [
  { kind: "plain", mode: "bridge" },
  { kind: "plain", mode: "mod-prompt" },
  { kind: "command", mode: "bridge" },
  { kind: "command", mode: "mod-prompt" },
]

const SESSION = ATTEMPT_SESSION_ID
const MESSAGE = ATTEMPT_MESSAGE_ID
const keyOf = (attempt: number): string => handledAttemptKey(MESSAGE, attempt)
const DIRECT = `notifications.agent.${SESSION}`
export const DISPATCH_URL = "http://dispatch.test"
export const fixtureToken = fixtureSecret("ord")
const TURN = "turn-running"
const BRIDGE_WITHDREW = `withdrawn by a stop of turn ${TURN}`
const RELEASED_BRIDGE_NOT_TAKEN = "Claude Code ended the step without taking the delivery"
const QUEUE_NOTICE = "Envoy: an earlier notice this session is still taking"

const nativeSessionState = { ...sessionState }
let heldSaves: { readonly file: string; readonly landed: Promise<void> } | undefined
mock.module("../src/session-state", () => ({
  ...nativeSessionState,
  writeDurableStateFile: async (file: string, contents: string) => {
    if (heldSaves !== undefined && file === heldSaves.file) await heldSaves.landed
    await nativeSessionState.writeDurableStateFile(file, contents)
  },
}))

export function personSend(body: string, eventId: string | null, attempt = 1): string {
  const mode = attempt === 1 ? "steer" : "aside"
  return JSON.stringify({
    ...(eventId === null ? {} : { event_id: eventId }),
    source: "dispatch",
    source_event_id: "src-send",
    topic: DIRECT,
    dedupe_key: `agent.${SESSION}.${MESSAGE}:${mode}`,
    issued_at: 1_760_000_000_000,
    payload_summary: body,
    payload: JSON.stringify({
      event: {
        actor: { id: "person", kind: "user" },
        issue_key: null,
        payload: {
          author: { id: "person", kind: "user" },
          body,
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id: MESSAGE,
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
      delivery: { attempt, mode },
    }),
    trace_id: "trace-send",
  })
}

export class HeldCall<T> {
  readonly promise: Promise<T>
  readonly #resolve: (value: T) => void
  readonly #reject: (error: Error) => void
  answered = false

  constructor() {
    const { promise, resolve, reject } = Promise.withResolvers<T>()
    this.promise = promise
    this.#resolve = resolve
    this.#reject = reject
  }

  answer(value: T): void {
    this.answered = true
    this.#resolve(value)
  }

  fail(error: Error): void {
    this.answered = true
    this.#reject(error)
  }
}

interface Prompt {
  readonly call: HeldCall<ModCallResults["session.message"]>
  readonly eventId: string
  readonly text: string
  rowWritten: boolean
  lost: boolean
}

interface InboxLine {
  readonly call: HeldCall<ChannelNotificationOutcome>
  readonly messageId: string
  readonly uuid: string
  readonly content: string
  unreached: boolean
  queued?: boolean
}

type ModAnswer<N extends ModCallName> = (args: ModCallArguments[N]) => Promise<ModCallResults[N]>

class NativeMod {
  readonly prompts: Prompt[] = []
  readonly commands: HeldCall<ModCallResults["command.run"]>[] = []
  #armed: ModCallArguments["session.withdraw"] | undefined
  #committed: ModWithdrawal | undefined
  readonly #answers: { readonly [N in ModCallName]?: ModAnswer<N> }

  constructor(commandAsked: (body: string) => void, promptAsked: (body: string) => void) {
    this.#answers = {
      "session.message": async ({ eventId, message }) => {
        if (message.kind !== "person") return { as: "prompt" }
        promptAsked(message.text)
        const again = this.prompts.find((prompt) => prompt.eventId === eventId)
        if (again !== undefined) return await again.call.promise
        const call = new HeldCall<ModCallResults["session.message"]>()
        this.prompts.push({
          call,
          eventId: eventId ?? "",
          text: message.text,
          rowWritten: false,
          lost: false,
        })
        return await call.promise
      },
      "session.state": async () => ({ interactive: true, idle: false, turnId: TURN, unread: [] }),
      "session.withdraw": async (args) => {
        this.#armed = args
        return { armed: args.turnId === TURN }
      },
      "session.withdraw-cancel": async ({ token }) => {
        if (this.#armed?.token === token) {
          this.#armed = undefined
          return { cancelled: true }
        }
        const committed = this.#committed
        return committed?.token === token
          ? { cancelled: false, stop: committed }
          : { cancelled: false }
      },
      "command.run": async ({ command, args }) => {
        commandAsked(`/${command}${args === undefined ? "" : ` ${args}`}`)
        const call = new HeldCall<ModCallResults["command.run"]>()
        this.commands.push(call)
        return await call.promise
      },
    }
  }

  readonly link = {
    connected: (): boolean => true,
    request: <N extends ModCallName>(
      call: N,
      args: ModCallArguments[N],
    ): Promise<ModCallResults[N]> => {
      const answer = this.#answers[call]
      if (answer === undefined) {
        return Promise.reject(new Error(`the attempt-order mod has no answer for ${call}`))
      }
      return answer(args)
    },
  }

  escape(session: ModSession): void {
    const armed = this.#armed?.turnId === TURN ? this.#armed : undefined
    this.#armed = undefined
    if (armed !== undefined) this.#committed = { token: armed.token, withdrawn: [...armed.waiting] }
    const stop = this.#committed
    session.observe({
      kind: "turn-complete",
      turnId: TURN,
      stopReason: "aborted",
      ...(stop === undefined ? {} : { stop }),
    })
  }
}

interface ClaudeProcess {
  readonly generation: number
  readonly state: UserTurnState
  readonly session: ModSession
  readonly mod: NativeMod
  readonly router: UserTurnRouter
  readonly channel: ChannelDeliveryPath
  readonly lines: InboxLine[]
  readonly warnings: string[]
  readonly tmuxStop: ClaudeStop | undefined
  readonly notice: HeldCall<ChannelNotificationOutcome> | undefined
  readonly lifetime: AbortController
  readonly transcriptSync: CountedRowSync
  dead: boolean
}

export interface RelayFrame {
  readonly generation: number
  readonly attempt: number
  readonly eventId: string | null
  outcome: "in flight" | "acknowledged" | "unanswered"
}

interface RelayProcess {
  readonly generation: number
  readonly channel: ChannelDelivery
  readonly dead: boolean
}

export function enqueueRelayFrame(
  frames: RelayFrame[],
  process: RelayProcess,
  body: string,
  attempt = 1,
  eventId: string | null = `evt-attempt-${frames.length + 1}`,
): void {
  const frame: RelayFrame = {
    generation: process.generation,
    attempt,
    eventId,
    outcome: "in flight",
  }
  frames.push(frame)
  const lifetime: Parameters<ChannelDelivery["enqueue"]>[1] = {
    isOpen: () => !process.dead,
    started: () => undefined,
    replyOnClose: () => undefined,
  }
  void process.channel
    .enqueue({ subject: DIRECT, raw: personSend(body, frame.eventId, attempt) }, lifetime)
    .then(
      async (result) => {
        const settled = typeof result === "object" ? await result.settlement : "done"
        frame.outcome = settled === "done" ? "acknowledged" : "unanswered"
      },
      () => {
        frame.outcome = "unanswered"
      },
    )
}

export function unacknowledgedAttempts(
  frames: readonly RelayFrame[],
  attempts: readonly number[],
  generation: number,
): { readonly waiting: readonly RelayFrame[]; readonly acknowledged: boolean } {
  const live = frames.filter((frame) => frame.generation === generation)
  const acknowledged = attempts.every((attempt) =>
    live.some((frame) => frame.attempt === attempt && frame.outcome === "acknowledged"),
  )
  const waiting = attempts
    .filter(
      (attempt) =>
        !live.some(
          (frame) =>
            frame.attempt === attempt &&
            (frame.outcome === "acknowledged" || frame.outcome === "in flight"),
        ),
    )
    .map((attempt) => {
      const ofAttempt = frames.filter((frame) => frame.attempt === attempt)
      const again = ofAttempt.find((frame) => frame.outcome !== "acknowledged") ?? ofAttempt[0]
      if (again === undefined) throw new Error(`the relay sent no frame of attempt ${attempt}`)
      return again
    })
  return { waiting, acknowledged }
}

export async function postReplyThrough(
  client: DispatchClient,
  target: DeliveryReplyTarget,
  result: DeliveryReplyArgs,
  sessionId: string,
  acceptingSessionId: string | undefined,
): Promise<undefined> {
  const { command_outcome, ...ordinary } = result
  const sent = command_outcome !== undefined && sessionId !== acceptingSessionId ? ordinary : result
  const { followUp, ...body } = sent
  await client.deliveryReply(
    target.resource,
    target.id,
    {
      actor: { kind: "session", id: sessionId },
      attempt: target.attempt,
      ...target.replyFields,
      ...body,
    },
    followUp === undefined ? {} : { followUp },
  )
  return undefined
}

export class WriteChainWatch {
  readonly #watched = new WeakSet<Promise<void>>()
  readonly #settled = new WeakSet<Promise<void>>()

  settled(idle: Promise<void>): boolean {
    if (this.#settled.has(idle)) return true
    if (!this.#watched.has(idle)) {
      this.#watched.add(idle)
      void idle.then(() => this.#settled.add(idle))
    }
    return false
  }
}

interface CountedRowSync {
  readonly rowSync: NativeRowSync
  readonly inFlight: () => number
}

function countedRowSync(transcript: string): CountedRowSync {
  let waited = 0
  const synced = claudeTranscriptRowSync(async () => transcript, undefined, {
    now: () => waited,
    sleep: async () => {
      waited += ROW_SYNC_WAIT_MS
    },
  })
  let running = 0
  const counted = <T>(call: Promise<T>): Promise<T> => {
    running += 1
    return call.finally(() => {
      running -= 1
    })
  }
  return {
    rowSync: {
      sync: (rows, failures) => counted(synced.sync(rows, failures)),
      held: (rows, failures) => counted(synced.held(rows, failures)),
      holds: (rows) => counted(synced.holds(rows)),
      close: () => synced.close(),
    },
    inFlight: () => running,
  }
}

export async function turnsUntilQuiet(
  progress: () => string,
  settled: () => boolean,
  what: string,
  state: () => string,
): Promise<void> {
  let previous: string | undefined
  await turnsUntil(
    what,
    () => {
      const current = progress()
      const quiet = current === previous && settled()
      previous = current
      return quiet
    },
    { state },
  )
}

export class Continuations<Kind extends string> {
  #from: string | undefined
  readonly #run = new Set<Kind>()

  from(saved: string): void {
    if (saved === this.#from) return
    this.#from = saved
    this.#run.clear()
  }

  take(kind: Kind): boolean {
    if (this.#run.has(kind)) return false
    this.#run.add(kind)
    return true
  }
}

type StoppedAnswer = Extract<AgentStreamInterruptAnswer, { readonly outcome: "stopped" }>

function stoppedAnswer(
  withdrawn: readonly string[],
  attempts?: readonly (number | null)[],
): StoppedAnswer {
  const answer = parseAgentStreamInterruptAnswer({
    v: AGENT_STREAM_PROTOCOL,
    outcome: "stopped",
    withdrawn: [...withdrawn],
    ...(attempts === undefined ? {} : { withdrawn_attempts: [...attempts] }),
  })
  if (answer?.outcome !== "stopped") {
    throw new Error(`the Stop's answer ${JSON.stringify(withdrawn)} is no stopped answer`)
  }
  return answer
}

export class ClaudeOrderDriver implements HostDriver {
  readonly host = "claude" as const
  readonly kind: AttemptKind
  readonly mode: ClaudeOrderVariant["mode"]
  readonly dispatch: FakeDispatch
  readonly nativeInputs: string[] = []
  readonly #directory: string
  readonly #body: string
  readonly #processes: ClaudeProcess[] = []
  readonly #frames: RelayFrame[] = []
  #written = 0
  readonly #carded = new Set<number>()
  #commandRuns = 0
  #now = 1_760_000_000_000
  #stopping: Promise<void> | undefined
  #stopsPressed = 0
  #stopFailure: unknown
  #savesRefused = false
  #saveLanding: (() => void) | undefined
  #readFails = false
  #readsInFlight = 0
  #bridge: ReceiptsBridge | undefined
  #acknowledged = false
  readonly #continuations = new Continuations<`frame#${number}` | "heartbeat">()
  readonly #writes = new WriteChainWatch()

  private constructor(variant: ClaudeOrderVariant, directory: string) {
    this.kind = variant.kind
    this.mode = variant.mode
    this.#directory = directory
    this.#body = ATTEMPT_FRAME_BODY[variant.kind]
    this.dispatch = new FakeDispatch({ body: ATTEMPT_BODY[variant.kind] })
  }

  static async start(variant: ClaudeOrderVariant, directory: string): Promise<ClaudeOrderDriver> {
    jest.useFakeTimers()
    try {
      resetUserTurnAcceptsForTests()
      const driver = new ClaudeOrderDriver(variant, directory)
      setSystemTime(driver.#now)
      mkdirSync(dirname(driver.#transcript), { recursive: true })
      appendFileSync(driver.#transcript, "")
      if (variant.mode === "receipts") {
        driver.#bridge = await ReceiptsBridge.start(driver.#bridgePath, (content) =>
          driver.nativeInputs.push(content),
        )
      }
      driver.#processes.push(await driver.#startProcess())
      return driver
    } catch (error) {
      setSystemTime()
      jest.useRealTimers()
      throw error
    }
  }

  #receiptsInbox(bridge: ReceiptsBridge, signal: AbortSignal, warnings: string[]): InboxNotifier {
    const notifier = createInboxNotifier(this.#bridgePath, this.#bridgePath, this.#bridgePath, {
      signal,
      log: (line) => warnings.push(line),
      now: () => this.#now,
    })
    return {
      ...notifier,
      notification: (line) => {
        if (line.eventId !== undefined) bridge.expect(line.eventId)
        return notifier.notification(line)
      },
    }
  }

  get #bridgePath(): string {
    return join(this.#directory, "inbox.sock")
  }

  get #inPane(): boolean {
    return this.mode !== "mod-prompt"
  }

  get #rows(): InboxRows {
    return this.mode === "released" ? "message" : "attempt"
  }

  get #live(): ClaudeProcess {
    const process = this.#processes.at(-1)
    if (process === undefined) throw new Error("the Claude Code session has not started")
    return process
  }

  get #transcript(): string {
    return join(this.#directory, "claude-config", "projects", "project", `${SESSION}.jsonl`)
  }

  get relayAckCommitted(): boolean {
    return this.#acknowledged
  }
  get written(): number {
    return this.#written
  }
  get cards(): number {
    return this.#carded.size
  }
  get commandRuns(): number {
    return this.#commandRuns
  }
  get withdrawnAttempts(): readonly number[] {
    const { state } = this.#live
    return this.dispatch.attempts.filter(
      (attempt) => state.withdrawal(keyOf(attempt)) !== undefined,
    )
  }

  async #startProcess(): Promise<ClaudeProcess> {
    const generation = this.dispatch.generation
    const file = userTurnStateFile(this.#directory, SESSION)
    const restored = await readUserTurnState(file)
    const read = (): Promise<ReadonlySet<string>> => {
      this.#readsInFlight += 1
      return readClaudeNativeUserRows(join(this.#directory, "claude-config"), SESSION).finally(
        () => {
          this.#readsInFlight -= 1
        },
      )
    }
    const readFails = this.#readFails
    this.#readFails = false
    const nativeRows =
      this.#inPane &&
      (restoredNativeCandidates(restored).length > 0 ||
        (this.mode === "receipts" && lateRowsUnread(restored)))
        ? readFails
          ? { read }
          : await read()
        : undefined
    const transcriptSync = countedRowSync(this.#transcript)
    const state = userTurnState(
      file,
      restored,
      () => this.#now,
      nativeRows,
      transcriptSync.rowSync,
      this.mode === "receipts" ? { receiptBridge: true } : undefined,
    )
    const lifetime = new AbortController()
    const processFetch = this.dispatch.fetch
    const warnings: string[] = []
    const lines: InboxLine[] = []
    const mod = new NativeMod(
      (body) => {
        this.nativeInputs.push(body)
        this.#commandRuns += 1
      },
      (body) => this.nativeInputs.push(body),
    )
    const session = modSession({ link: mod.link, warn: (text) => warnings.push(text) })
    const client = (deadlineMs?: number): DispatchClient =>
      new DispatchClient(DISPATCH_URL, bearerCredential(fixtureToken), processFetch, {
        ...(deadlineMs === undefined ? {} : { deadlineMs }),
        userAgent: CLAUDE_ENVOY_USER_AGENT,
      })
    const postReply = (
      target: DeliveryReplyTarget,
      result: DeliveryReplyArgs,
      sessionId: string,
      acceptingSessionId: string | undefined,
    ): Promise<undefined> =>
      postReplyThrough(client(), target, result, sessionId, acceptingSessionId)
    const router = createUserTurnRouter({
      dispatch: (ms) => Promise.resolve(client(ms)),
      effortPicked: () => undefined,
      refreshSettings: () => undefined,
      reply: (delivery, result, acceptingSessionId) =>
        postReply(delivery, result, SESSION, acceptingSessionId),
      session,
      sessionId: () => SESSION,
      state,
      taken: async () => undefined,
      warn: (text) => warnings.push(text),
      log: (text) => warnings.push(text),
      ...(this.#bridge !== undefined
        ? { inbox: this.#receiptsInbox(this.#bridge, lifetime.signal, warnings) }
        : this.#inPane
          ? {
              inbox: {
                rows: this.#rows,
                notification: (line: ChannelNotification): Promise<ChannelNotificationOutcome> => {
                  const call = new HeldCall<ChannelNotificationOutcome>()
                  this.nativeInputs.push(line.content)
                  lines.push({
                    call,
                    messageId: line.messageId ?? "",
                    uuid: inboxLineRows(line, line.eventId ?? "", this.#rows).uuid,
                    content: line.content,
                    unreached: false,
                  })
                  return call.promise
                },
              },
            }
          : {}),
    })
    const notice =
      this.kind === "command" &&
      this.dispatch.attempts.every((attempt) => state.command(keyOf(attempt)) === undefined)
        ? new HeldCall<ChannelNotificationOutcome>()
        : undefined
    const channel = createChannelDelivery({
      identity: new SessionIdentity(SESSION, this.#directory),
      notifier: {
        notification: (line): Promise<ChannelNotificationOutcome> => {
          if (notice !== undefined && line.content === QUEUE_NOTICE && line.eventId === undefined)
            return notice.promise
          const frame = this.#frames.find((sent) => sent.eventId === line.eventId)
          if (frame !== undefined) this.#carded.add(frame.attempt)
          else if (line.nativeAttempt?.messageId === MESSAGE)
            this.#carded.add(this.dispatch.acceptedAttempt ?? 1)
          return Promise.resolve("taken")
        },
      },
      reply: (target, result, recipient) => postReply(target, result, recipient, recipient),
      routing: () => ({ router, state }),
      ...(this.#inPane
        ? { bridgeQueue: true }
        : { unreadPersonMessages: async () => (await session.stopState()).unread }),
      stderr: (line) => warnings.push(line),
    })
    if (notice !== undefined) void channel.notice(QUEUE_NOTICE).catch(() => undefined)
    const pane: TmuxPaneInput = {
      verify: async () => undefined,
      key: async (_key, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        mod.escape(session)
        return true
      },
    }
    return {
      generation,
      state,
      session,
      mod,
      router,
      channel,
      lines,
      warnings,
      tmuxStop:
        this.mode === "mod-prompt"
          ? createClaudeStop({
              inboxSocket: undefined,
              stopSocket: undefined,
              tmux: { pane, mod: session },
              sessionId: () => SESSION,
              markWaiting: channel.markWaitingPersonMessages,
              log: (line) => warnings.push(line),
            })
          : undefined,
      notice,
      lifetime,
      transcriptSync,
      dead: false,
    }
  }

  #enqueue(attempt = 1): void {
    enqueueRelayFrame(this.#frames, this.#live, this.#body, attempt)
  }

  frame(): Promise<void> {
    this.#enqueue()
    return Promise.resolve()
  }

  redeliver(): Promise<void> {
    this.#enqueue()
    return Promise.resolve()
  }

  redeliverUnnamed(): Promise<void> {
    enqueueRelayFrame(this.#frames, this.#live, this.#body, 1, null)
    return Promise.resolve()
  }

  brokerRedeliver(): Promise<void> {
    const frame = this.#frames.find((sent) => sent.attempt === 1 && sent.outcome !== "acknowledged")
    if (frame === undefined) throw new Error("No frame of attempt 1 waits for an ACK")
    enqueueRelayFrame(this.#frames, this.#live, this.#body, 1, frame.eventId)
    return Promise.resolve()
  }

  retry(): Promise<void> {
    this.#enqueue(this.dispatch.attempts.at(-1))
    return Promise.resolve()
  }

  agentReply(): Promise<void> {
    return agentReplyThrough(this.dispatch, "claude")
  }

  answers(): Promise<SessionAnswerCommand | undefined> {
    return answersThrough(this.dispatch)
  }

  stop(): Promise<void> {
    const process = this.#live
    if (this.#stopsPressed++ > 0) for (const line of process.lines) line.unreached = false
    const answering = this.#inPane ? this.#bridgeStop(process) : this.#tmuxStop(process)
    const stopping = answering
      .then(
        (answer) => {
          if (!process.dead) this.dispatch.holdStopAnswer(answer, process.generation)
        },
        (error: unknown) => {
          this.#stopFailure = error
        },
      )
      .finally(() => {
        if (this.#stopping === stopping) this.#stopping = undefined
      })
    this.#stopping = stopping
    return Promise.resolve()
  }

  stopSaveFails(): Promise<void> {
    const file = userTurnStateFile(this.#directory, SESSION)
    rmSync(file, { force: true })
    mkdirSync(file)
    this.#savesRefused = true
    return this.stop()
  }

  handedSaveHeld(): Promise<void> {
    const landed = Promise.withResolvers<void>()
    this.#saveLanding = landed.resolve
    heldSaves = { file: userTurnStateFile(this.#directory, SESSION), landed: landed.promise }
    return Promise.resolve()
  }

  handedSaveLands(): Promise<void> {
    heldSaves = undefined
    this.#saveLanding?.()
    this.#saveLanding = undefined
    return Promise.resolve()
  }

  savesLand(): Promise<void> {
    rmSync(userTurnStateFile(this.#directory, SESSION), { recursive: true })
    this.#savesRefused = false
    this.#now += STOP_SAVE_RETRY_MS
    jest.advanceTimersByTime(STOP_SAVE_RETRY_MS)
    setSystemTime(this.#now)
    return Promise.resolve()
  }

  async #bridgeStop(process: ClaudeProcess): Promise<StoppedAnswer> {
    const marked = process.channel.markWaitingPersonMessages(TURN)
    const byBridge: string[] = []
    for (const line of process.lines) {
      if (line.unreached) continue
      if (line.queued === true) {
        line.queued = false
        byBridge.push(line.messageId)
        continue
      }
      if (line.call.answered) continue
      line.call.answer({ outcome: "withdrawn", reason: BRIDGE_WITHDREW })
      byBridge.push(line.messageId)
    }
    for (const held of this.#bridge?.unanswered() ?? []) {
      if (held.unreached) continue
      this.#bridge?.withdraw(held, BRIDGE_WITHDREW)
      byBridge.push(held.line.message ?? "")
    }
    const withdrawals = await marked.finish(byBridge)
    if (withdrawals === undefined) {
      throw new Error("the Stop's records were on disk only past its switch point")
    }
    return stoppedAnswer(
      withdrawals.map(({ id }) => id),
      withdrawals.map(({ attempt }) => {
        if (attempt === undefined) throw new Error("A bridge withdrawal has no attempt")
        return attempt
      }),
    )
  }

  async #tmuxStop(process: ClaudeProcess): Promise<StoppedAnswer> {
    if (process.tmuxStop === undefined) throw new Error("a terminal session has no tmux Stop")
    const result = await process.tmuxStop.stopTurn(TURN)
    if (result.outcome !== "stopped") {
      throw new Error(`the tmux Stop answered ${JSON.stringify(result)}, not stopped`)
    }
    return stoppedAnswer(result.withdrawn, result.withdrawn_attempts)
  }

  write(): Promise<void> {
    const process = this.#live
    if (this.#bridge !== undefined) {
      const held = this.#bridge.unanswered()[0]
      if (held !== undefined) {
        this.#writeRow(held.line.uuid)
        this.#bridge.take(held)
      }
    } else if (this.#inPane) {
      const line = process.lines.find((held) => !held.call.answered)
      if (line !== undefined) this.#take(line)
    } else {
      const prompt = process.mod.prompts.find((held) => !held.rowWritten && !held.lost)
      if (prompt !== undefined) this.#writePromptRow(process, prompt)
    }
    return Promise.resolve()
  }

  writeUnanswered(): Promise<void> {
    const process = this.#live
    if (this.#bridge !== undefined) {
      const held = this.#bridge.unanswered()[0]
      if (held === undefined) throw new Error("The bridge holds no line to leave unanswered")
      this.#bridge.hangUp(held)
    } else if (this.#inPane) {
      const line = process.lines.find((held) => !held.call.answered)
      if (line === undefined) throw new Error("The bridge holds no line to leave unanswered")
      line.call.fail(
        new InboxUnansweredError(line.messageId, new Error("the inbox connection ended")),
      )
      line.queued = true
    } else {
      const prompt = process.mod.prompts.find((held) => !held.call.answered)
      if (prompt === undefined) throw new Error("The mod holds no prompt to answer late")
      prompt.lost = true
      prompt.call.fail(new ModRequestUnansweredError("the mod did not answer session.message"))
    }
    return Promise.resolve()
  }

  writeNotTaken(): Promise<void> {
    const line = this.#live.lines.find((held) => !held.call.answered)
    if (line === undefined) throw new Error("The bridge holds no line to answer not taken")
    line.call.fail(
      refusal(line.messageId, { ok: false, error: RELEASED_BRIDGE_NOT_TAKEN }, "the line"),
    )
    return Promise.resolve()
  }

  takenRowUnsaved(): Promise<void> {
    const held = this.#bridge?.unanswered()[0]
    if (held === undefined) throw new Error("The bridge holds no line to take")
    const row = `row-rehanded-${this.#written + 1}`
    this.#writeRow(row)
    const state = this.#live.state as unknown as {
      saveRowUuid(key: string, row: string): Promise<void>
    }
    const save = state.saveRowUuid.bind(state)
    state.saveRowUuid = () => {
      state.saveRowUuid = save
      return Promise.reject(new Error("the disk is full"))
    }
    this.#bridge?.take(held, row)
    return Promise.resolve()
  }

  lineUnreached(): Promise<void> {
    const held = this.#bridge?.unanswered()[0]
    if (held !== undefined) {
      held.unreached = true
      return Promise.resolve()
    }
    const line = this.#live.lines.find((each) => !each.call.answered)
    if (line === undefined) throw new Error("The bridge holds no line out of a Stop's reach")
    line.unreached = true
    return Promise.resolve()
  }

  requestNotSent(): Promise<void> {
    if (this.mode !== "mod-prompt") throw new Error("Only the mod's write request goes unsent")
    const { mod } = this.#live
    const prompt = mod.prompts.find((held) => !held.call.answered)
    if (prompt === undefined) throw new Error("The mod holds no write request to leave unsent")
    mod.prompts.splice(mod.prompts.indexOf(prompt), 1)
    prompt.call.fail(new ModRequestNotSentError("the mod request session.message was not sent"))
    return Promise.resolve()
  }

  async unsavedWrite(): Promise<void> {
    if (this.mode !== "bridge") throw new Error("A terminal prompt has no tagged native row")
    const line = this.#live.lines.find((held) => !held.call.answered)
    if (line === undefined) throw new Error("The bridge holds no Send to write before death")
    this.#writeRow(line.uuid)
    await this.restart()
  }

  #writeRow(uuid: string, words?: string): void {
    const message = words === undefined ? { role: "user" } : { role: "user", content: words }
    appendFileSync(this.#transcript, `${JSON.stringify({ type: "user", uuid, message })}\n`)
    this.#written += 1
  }

  #take(line: InboxLine): void {
    if (this.mode === "released") {
      const uuid = `row-released-${this.#written + 1}`
      this.#writeRow(uuid, line.content)
      this.#live.router.observe({
        kind: "append",
        uuid,
        door: "prompt",
        origin: { kind: "user" },
        message: { type: "user", content: [{ type: "text", text: line.content }] },
      })
    } else this.#writeRow(line.uuid)
    line.call.answer("taken")
  }

  #writePromptRow(process: ClaudeProcess, prompt: Prompt): void {
    prompt.rowWritten = true
    const row: ModEvent = {
      kind: "append",
      uuid: `row-${prompt.eventId}`,
      door: "prompt",
      origin: { kind: "user" },
      message: { type: "user", content: [{ type: "text", text: prompt.text }] },
    }
    this.#writeRow(row.uuid)
    process.session.observe(row)
    process.router.observe(row)
  }

  hostHandoffComplete(): Promise<void> {
    if (this.mode === "mod-prompt") {
      this.#live.mod.prompts.find((prompt) => !prompt.call.answered)?.call.answer({ as: "prompt" })
    }
    return Promise.resolve()
  }

  commandStart(): Promise<void> {
    const { notice, state } = this.#live
    const queued = this.dispatch.attempts.some(
      (attempt) => state.command(keyOf(attempt)) === "queued",
    )
    if (notice !== undefined && !notice.answered && queued) {
      notice.answer("taken")
    }
    return Promise.resolve()
  }

  commandResult(): Promise<void> {
    this.#live.mod.commands.find((call) => !call.answered)?.answer({ text: ORDER_COMMAND_OUTPUT })
    return Promise.resolve()
  }

  restart(): Promise<void> {
    return this.#restart(UNKNOWN_SEND_BOUND_MS)
  }

  restartWithinBound(): Promise<void> {
    return this.#restart(0)
  }

  restartReadFails(): Promise<void> {
    this.#readFails = true
    return this.#restart(0)
  }

  async #restart(clockMoves: number): Promise<void> {
    this.#live.dead = true
    this.#live.lifetime.abort()
    this.#bridge?.dropConnections()
    void this.#live.transcriptSync.rowSync.close().catch(() => undefined)
    resetUserTurnAcceptsForTests()
    this.#moveClock(clockMoves)
    this.#processes.push(await this.#startProcess())
  }

  passBound(): Promise<void> {
    this.#moveClock(UNKNOWN_SEND_BOUND_MS)
    return Promise.resolve()
  }

  recoverPass(_occurrence: number): Promise<void> {
    this.#heartbeat()
    return Promise.resolve()
  }

  #heartbeat(): void {
    const { router, warnings } = this.#live
    void router.recover().catch((error: unknown) => {
      warnings.push(`the recovery pass failed: ${String(error)}`)
    })
  }

  expireStopAnswerWindow(): Promise<void> {
    this.#moveClock(STOP_ANSWER_WINDOW_MS + 1)
    return Promise.resolve()
  }

  #moveClock(ms: number): void {
    this.#now += ms
    setSystemTime(this.#now)
  }

  async flush(): Promise<void> {
    await turnsUntilQuiet(
      () => this.#progress(),
      () =>
        (this.#writes.settled(this.#live.state.idle()) || this.#saveLanding !== undefined) &&
        this.#live.transcriptSync.inFlight() === 0 &&
        this.#readsInFlight === 0 &&
        (this.#bridge?.settled() ?? true) &&
        (this.#stopping === undefined || this.#savesRefused || this.#saveLanding !== undefined),
      "the Claude Code session to reach its next external gate",
      () => this.#describe(),
    )
    if (this.#stopFailure !== undefined) {
      const failure = this.#stopFailure
      this.#stopFailure = undefined
      throw failure
    }
  }

  #progress(): string {
    return JSON.stringify([
      this.#external(),
      this.#frames.map((frame) => frame.outcome),
      this.#live.warnings.length,
    ])
  }

  #external(): string {
    return JSON.stringify([this.dispatch.posts.length, this.#saved()])
  }

  #saved(): string {
    const process = this.#live
    let file: string
    try {
      file = readFileSync(userTurnStateFile(this.#directory, SESSION), "utf8")
    } catch {
      file = "no state file"
    }
    return JSON.stringify([
      this.dispatch.attempts.map((attempt) => this.dispatch.observation(attempt)),
      this.#written,
      [...this.#carded],
      this.#commandRuns,
      process.lines.map((line) => line.call.answered),
      this.#bridge?.held.map((held) => held.answered),
      process.mod.prompts.map((prompt) => [prompt.call.answered, prompt.rowWritten]),
      process.mod.commands.map((call) => call.answered),
      process.notice?.answered,
      this.#frames.filter((frame) => frame.outcome === "acknowledged").length,
      file,
    ])
  }

  #describe(): string {
    const process = this.#live
    return JSON.stringify({
      generation: process.generation,
      posts: this.dispatch.posts.map((post) => `${post.generation}/${post.route}`),
      frames: this.#frames,
      lines: process.lines.length,
      prompts: process.mod.prompts.length,
      commands: process.mod.commands.length,
      stopping: this.#stopping !== undefined,
      warnings: process.warnings.slice(-3),
    })
  }

  async settle(): Promise<boolean> {
    const process = this.#live
    const held = this.#bridge?.unanswered()[0]
    if (held !== undefined) {
      this.#writeRow(held.line.uuid)
      this.#bridge?.take(held)
      return true
    }
    const line = process.lines.find((each) => !each.call.answered)
    if (line !== undefined) {
      this.#take(line)
      return true
    }
    const prompt = process.mod.prompts.find((held) => !held.call.answered)
    if (prompt !== undefined) {
      prompt.call.answer({ as: "prompt" })
      return true
    }
    const unwritten = process.mod.prompts.find((held) => !held.rowWritten && !held.lost)
    if (unwritten !== undefined) {
      this.#writePromptRow(process, unwritten)
      return true
    }
    const command = process.mod.commands.find((call) => !call.answered)
    if (command !== undefined) {
      command.answer({ text: ORDER_COMMAND_OUTPUT })
      return true
    }
    if (process.notice !== undefined && !process.notice.answered) {
      process.notice.answer("taken")
      return true
    }
    const saved = this.#saved()
    this.#continuations.from(saved)
    const before = JSON.stringify([this.dispatch.posts.length, saved])
    const relay = unacknowledgedAttempts(this.#frames, this.dispatch.attempts, process.generation)
    if (relay.acknowledged) this.#acknowledged = true
    for (const frame of relay.waiting) {
      if (!this.#continuations.take(`frame#${frame.attempt}`)) continue
      enqueueRelayFrame(this.#frames, process, this.#body, frame.attempt, frame.eventId)
      await this.flush()
      if (this.#external() !== before) return true
    }
    if (!this.#continuations.take("heartbeat")) return false
    this.#heartbeat()
    await this.flush()
    return this.#external() !== before
  }

  async close(): Promise<void> {
    await this.handedSaveLands()
    for (const process of this.#processes) {
      process.dead = true
      process.lifetime.abort()
    }
    await this.#bridge?.close()
    jest.clearAllTimers()
    setSystemTime()
    jest.useRealTimers()
    await Promise.allSettled(this.#processes.map((each) => each.transcriptSync.rowSync.close()))
  }
}
