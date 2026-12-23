/**
 * Codex behind the shared attempt-order runner (`@legion/pi-shared/test/attempt-orders`): the
 * real Codex router (`createCodexUserTurnRouter`), the real turn-state file (`userTurnState`),
 * the real channel queue a Codex session runs its frames through (`createChannelDelivery`), the
 * real Codex delivery on its idle path (`createCodexDelivery`, which hands a line to
 * `codex queue`), the real live view (`startCodexAgentStream`), which confirms the Send's write
 * at its native row, the real native admission store (`claimAdmission`,
 * `admissionHeld`), and the real Dispatch clients (`codexDispatchClient` for the router, and the
 * reply's client as `postDeliveryReply` builds it), which reach the runner's Dispatch through one
 * fetch per process (`FakeDispatch.fetch`). Each variant is an `OrderVariant`, so a seeded order
 * (`randomOrder`) replays through this driver as a cover's order does.
 *
 * What stands in for the native Codex host, outside this package's code, and how each order
 * event reaches it:
 *
 *   - `codex queue`. Each call puts the marked prompt it is given into Codex's queue, and its
 *     return is held until `handoff-complete`: the handoff of a frame, or of a recovery pass,
 *     ends there. A queue call is no write.
 *   - Codex taking a queued prompt into a turn (`write`). The plugin's UserPromptSubmit hook
 *     claims the Send in the real admission store as the native host's process, and Codex
 *     appends the prompt's user row to the session's rollout only where the claim admits it; a
 *     prompt the claim refuses is blocked and writes nothing. `claimAdmission`, the PostToolUse
 *     hook's claim, stands in for the prompt hook's own (`admitPrompt`): both refuse a Send whose
 *     row the rollout holds or whose claim a live host holds, and claim it otherwise. They part
 *     only where the store changes while one decides, or the store is busy: `admitPrompt`
 *     answers a claim that came meanwhile with an error, and stops on a dead claim it could not
 *     read through a busy store, which `claimAdmission` waits for and takes over. No order here
 *     makes either, since this driver claims once at a time and holds no store busy. `admitPrompt`
 *     also records the hook's run against the plugin's install and configuration, which this
 *     fixture has none of. codex-admission.test.ts runs the shipped prompt hook's claim itself.
 *     The row's events, its marker rows (`receiptEvents`) and the rows the reader names from the
 *     session's inbox (`transcriptReader`), reach the live process's live view at once, as its
 *     transcript follower hands each appended line on; a new process's live view reads the whole
 *     rollout before its router exists, so its follower is caught up before any frame or pass
 *     (`nativeReady`). The turn's own start and end lines are not written, so the delivery stays
 *     on its idle path.
 *   - The hook's capability: the native host resolves the plugin's admission hook, enabled and
 *     trusted, so `nativeAdmission.ready` answers true. The published-Codex admission test, not
 *     this fixture, proves the actual hook and the actual `codex queue`.
 *   - The native host process. Each process generation's Codex is a child process of its own,
 *     started at that generation's first claim and ended with it, so a claim names a live host
 *     only while its generation lives (`claimantAlive`).
 *   - A restart. Codex and its plugin server die together: no queue call of a dead process
 *     returns, no prompt it queued is ever taken into a turn, its host process ends, its fetch is
 *     dead, and its timers stay held on the fake clock until the order ends. The new process reads
 *     the same state file, the same rollout and the same admission store.
 *   - The relay, as for Claude Code (`enqueueRelayFrame`, `./attempt-orders-claude-driver`), and
 *     the person's retry with it: a frame of the message's next attempt, an Aside, which Codex
 *     accepts through the step a Send takes (`acceptUserTurn`, ../src/codex/codex-user-turns.ts).
 *     The agent's reply and the answers list are the session's `dispatch` command, as for Claude
 *     Code.
 *   - Codex has no Stop and runs no command a Send names: `stop`, `commandStart`,
 *     `commandResult` and `expireStopAnswerWindow` reject the schedule that calls them, and so do
 *     `write` and `hostHandoffComplete` for a slash Send, which has no native row. `commandRuns`
 *     counts each queue call of the slash Send's text, since Codex runs a queued line as typed
 *     input; a card of the Send is counted and answered at once, and handed to no queue.
 *   - The events Codex's orders take are its driver's declaration in the shared table
 *     (`ORDER_DRIVERS`), which holds no `unsaved-write`, so this driver has no `unsavedWrite`.
 *
 * Every timer the host arms runs on Bun's fake clock, which no order moves.
 */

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
import { CODEX_ENVOY_USER_AGENT, codexDispatchClient } from "../src/codex/codex-server"
import {
  type CodexTranscriptEvent,
  receiptEvents,
  transcriptReader,
} from "../src/codex/codex-transcript"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { type ChannelDeliveryPath, createChannelDelivery } from "../src/envoy-channel-server"
import { processStarted, SessionIdentity } from "../src/session-identity"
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

/** Codex's two variants: a plain Send and a slash Send, each through its one native path. */
export const CODEX_ORDER_VARIANTS: readonly CodexOrderVariant[] = [
  { host: "codex", kind: "plain", mode: "not-applicable" },
  { host: "codex", kind: "command", mode: "not-applicable" },
]

const SESSION = ATTEMPT_SESSION_ID
const MESSAGE = ATTEMPT_MESSAGE_ID
/** The session's key of `attempt` of the message (`handledAttemptKey`). */
const keyOf = (attempt: number): string => handledAttemptKey(MESSAGE, attempt)

/** A prompt a `codex queue` call put into Codex's queue: the call, whose return is held, and
 *  whether Codex has taken the prompt into a turn. */
interface QueuedPrompt {
  readonly text: string
  readonly call: HeldCall<void>
  taken: boolean
}

/** The Codex process of one generation, as its plugin server's `codex queue` reaches it. */
class NativeCodex {
  readonly queued: QueuedPrompt[] = []
  readonly #queuedLine: (text: string) => void
  #process: Subprocess | undefined

  constructor(queuedLine: (text: string) => void) {
    this.#queuedLine = queuedLine
  }

  /** `codex queue`: the prompt is in Codex's queue, and the call returns at `handoff-complete`. */
  readonly queue = (text: string): Promise<void> => {
    this.#queuedLine(text)
    const call = new HeldCall<void>()
    this.queued.push({ text, call, taken: false })
    return call.promise
  }

  /** This generation's host process as its hook names it (`hookHost`), started at its first
   *  claim. */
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

  /** Codex ends with its plugin server's process: at a restart, and at the order's end. */
  async end(): Promise<void> {
    const process = this.#process
    if (process === undefined) return
    if (!process.killed) process.kill()
    await process.exited
  }
}

/** One Codex plugin-server process: what a restart replaces, on the same state directory. */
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
  /** The session's rollout, which Codex appends each native row to and which outlives restarts. */
  readonly #rollout: string
  readonly #admission: CodexAdmission
  readonly #dispatchConfig: ActiveDispatchConfig
  readonly #processes: CodexProcess[] = []
  readonly #frames: RelayFrame[] = []
  #rows = 0
  /** The attempts of the message the session showed a frame of as a card. */
  readonly #carded = new Set<number>()
  #commandRuns = 0
  #acknowledged = false
  /** The continuations settlement already ran from the state it stands in. */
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

  /** A fresh session on `directory`: process-wide owner state reset, an empty rollout, and every
   *  timer on the fake clock until `close`. */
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
    // This process's own fetch: a request it sent before a restart never wakes the next one.
    const processFetch = this.dispatch.fetch
    const warnings: string[] = []
    const warn = (text: string): void => {
      warnings.push(text)
    }
    const stream = startCodexAgentStream({ connection: new FakeNats(), sessionId: SESSION, warn })
    // The transcript follower's first read, before the router exists: every row Codex wrote.
    for (const line of readFileSync(this.#rollout, "utf8").split("\n")) {
      for (const event of this.#lineEvents(line)) stream.event(event)
    }
    const native = new NativeCodex((text) => {
      this.nativeInputs.push(withoutDispatchMarker(text))
      if (withoutDispatchMarker(text).startsWith("/")) this.#commandRuns += 1
    })
    const delivery = createCodexDelivery({
      inboxDirectory: (sessionId) => codexInboxDirectory(this.#directory, sessionId),
      // The marker-framed text `codex queue` is given (`queuedPrompt`).
      queue: (item) => native.queue(item.content),
      sessionId: () => SESSION,
      nativeRow: async (_sessionId, messageId) => nativeMessageRows(this.#rollout).has(messageId),
      hookTake: (_sessionId, messageId, line) => hookTakeState(this.#admission, messageId, line),
      warn,
    })
    /** As `postDeliveryReply` builds it, with no deadline of its own, on this process's fetch. */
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
          // A card of a frame shows the attempt the frame names; one that replays the accepted
          // Send shows that attempt.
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

  /** The person's retry, an Aside of the message's next attempt, under a frame of its own. */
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

  /** Codex takes the next prompt its queue holds into a turn. */
  write(): Promise<void> {
    if (this.kind === "command") {
      return Promise.reject(new Error("a slash Send has no native row; no Codex order writes one"))
    }
    const process = this.#live
    const prompt = process.native.queued.find((queued) => !queued.taken)
    if (prompt !== undefined) this.#take(process, prompt)
    return Promise.resolve()
  }

  /** A native prompt without a Dispatch marker, used to check the isolated host's write census. */
  async writeUnmarkedPrompt(text: string): Promise<void> {
    void this.#live.native.queue(text)
    await this.write()
  }

  /** The events the transcript follower hands the live view for the rollout line `line`. */
  #lineEvents(line: string): CodexTranscriptEvent[] {
    return [
      ...receiptEvents(line),
      ...transcriptReader(inboxDeliveries(codexInboxDirectory(this.#directory, SESSION)))(line),
    ]
  }

  /** The hook's claim, then the prompt's row in the rollout where the claim admits it, which
   *  the live view reads at once. A prompt the claim refuses is blocked and writes nothing. */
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

  /** The return of the first queue call Codex still holds. */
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

  /** One heartbeat's call of the router's public recovery entry. */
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

  /**
   * Turns of the real event loop until one passes with nothing new and no write of the turn
   * state in flight (`turnsUntilQuiet`). The native host's own writes, of the rollout and the
   * admission store, are synchronous.
   */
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

  /** What reached Dispatch, the native host or the disk. */
  #external(): string {
    return JSON.stringify([this.dispatch.posts.length, this.#saved()])
  }

  /** What Dispatch records, what the native host did and what the session's file holds: not the
   *  requests themselves, so a request answered the way the one before it was changes nothing. */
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

  /** Every request that reached Dispatch, with the fields of each reply a failure is read by. */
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

  /**
   * One step of settlement, outside the enumerated prefix: the return of a queue call Codex
   * holds, then Codex taking a queued prompt into a turn, then the broker's redelivery of a frame
   * no ACK reached it for, then a heartbeat, each to its next external gate, under the
   * settlement's fixed-point rule (`Continuations`).
   */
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
