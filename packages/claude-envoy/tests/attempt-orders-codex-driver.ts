import { jest } from "bun:test"
import { appendFileSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { bearerCredential } from "@legion/envoy-client/bearer"
import type { ActiveDispatchConfig } from "@legion/envoy-client/dispatch-config"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import {
  ATTEMPT_BODY,
  ATTEMPT_FRAME_BODY,
  ATTEMPT_MESSAGE_ID,
  ATTEMPT_SESSION_ID,
  type AttemptKind,
  agentReplyThrough,
  answersThrough,
  FakeDispatch,
  type HostDriver,
  type SessionAnswerCommand,
} from "@legion/pi-shared/test/attempt-orders"
import type { OrderVariant } from "@legion/pi-shared/test/attempt-table"
import type { Subprocess } from "bun"
import {
  admissionHeld,
  type CodexAdmission,
  claimAdmission,
  hookTakeState,
  type NativeClaimant,
  nativeMessageRows,
} from "../src/codex/codex-admission"
import { type CodexAgentStream, startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { codexInboxDirectory, inboxDeliveries } from "../src/codex/codex-inbox"
import { dispatchMessageId, withoutDispatchMarker } from "../src/codex/codex-message-id"
import { processStarted } from "../src/codex/codex-process-reads"
import { CODEX_ENVOY_USER_AGENT, codexDispatchClient } from "../src/codex/codex-server"
import {
  type CodexTranscriptEvent,
  receiptEvents,
  transcriptReader,
} from "../src/codex/codex-transcript"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { type ChannelDeliveryPath, createChannelDelivery } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import type { UserTurnRouter } from "../src/user-turn-router"
import {
  readUserTurnState,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import {
  Continuations,
  DISPATCH_URL,
  enqueueRelayFrame,
  fixtureToken,
  HeldCall,
  postReplyThrough,
  type RelayFrame,
  turnsUntilQuiet,
  unacknowledgedAttempts,
  WriteChainWatch,
} from "./attempt-orders-claude-driver"
import { FakeNats } from "./channel-session-harness"

export interface CodexOrderVariant extends OrderVariant {
  readonly host: "codex"
  readonly mode: "not-applicable"
}

export const CODEX_ORDER_VARIANTS: readonly CodexOrderVariant[] = [
  { host: "codex", kind: "plain", mode: "not-applicable" },
  { host: "codex", kind: "command", mode: "not-applicable" },
]

const SESSION = ATTEMPT_SESSION_ID
const MESSAGE = ATTEMPT_MESSAGE_ID
const keyOf = (attempt: number): string => handledAttemptKey(MESSAGE, attempt)

interface QueuedPrompt {
  readonly text: string
  readonly call: HeldCall<void>
  taken: boolean
}

class NativeCodex {
  readonly queued: QueuedPrompt[] = []
  readonly #queuedLine: (text: string) => void
  #process: Subprocess | undefined

  constructor(queuedLine: (text: string) => void) {
    this.#queuedLine = queuedLine
  }

  readonly queue = (text: string): Promise<void> => {
    this.#queuedLine(text)
    const call = new HeldCall<void>()
    this.queued.push({ text, call, taken: false })
    return call.promise
  }

  claimant(): NativeClaimant {
    this.#process ??= Bun.spawn(["sleep", "86400"], {
      stdin: "ignore",
      stdout: "ignore",
      stderr: "ignore",
    })
    const { pid } = this.#process
    const started = processStarted(pid)
    if (started === undefined) throw new Error(`cannot read the start of native host ${pid}`)
    return { pid, started }
  }

  async end(): Promise<void> {
    const process = this.#process
    if (process === undefined) return
    if (!process.killed) process.kill()
    await process.exited
  }
}

interface CodexProcess {
  readonly generation: number
  readonly state: UserTurnState
  readonly stream: CodexAgentStream
  readonly native: NativeCodex
  readonly router: UserTurnRouter
  readonly channel: ChannelDeliveryPath
  readonly warnings: string[]
  dead: boolean
}

export class CodexOrderDriver implements HostDriver {
  readonly host = "codex" as const
  readonly kind: AttemptKind
  readonly mode = "not-applicable" as const
  readonly dispatch: FakeDispatch
  readonly nativeInputs: string[] = []
  readonly #directory: string
  readonly #body: string
  readonly #rollout: string
  readonly #admission: CodexAdmission
  readonly #dispatchConfig: ActiveDispatchConfig
  readonly #processes: CodexProcess[] = []
  readonly #frames: RelayFrame[] = []
  #rows = 0
  readonly #carded = new Set<number>()
  #commandRuns = 0
  #acknowledged = false
  readonly #continuations = new Continuations<`frame#${number}` | "heartbeat">()
  readonly #writes = new WriteChainWatch()

  private constructor(variant: CodexOrderVariant, directory: string) {
    this.kind = variant.kind
    this.#directory = directory
    this.#body = ATTEMPT_FRAME_BODY[variant.kind]
    this.#rollout = join(directory, "rollout.jsonl")
    this.#admission = {
      stateDirectory: directory,
      sessionId: SESSION,
      transcriptPath: this.#rollout,
    }
    this.#dispatchConfig = {
      enabled: true,
      url: DISPATCH_URL,
      credential: bearerCredential(fixtureToken),
    }
    this.dispatch = new FakeDispatch({ body: ATTEMPT_BODY[variant.kind] })
  }

  static async start(variant: CodexOrderVariant, directory: string): Promise<CodexOrderDriver> {
    jest.useFakeTimers()
    try {
      resetUserTurnAcceptsForTests()
      const driver = new CodexOrderDriver(variant, directory)
      writeFileSync(driver.#rollout, "")
      driver.#processes.push(await driver.#startProcess())
      return driver
    } catch (error) {
      jest.useRealTimers()
      throw error
    }
  }

  get #live(): CodexProcess {
    const process = this.#processes.at(-1)
    if (process === undefined) throw new Error("the Codex session has not started")
    return process
  }

  get relayAckCommitted(): boolean {
    return this.#acknowledged
  }
  get written(): number {
    return this.#rows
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

  async #startProcess(): Promise<CodexProcess> {
    const generation = this.dispatch.generation
    const file = userTurnStateFile(this.#directory, SESSION)
    const state = userTurnState(file, await readUserTurnState(file))
    const processFetch = this.dispatch.fetch
    const warnings: string[] = []
    const warn = (text: string): void => {
      warnings.push(text)
    }
    const stream = startCodexAgentStream({ connection: new FakeNats(), sessionId: SESSION, warn })
    for (const line of readFileSync(this.#rollout, "utf8").split("\n")) {
      for (const event of this.#lineEvents(line)) stream.event(event)
    }
    const native = new NativeCodex((text) => {
      this.nativeInputs.push(withoutDispatchMarker(text))
      if (withoutDispatchMarker(text).startsWith("/")) this.#commandRuns += 1
    })
    const delivery = createCodexDelivery({
      inboxDirectory: (sessionId) => codexInboxDirectory(this.#directory, sessionId),
      queue: (item) => native.queue(item.content),
      sessionId: () => SESSION,
      nativeRow: async (_sessionId, messageId) => nativeMessageRows(this.#rollout).has(messageId),
      hookTake: (_sessionId, messageId, line) => hookTakeState(this.#admission, messageId, line),
      warn,
    })
    const replyClient = (): DispatchClient =>
      new DispatchClient(DISPATCH_URL, this.#dispatchConfig.credential, processFetch, {
        userAgent: CODEX_ENVOY_USER_AGENT,
      })
    const router = createCodexUserTurnRouter({
      taken: async () => undefined,
      sessionId: () => SESSION,
      state,
      dispatch: async (ms) => codexDispatchClient(this.#dispatchConfig, ms, processFetch),
      reply: (target, result, acceptingSessionId) =>
        postReplyThrough(replyClient(), target, result, SESSION, acceptingSessionId),
      deliver: delivery.deliver,
      ask: () => Promise.reject(new Error("a person's Send asks no side question")),
      expect: stream.expect,
      warn,
      log: warn,
      wasWritten: (messageId) => stream.hasWritten(messageId),
      nativeReady: () => Promise.resolve(),
      nativeAdmission: {
        ready: () => true,
        held: (messageId) => admissionHeld(this.#admission, messageId),
      },
    })
    const channel = createChannelDelivery({
      identity: new SessionIdentity(SESSION, this.#directory),
      notifier: {
        notification: (line) => {
          const frame = this.#frames.find((sent) => sent.eventId === line.eventId)
          if (frame !== undefined) this.#carded.add(frame.attempt)
          else if (line.nativeAttempt?.messageId === MESSAGE)
            this.#carded.add(this.dispatch.acceptedAttempt ?? 1)
          return Promise.resolve()
        },
      },
      reply: (target, result, recipient) =>
        postReplyThrough(replyClient(), target, result, recipient, recipient),
      routing: () => ({ router, state }),
      stderr: warn,
    })
    return { generation, state, stream, native, router, channel, warnings, dead: false }
  }

  frame(): Promise<void> {
    enqueueRelayFrame(this.#frames, this.#live, this.#body)
    return Promise.resolve()
  }

  redeliver(): Promise<void> {
    enqueueRelayFrame(this.#frames, this.#live, this.#body)
    return Promise.resolve()
  }

  retry(): Promise<void> {
    enqueueRelayFrame(this.#frames, this.#live, this.#body, this.dispatch.attempts.at(-1))
    return Promise.resolve()
  }

  agentReply(): Promise<void> {
    return agentReplyThrough(this.dispatch, "codex")
  }

  answers(): Promise<SessionAnswerCommand | undefined> {
    return answersThrough(this.dispatch)
  }

  stop(): Promise<void> {
    return Promise.reject(new Error("Codex has no Stop entry point; no Codex order holds a Stop"))
  }

  write(): Promise<void> {
    if (this.kind === "command") {
      return Promise.reject(new Error("a slash Send has no native row; no Codex order writes one"))
    }
    const process = this.#live
    const prompt = process.native.queued.find((queued) => !queued.taken)
    if (prompt !== undefined) this.#take(process, prompt)
    return Promise.resolve()
  }

  #lineEvents(line: string): CodexTranscriptEvent[] {
    return [
      ...receiptEvents(line),
      ...transcriptReader(inboxDeliveries(codexInboxDirectory(this.#directory, SESSION)))(line),
    ]
  }

  #take(process: CodexProcess, prompt: QueuedPrompt): void {
    prompt.taken = true
    const messageId = dispatchMessageId(prompt.text)
    if (
      messageId !== undefined &&
      !claimAdmission(this.#admission, messageId, process.native.claimant())
    )
      return
    this.#rows += 1
    const line = JSON.stringify({
      timestamp: new Date().toISOString(),
      type: "response_item",
      payload: {
        type: "message",
        role: "user",
        id: `native-row-${this.#rows}`,
        content: [{ type: "input_text", text: prompt.text }],
        internal_chat_message_metadata_passthrough: { content_item_kinds: ["user.text"] },
      },
    })
    appendFileSync(this.#rollout, `${line}\n`)
    for (const event of this.#lineEvents(line)) process.stream.event(event)
  }

  hostHandoffComplete(): Promise<void> {
    if (this.kind === "command") {
      return Promise.reject(new Error("a slash Send has no native handoff; no Codex order has one"))
    }
    this.#live.native.queued.find((queued) => !queued.call.answered)?.call.answer()
    return Promise.resolve()
  }

  commandStart(): Promise<void> {
    return Promise.reject(
      new Error("Codex runs no command a Send names; no Codex order starts one"),
    )
  }

  commandResult(): Promise<void> {
    return Promise.reject(
      new Error("Codex runs no command a Send names; no Codex order has a result"),
    )
  }

  async restart(): Promise<void> {
    const dead = this.#live
    dead.dead = true
    await dead.native.end()
    resetUserTurnAcceptsForTests()
    this.#processes.push(await this.#startProcess())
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
    return Promise.reject(new Error("Codex has no Stop, so no Stop answer window"))
  }

  async flush(): Promise<void> {
    await turnsUntilQuiet(
      () => this.#progress(),
      () => this.#writes.settled(this.#live.state.idle()),
      "the Codex session to reach its next external gate",
      () => this.#describe(),
    )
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
    let file: string
    try {
      file = readFileSync(userTurnStateFile(this.#directory, SESSION), "utf8")
    } catch {
      file = "no state file"
    }
    return JSON.stringify([
      this.dispatch.attempts.map((attempt) => this.dispatch.observation(attempt)),
      this.#rows,
      [...this.#carded],
      this.#commandRuns,
      this.#live.native.queued.map((queued) => [queued.call.answered, queued.taken]),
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
      queued: process.native.queued.length,
      warnings: process.warnings.slice(-3),
    })
  }

  posted(): string {
    return this.dispatch.posts
      .map((post) => {
        const sent = `${post.generation}/${post.route}`
        if (post.route !== "reply") return sent
        const { body, error, command_outcome } = post.body
        return `${sent} ${JSON.stringify({ body, error, command_outcome })}`
      })
      .join("; ")
  }

  async settle(): Promise<boolean> {
    const process = this.#live
    const held = process.native.queued.find((queued) => !queued.call.answered)
    if (held !== undefined) {
      held.call.answer()
      return true
    }
    const prompt = process.native.queued.find((queued) => !queued.taken)
    if (prompt !== undefined) {
      this.#take(process, prompt)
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
    for (const process of this.#processes) process.dead = true
    jest.clearAllTimers()
    jest.useRealTimers()
    await Promise.all(this.#processes.map((process) => process.native.end()))
  }
}
