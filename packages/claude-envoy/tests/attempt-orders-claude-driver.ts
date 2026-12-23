/**
 * Claude Code behind the shared attempt-order runner (`@legion/pi-shared/test/attempt-orders`):
 * the real router (`createUserTurnRouter`), the real turn-state file (`userTurnState`), the real
 * channel queue and its Stop marks (`createChannelDelivery`), the real mod session
 * (`modSession`), the real tmux Stop (`createClaudeStop`) and the real Dispatch client, which
 * reaches the runner's Dispatch through one fetch per process (`FakeDispatch.fetch`).
 *
 * What stands in for the native host, outside this package's code, and how each order event
 * reaches it:
 *
 *   - The Legion bridge (bridge variants). Its inbox holds each person's line it was handed until
 *     Claude Code takes it into a step: `write` answers the line taken, which is the native write,
 *     its row written into the transcript under the line's own id first. Its Stop stops the
 *     running turn and withdraws every line it holds untaken, answering each line withdrawn and
 *     naming it in its stopped answer. The router's handoff returns once the line is taken and its
 *     write receipt answered, so `handoff-complete` has no gate of its own to release in a pane.
 *     The released bridge (`released`, named orders only) takes no receipts and writes the row
 *     under an id of its own (rows `message`), holding the line's words, which the live view
 *     hands the router: only those words tie the row to the Send.
 *   - Claude Code and its mod (mod-prompt variants). A person's Send reaches the mod as a prompt
 *     (`session.message`), which the mod holds while the person's own turn at the terminal runs:
 *     `handoff-complete` is the mod's `{ as: "prompt" }` answer, and `write` is the prompt's row
 *     Claude Code writes into its transcript, which the live view then hands to the session and
 *     the router. The Stop is the real tmux Stop: Esc ends the running turn, and the mod's
 *     withdrawal names the waiting messages the Stop armed it with and no prompt, as
 *     `commitWithdrawal` in `../hooks/mod-writer.ts` withdraws only rows and the armed ids.
 *   - Commands. The mod's `command.run` is the command's execution: it counts as the run when the
 *     mod is asked, and its answer is held until `command-result`. A slash Send waits in the
 *     channel's ordered queue behind a notice of Envoy's own that Claude Code is still taking;
 *     `command-start` lets Claude Code take that notice, and only when a queued command waits
 *     behind it, so the queue reaches the command, whose start the state file records.
 *   - A restart. The process dies with every host gate it held: no held inbox line, prompt,
 *     command or notice of a dead process is ever answered, its fetch is dead, and its timers are
 *     held on the fake clock until the order ends. The new process reads the same state file.
 *   - The relay. Each frame is one `enqueue`. A new delivery of an attempt, the initial frame, a
 *     `redeliver` and the retry's, comes under an Envoy event id of its own; the broker's
 *     redelivery of a frame keeps that frame's id, as a JetStream redelivery does. A frame's ACK
 *     (its enqueue settled) is held at the broker through the prefix; a dead process's ACKs never
 *     arrive. At settlement the live process's ACK arrives, or the broker sends again the oldest
 *     frame of an attempt that no ACK reached.
 *   - The person's retry and the agent's reply. The retry is a frame of the message's next
 *     attempt, an Aside (`personSend`), which Claude Code takes the way it takes a Send: the
 *     bridge's inbox line carries no mode (`INBOX_CAPABILITIES`, ../src/legion-inbox.ts), and
 *     the router and the mod treat only a BTW apart. The agent's reply is the session's own
 *     `dispatch message --in-reply-to`, and the answers list its `dispatch answers` read.
 *
 * Every timer the host arms runs on Bun's fake clock, which no order moves: a deadline of the
 * Dispatch client, the command's still-running reply, the tmux Stop's bounds. The time of day is
 * one clock apart from those timers, read both as the turn state's clock and as Bun's fake `Date`,
 * from which the channel takes a frame's wait start, and so the Send's bound. It moves only where
 * the reference's own steps pass a stretch of time: `expireStopAnswerWindow` moves it past the
 * Stop's answer window, and a restart past the bound of each Send the dead process handed over.
 *
 * The pieces another host's driver of this package runs the same way are exported for it
 * (`./attempt-orders-codex-driver`): the relay's frames (`personSend`, `enqueueRelayFrame`), a
 * held native call (`HeldCall`), the replies on one process's client (`postReplyThrough`), and
 * the flush's and settlement's rules (`turnsUntilQuiet`, `WriteChainWatch`, `Continuations`).
 */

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

/** Claude Code's four variants the covers enumerate: each kind of Send through the bridge and
 *  through the mod. */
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
/** The session's key of `attempt` of the message (`handledAttemptKey`). */
const keyOf = (attempt: number): string => handledAttemptKey(MESSAGE, attempt)
const DIRECT = `notifications.agent.${SESSION}`
export const DISPATCH_URL = "http://dispatch.test"
/** The fixture's token, never a credential; the real client builds its header. */
export const fixtureToken = fixtureSecret("ord")
/** The turn Claude Code runs when the person's Stop comes. */
const TURN = "turn-running"
/** The reason the bridge gives for a line its Stop withdrew. */
const BRIDGE_WITHDREW = `withdrawn by a stop of turn ${TURN}`
/** The released bridge's answer to a line Claude Code did not take (v30 `bridge.go:76`). */
const RELEASED_BRIDGE_NOT_TAKEN = "Claude Code ended the step without taking the delivery"
/** The notice Claude Code is still taking while a slash Send waits behind it in the queue. */
const QUEUE_NOTICE = "Envoy: an earlier notice this session is still taking"

const nativeSessionState = { ...sessionState }
/** The turn file whose saves the disk holds in flight, and when they land (`handedSaveHeld`). */
let heldSaves: { readonly file: string; readonly landed: Promise<void> } | undefined
// Holds a save of the turn file in flight where an order asks; outside such an order, and outside
// this driver, it is the real write.
mock.module("../src/session-state", () => ({
  ...nativeSessionState,
  writeDurableStateFile: async (file: string, contents: string) => {
    if (heldSaves !== undefined && file === heldSaves.file) await heldSaves.landed
    await nativeSessionState.writeDurableStateFile(file, contents)
  },
}))

/** A frame of `attempt` of the person's Send, as the relay hands it to the channel. The person's
 *  Send steers, and their retry is an Aside: Dispatch keys a send by message and mode, so only a
 *  mode change is a frame the stream and the host do not drop as a repeat
 *  (`DELIVERY_DUPLICATE_WINDOW_MS`). */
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

/** A call into the native host that the driver answers, once. */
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

/** A person's message the mod took to submit as a prompt, whether its row is written, and
 *  whether the mod's answer to it is late and never comes (`lost`), so the mod writes it never. */
interface Prompt {
  readonly call: HeldCall<ModCallResults["session.message"]>
  readonly eventId: string
  readonly text: string
  rowWritten: boolean
  lost: boolean
}

/** A person's line the bridge's inbox holds until Claude Code takes it into a step. */
interface InboxLine {
  readonly call: HeldCall<ChannelNotificationOutcome>
  readonly messageId: string
  /** The row id the bridge writes the line under, as the server's inbox names it (`uuid`). */
  readonly uuid: string
  /** The words the line carries, which the released bridge's row holds. */
  readonly content: string
  /** The line is out of a Stop's reach (`lineUnreached`), so the bridge's cancel withdraws nothing
   *  of it. */
  unreached: boolean
  /** The line's connection ended unanswered, and the bridge still holds it queued, so a Stop's
   *  cancel that reaches it removes it and names it in the bridge's stopped answer. */
  queued?: boolean
}

type ModAnswer<N extends ModCallName> = (args: ModCallArguments[N]) => Promise<ModCallResults[N]>

/** Claude Code with the mod loaded, as the mod link reaches it. */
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
        // The mod writes one Envoy event once (`writeOnce`, ../hooks/mod-writer.ts).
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

  /** Esc ends the running turn as aborted: the mod commits the withdrawal armed for it, which
   *  names the waiting messages it was armed with, and reports the turn's end. */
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

/** One channel-server process: what a restart replaces, on the same state directory. */
interface ClaudeProcess {
  readonly generation: number
  readonly state: UserTurnState
  readonly session: ModSession
  readonly mod: NativeMod
  readonly router: UserTurnRouter
  readonly channel: ChannelDeliveryPath
  readonly lines: InboxLine[]
  readonly warnings: string[]
  /** The tmux Stop of a terminal session; a pane's Stop goes through the bridge. */
  readonly tmuxStop: ClaudeStop | undefined
  /** The notice a queued slash Send waits behind (`QUEUE_NOTICE`). */
  readonly notice: HeldCall<ChannelNotificationOutcome> | undefined
  /** Ends the inbox notifier's receipts connection and its reconnects when the process dies. */
  readonly lifetime: AbortController
  /** The turn state's sync of a Send's transcript row (`countedRowSync`). */
  readonly transcriptSync: CountedRowSync
  dead: boolean
}

/** A frame the relay handed the channel, the attempt it names, and whether its ACK would reach
 *  the broker. */
export interface RelayFrame {
  readonly generation: number
  readonly attempt: number
  /** Null for a frame that carries no Envoy event id. */
  readonly eventId: string | null
  outcome: "in flight" | "acknowledged" | "unanswered"
}

/** One process's channel as the relay reaches it: open until the process dies. */
interface RelayProcess {
  readonly generation: number
  readonly channel: ChannelDelivery
  readonly dead: boolean
}

/** The relay hands `process`'s channel one frame of `attempt` of the person's Send with `body`,
 *  under the Envoy event id `eventId`: a new one for a new delivery, and for the broker's
 *  redelivery the id of the frame it sends again (`unacknowledgedAttempts`). `frames` records
 *  whether its ACK would reach the broker: the frame's enqueue settled (`acknowledged`), or failed
 *  or was left for a redelivery. */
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

/** The frames the broker sends again at settlement, one for each attempt of the message whose
 *  frames in `generation` no ACK has reached the broker for yet and none is in flight: the oldest
 *  frame of that attempt no ACK reached, which the broker still holds, and where every frame of it
 *  was acknowledged in an earlier process, its first. A redelivery keeps that frame's event id. */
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

/** `postDispatchReply` and `postDeliveryReply` (../src/envoy-channel-server.ts) on `client`,
 *  one process's own: only the accepting session reports a command's outcome, and a follow-up
 *  rides the route's query. */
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

/** Whether a turn state's write chain (`UserTurnState.idle`) has settled: a chain seen for the
 *  first time is watched, and reads as settled from the turn after it settles. */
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

/** A row sync and the count of its calls in flight (`countedRowSync`). */
interface CountedRowSync {
  readonly rowSync: NativeRowSync
  readonly inFlight: () => number
}

/** The turn state's sync of a Send's transcript row as the server makes it (`nativeRowSync`,
 *  ../src/envoy-channel-server.ts), on the transcript at `transcript`, with the count of its calls
 *  in flight, each a read of the file, which a flush waits for. A row comes into the transcript
 *  only at a driver step, never while the host runs between steps, so each wait for a row moves
 *  the sync's own clock to its bound: a sync whose row is not there reads once more and gives up,
 *  as one does at its bound. */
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

/**
 * Turns of the real event loop until one passes with `progress` unchanged and `settled` true: a
 * host's work between gates is promise continuations, which drain within a turn, and file writes,
 * which `settled` tracks, while every timer is held. No count of turns and no sleep.
 */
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

/** Settlement's fixed point: each continuation (a frame sent again, a heartbeat) runs once from
 *  each saved state of Dispatch, the native host and the session's file. One whose requests, once
 *  answered, left that state as it was would only repeat itself. */
export class Continuations<Kind extends string> {
  #from: string | undefined
  readonly #run = new Set<Kind>()

  /** The saved state settlement stands in now; a new one runs every continuation again. */
  from(saved: string): void {
    if (saved === this.#from) return
    this.#from = saved
    this.#run.clear()
  }

  /** Whether `kind` has not run from this saved state yet; it counts as run from here on. */
  take(kind: Kind): boolean {
    if (this.#run.has(kind)) return false
    this.#run.add(kind)
    return true
  }
}

type StoppedAnswer = Extract<AgentStreamInterruptAnswer, { readonly outcome: "stopped" }>

/** The stream's stopped answer, as the live view builds it (`answerInterrupt`,
 *  ../src/agent-stream-runner.ts), through the contract's own parser: an entry of `attempts` is
 *  null where the session does not know that withdrawal's attempt. */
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
  /** The attempts of the message the session showed a frame of as a card. */
  readonly #carded = new Set<number>()
  #commandRuns = 0
  /** The time of day the host reads, the turn state's clock and the fake `Date` alike
   *  (`#moveClock`). */
  #now = 1_760_000_000_000
  #stopping: Promise<void> | undefined
  #stopsPressed = 0
  #stopFailure: unknown
  /** A directory takes the turn file's path, so no save renames a file over it
   *  (`stopSaveFails`). */
  #savesRefused = false
  #saveLanding: (() => void) | undefined
  /** The next process's restore read of the transcript fails (`restartReadFails`). */
  #readFails = false
  /** The reads of the transcript a restore or a recovery pass has under way, whose file I/O takes
   *  turns of the event loop. */
  #readsInFlight = 0
  /** The receipts host's bridge, which outlives every process of the session. */
  #bridge: ReceiptsBridge | undefined
  #acknowledged = false
  /** The continuations settlement already ran from the state it stands in. */
  readonly #continuations = new Continuations<`frame#${number}` | "heartbeat">()
  readonly #writes = new WriteChainWatch()

  private constructor(variant: ClaudeOrderVariant, directory: string) {
    this.kind = variant.kind
    this.mode = variant.mode
    this.#directory = directory
    this.#body = ATTEMPT_FRAME_BODY[variant.kind]
    this.dispatch = new FakeDispatch({ body: ATTEMPT_BODY[variant.kind] })
  }

  /** A fresh session on `directory`: process-wide owner state reset, and every timer on the
   *  fake clock until `close`. */
  static async start(variant: ClaudeOrderVariant, directory: string): Promise<ClaudeOrderDriver> {
    jest.useFakeTimers()
    try {
      resetUserTurnAcceptsForTests()
      const driver = new ClaudeOrderDriver(variant, directory)
      setSystemTime(driver.#now)
      // A live Claude session already has a native transcript, even before this Send arrives.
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

  /** The plugin's own inbox notifier on `bridge`, telling the bridge of each line it writes, so a
   *  flush waits for the bridge to read it. */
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

  /** The socket of the receipts host's bridge. */
  get #bridgePath(): string {
    return join(this.#directory, "inbox.sock")
  }

  /** Whether the session is a pane, whose bridge's inbox holds each person's line. */
  get #inPane(): boolean {
    return this.mode !== "mod-prompt"
  }

  /** The row ids the pane's bridge writes a line under (`InboxRows`). */
  get #rows(): InboxRows {
    return this.mode === "released" ? "message" : "attempt"
  }

  get #live(): ClaudeProcess {
    const process = this.#processes.at(-1)
    if (process === undefined) throw new Error("the Claude Code session has not started")
    return process
  }

  /** Claude Code's transcript of the session. */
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
    // As the server keeps a failed restore read to make again (`restoreTurns`).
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
    // This process's own fetch: a request it sent before a restart never wakes the next one.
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
    /** As `userTurnDispatchClient` builds it (../src/envoy-channel-server.ts), and
     *  `postDeliveryReply` with no deadline of its own. */
    const client = (deadlineMs?: number): DispatchClient =>
      new DispatchClient(DISPATCH_URL, bearerCredential(fixtureToken), processFetch, {
        ...(deadlineMs === undefined ? {} : { deadlineMs }),
        userAgent: CLAUDE_ENVOY_USER_AGENT,
      })
    /** `postDispatchReply` and `postDeliveryReply` on this process's fetch. */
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
      // The driver's guarded bridge writes the line under the attempt's own row id, which its fake
      // transcript holds beside no row an earlier release wrote, so its guard never holds a line
      // back; the released bridge writes it under an id of its own (rows `message`). The receipts
      // host's bridge is reached through the plugin's own inbox notifier.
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
    // A slash Send of this process waits in the queue behind a notice Claude Code is taking. A
    // command a dead process already queued or started has its record, and never starts again.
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
          // A card of a frame shows the attempt the frame names; one that replays the accepted
          // Send shows that attempt.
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

  /** The relay hands the session a frame of attempt 1 that carries no Envoy event id. */
  redeliverUnnamed(): Promise<void> {
    enqueueRelayFrame(this.#frames, this.#live, this.#body, 1, null)
    return Promise.resolve()
  }

  /** The broker sends again attempt 1's oldest frame no ACK reached it for, under its event id. */
  brokerRedeliver(): Promise<void> {
    const frame = this.#frames.find((sent) => sent.attempt === 1 && sent.outcome !== "acknowledged")
    if (frame === undefined) throw new Error("No frame of attempt 1 waits for an ACK")
    enqueueRelayFrame(this.#frames, this.#live, this.#body, 1, frame.eventId)
    return Promise.resolve()
  }

  /** The person's retry, an Aside of the message's next attempt, under a frame of its own. */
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

  /** The person's Stop of the running turn, answered on the agent stream once it settles. */
  stop(): Promise<void> {
    const process = this.#live
    // By a second Stop a line the first one's cancel could not reach has come to the bridge.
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

  /** The disk refuses every save of the turn file, and the person presses Stop: the save of its
   *  records fails, and goes again after `STOP_SAVE_RETRY_MS`, a timer the fake clock holds. */
  stopSaveFails(): Promise<void> {
    const file = userTurnStateFile(this.#directory, SESSION)
    rmSync(file, { force: true })
    mkdirSync(file)
    this.#savesRefused = true
    return this.stop()
  }

  /** The disk holds every save of the turn file in flight, the hand-over's save of the handed
   *  record first, until `handedSaveLands`. */
  handedSaveHeld(): Promise<void> {
    const landed = Promise.withResolvers<void>()
    this.#saveLanding = landed.resolve
    heldSaves = { file: userTurnStateFile(this.#directory, SESSION), landed: landed.promise }
    return Promise.resolve()
  }

  /** The saves the disk held land. */
  handedSaveLands(): Promise<void> {
    heldSaves = undefined
    this.#saveLanding?.()
    this.#saveLanding = undefined
    return Promise.resolve()
  }

  /** The disk takes the turn file's saves again, and the clock runs to the Stop's next save. */
  savesLand(): Promise<void> {
    rmSync(userTurnStateFile(this.#directory, SESSION), { recursive: true })
    this.#savesRefused = false
    this.#now += STOP_SAVE_RETRY_MS
    jest.advanceTimersByTime(STOP_SAVE_RETRY_MS)
    setSystemTime(this.#now)
    return Promise.resolve()
  }

  /** As the bridge path of `createClaudeStop` (../src/claude-stop.ts): the channel's marks, the
   *  bridge's stopped answer, and the answer naming each withdrawal the channel recorded, the
   *  bridge's and the waiting messages'. */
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

  /** The real tmux Stop, as the live view calls it (`answerInterrupt`). */
  async #tmuxStop(process: ClaudeProcess): Promise<StoppedAnswer> {
    if (process.tmuxStop === undefined) throw new Error("a terminal session has no tmux Stop")
    const result = await process.tmuxStop.stopTurn(TURN)
    if (result.outcome !== "stopped") {
      throw new Error(`the tmux Stop answered ${JSON.stringify(result)}, not stopped`)
    }
    return stoppedAnswer(result.withdrawn, result.withdrawn_attempts)
  }

  /** Claude Code takes the bridge's line into a step, or writes the prompt's row. */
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

  /** The write of the Send ends with no answer: the inbox's connection ends before the bridge
   *  answers the line, which the bridge then never takes, or the mod's answer to the prompt is
   *  late, and the mod never writes it; each later request for the same Envoy event is late too. */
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

  /** The released bridge writes the Send's line, and the step ends before Claude Code takes it:
   *  the bridge answers with its own text that Claude Code did not take the delivery, and writes
   *  no row of it. The inbox reads that answer as the plugin does, by the text alone. */
  writeNotTaken(): Promise<void> {
    const line = this.#live.lines.find((held) => !held.call.answered)
    if (line === undefined) throw new Error("The bridge holds no line to answer not taken")
    line.call.fail(
      refusal(line.messageId, { ok: false, error: RELEASED_BRIDGE_NOT_TAKEN }, "the line"),
    )
    return Promise.resolve()
  }

  /** Claude Code takes the receipts bridge's line under a row id of its own, whose first save in
   *  this session fails, and the bridge answers it taken and then sends its settled line. */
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

  /** The bridge that takes receipts refuses the Send's line, having written nothing of it. */
  lineRefused(): Promise<void> {
    const held = this.#bridge?.unanswered()[0]
    if (held === undefined) throw new Error("The bridge holds no line to refuse")
    this.#bridge?.refuse(held)
    return Promise.resolve()
  }

  /** The bridge's line of the Send is out of a Stop's reach: on its way to the bridge, or being
   *  taken by Claude Code as the cancel comes. */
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

  /** The mod's write request of the prompt never leaves the plugin's link, as where the mod is
   *  unbound past the request's timeout: the mod never saw it. */
  requestNotSent(): Promise<void> {
    if (this.mode !== "mod-prompt") throw new Error("Only the mod's write request goes unsent")
    const { mod } = this.#live
    const prompt = mod.prompts.find((held) => !held.call.answered)
    if (prompt === undefined) throw new Error("The mod holds no write request to leave unsent")
    mod.prompts.splice(mod.prompts.indexOf(prompt), 1)
    prompt.call.fail(new ModRequestNotSentError("the mod request session.message was not sent"))
    return Promise.resolve()
  }

  /** The host's row outlives the process, but its taken answer never reaches the plugin. */
  async unsavedWrite(): Promise<void> {
    if (this.mode !== "bridge") throw new Error("A terminal prompt has no tagged native row")
    const line = this.#live.lines.find((held) => !held.call.answered)
    if (line === undefined) throw new Error("The bridge holds no Send to write before death")
    this.#writeRow(line.uuid)
    await this.restart()
  }

  /** Claude Code writes a person's row under `uuid` into its transcript, holding `words` where
   *  given: the native write. */
  #writeRow(uuid: string, words?: string): void {
    const message = words === undefined ? { role: "user" } : { role: "user", content: words }
    appendFileSync(this.#transcript, `${JSON.stringify({ type: "user", uuid, message })}\n`)
    this.#written += 1
  }

  /** Claude Code takes the bridge's line, writing its row, and the bridge answers it taken. The
   *  released bridge's row is under an id of its own and holds the line's words, which the live
   *  view hands the router, as the mod's row is. */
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

  /** Claude Code writes the prompt's row into its transcript, and the live view then hands it the
   *  session, then the router (`startAgentStream`). */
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

  /** The mod's answer to the prompt it took. A pane's handoff returns with the bridge's taken
   *  answer and the write receipt's, so it has no gate of its own here. */
  hostHandoffComplete(): Promise<void> {
    if (this.mode === "mod-prompt") {
      this.#live.mod.prompts.find((prompt) => !prompt.call.answered)?.call.answer({ as: "prompt" })
    }
    return Promise.resolve()
  }

  /** Claude Code takes the notice, so the queue reaches the slash Send waiting behind it. */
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

  /** The process dies, and a new one starts on the same state file once the bound of each Send the
   *  dead one handed over has passed. The reference keeps no clock, and answers a restored Send whose
   *  write cannot be told at the new process's first frame or pass, where the plugin posts that
   *  answer at the Send's bound; every wait start the dead process saved is at most this clock, so
   *  the bound past it covers them all. It stays inside the Stop's answer window, which the
   *  reference keeps across a restart. */
  restart(): Promise<void> {
    return this.#restart(UNKNOWN_SEND_BOUND_MS)
  }

  /** The process dies, and a new one starts on the same state file before any Send's bound has
   *  passed. */
  restartWithinBound(): Promise<void> {
    return this.#restart(0)
  }

  /** As `restartWithinBound`, where the new process's restore read of the transcript fails, and
   *  the next read succeeds. */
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

  /** The host's clock moves past the bound of every Send handed over so far: every wait start is
   *  at most this clock. */
  passBound(): Promise<void> {
    this.#moveClock(UNKNOWN_SEND_BOUND_MS)
    return Promise.resolve()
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
    this.#moveClock(STOP_ANSWER_WINDOW_MS + 1)
    return Promise.resolve()
  }

  /** Moves the time of day `ms` on, the fake `Date` with it, and runs no timer. */
  #moveClock(ms: number): void {
    this.#now += ms
    setSystemTime(this.#now)
  }

  /**
   * Turns of the real event loop until one passes with nothing new and no write of the turn
   * state, read of the transcript or Stop in flight. The host's work between gates is promise
   * continuations, which drain within a turn, file writes, which the state's write chain (`idle`)
   * tracks, and the row sync's reads (`countedRowSync`); every timer is held.
   */
  async flush(): Promise<void> {
    await turnsUntilQuiet(
      () => this.#progress(),
      () =>
        // A save the disk holds waits for an order's step, as the Stop's does after it.
        (this.#writes.settled(this.#live.state.idle()) || this.#saveLanding !== undefined) &&
        this.#live.transcriptSync.inFlight() === 0 &&
        this.#readsInFlight === 0 &&
        (this.#bridge?.settled() ?? true) &&
        // A Stop whose save failed waits for its retry on a timer the fake clock holds.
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

  /** What reached Dispatch, the native host or the disk. */
  #external(): string {
    return JSON.stringify([this.dispatch.posts.length, this.#saved()])
  }

  /** What Dispatch records, what the native host did and what the session's file holds: not the
   *  requests themselves, so a request answered the way the one before it was changes nothing. */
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

  /**
   * One step of settlement, outside the enumerated prefix: the next native host effect a live
   * gate holds, then the broker's redelivery of a frame no ACK reached it for, then a heartbeat.
   * Each returns at the next external gate. A continuation runs once from each saved state: one
   * whose requests, once answered, left Dispatch's record, the native host and the session's file
   * as they were would only repeat itself, so the host has reached its fixed point.
   */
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
