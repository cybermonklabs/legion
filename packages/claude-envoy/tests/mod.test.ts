/**
 * The mod's own hooks (`../hooks/mod.ts`), driven the way Claude Code drives them: `register`
 * hands its hooks over, `session.start` gives the link a `$` of this file's own, and the server on
 * the far side of the socket is the real one (`../src/mod-link.ts`), so a `set-effort` is in force
 * here exactly as the live view puts it in force.
 *
 * The module holds one link per load, as a mod loaded into a session does, so the whole file
 * shares one session: it is started once and every test drives steps through it.
 */
import { afterAll, beforeAll, expect, jest, onTestFinished, test } from "bun:test"
import { AsyncLocalStorage } from "node:async_hooks"
import { randomUUID } from "node:crypto"
import { rm } from "node:fs/promises"
import { request as httpRequest } from "node:http"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  agentStreamFramesSubject,
  capAgentStreamText,
  legacyAgentSubject,
} from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { turn as loopTurn } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { until as waitUntil } from "@legion/test-fixtures/wait"
import type {
  CommandRunInput,
  CommandRunResult,
  EngineInterface,
  HookStream,
  HttpInit,
  HttpResponse,
  On,
  PromptBox,
  PromptSubmitInput,
  PromptSubmitResult,
  SessionAppendHook,
  SessionStartInput,
  SessionStartResult,
  TurnCompleteInput,
  TurnCompleteResult,
  TurnStartInput,
  TurnStartResult,
  TurnStepChunk,
  TurnStepInput,
  TurnStepResult,
} from "claude-code"
import { register } from "../hooks/mod"
import {
  type ComposerRecovery,
  HOST_STOPPED,
  MOD_INBOX_HEADER,
  MOD_INBOX_VARIABLE,
  MOD_INSTANCE_HEADER,
  MOD_MIN_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  type ModCallResults,
  type ModEvent,
  type ModEventsBody,
  type ModRequestsBody,
  type ModResultsBody,
  RECOVERY_MARKER_PREFIX,
  unreadRowPrompt,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import { createClaudeAgentStream } from "../src/agent-stream-claude"
import { createChannelDelivery, terminalNotifier } from "../src/envoy-channel-server"
import { type ModLink, startModLink } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import {
  commandPrintedNothing,
  commandStillRunning,
  createUserTurnRouter,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import { readUserTurnState, userTurnState } from "../src/user-turn-state"
import { ISSUE_MESSAGE_TOPIC, issueMessageFrame, personSendFrame } from "./dispatch-frames"
import { modSocketScratch } from "./mod-socket-scratch"

const commandStateRoot = temporaryDirectory("claude-mod-commands-")

/** The hook `on("session.start", ...)` takes, as `On` declares it. */
type SessionStartHook = (
  $: EngineInterface,
  e: SessionStartInput,
  next: (e: SessionStartInput) => Promise<SessionStartResult>,
) => Promise<SessionStartResult>

type TurnStartHook = (
  $: EngineInterface,
  e: TurnStartInput,
  next: (e: TurnStartInput) => Promise<TurnStartResult>,
) => Promise<TurnStartResult>

type TurnCompleteHook = (
  $: EngineInterface,
  e: TurnCompleteInput,
  next: (e: TurnCompleteInput) => Promise<TurnCompleteResult>,
) => Promise<TurnCompleteResult>

type StepHook = (
  $: EngineInterface,
  e: TurnStepInput,
  next: (e: TurnStepInput) => HookStream<TurnStepChunk, TurnStepResult>,
) => AsyncGenerator<TurnStepChunk, TurnStepResult | undefined>

interface Session {
  readonly server: ModLink
  readonly engine: EngineInterface
  readonly step: StepHook
  readonly turnStart: TurnStartHook
  readonly turnComplete: TurnCompleteHook
  /** The `session.append` hook every door's registration shares. */
  readonly appended: SessionAppendHook
  readonly promptSubmit: (
    $: EngineInterface,
    e: PromptSubmitInput,
    next: (e: PromptSubmitInput) => Promise<PromptSubmitResult>,
  ) => Promise<PromptSubmitResult>
  readonly commandRun: (
    $: EngineInterface,
    e: CommandRunInput,
    next: (e: CommandRunInput) => Promise<CommandRunResult>,
  ) => Promise<CommandRunResult>
}

/** Short on purpose: the socket is `<base>/claude-envoy/ce-<hash>.sock` and that whole path has
 *  100 bytes to fit in (`MOD_SOCKET_PATH_MAX_BYTES`). */
const SESSION_ID = "mod-step"

/** A model Claude Code names an effort for: measured on 2.1.310, a request of it before any pick
 *  carried `output_config.effort: medium`. */
const MODEL_WITH_EFFORT = "claude-opus-5-5"

/** A model Claude Code names no effort for: measured on 2.1.310, its requests carried
 *  `thinking=None` while a pick of `low` was in force. */
const MODEL_WITHOUT_EFFORT = "claude-haiku-4-5"

/** The id Claude Code gives the nth row this file's engine appends. */
const appendedRow = (at: number): string => `appended-row-${at}`

/** The Dispatch message a person's own words are, where a test hands one over. */
const MESSAGE = "33333333-3333-4333-8333-333333333333"
/** Every row this file's engine appended, oldest first, and every prompt it took. The mod's own
 *  writes are read off these, as the live session's are read off its transcript. */
const appends: { readonly uuid: string; readonly text: string }[] = []
const submits: { readonly text: string; readonly asUser: boolean }[] = []
let dropNextPrompt: string | undefined
/** What the engine's next `$.prompt.submit` throws, as a submit that fails after the engine may
 *  have taken the prompt does. */
let throwNextPrompt: Error | undefined
let holdNextPrompt: PromiseWithResolvers<void> | undefined
let draft: PromptBox = { text: "", cursor: 0 }
let stoppedCommand = false
let holdNextAppend: PromiseWithResolvers<void> | undefined
/** The refusal the engine answers the next `$.session.append` with, as another plugin's
 *  `session.append` hook refuses a row. */
let denyNextAppend: string | undefined
let throwNextAppend: Error | undefined
/** What the next `$.store.get` and the next `$.store.set` throw, as a store file that cannot be
 *  read or written does. */
let refuseNextStoreRead: Error | undefined
let refuseNextStoreWrite: Error | undefined
/** This plugin's `$.store`, which is a JSON file on the live binary and a map here: values
 *  round-trip as `JSON.parse(JSON.stringify(value))` and `keys()` is insertion order, both
 *  measured on 2.1.310 (`/legion/scratch/tmp/infra-1026-store`). */
const store = new Map<string, string>()

let session: Session | undefined
let scratch: string | undefined

/** A sleep of the host's clock (`$.clock.sleep`) that `hostClock` holds until it is due. */
interface HeldSleep {
  readonly due: number
  readonly ms: number
  readonly wake: () => void
}

/**
 * The host's clock (`$.clock.sleep`) as this file holds it, modelled on
 * `packages/proof-editor/tests/held-clock.ts`: it runs no timer, so each wait the mod spends on
 * the host's clock (its connect backoff, its poll floor, the row window `PROMPT_ROW_MS` and the
 * turn-start guard `TURN_START_MS`) ends only when a row steps the clock past it, and a loaded
 * machine moves none of them.
 */
function createHeldHostClock() {
  let now = 0
  let released = false
  /** Every sleep not woken yet, the earliest due first, ties in the order they were asked. */
  const held: HeldSleep[] = []
  return {
    /** `$.clock.sleep`: held until `step` moves the clock to its end; at once after `release`. */
    sleep: (ms: number): Promise<void> => {
      if (released) return Promise.resolve()
      const { promise, resolve } = Promise.withResolvers<void>()
      const due = now + ms
      const later = held.findIndex((sleep) => sleep.due > due)
      held.splice(later === -1 ? held.length : later, 0, { due, ms, wake: resolve })
      return promise
    },
    /** Moves the clock `ms` on, waking each sleep due by then, the earliest first, and waiting
     *  out one turn of the real event loop after each, inside which what it set going settles:
     *  a sleep that wakeup asks for is woken too, where it is due by then. */
    step: async (ms: number): Promise<void> => {
      const until = now + ms
      for (;;) {
        const next = held[0]
        if (next === undefined || next.due > until) break
        held.shift()
        now = next.due
        next.wake()
        await loopTurn()
      }
      now = until
    },
    /** Wakes every held sleep, and every later sleep ends at once: once the tests are over, the
     *  mod's poll loop spends its reconnect backoff at once on the socket this file has unlinked
     *  instead of holding it into the next test file. */
    release: (): void => {
      released = true
      for (const sleep of held.splice(0)) sleep.wake()
    },
  }
}

/** The host's clock the mod is given (`engineOn`). */
const hostClock = createHeldHostClock()

/** One request over the socket, as the host's own `$.http.fetch({ socketPath })` makes it. */
function fetchOverSocket(
  url: string,
  init: HttpInit = {},
  signal?: AbortSignal,
): Promise<HttpResponse> {
  const { promise, resolve, reject } = Promise.withResolvers<HttpResponse>()
  const target = new URL(url)
  const sent = httpRequest(
    {
      socketPath: init.socketPath,
      path: target.pathname,
      method: init.method ?? "GET",
      headers: { host: target.host, ...(init.headers ?? {}) },
      signal,
    },
    (response) => {
      let text = ""
      response.setEncoding("utf8")
      response.on("data", (chunk: string) => {
        text += chunk
      })
      response.on("end", () => {
        const status = response.statusCode ?? 0
        const headers: Record<string, string> = {}
        for (const [name, value] of Object.entries(response.headers)) {
          if (typeof value === "string") headers[name] = value
        }
        resolve({ status, ok: status >= 200 && status < 300, headers, text })
      })
    },
  )
  sent.on("error", reject)
  sent.end(init.body)
  return promise
}

const requested: {
  readonly method: string
  readonly instance: string | undefined
  readonly inbox: string | undefined
}[] = []

/** The most characters Claude Code's `$.http.fetch` sends in one request body. Above it, the call
 *  throws before anything is sent, with the error `refused` below spells. Read from the embedded
 *  script of the 2.1.310 and 2.1.311 binaries, the pins of `scripts/e2e/claude-crash-recovery/fetch-claude.ts`. */
const CLAUDE_CODE_POST_LIMIT = 4_194_304

/** The limit this file's `$.http.fetch` enforces. A row sets it lower to stand in for a release
 *  that refuses a body the mod takes to fit. */
let hostPostLimit = CLAUDE_CODE_POST_LIMIT

/** A post this file's `$.http.fetch` fails with `error` instead of sending: the first whose body
 *  holds `marker`, as a socket a plugin restart closed fails a post that fits. */
let failingPost: { readonly marker: string; readonly error: Error } | undefined

/** The length of each body the mod handed `$.http.fetch`, a refused one included. */
const postedChars: number[] = []

/** Each line the server's link wrote to its stderr (`startModLink`'s `warn`). */
const linkWarnings: string[] = []

/** What Claude Code throws for a body over its limit, on both pins. */
function refused(url: string, body: string, limit: number): Error {
  return new Error(
    `${MOD_PLUGIN_NAME}: $.http.fetch: ${url} refused: a request body of ${body.length} characters is over the ${limit}-character limit`,
  )
}

/** The Legion bridge inbox the fake Claude Code's environment names, and the server's too. */
const BRIDGE_INBOX = "/run/legion-claude-0123456789/inbox.sock"

/** Native HTTP cancellation follows the calling hook's async context, not the closure that
 *  saved its host call. A session.start worker has no turn signal, even when a turn wakes it. */
const nativeCancellation = new AsyncLocalStorage<AbortSignal>()

interface TransportBoundary {
  readonly eventUuid: string
  readonly poll: PromiseWithResolvers<void>
  readonly releasePoll: PromiseWithResolvers<void>
  readonly event: PromiseWithResolvers<void>
  readonly releaseEvent: PromiseWithResolvers<void>
  readonly eventSettled: PromiseWithResolvers<boolean>
  readonly eventFailure: AbortSignal | undefined
  readonly requestIds: string[]
  readonly resultIds: string[]
  pollHeld: boolean
  pollReleased: boolean
  pollsWhileHeld: number
  eventHeld: boolean
}

let transportBoundary: TransportBoundary | undefined
/** Records the id of one named call, and can hold that call's result before the real ModLink
 *  receives it. */
let heldCallResult:
  | {
      readonly call: "composer.finish" | "composer.run" | "command.run" | "session.withdraw-cancel"
      id?: string
      readonly reached: PromiseWithResolvers<void>
      readonly release: PromiseWithResolvers<void>
    }
  | undefined

/** Holds the next events post in flight until released, so the mod's queue fills behind it. */
let heldEventsPost:
  | { readonly reached: PromiseWithResolvers<void>; readonly release: PromiseWithResolvers<void> }
  | undefined

/** Keep the real socket response intact while the mod cannot consume its poll yet.
 *  The event gate lets cancellation happen before that socket call completes. */
async function fetchFromContext(url: string, init?: HttpInit): Promise<HttpResponse> {
  let boundary = transportBoundary
  const route = new URL(url).pathname
  let signal = nativeCancellation.getStore()
  let heldEvent = false
  const heldResult = heldCallResult
  const heldPost = route === MOD_ROUTE_EVENTS ? heldEventsPost : undefined
  if (heldPost !== undefined) {
    heldEventsPost = undefined
    heldPost.reached.resolve()
    await heldPost.release.promise
  }
  if (route === MOD_ROUTE_RESULTS && heldResult !== undefined) {
    const body = JSON.parse(init?.body ?? "{}") as ModResultsBody
    if (body.results.some(({ id }) => id === heldResult.id)) {
      heldResult.reached.resolve()
      await heldResult.release.promise
    }
  }
  if (boundary !== undefined) {
    if (route === MOD_ROUTE_REQUESTS && boundary.pollHeld && !boundary.pollReleased) {
      boundary.pollsWhileHeld += 1
    }
    if (route === MOD_ROUTE_RESULTS) {
      const body = JSON.parse(init?.body ?? "{}") as ModResultsBody
      boundary.resultIds.push(...body.results.map((result) => result.id))
    }
    if (route === MOD_ROUTE_EVENTS && !boundary.eventHeld) {
      const body = JSON.parse(init?.body ?? "{}") as ModEventsBody
      const eventUuid = boundary.eventUuid
      if (body.events.some((event) => event.kind === "append" && event.uuid === eventUuid)) {
        boundary.eventHeld = true
        heldEvent = true
        signal = boundary.eventFailure ?? signal
        boundary.event.resolve()
        await boundary.releaseEvent.promise
      }
    }
  }
  let succeeded = false
  try {
    const response = await fetchOverSocket(url, init, signal)
    // The poll may already be on the socket when the test arms the boundary.
    if (route === MOD_ROUTE_REQUESTS) boundary = transportBoundary
    const heldResult = heldCallResult
    if (route === MOD_ROUTE_REQUESTS && heldResult !== undefined) {
      const body = JSON.parse(response.text) as ModRequestsBody
      const request = body.requests.find(
        (request) =>
          request.call === heldResult.call &&
          (request.call !== "composer.finish" || request.args.sent),
      )
      if (request !== undefined) heldResult.id = request.id
    }
    if (boundary !== undefined && route === MOD_ROUTE_REQUESTS) {
      const body = JSON.parse(response.text) as ModRequestsBody
      boundary.requestIds.push(...body.requests.map((request) => request.id))
      if (!boundary.pollHeld && body.requests.length > 0) {
        boundary.pollHeld = true
        boundary.poll.resolve()
        await boundary.releasePoll.promise
      }
    }
    succeeded = response.ok
    return response
  } finally {
    if (heldEvent) boundary?.eventSettled.resolve(succeeded)
  }
}

function engineOn(directory: string): EngineInterface {
  const unused = (call: string): Promise<never> =>
    Promise.reject(new Error(`$.${call} is no call of this test`))
  return {
    session: {
      id: async () => SESSION_ID,
      version: async () => ({ version: MOD_MIN_CLAUDE_VERSION }),
      model: async () => MODEL_WITH_EFFORT,
      // What Claude Code answers a plugin's own append with, measured in the issue's spike on
      // 2.1.310: the row as stored, which the engine marks `isMeta` and gives the user role,
      // and its id (`/legion/scratch/tmp/infra-1026-spike/logs/mod3-q1q3q5.jsonl:36`). No
      // `session.append` hook runs for it: Claude Code does not re-enter a mod's own, which is
      // why the mod reports the row itself.
      append: async (args) => {
        const heldAppend = holdNextAppend
        holdNextAppend = undefined
        if (heldAppend !== undefined) await heldAppend.promise
        const deny = denyNextAppend
        denyNextAppend = undefined
        if (deny !== undefined) return { deny }
        const thrown = throwNextAppend
        throwNextAppend = undefined
        if (thrown !== undefined) throw thrown
        const uuid = appendedRow(appends.length + 1)
        appends.push({ text: rowText(args.message.content), uuid })
        return { message: { ...args.message, isMeta: true, role: "user" } as const, uuid }
      },
    },
    prompt: {
      read: async () => draft,
      fill: async (box) => {
        draft = box
        return { ...box, isFilled: true }
      },
      submit: async (args) => {
        const held = holdNextPrompt
        holdNextPrompt = undefined
        if (held !== undefined) await held.promise
        const drop = dropNextPrompt
        dropNextPrompt = undefined
        if (drop !== undefined) return { drop }
        const thrown = throwNextPrompt
        throwNextPrompt = undefined
        if (thrown !== undefined) throw thrown
        if (args.text.startsWith("/"))
          throw new Error("a text beginning with / would run a command (host check)")
        submits.push({ asUser: args.asUser === true, text: args.text })
        // Claude Code writes the prompt's row, and runs this mod's `session.append` hook for
        // it, before the call resolves: the row landed 15 ms to 26 ms ahead of the answer in
        // all six submits recorded on 2.1.310
        // (`/legion/scratch/tmp/infra-1026-spike/logs/mod3-q1q3q5.jsonl:236-239`,
        // `logs/mod3-q2-310.jsonl:51-52,86-87`, `logs/mod2.jsonl:144-145`).
        await promptRowWritten(args.text, args.asUser === true)
        return { text: args.text }
      },
    },
    command: {
      list: () => unused("command.list"),
      run: () =>
        stoppedCommand
          ? Promise.reject(
              new Error(`HooksError: ${MOD_PLUGIN_NAME}: $.command.run: ${HOST_STOPPED}`),
            )
          : unused("command.run"),
    },
    config: { list: () => unused("config.list"), set: () => unused("config.set") },
    model: { fork: () => unused("model.fork") },
    http: {
      fetch: async (url, init) => {
        requested.push({
          method: init?.method ?? "GET",
          instance: init?.headers?.[MOD_INSTANCE_HEADER],
          inbox: init?.headers?.[MOD_INBOX_HEADER],
        })
        const body = init?.body
        if (body !== undefined) {
          postedChars.push(body.length)
          if (body.length > hostPostLimit) throw refused(url, body, hostPostLimit)
          const failing = failingPost
          if (failing !== undefined && body.includes(failing.marker)) {
            failingPost = undefined
            throw failing.error
          }
        }
        return await fetchFromContext(url, init)
      },
    },
    env: {
      get: async (name) =>
        name === "XDG_RUNTIME_DIR"
          ? directory
          : name === MOD_INBOX_VARIABLE
            ? BRIDGE_INBOX
            : undefined,
    },
    clock: { sleep: hostClock.sleep },
    // This plugin's own store, which 2.1.310 keeps as a JSON file: a value round-trips as
    // `JSON.parse(JSON.stringify(value))` and `keys()` answers in insertion order (the issue's
    // store spike, `/legion/scratch/tmp/infra-1026-store/README.md`).
    store: {
      get: async (key) => {
        const refusal = refuseNextStoreRead
        refuseNextStoreRead = undefined
        if (refusal !== undefined) throw refusal
        const held = store.get(key)
        return held === undefined ? undefined : JSON.parse(held)
      },
      set: async (key, value) => {
        const refusal = refuseNextStoreWrite
        refuseNextStoreWrite = undefined
        if (refusal !== undefined) throw refusal
        store.set(key, JSON.stringify(value))
      },
      delete: async (key) => {
        store.delete(key)
      },
      keys: async () => [...store.keys()],
    },
  }
}

function rowText(content: readonly { readonly type: string; readonly [key: string]: unknown }[]) {
  return content.map((block) => (typeof block["text"] === "string" ? block["text"] : "")).join("\n")
}

let promptRows = 0

/** The row Claude Code writes for a prompt a plugin submitted, run through this mod's own
 *  `session.append` hook as the engine runs it: by the `prompt` door, under the plugin's
 *  origin, with Claude Code's own framing in front of a submit that named no `asUser`
 *  (measured on 2.1.310, `logs/mod3-q7-int.jsonl:52-53`). */
async function promptRowWritten(text: string, asUser: boolean): Promise<string> {
  promptRows += 1
  const uuid = `prompt-row-${promptRows}`
  const written = asUser ? text : `The claude-envoy plugin sent a message:\n${text}`
  const { appended, engine } = started()
  await appended(
    engine,
    {
      door: "prompt",
      message: { content: [{ text: written, type: "text" }], role: "user", type: "user" },
      origin: { kind: "plugin", name: "claude-envoy" },
      uuid,
    },
    async (e) => ({ message: e.message, uuid: e.uuid }),
  )
  return uuid
}

function started(): Session {
  if (session === undefined) throw new Error("the session did not start")
  return session
}

function beneath(
  seen: TurnStepInput[],
): (e: TurnStepInput) => HookStream<TurnStepChunk, TurnStepResult> {
  return (e: TurnStepInput): HookStream<TurnStepChunk, TurnStepResult> => {
    seen.push(e)
    const result: TurnStepResult = { turnId: e.turnId, index: e.index, stopReason: "end_turn" }
    const stream = (async function* (): AsyncGenerator<TurnStepChunk, TurnStepResult> {
      yield { kind: "text", index: 0, text: "ready" }
      return result
    })()
    return Object.assign(stream, { result: Promise.resolve(result) })
  }
}

/** Run one step through the hook as Claude Code runs it - the stream read to its end - and answer
 *  with the request that reached the engine beneath. */
async function runStep(input: TurnStepInput): Promise<TurnStepInput> {
  const seen: TurnStepInput[] = []
  const { engine, step } = started()
  const chunks: TurnStepChunk[] = []
  for await (const chunk of step(engine, input, beneath(seen))) chunks.push(chunk)
  expect(chunks).toHaveLength(1)
  const requested = seen[0]
  if (requested === undefined) throw new Error("the hook made no request")
  return requested
}

async function finishedStep(): Promise<Extract<ModEvent, { kind: "step" }>> {
  const { server } = started()
  let draftAt: number | undefined
  for (;;) {
    const next = await server.events.next()
    if (next.done === true) throw new Error("the link ended before the step was whole")
    if (next.value.kind !== "step") continue
    const { at, done } = next.value
    expect(at).toEqual(expect.any(Number))
    if (done) {
      expect(at).toBe(draftAt)
      return next.value
    }
    draftAt = at
  }
}

async function rowReported(uuid: string): Promise<Extract<ModEvent, { kind: "append" }>> {
  const { server } = started()
  for (;;) {
    const next = await server.events.next()
    if (next.done === true) throw new Error("the link ended before the row arrived")
    if (next.value.kind === "append" && next.value.uuid === uuid) return next.value
  }
}

/** Every event the server read up to and including the one `holds` names, oldest first: what
 *  the live view would have been handed over that stretch of the session. The mod posts its
 *  events in one queue, oldest first, so an event the mod sent before that one is in here. */
async function eventsThrough(holds: (event: ModEvent) => boolean): Promise<ModEvent[]> {
  const { server } = started()
  const seen: ModEvent[] = []
  for (;;) {
    const next = await server.events.next()
    if (next.done === true) throw new Error("the link ended before the event arrived")
    seen.push(next.value)
    if (holds(next.value)) return seen
  }
}

/** The first event the server reads that `holds`, or undefined when none comes within `ms`: an
 *  event whose post Claude Code refused never comes. A wait that ends so leaves its read of the
 *  link pending, and that read takes the next event, so only a run that already failed has one. */
async function eventWithin<E extends ModEvent>(
  holds: (event: ModEvent) => event is E,
  ms: number,
): Promise<E | undefined> {
  const { server } = started()
  const deadline = Date.now() + ms
  for (;;) {
    const left = deadline - Date.now()
    if (left <= 0) return undefined
    const next = await Promise.race([server.events.next(), Bun.sleep(left)])
    if (next === undefined || next.done === true) return undefined
    if (holds(next.value)) return next.value
  }
}

/** Poll until `holds`, which is how this file waits on work the mod does off a hook: the
 *  prompt at unread rows goes out after `turn.complete` has returned. */
async function until(what: string, holds: () => boolean): Promise<void> {
  for (let attempt = 0; attempt < 400; attempt += 1) {
    if (holds()) return
    await Bun.sleep(5)
  }
  throw new Error(`timed out waiting for ${what}`)
}

/** `prompt` with the mark it carries put aside, so a prompt the mod submitted and the prompt
 *  it should be compare equal: the mark is minted fresh for every prompt and checked absent
 *  from the messages it quotes (`unreadRowPrompt`), so this leaves every other character of
 *  the two to be compared exactly. A text naming no mark is no prompt of this plugin's. */
function promptLike(prompt: string | undefined): string {
  const text = prompt ?? ""
  const fence = /the mark \[([0-9a-z]+)\]/.exec(text)?.[1]
  if (fence === undefined) throw new Error("the prompt names no mark")
  return text.replaceAll(fence, "<mark>")
}

function message(
  text: string,
  eventId?: string,
  kind: "card" | "person" = "card",
): Promise<ModCallResults["session.message"]> {
  const { server } = started()
  return server.request("session.message", {
    content: [{ text, type: "text" }],
    message: kind === "card" ? { kind, text } : { kind, messageId: MESSAGE, text },
    ...(eventId === undefined ? {} : { eventId }),
  })
}

/** What a request rejected with: the error's message and the write class it carries, which the
 *  server reads a failure of the mod's by. */
interface Failure {
  readonly message: string
  readonly wrote: unknown
}

/** The `Failure` `request` rejects with, read as the request is made, since a rejection nothing
 *  is listening for yet fails the run on its own; a request that resolves fails the row with what
 *  it resolved with. */
async function failure(request: Promise<unknown>): Promise<Failure> {
  const error = await request.then(
    (value) => {
      throw new Error(`the request resolved with ${JSON.stringify(value)}`)
    },
    (error: unknown) => error,
  )
  if (!(error instanceof Error)) throw new Error(`the request rejected with ${String(error)}`)
  return { message: error.message, wrote: "wrote" in error ? error.wrote : undefined }
}

/** A turn, started and ended with the steps `requests` names, as Claude Code drives the hooks. */
async function turn(turnId: string, requests: number, inside?: () => Promise<void>): Promise<void> {
  const { engine, turnStart, turnComplete } = started()
  await turnStart(engine, { text: "go", turnId }, async (e) => ({ turnId: e.turnId }))
  for (let index = 0; index < requests; index += 1) {
    await runStep({ turnId, index, model: MODEL_WITH_EFFORT, messageCount: 2 })
  }
  await inside?.()
  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId },
    async (e) => ({ text: e.answer }),
  )
}

beforeAll(async () => {
  const directory = await modSocketScratch("mod-")
  scratch = directory
  const server = await startModLink({
    sessionId: SESSION_ID,
    env: { XDG_RUNTIME_DIR: directory, [MOD_INBOX_VARIABLE]: BRIDGE_INBOX },
    warn: (text) => void linkWarnings.push(text),
  })
  const hooks = new Map<string, unknown>()
  const collect: On = (pattern: string, ...rest: unknown[]) => {
    hooks.set(pattern, rest[rest.length - 1])
    return { catch: () => undefined }
  }
  register(collect)
  const engine = engineOn(directory)
  // Captured before `session.start` runs: the engine's own `$.prompt.submit` runs the
  // `session.append` hook for the prompt's row, as Claude Code does.
  session = {
    appended: hooks.get("session.append") as SessionAppendHook,
    engine,
    promptSubmit: hooks.get("prompt.submit") as Session["promptSubmit"],
    commandRun: hooks.get("command.run") as Session["commandRun"],
    server,
    step: hooks.get("turn.step") as StepHook,
    turnComplete: hooks.get("turn.complete") as TurnCompleteHook,
    turnStart: hooks.get("turn.start") as TurnStartHook,
  }
  const start = hooks.get("session.start") as SessionStartHook
  await start(engine, { cwd: directory, isInteractive: true }, async (e) => ({ cwd: e.cwd }))
  // The mod probes the socket off the hook, so the link is up a moment after `session.start`
  // returns; the server says when, rather than this file guessing a delay.
  while (!server.connected()) await Bun.sleep(5)
})

afterAll(async () => {
  hostClock.release()
  await session?.server.close()
  session = undefined
  if (scratch !== undefined) await rm(scratch, { recursive: true, force: true })
})

// One server serves one mod: it keeps the first instance that names itself in a post and refuses
// every other, so two Claude Code processes booted on one session id do not share a live view or
// a person's Send (INFRA-1026 review).
test("every post the mod makes names the one instance this process's mod is", () => {
  const posts = requested.filter(({ method }) => method === "POST")
  expect(posts.length).toBeGreaterThan(0)
  const instances = new Set(posts.map(({ instance }) => instance))
  expect(instances.size).toBe(1)
  expect([...instances][0]).toMatch(/^[0-9a-z]+-[0-9a-z]+$/)
  // The liveness probe claims nothing: it is how a mod finds a server, not how it holds one.
  const probes = requested.filter(({ method }) => method === "GET")
  expect(probes.length).toBeGreaterThan(0)
  expect(probes.every(({ instance }) => instance === undefined)).toBe(true)
})

// The server tells the mod of its own Claude Code from one an earlier run of the Legion bridge left
// ending by the inbox both name; a mod that named none would leave the first post deciding.
test("every post the mod makes names the bridge inbox its Claude Code's environment names", () => {
  const posts = requested.filter(({ method }) => method === "POST")
  expect(posts.length).toBeGreaterThan(0)
  expect(posts.every(({ inbox }) => inbox === BRIDGE_INBOX)).toBe(true)
})

// Measured live on 2.1.310: after a pick of `low` the requests of `claude-haiku-4-5` carried
// `thinking=None`, the model taking no effort whatever the mod set, while the mod went on
// reporting `low` on every step and the live view's header read `low` for a session thinking at no
// level at all. The step reports the request that ran, so the pick is left off a request Claude
// Code names no effort for, and off its step (INFRA-1026).
test("a step of a model with no effort of its own runs and reports none, pick or no pick", async () => {
  const { server } = started()
  expect(await server.request("set-effort", { effort: "low" })).toEqual({ effort: "low" })

  const requested = await runStep({
    turnId: "turn-1",
    index: 0,
    model: MODEL_WITHOUT_EFFORT,
    messageCount: 2,
  })

  // The step is read off the link before anything is asserted: a test that left its own
  // snapshots unread would hand them to the next one, whose failure would then name this step.
  const sent = await finishedStep()
  expect(requested.effort).toBeUndefined()
  expect(sent.model).toBe(MODEL_WITHOUT_EFFORT)
  expect(sent.effort).toBeUndefined()
})

test("a step of a model with an effort of its own runs and reports the picked one", async () => {
  const { server } = started()
  expect(await server.request("set-effort", { effort: "low" })).toEqual({ effort: "low" })

  const requested = await runStep({
    turnId: "turn-2",
    index: 0,
    model: MODEL_WITH_EFFORT,
    effort: "max",
    messageCount: 4,
  })

  const sent = await finishedStep()
  expect(requested.effort).toBe("low")
  expect(sent.model).toBe(MODEL_WITH_EFFORT)
  expect(sent.effort).toBe("low")
})

// Claude Code does not re-enter a mod's own `session.append` hook for a row that mod appended:
// measured in the issue's spike, where two `$.session.append` calls resolved with their rows
// and neither uuid ever reached a hook
// (`/legion/scratch/tmp/infra-1026-spike/logs/mod3-q1q3q5.jsonl:36,64`). So the row would reach
// the live view's mapper nowhere at all, and a card delivered during a turn was drawn nowhere
// (INFRA-1026, handoff v6). The mod reports it itself, out of what the call answered, stamped
// with what it wrote the row for.
test("a message handed to a running turn is a row, reported as the row this plugin wrote", async () => {
  const card = "Dispatch message from alice: the migration is approved."
  const { engine, turnStart, turnComplete } = started()
  await turnStart(engine, { text: "go", turnId: "turn-row" }, async (e) => ({ turnId: e.turnId }))
  await runStep({ turnId: "turn-row", index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })

  const written = await message(card)
  expect(written).toEqual({ as: "row", uuid: appendedRow(1) })

  const row = await rowReported(appendedRow(1))
  expect(row.at).toEqual(expect.any(Number))
  // The door and the origin the engine gives a plugin's own append, and the stamp the server
  // claims the row by: `message` says this row is the one message became, which is the one
  // `isMeta` row the live view draws (`../src/mod-session.ts`, `appendedRow`). Another
  // installed mod's append reaches this hook under that mod's own name and carries no stamp.
  expect(row.door).toBe("note")
  expect(row.origin).toEqual({ kind: "plugin", name: "claude-envoy" })
  expect(row.wrote).toBe("message")
  expect(row.message).toEqual({
    content: [{ text: card, type: "text" }],
    isMeta: true,
    role: "user",
    type: "user",
  })

  // A request went out before the row and none after it, so the turn's end points the model at
  // it with the one prompt that quotes it in full, and the row that prompt writes is stamped
  // `pointer`: the live view draws nothing of it, since it quotes a row already drawn.
  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-row" },
    async (e) => ({ text: e.answer }),
  )
  await until("the prompt at the unread row", () => submits.length === 1)
  expect(submits[0]?.asUser).toBe(false)
  expect(promptLike(submits[0]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: card }])),
  )
  expect((await rowReported("prompt-row-1")).wrote).toBe("pointer")
  // The prompt started its turn, which reads it: the mod stops holding rows for it.
  await turn("turn-after-pointer", 1)
})

// The server is at-least-once: a frame it leaves unanswered is sent again, and the copy reaches
// the mod as the same Envoy event id. The write is idempotent by that id, so the engine sees one
// message however many copies arrive (INFRA-1026 review, round eleven). Two copies at once are
// the case the store cannot answer on its own: two `get`s of an unset key both answered
// undefined, 0 ms and 2 s apart, in one session and across two
// (`/legion/scratch/tmp/infra-1026-store/README.md`), so the mod chains them per id.
test("the same event id handed over twice is written once, at once or later", async () => {
  const card = "an architect's answer, sent twice"
  const before = appends.length
  await turn("turn-once", 1, async () => {
    const [first, second] = await Promise.all([
      message(card, "evt-once"),
      message(card, "evt-once"),
    ])
    expect(second).toEqual(first)
    expect(await message(card, "evt-once")).toEqual(first)
    expect(appends.length).toBe(before + 1)
  })
  // One row, so one message went unread, and the turn's end points at it once.
  await until("the prompt at the unread row", () => submits.length === 2)
  await turn("turn-after-once", 1)
})

// Repro `R-B` (INFRA-1026 review, round eleven): the server read "which request has gone out"
// off a `step-request` event and "the row exists" off the append's answer, and the two cross on
// the wire, so a row stored after the turn's last request looked read by it and was never
// quoted. In the mod the two are one order: the request is counted at the top of the
// `turn.step` hook and the row is watched when the append resolves, so the row is unread.
test("a row stored after the turn's last request is quoted, though its step answered first", async () => {
  const card = "the migration guard is ready for review"
  const sent = submits.length
  await turn("turn-unread", 2, async () => {
    expect((await message(card)).as).toBe("row")
  })
  await until("the prompt at the unread row", () => submits.length === sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: card }])),
  )
  await turn("turn-after-unread", 1)
})

// Repro `R-C` (INFRA-1026 review, round three):
// a row stored behind a submit that the session then drops waited for a turn that never starts,
// so nothing ever pointed the model at it. The mod gives the prompt it handed over
// `TURN_START_MS` to start its turn, and points at the rows behind a prompt that started none.
test("a row stored behind a prompt the session dropped is pointed at", async () => {
  const sent = submits.length
  const held = Promise.withResolvers<void>()
  holdNextPrompt = held
  const prompting = message("the first card, which the session will refuse")
  await until("the submit to be in flight", () => holdNextPrompt === undefined)
  const behind = "the second card, stored behind the first"
  expect((await message(behind)).as).toBe("row")

  dropNextPrompt = "a UserPromptSubmit hook blocked it"
  held.resolve()
  const dropped = await prompting

  await until("the prompt at the row the dropped prompt left", () => submits.length === sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: behind }])),
  )
  await turn("turn-after-dropped", 1)
  // Read once the row's turn is over, so a refusal of the wrong shape fails this row alone.
  expect(dropped).toEqual({
    as: "prompt",
    deny: "a UserPromptSubmit hook blocked it",
    wrote: "nothing",
  })
})

// The same row one tick later (INFRA-1026 review, round five): the prompt it was stored behind
// is dropped while its own store is still in flight. The drop's `stopPrompting` finds nothing,
// because the row is not watched yet, so the end of that store is the last moment anything can
// catch it. Read off the turn as it stood before the store — `undefined`, since it was a prompt
// and not a turn that was running — that moment said there was nothing to catch, and the row sat
// in the watch with its Envoy frame already answered, waiting for a turn nobody would start.
test("a row stored behind a prompt dropped while that row was being stored is pointed at", async () => {
  const sent = submits.length
  const held = Promise.withResolvers<void>()
  holdNextPrompt = held
  const prompting = message("the first card, which the session will refuse", "evt-strand-1")
  await until("the submit to be in flight", () => holdNextPrompt === undefined)

  const heldRow = Promise.withResolvers<void>()
  holdNextAppend = heldRow
  const behind = "the second card, stored while the first was being dropped"
  const storing = message(behind, "evt-strand-2")
  await until("the store of that row to be in flight", () => holdNextAppend === undefined)

  dropNextPrompt = "a UserPromptSubmit hook blocked it"
  held.resolve()
  const dropped = await prompting
  heldRow.resolve()
  expect((await storing).as).toBe("row")

  await until("the prompt at the row the dropped prompt left", () => submits.length === sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: behind }])),
  )
  await turn("turn-after-strand", 1)
  // Read once the row's turn is over, so a refusal of the wrong shape fails this row alone.
  expect(dropped).toEqual({
    as: "prompt",
    deny: "a UserPromptSubmit hook blocked it",
    wrote: "nothing",
  })
})

// An idle session takes the message as the prompt of a new turn and nothing else: an appended
// row starts nothing, so a card only appended would wait for the person to type, and a card
// appended *and* quoted reached the model twice (INFRA-1026, handoff v6). The row Claude Code
// writes for that prompt is the prompt's own: the mod stamps it for the live view and answers
// the write with no row at all (`../hooks/mod-protocol.ts`, `ModCallResults["session.message"]`).
test("an idle session takes the message as its prompt, answered as a prompt and no row", async () => {
  const sent = submits.length
  const stored = appends.length
  const card = "a teammate's message, to an idle session"

  expect(await message(card)).toEqual({ as: "prompt" })
  expect(appends.length).toBe(stored)
  // The prompt's own row is claimed and stamped all the same: that stamp is what the live view
  // reads such a row by (`ModEvent`'s `wrote`).
  const row = await rowReported(`prompt-row-${promptRows}`)
  expect(row.wrote).toBe("message")
  expect(row.at).toEqual(expect.any(Number))
  // Without `asUser`: nobody at this session typed a card. A person's own words go with it.
  expect(submits[sent]).toEqual({ asUser: false, text: card })
  await turn("turn-after-card", 1)

  expect((await message("ship it", undefined, "person")).as).toBe("prompt")
  expect(submits[sent + 1]).toEqual({ asUser: true, text: "ship it" })
  await turn("turn-after-person", 1)
})

// A subagent runs a loop of its own, and Claude Code says so with one key: measured live on
// 2.1.310 (`/legion/scratch/tmp/infra-1026-turn`), a subagent's `turn.start`, `turn.step`,
// `turn.complete` and `session.append` carry `agentId` — `a` and 16 hex digits — while the main
// loop's carry no such key at all, in the same run and the same log, and a foreground
// subagent's whole turn opens and closes inside the main turn, between two of its steps.
// Counted as the main turn's, that turn's `turn.complete` cleared the turn a message joins, so
// the next message went in as a prompt that waits for the whole running turn, and the
// subagent's steps and rows reached the live view as the main conversation's, which the spec
// puts out of scope ("their work shows as the parent's tool call").
test("a subagent's turn inside the main turn is none of the main turn's", async () => {
  const { appended, engine, turnStart, turnComplete } = started()
  const sent = submits.length
  const agentId = "a97c898d2a50d5679"
  const card = "the reviewer answered while a subagent was running"
  await turnStart(engine, { text: "go", turnId: "turn-main" }, async (e) => ({ turnId: e.turnId }))
  await runStep({ turnId: "turn-main", index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })

  await turnStart(engine, { agentId, text: "search the tree", turnId: "turn-sub" }, async (e) => ({
    turnId: e.turnId,
  }))
  await runStep({
    agentId,
    turnId: "turn-sub",
    index: 0,
    model: MODEL_WITH_EFFORT,
    messageCount: 2,
  })
  await appended(
    engine,
    {
      agentId,
      door: "response",
      message: {
        content: [{ text: "the subagent's own answer", type: "text" }],
        role: "assistant",
        type: "assistant",
      },
      origin: { kind: "model", model: MODEL_WITH_EFFORT },
      uuid: "row-subagent",
    },
    async (e) => ({ message: e.message, uuid: e.uuid }),
  )
  await turnComplete(
    engine,
    {
      agentId,
      answer: "found it",
      durationMs: 1,
      isAborted: false,
      reason: "answer",
      turnId: "turn-sub",
    },
    async (e) => ({ text: e.answer }),
  )

  // The main turn is still the turn: the message is a row of it, read at its next request,
  // rather than a prompt waiting behind everything the main turn has left to do.
  expect((await message(card)).as).toBe("row")

  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-main" },
    async (e) => ({ text: e.answer }),
  )
  await until("the prompt at the unread row", () => submits.length === sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: card }])),
  )

  const stream = await eventsThrough(
    (event) => event.kind === "turn-complete" && event.turnId === "turn-main",
  )
  expect(
    stream.filter(
      (event) =>
        ("turnId" in event && event.turnId === "turn-sub") ||
        (event.kind === "append" && event.uuid === "row-subagent"),
    ),
  ).toEqual([])
  await turn("turn-after-subagent", 1)
})

// Measured in the same run: a background subagent's `turn.step` arrives while the main turn is
// running, with `agentId`, and its turn can still be open after the main turn completed. Its
// request is none of this session's, so it raises no count here — counted, a row stored after
// the main turn's last request looked read by it and was never quoted, which is repro `R-B`
// again. The mod never saw this turn start: when the plugin itself spawns a subagent, that
// loop's `turn.start` and `turn.step` never reach the spawning plugin, so the rule is the key
// the event carries and not a turn this mod watched begin.
test("a background subagent's step is none of the main turn's requests", async () => {
  const { engine, turnStart, turnComplete } = started()
  const sent = submits.length
  const card = "an issue event, stored after the main turn's last request"
  await turnStart(engine, { text: "go", turnId: "turn-bg" }, async (e) => ({ turnId: e.turnId }))
  await runStep({ turnId: "turn-bg", index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })

  expect((await message(card)).as).toBe("row")
  await runStep({
    agentId: "a0f31c7b5d2e4a908",
    turnId: "turn-bg-sub",
    index: 4,
    model: MODEL_WITH_EFFORT,
    messageCount: 9,
  })

  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-bg" },
    async (e) => ({ text: e.answer }),
  )
  await until("the prompt at the unread row", () => submits.length === sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: card }])),
  )
  await turn("turn-after-background", 1)
})

// The pick is the session's, so it rides on every request of the session, a subagent's loop
// included (requirement R8, `docs/site/src/content/docs/dispatch/agents.md`). Measured on
// 2.1.310, a subagent's `turn.step` carries the session's own effort, so a hook that passed one
// straight through left the main loop at the picked level while every Task subagent ran at the
// level Claude Code had saved, under a header reading the pick (INFRA-1026 review, round five).
// What a subagent's step is still none of is this session's bookkeeping: the count the unread
// rule reads, and the live view.
test("a subagent's step takes the session's pick and is still none of this session's requests", async () => {
  const { engine, server, turnStart, turnComplete } = started()
  expect(await server.request("set-effort", { effort: "low" })).toEqual({ effort: "low" })
  const sent = submits.length
  const card = "a card stored after the main turn's last request"
  await turnStart(engine, { text: "go", turnId: "turn-pick" }, async (e) => ({ turnId: e.turnId }))
  await runStep({
    turnId: "turn-pick",
    index: 0,
    model: MODEL_WITH_EFFORT,
    effort: "max",
    messageCount: 2,
  })
  expect((await message(card)).as).toBe("row")

  // The subagent's own step, with the effort Claude Code saved for this session on it: the
  // request that goes out carries the pick instead, as the main loop's does.
  const requested = await runStep({
    agentId: "a0f31c7b5d2e4a908",
    turnId: "turn-pick-sub",
    index: 0,
    model: MODEL_WITH_EFFORT,
    effort: "medium",
    messageCount: 9,
  })
  expect(requested.effort).toBe("low")

  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-pick" },
    async (e) => ({ text: e.answer }),
  )
  await until("the prompt at the unread row", () => submits.length === sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: card }])),
  )

  // And the live view was told nothing of that step: the spec puts a subagent's work inside the
  // parent's tool call.
  const stream = await eventsThrough(
    (event) => event.kind === "turn-complete" && event.turnId === "turn-pick",
  )
  expect(stream.filter((event) => "turnId" in event && event.turnId === "turn-pick-sub")).toEqual(
    [],
  )
  await turn("turn-after-pick", 1)
})

// A person's message whose answer was late is sent again by Envoy and arrives as a card, the
// accept having spent its Dispatch attempt (`../src/user-turn-router.ts`). The two carry the
// one Envoy event id, so they are one write and the resend is answered with the row the
// person's own words became.
test("a person's message and the card its resend becomes are one write", async () => {
  const words = "ship it, and tell me when it is out"
  const stored = appends.length
  const sent = submits.length
  await turn("turn-resend", 1, async () => {
    const written = await message(words, "evt-person", "person")
    expect(written.as).toBe("row")
    expect(await message(words, "evt-person")).toEqual(written)
    expect(appends.length).toBe(stored + 1)
  })
  await until("the prompt at the unread row", () => submits.length === sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "person", messageId: MESSAGE, text: words }])),
  )
  await turn("turn-after-resend", 1)
})

// A prompt the engine took is the write itself, and it names no row of this mod's: the answer
// carries no uuid, and no `deny`, because the session has the prompt. The Envoy event is
// recorded under it all the same, which is what keeps the resend of that event from writing
// the message a second time — unrecorded, it was written twice, and for a person's own
// message Dispatch told them their session had dropped a prompt it took (INFRA-1026 review).
// The answer says the record saved, and so does the resend's, answered from that record.
test("a prompt the session took is recorded, so the resend of its event writes nothing", async () => {
  const words = "the staging box is yours for the afternoon"
  const sent = submits.length
  const stored = appends.length

  // No uuid, because there is no row to name — and no `deny`, because the session has it.
  const taken = await message(words, "evt-taken", "person")
  expect(submits[sent]).toEqual({ asUser: true, text: words })

  const resent = await message(words, "evt-taken")
  expect(submits.length).toBe(sent + 1)
  expect(appends.length).toBe(stored)
  await turn("turn-after-taken", 1)
  // Read once the row's turn is over, so an answer of the wrong shape fails this row alone.
  expect(taken).toEqual({ as: "prompt", record: "saved" })
  expect(resent).toEqual({ as: "prompt", record: "saved" })
})

// The record of a write is saved after the write, and a store that refuses that save leaves the
// message written with no record: a later copy of its event would find none and be written
// again. So the answer says the record did not save, and the server offers no later copy. Each
// row below ends with a turn, pass or fail, so a prompt it wrote never holds the next row's write.
test("a prompt the session took whose record the store refuses to save answers that the record is unsaved", async () => {
  const words = "a prompt whose record the store does not keep"
  const sent = submits.length
  refuseNextStoreWrite = new Error("ENOSPC: no space left for the plugin's store")
  try {
    expect(await message(words, "evt-unsaved", "person")).toEqual({
      as: "prompt",
      record: "unsaved",
    })
    expect(submits.slice(sent)).toEqual([{ asUser: true, text: words }])
  } finally {
    await turn("turn-after-unsaved", 1)
  }
})

// With no record of an event the mod cannot tell its first copy from a resend, so a store that
// refuses the read of the record gets no write: the mod answers that it may have written, which
// keeps the server from offering the message again, and carries the store's words, which the
// server's stderr says, since the mod has nowhere of its own to say them.
test("a first copy whose record the store refuses to read is not written, its failure may have written, and the server says the store's words", async () => {
  const cause = "EIO: the plugin's store could not be read"
  const sent = submits.length
  const stored = appends.length
  const warned = linkWarnings.length
  refuseNextStoreRead = new Error(cause)
  try {
    const refused = await failure(
      message("a card whose record the store cannot read", "evt-unread"),
    )
    expect(refused.wrote).toBe("maybe")
    expect(refused.message).toContain(cause)
    expect(submits).toHaveLength(sent)
    expect(appends).toHaveLength(stored)
    // The server says it as it reads the failure, before the request rejects.
    expect(linkWarnings.slice(warned).join("\n")).toContain(cause)
  } finally {
    await turn("turn-after-unread", 1)
  }
})

// The same refusal on a resend: the first copy was written and recorded, and the store then
// refuses the read of that record, so a write would put the message in front of the model twice.
test("a resend whose record the store refuses to read is not written a second time", async () => {
  const card = "a card written once and sent again while the store refuses its read"
  const sent = submits.length
  const stored = appends.length
  try {
    expect((await message(card, "evt-unread-resend")).as).toBe("prompt")
    refuseNextStoreRead = new Error("EIO: the plugin's store could not be read")
    expect((await failure(message(card, "evt-unread-resend"))).wrote).toBe("maybe")
    expect(submits.slice(sent)).toEqual([{ asUser: false, text: card }])
    expect(appends).toHaveLength(stored)
  } finally {
    await turn("turn-after-unread-resend", 1)
  }
})

// The server tells a refusal that wrote nothing, which it may answer as a Send that never ran,
// from a failure that may have written, which it must not, by the class each answer carries and
// never by its words.
test("a row the engine refuses to append is a refusal that wrote nothing", async () => {
  const stored = appends.length
  let denied: ModCallResults["session.message"] | undefined
  await turn("turn-append-denied", 1, async () => {
    denyNextAppend = "another plugin's session.append hook refused the row"
    denied = await message("a card another plugin refuses")
  })
  expect(denied).toEqual({
    as: "row",
    deny: "another plugin's session.append hook refused the row",
    wrote: "nothing",
  })
  expect(appends).toHaveLength(stored)
})

// A submit or an append that throws can have thrown after the engine took the message.
test.each(["submit", "append"] as const)(
  "a %s the engine throws on is a failure that may have written",
  async (call) => {
    const thrown = `Claude Code's ${call} failed`
    const sent = submits.length
    const write = () => failure(message(`a card whose ${call} throws`))
    let failed: Failure | undefined
    if (call === "submit") {
      throwNextPrompt = new Error(thrown)
      failed = await write()
    } else {
      await turn("turn-append-throws", 1, async () => {
        throwNextAppend = new Error(thrown)
        failed = await write()
      })
    }
    expect(failed).toEqual({
      message: `the mod could not session.message: ${thrown}`,
      wrote: "maybe",
    })
    expect(submits).toHaveLength(sent)
  },
)

// A submit resolves when the engine takes the prompt, and one that waits behind a turn already
// running took 8.5 s, 11.2 s and 12.4 s on 2.1.310
// (`/legion/scratch/tmp/infra-1026-spike/logs/mod2.jsonl:136-147`) while the row still landed
// 15 ms to 26 ms before that answer. So the watch for the row is bounded from the answer and
// not from the call: bounded from the call, a prompt the engine held longer than
// `PROMPT_ROW_MS` had its row arrive unclaimed, the pointer prompt's row went unstamped, and
// the live view drew every message that prompt quotes a second time (INFRA-1026 review, round
// six).
test("a pointer prompt the engine holds past the row window still has its row stamped pointer", async () => {
  const card = "the deploy window moved to Thursday"
  const sent = submits.length
  const { engine, turnStart, turnComplete } = started()
  await turnStart(engine, { text: "go", turnId: "turn-slow" }, async (e) => ({ turnId: e.turnId }))
  await runStep({ turnId: "turn-slow", index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })
  expect((await message(card)).as).toBe("row")

  // The turn's end points the model at that unread row, and the engine holds the prompt it
  // submits for 2.5 s — past `PROMPT_ROW_MS` (2 s) — before taking it and writing its row.
  // The mod spends that window on the host's own clock (`$.clock.sleep`), which this file holds
  // (`hostClock`), so the row steps that clock 2.5 s on while the engine holds the submit.
  const held = Promise.withResolvers<void>()
  holdNextPrompt = held
  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-slow" },
    async (e) => ({ text: e.answer }),
  )
  await until("the pointer submit to be in flight", () => holdNextPrompt === undefined)
  await hostClock.step(2_500)
  held.resolve()
  await until("the pointer submitted", () => submits.length === sent + 1)

  expect((await rowReported(`prompt-row-${promptRows}`)).wrote).toBe("pointer")
  await turn("turn-after-slow-pointer", 1)
}, 20_000)

test("session.state answers the interactive flag, current main-loop turn and unreleased row ids", async () => {
  const { server } = started()
  expect(await server.request("session.state", undefined)).toEqual({
    interactive: true,
    idle: true,
    unread: [],
  })
  await turn("state-turn", 0, async () => {
    expect(await server.request("session.state", undefined)).toMatchObject({
      interactive: true,
      idle: false,
      turnId: "state-turn",
      unread: [],
    })
    expect((await message("not yet read", undefined, "person")).as).toBe("row")
    expect((await server.request("session.state", undefined)).unread).toEqual([MESSAGE])
    await runStep({ turnId: "state-turn", index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })
    expect((await server.request("session.state", undefined)).unread).toEqual([])
  })
})

// Distinct Dispatch ids matter: the mod counts a person's unread messages, not engine rows.
// A refused event must remain writable after a request frees capacity, rather than replaying
// a write receipt for a message the engine never took.
test("a person's message past the bound of unread person rows is refused unwritten until a request reads them", async () => {
  const { server } = started()
  const person = modSession({ link: server, warn: () => undefined })
  const failures: unknown[] = []
  const messageId = (n: number): string => `44444444-4444-4444-8444-${String(n).padStart(12, "0")}`
  const text = (n: number): string => `queued person message ${n}`
  const deliver = (n: number): Promise<string | undefined> =>
    person.deliver({
      text: text(n),
      messageId: messageId(n),
      content: [{ text: text(n), type: "text" }],
      eventId: `evt-bound-${n}`,
      failed: (error) => failures.push(error),
    })
  const unread = async () => (await server.request("session.state", undefined)).unread
  const sent = submits.length
  const stored = appends.length
  const turnId = "turn-bound"
  const held = Array.from({ length: WITHDRAWABLE_MESSAGE_LIMIT }, (_, at) => at + 1)
  const past = WITHDRAWABLE_MESSAGE_LIMIT + 1

  expect(await unread()).toEqual([])
  let pastBound: ModCallResults["session.message"] | undefined
  await turn(turnId, 0, async () => {
    // These messages arrive before this turn's first model request.
    for (const n of held) expect(await deliver(n)).toBe(appendedRow(stored + n))
    expect(await unread()).toEqual(held.map(messageId))

    expect(await deliver(past)).toBeUndefined()
    expect(failures).toHaveLength(1)
    expect(String(failures[0])).toContain(String(WITHDRAWABLE_MESSAGE_LIMIT))
    expect(appends.slice(stored)).toEqual(
      held.map((n) => ({ uuid: appendedRow(stored + n), text: text(n) })),
    )
    expect(submits).toHaveLength(sent)
    expect(await unread()).toEqual(held.map(messageId))
    // The mod's own answer past the bound: a refusal made before any write.
    pastBound = await message(text(past), undefined, "person")
    expect(appends).toHaveLength(stored + WITHDRAWABLE_MESSAGE_LIMIT)

    // The first request reads all admitted rows; turn.complete then has nothing to point at.
    await runStep({ turnId, index: 0, model: MODEL_WITH_EFFORT, messageCount: held.length + 1 })
    expect(await unread()).toEqual([])
  })
  expect(await deliver(past)).toBeUndefined()
  expect(submits.slice(sent)).toEqual([{ asUser: true, text: text(past) }])
  expect(appends).toHaveLength(stored + WITHDRAWABLE_MESSAGE_LIMIT)
  expect(failures).toHaveLength(1)
  await turn("turn-after-bound", 1)
  expect(await server.request("session.state", undefined)).toEqual({
    interactive: true,
    idle: true,
    unread: [],
  })
  // Read once the row's turns are over, so a refusal of the wrong shape fails this row alone.
  expect(pastBound).toEqual({
    as: "prompt",
    deny: expect.stringContaining(String(WITHDRAWABLE_MESSAGE_LIMIT)),
    wrote: "nothing",
  })
})

async function armWithdrawal(turnId: string, token = turnId, waiting: readonly string[] = []) {
  return await started().server.request("session.withdraw", {
    turnId,
    token,
    waiting,
    deadline: Date.now() + 3_000,
  })
}

test("an aborted turn appends one note within turn.complete and retains the unread card until the person's next request", async () => {
  const { engine, server, turnStart, turnComplete } = started()
  const old = "withdraw-the-person"
  await turnStart(engine, { text: "go", turnId: old }, async (e) => ({ turnId: e.turnId }))
  expect((await message("read before Esc", undefined, "person")).as).toBe("row")
  await runStep({ turnId: old, index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })
  const unread = "This row was stored after the request."
  expect((await message(unread, undefined, "person")).as).toBe("row")
  expect((await message("unread agent card")).as).toBe("row")
  const stored = appends.length
  const sent = submits.length
  expect(await armWithdrawal("another-turn")).toEqual({ armed: false })
  expect(await armWithdrawal(old)).toEqual({ armed: true })
  dropNextPrompt = HOST_STOPPED
  await turnComplete(
    engine,
    { answer: "", durationMs: 1, isAborted: true, reason: "aborted", turnId: old },
    async (e) => {
      expect(appends.length).toBe(stored + 1)
      return { text: e.answer }
    },
  )
  expect(appends[stored]?.text).toMatch(/The person withdrew 1 message.*This row was stored/)
  expect(appends[stored]?.text).not.toContain("read before Esc")
  expect(appends[stored]?.text).not.toContain("unread agent card")
  expect(
    (await eventsThrough((e) => e.kind === "turn-complete" && e.turnId === old)).at(-1),
  ).toMatchObject({ stop: { token: old, withdrawn: [MESSAGE] } })
  await until("the host's stopped refusal of the pointer", () => dropNextPrompt === undefined)
  expect(submits.length).toBe(sent)
  expect((await server.request("session.state", undefined)).unread).toEqual([])
  // End an intervening person turn without a model request: the original card must still
  // be watched, so its one pointer is sent now, without quoting the withdrawn person row.
  await turn("person-resumed", 0)
  await until("the original card was pointed at", () => submits.length === sent + 1)
  expect(submits[sent]?.text).toContain("unread agent card")
  expect(submits[sent]?.text).not.toContain(unread)
  await turn("person-reads-card", 1)
})

test.each(["turn-context cancellation", "an event socket failure"] as const)(
  "events cross a held requests poll after %s without abandoning its requests",
  async (cause) => {
    const { engine, server, turnStart, turnComplete } = started()
    const turnId = `held-poll-${cause}`
    const cancellation = new AbortController()
    const failure = new AbortController()
    const boundary: TransportBoundary = {
      eventUuid: `${turnId}-inflight`,
      poll: Promise.withResolvers<void>(),
      releasePoll: Promise.withResolvers<void>(),
      event: Promise.withResolvers<void>(),
      releaseEvent: Promise.withResolvers<void>(),
      eventSettled: Promise.withResolvers<boolean>(),
      eventFailure: cause === "an event socket failure" ? failure.signal : undefined,
      requestIds: [],
      resultIds: [],
      pollHeld: false,
      pollReleased: false,
      pollsWhileHeld: 0,
      eventHeld: false,
    }
    const appendResponse = async (uuid: string): Promise<void> => {
      await started().appended(
        engine,
        {
          door: "response",
          uuid,
          origin: { kind: "model", model: MODEL_WITH_EFFORT },
          message: {
            type: "assistant",
            role: "assistant",
            content: [{ type: "text", text: "partial answer" }],
          },
        },
        async (e) => ({ message: e.message, uuid: e.uuid }),
      )
    }
    try {
      await nativeCancellation.run(cancellation.signal, async () => {
        await turnStart(engine, { text: "go", turnId }, async (e) => ({ turnId: e.turnId }))
        expect((await message("unread across cancellation", undefined, "person")).as).toBe("row")
        expect(await armWithdrawal(turnId)).toEqual({ armed: true })
        transportBoundary = boundary
        // This is a real server request inside the held response, not an empty fake poll.
        const pendingState = server.request("session.state", undefined)
        await boundary.poll.promise
        await appendResponse(boundary.eventUuid)
        await boundary.event.promise
        cancellation.abort(new Error("user-cancel"))
        if (boundary.eventFailure !== undefined) failure.abort(new Error("event socket closed"))
        boundary.releaseEvent.resolve()
        expect(await boundary.eventSettled.promise).toBe(cause === "turn-context cancellation")
        // Another native row precedes completion, but only turn.complete may confirm the end.
        const uuid = `${turnId}-after-cancel`
        await appendResponse(uuid)
        const stored = appends.length
        await turnComplete(
          engine,
          { answer: "", durationMs: 1, isAborted: true, reason: "aborted", turnId },
          async (e) => ({ text: e.answer }),
        )
        // Completion must arrive before this test releases the poll. No clock decides it.
        const events = await eventsThrough((e) => e.kind === "turn-complete" && e.turnId === turnId)
        expect(events.at(-1)).toMatchObject({
          stopReason: "aborted",
          turnId,
          stop: { token: turnId, withdrawn: [MESSAGE] },
        })
        expect(
          events.findIndex((e) => e.kind === "append" && e.uuid === uuid),
        ).toBeGreaterThanOrEqual(0)
        expect(boundary.pollsWhileHeld).toBe(0)
        expect(boundary.resultIds).toEqual([])
        expect(appends).toHaveLength(stored + 1)
        expect(appends[stored]?.text).toContain("unread across cancellation")
        boundary.pollReleased = true
        boundary.releasePoll.resolve()
        expect((await pendingState).turnId).toBeUndefined()
      })
      // The held request still completes once. A later mutating request also writes once.
      const next = `${turnId}-next`
      await turnStart(engine, { text: "next", turnId: next }, async (e) => ({ turnId: e.turnId }))
      const stored = appends.length
      expect((await message("one later write")).as).toBe("row")
      expect(appends).toHaveLength(stored + 1)
      await runStep({ turnId: next, index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })
      await server.request("session.state", undefined)
      expect(boundary.resultIds.toSorted()).toEqual(boundary.requestIds.toSorted())
      expect(new Set(boundary.resultIds).size).toBe(boundary.resultIds.length)
      await turnComplete(
        engine,
        { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: next },
        async (e) => ({ text: e.answer }),
      )
    } finally {
      boundary.pollReleased = true
      boundary.releasePoll.resolve()
      boundary.releaseEvent.resolve()
      transportBoundary = undefined
    }
  },
)

test("a natural or cancelled stop leaves the person's row in the watch until a request reads it", async () => {
  const { server } = started()
  for (const cancelled of [false, true]) {
    const turnId = `restore-unread-${String(cancelled)}`
    const sent = submits.length
    const stored = appends.length
    await turn(turnId, 0, async () => {
      expect((await message(`restore ${turnId}`, undefined, "person")).as).toBe("row")
      expect(await armWithdrawal(turnId)).toEqual({ armed: true })
      if (cancelled)
        expect(await server.request("session.withdraw-cancel", { token: turnId })).toEqual({
          cancelled: true,
        })
    })
    await until("the normal unread pointer", () => submits.length === sent + 1)
    expect(submits[sent]?.text).toContain(`restore ${turnId}`)
    expect(appends.length).toBe(stored + 1)
    expect((await server.request("session.state", undefined)).unread).toEqual([MESSAGE])
    await turn(`${turnId}-read`, 1)
    expect((await server.request("session.state", undefined)).unread).toEqual([])
  }
})

test("a cancel that arrives while an aborted turn's note is being appended answers the withdrawal once the note lands", async () => {
  const { engine, server, turnStart, turnComplete } = started()
  const turnId = "withdraw-then-cancel"
  await turnStart(engine, { text: "go", turnId }, async (e) => ({ turnId: e.turnId }))
  expect((await message("withdraw this one", undefined, "person")).as).toBe("row")
  expect(await armWithdrawal(turnId)).toEqual({ armed: true })
  const stored = appends.length
  const note = Promise.withResolvers<void>()
  holdNextAppend = note
  const taken: NonNullable<typeof heldCallResult> = {
    call: "session.withdraw-cancel",
    reached: Promise.withResolvers<void>(),
    release: Promise.withResolvers<void>(),
  }
  taken.release.resolve()
  try {
    const completed = turnComplete(
      engine,
      { answer: "", durationMs: 1, isAborted: true, reason: "aborted", turnId },
      async (e) => ({ text: e.answer }),
    )
    await waitUntil("the withdrawal note's append", () => holdNextAppend === undefined)
    heldCallResult = taken
    const cancel = server.request("session.withdraw-cancel", { token: turnId })
    await waitUntil("the mod's take of the cancel", () => taken.id !== undefined)
    note.resolve()
    const stop = { token: turnId, withdrawn: [MESSAGE], rows: [MESSAGE] }
    expect(await cancel).toEqual({ cancelled: false, stop })
    await completed
    expect(appends).toHaveLength(stored + 1)
    expect(appends[stored]?.text).toContain("withdraw this one")
    expect(
      (await eventsThrough((e) => e.kind === "turn-complete" && e.turnId === turnId)).at(-1),
    ).toMatchObject({ stop })
    expect((await server.request("session.state", undefined)).unread).toEqual([])
  } finally {
    note.resolve()
    heldCallResult = undefined
  }
})

// The commit of an aborted turn's withdrawal names apart the person's rows its note withdrew
// (`rows`), beside every id it withdrew: those rows and the waiting messages the Stop armed it
// with. A row a request of the turn read before the commit is no longer watched, so the commit
// names no row of its message, appends no note, and names the message withdrawn only where the
// Stop armed it.
test("an aborted turn's commit names the rows its note withdrew apart from the armed waiting ids, and no row a request read first", async () => {
  const { engine, turnStart, turnComplete } = started()
  const waiting = "44444444-4444-4444-8444-444444444444"
  const aborted = async (turnId: string): Promise<ModEvent | undefined> => {
    await turnComplete(
      engine,
      { answer: "", durationMs: 1, isAborted: true, reason: "aborted", turnId },
      async (e) => ({ text: e.answer }),
    )
    return (await eventsThrough((e) => e.kind === "turn-complete" && e.turnId === turnId)).at(-1)
  }

  const noted = "commit-names-its-rows"
  await turnStart(engine, { text: "go", turnId: noted }, async (e) => ({ turnId: e.turnId }))
  expect((await message("a row no request read", undefined, "person")).as).toBe("row")
  expect(await armWithdrawal(noted, noted, [waiting])).toEqual({ armed: true })
  const beforeNote = appends.length
  expect(await aborted(noted)).toEqual({
    kind: "turn-complete",
    turnId: noted,
    stopReason: "aborted",
    stop: { token: noted, withdrawn: [MESSAGE, waiting], rows: [MESSAGE] },
  })
  expect(appends).toHaveLength(beforeNote + 1)
  expect(appends[beforeNote]?.text).toContain("a row no request read")

  const read = "commit-names-no-read-row"
  await turnStart(engine, { text: "go", turnId: read }, async (e) => ({ turnId: e.turnId }))
  expect((await message("a row a request read", undefined, "person")).as).toBe("row")
  await runStep({ turnId: read, index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })
  expect(await armWithdrawal(read, read, [MESSAGE])).toEqual({ armed: true })
  const beforeCommit = appends.length
  expect(await aborted(read)).toEqual({
    kind: "turn-complete",
    turnId: read,
    stopReason: "aborted",
    stop: { token: read, withdrawn: [MESSAGE], rows: [] },
  })
  expect(appends).toHaveLength(beforeCommit)
})

const literalBodies = [
  "@local-context.txt\nReply without tools.",
  "! printf SHELL-CANARY",
  "# Literal text",
  "Line one.\n\nLine three.",
]

test.each(literalBodies)(
  "guarded composer preserves the same literal text as asUser: %j",
  async (text) => {
    const { engine, promptSubmit, server, appended } = started()
    const token = fixtureSecret("literal")
    const marker = `${RECOVERY_MARKER_PREFIX}${randomUUID()}`
    const saved = { text: "Unsent draft", cursor: 5 }
    draft = saved
    dropNextPrompt = HOST_STOPPED
    const stopped = await message(text, undefined, "person")
    expect(
      await server.request("composer.prepare", {
        token,
        deadline: Date.now() + 3_000,
        recovery: { kind: "prompt", marker, text, messageId: MESSAGE },
      }),
    ).toEqual({})
    expect(draft.text).toBe(marker)
    const sent = await server.request("composer.ready", { token })
    expect(sent).toEqual({ ready: true })
    const pending = server.request("composer.finish", { token, sent: true })
    let resolved = false
    void pending.then(() => {
      resolved = true
    })
    draft = { text: "", cursor: 0 }
    const received: string[] = []
    const input = { text: marker, origin: { kind: "composer" } }
    expect(
      await promptSubmit(engine, input, async (e) => {
        received.push(e.text)
        return { text: e.text }
      }),
    ).toEqual({ text })
    expect(received).toEqual([text])
    expect(resolved).toBe(false)
    const changedRow = `${token}-changed-by-another-hook`
    await appended(
      engine,
      {
        door: "prompt",
        origin: { kind: "composer" },
        uuid: changedRow,
        message: { type: "user", content: [{ type: "text", text }] },
      },
      async (e) => ({
        message: { ...e.message, content: [{ type: "text", text: "not the exact body" }] },
        uuid: e.uuid,
      }),
    )
    expect((await rowReported(changedRow)).dispatchMessageId).toBeUndefined()
    expect(resolved).toBe(false)
    const uuid = `${token}-row`
    await appended(
      engine,
      {
        door: "prompt",
        origin: { kind: "composer" },
        uuid,
        message: { type: "user", content: [{ type: "text", text }] },
      },
      async (e) => ({ message: e.message, uuid: e.uuid }),
    )
    expect(await pending).toEqual({ kind: "prompt", uuid })
    expect(await rowReported(uuid)).toMatchObject({
      at: expect.any(Number),
      dispatchMessageId: MESSAGE,
      wrote: "message",
    })
    expect(draft).toEqual(saved)
    expect(
      await promptSubmit(engine, input, async () => {
        throw new Error("an old marker must not submit twice")
      }),
    ).toMatchObject({ drop: expect.any(String) })
    expect(await message(text, undefined, "person")).toEqual({ as: "prompt" })
    expect(submits.at(-1)).toEqual({ asUser: true, text })
    await turn(`${token}-taken`, 1)
    // Read once the row's turn is over, so a refusal of the wrong shape fails this row alone.
    expect(stopped).toEqual({ as: "prompt", deny: HOST_STOPPED, wrote: "nothing" })
  },
)

test("a missing marker fails closed, preserves newer input, and never attributes a matching stray row", async () => {
  const { engine, promptSubmit, server } = started()
  const token = "mismatch"
  draft = { text: "Unsent draft", cursor: 5 }
  const marker = `${RECOVERY_MARKER_PREFIX}${randomUUID()}`
  expect(
    await server.request("composer.prepare", {
      token,
      deadline: Date.now() + 3_000,
      recovery: { kind: "prompt", marker, text: "exact body", messageId: MESSAGE },
    }),
  ).toEqual({})
  expect(await server.request("composer.ready", { token })).toEqual({ ready: true })
  draft = { text: "A newer draft", cursor: 2 }
  const answer = await promptSubmit(
    engine,
    { text: draft.text, origin: { kind: "composer" } },
    async () => {
      throw new Error("a changed composer prompt must not submit")
    },
  )
  expect(answer).toEqual({ drop: "the prompt changed before the guarded Dispatch Send" })
  expect(await server.request("composer.finish", { token, sent: true })).toEqual({
    kind: "refused",
    reason: "the prompt changed before the guarded Dispatch Send",
    wrote: "nothing",
  })
  expect(draft).toEqual({ text: "A newer draft", cursor: 2 })
})

test("a typed prompt that only contains the recovery prefix is submitted, and a whole marker no guarded Send owns is dropped", async () => {
  const { engine, promptSubmit } = started()
  for (const text of [
    `What does ${RECOVERY_MARKER_PREFIX}${randomUUID()} in this log line mean?`,
    `${RECOVERY_MARKER_PREFIX}${randomUUID()} was pasted with more after it`,
    `${RECOVERY_MARKER_PREFIX}not-a-uuid`,
  ]) {
    const received: string[] = []
    expect(
      await promptSubmit(engine, { text, origin: { kind: "composer" } }, async (e) => {
        received.push(e.text)
        return { text: e.text }
      }),
    ).toEqual({ text })
    expect(received).toEqual([text])
  }
  expect(
    await promptSubmit(
      engine,
      { text: `${RECOVERY_MARKER_PREFIX}${randomUUID()}`, origin: { kind: "composer" } },
      async () => {
        throw new Error("a marker no guarded Send owns must not submit")
      },
    ),
  ).toEqual({ drop: "no guarded Dispatch Send owns this marker" })
})

test("after Esc the exact command runs once without a model prompt and restores the draft before execution", async () => {
  const { engine, server } = started()
  await expect(message("/context", undefined, "person")).rejects.toThrow("host check")
  stoppedCommand = true
  try {
    expect(await server.request("command.run", { command: "context" })).toEqual({ stopped: true })
  } finally {
    stoppedCommand = false
  }
  const token = randomUUID()
  const saved = { text: "Unsent draft", cursor: 5 }
  const originalRun = engine.command.run
  const output = { context: ["## Context Usage"] }
  const commands: unknown[] = []
  const sent = submits.length
  const stored = appends.length
  draft = saved
  engine.command.run = async (args) => {
    expect(draft).toEqual(saved)
    expect((await server.request("session.state", undefined)).idle).toBe(true)
    commands.push(args)
    return output
  }
  try {
    expect(
      await server.request("composer.prepare", {
        token,
        deadline: Date.now() + 3_000,
        recovery: {
          kind: "command",
          command: "context",
          args: "original arguments",
          text: "/context original arguments",
        },
      }),
    ).toEqual({})
    expect(draft.text).toBe(`${RECOVERY_MARKER_PREFIX}${token}`)
    expect(await server.request("composer.ready", { token })).toEqual({ ready: true })
    const marker = draft.text
    draft = { text: "", cursor: 0 }
    expect(
      await started().promptSubmit(
        engine,
        { text: marker, origin: { kind: "composer" } },
        async () => {
          throw new Error("the command marker must not enter a model turn")
        },
      ),
    ).toEqual({ drop: "Dispatch is submitting your command." })
    const pending = server.request("composer.finish", { token, sent: true })
    expect(
      await started().promptSubmit(
        engine,
        { text: marker, origin: { kind: "composer" } },
        async () => {
          throw new Error("a marker must not submit twice")
        },
      ),
    ).toMatchObject({ drop: expect.any(String) })
    expect(await pending).toEqual({ kind: "command" })
    expect(commands).toEqual([])
    expect(await server.request("composer.run", { token })).toEqual(output)
    await expect(server.request("composer.run", { token })).rejects.toThrow("expired")
    expect(commands).toEqual([{ command: "context", args: "original arguments" }])
    expect(draft).toEqual(saved)
    expect(submits).toHaveLength(sent)
    expect(appends).toHaveLength(stored)
  } finally {
    engine.command.run = originalRun
  }
})

/** A guarded prompt recovery of `text`, prepared and ready under a fresh token as the server arms
 *  one, with `saved` the draft it holds the composer's place for. Answers the token and the
 *  marker the composer holds. */
async function armedPrompt(
  saved: PromptBox,
  text = "the guarded Send's own words",
): Promise<{ readonly token: string; readonly marker: string }> {
  const { server } = started()
  const token = randomUUID()
  const marker = `${RECOVERY_MARKER_PREFIX}${randomUUID()}`
  draft = saved
  expect(
    await server.request("composer.prepare", {
      token,
      deadline: Date.now() + 3_000,
      recovery: { kind: "prompt", marker, text, messageId: MESSAGE },
    }),
  ).toEqual({})
  expect(await server.request("composer.ready", { token })).toEqual({ ready: true })
  return { token, marker }
}

/** Asks the mod to finish the composer of `token` as sent, and comes back once the mod has taken
 *  the request, its answer still to come: a row that then moves the host's clock past the
 *  composer's deadline moves it after a finish the server sent before that deadline. */
async function finishTaken(
  token: string,
): Promise<{ readonly answer: Promise<ModCallResults["composer.finish"]> }> {
  const taken: NonNullable<typeof heldCallResult> = {
    call: "composer.finish",
    reached: Promise.withResolvers<void>(),
    release: Promise.withResolvers<void>(),
  }
  taken.release.resolve()
  heldCallResult = taken
  try {
    const answer = started().server.request("composer.finish", { token, sent: true })
    void answer.catch(() => undefined)
    await waitUntil("the mod's take of the finish", () => taken.id !== undefined)
    // The mod reads the poll's requests and calls into the composer in the turn that read them.
    await loopTurn()
    return { answer }
  } finally {
    heldCallResult = undefined
  }
}

// Every refusal of a guarded recovery says what it wrote. One made before the composer could
// hand the Send to the engine wrote nothing.
test("each prepare the mod refuses is a refusal that wrote nothing", async () => {
  const { engine, server, turnStart, turnComplete } = started()
  const marker = (): string => `${RECOVERY_MARKER_PREFIX}${randomUUID()}`
  const prepare = (recovery: ComposerRecovery) =>
    server.request("composer.prepare", {
      token: randomUUID(),
      deadline: Date.now() + 3_000,
      recovery,
    })
  const prompt = (marked: string, text = "the guarded Send's own words"): ComposerRecovery => ({
    kind: "prompt",
    marker: marked,
    text,
    messageId: MESSAGE,
  })
  const nothing = (deny: string) => ({ deny, wrote: "nothing" as const })

  let busy: ModCallResults["composer.prepare"] | undefined
  await turn("turn-prepare-busy", 0, async () => {
    busy = await prepare(prompt(marker()))
  })
  expect(busy).toEqual(nothing("Claude Code is not idle at its composer"))
  expect(await prepare(prompt(`${RECOVERY_MARKER_PREFIX}not-a-uuid`))).toEqual(
    nothing("the guarded Dispatch Send names no recovery marker"),
  )
  expect(await prepare(prompt(marker(), "/context"))).toEqual(
    nothing("the Dispatch input is not a literal prompt"),
  )

  const read = engine.prompt.read
  engine.prompt.read = async () => {
    await turnStart(engine, { text: "go", turnId: "turn-during-read" }, async (e) => ({
      turnId: e.turnId,
    }))
    return draft
  }
  try {
    expect(await prepare(prompt(marker()))).toEqual(
      nothing("Claude Code is not idle at its composer"),
    )
  } finally {
    engine.prompt.read = read
    await turnComplete(
      engine,
      {
        answer: "done",
        durationMs: 1,
        isAborted: false,
        reason: "answer",
        turnId: "turn-during-read",
      },
      async (e) => ({ text: e.answer }),
    )
  }

  const fill = engine.prompt.fill
  const saved = { text: "Unsent draft", cursor: 5 }
  draft = saved
  engine.prompt.fill = async (box) =>
    box.text.startsWith(RECOVERY_MARKER_PREFIX) ? { ...box, isFilled: false } : await fill(box)
  try {
    expect(await prepare(prompt(marker()))).toEqual(
      nothing("Claude Code did not fill the exact composer input"),
    )
  } finally {
    engine.prompt.fill = fill
  }
  expect(draft).toEqual(saved)
})

test("a guarded Send the engine drops after the hook rewrote it is a refusal that wrote nothing", async () => {
  const { engine, promptSubmit, server } = started()
  const { token, marker } = await armedPrompt({ text: "Unsent draft", cursor: 5 })
  const drop = "a UserPromptSubmit hook blocked the Send"
  draft = { text: "", cursor: 0 }
  expect(
    await promptSubmit(engine, { text: marker, origin: { kind: "composer" } }, async () => ({
      drop,
    })),
  ).toEqual({ drop })
  expect(await server.request("composer.finish", { token, sent: true })).toEqual({
    kind: "refused",
    reason: drop,
    wrote: "nothing",
  })
})

test("a slash command run from the armed composer before the hook takes the Send is a refusal that wrote nothing", async () => {
  const { commandRun, engine, server } = started()
  const { token } = await armedPrompt({ text: "Unsent draft", cursor: 5 })
  const reason = "the command changed before the guarded Dispatch Send"
  expect(
    await commandRun(
      engine,
      { command: "usage", args: "", origin: { kind: "composer" } },
      async () => {
        throw new Error("a replacement slash command must not run")
      },
    ),
  ).toEqual({ text: reason })
  expect(await server.request("composer.finish", { token, sent: true })).toEqual({
    kind: "refused",
    reason,
    wrote: "nothing",
  })
})

// A finish the server sends as not sent is a composer nobody submitted; one sent as sent may have
// handed the Send to the engine, which did not report it by the deadline. A draft the mod could
// not restore replaces that refusal and keeps what it wrote.
test.each([
  ["not sent, its draft restored", "nothing", false, true],
  ["not sent, its draft not restored", "nothing", false, false],
  ["sent, its draft restored", "maybe", true, true],
  ["sent, its draft not restored", "maybe", true, false],
] as const)(
  "a guarded Send with no report of its submission, %s, is a refusal that wrote %s",
  async (_, wrote, sent, restored) => {
    const { engine, server } = started()
    const saved = { text: "Unsent draft", cursor: 5 }
    const { token } = await armedPrompt(saved)
    const fill = engine.prompt.fill
    if (!restored) {
      engine.prompt.fill = async (box) =>
        box === saved ? { ...draft, isFilled: false } : await fill(box)
    }
    try {
      const answer = sent
        ? (await finishTaken(token)).answer
        : server.request("composer.finish", { token, sent })
      if (sent) await hostClock.step(3_000)
      expect(await answer).toEqual({
        kind: "refused",
        reason: restored
          ? "Claude Code did not report the guarded composer submission"
          : "Claude Code did not restore the previous draft",
        wrote,
      })
    } finally {
      engine.prompt.fill = fill
    }
  },
)

// The mod gives a guarded composer up at its own deadline, and restores the draft. A finish the
// server sent before that deadline can reach the mod after it, though the hook handed the Send to
// the engine and its row landed in time: the refusal the mod answers then may have written. So
// may the refusal of a finish whose composer the mod no longer holds.
test.each(["while the mod restores the draft", "after the mod gave the composer up"] as const)(
  "a finish of a Send the hook handed over that reaches the mod after its deadline, %s, is a refusal that may have written",
  async (when) => {
    const { appended, engine, promptSubmit, server } = started()
    const saved = { text: "Unsent draft", cursor: 5 }
    const text = "the Send the hook handed over before the deadline"
    const { token, marker } = await armedPrompt(saved, text)
    const fill = engine.prompt.fill
    const restoring = Promise.withResolvers<void>()
    const restore = Promise.withResolvers<void>()
    if (when === "after the mod gave the composer up") restore.resolve()
    engine.prompt.fill = async (box) => {
      if (box === saved) {
        restoring.resolve()
        await restore.promise
      }
      return await fill(box)
    }
    const uuid = `${token}-row`
    try {
      draft = { text: "", cursor: 0 }
      expect(
        await promptSubmit(engine, { text: marker, origin: { kind: "composer" } }, async (e) => {
          await appended(
            engine,
            {
              door: "prompt",
              origin: { kind: "composer" },
              uuid,
              message: { type: "user", content: [{ type: "text", text: e.text }] },
            },
            async (row) => ({ message: row.message, uuid: row.uuid }),
          )
          return { text: e.text }
        }),
      ).toEqual({ text })
      expect((await rowReported(uuid)).dispatchMessageId).toBe(MESSAGE)
      await hostClock.step(3_000)
      await restoring.promise
      if (when === "while the mod restores the draft") {
        const { answer } = await finishTaken(token)
        restore.resolve()
        expect(await answer).toEqual({
          kind: "refused",
          reason: "Claude Code did not report the guarded composer submission",
          wrote: "maybe",
        })
      } else {
        await waitUntil("the mod to give the composer up", () => draft === saved)
        expect(await server.request("composer.finish", { token, sent: true })).toEqual({
          kind: "refused",
          reason: "the guarded composer input expired",
          wrote: "maybe",
        })
      }
    } finally {
      restore.resolve()
      engine.prompt.fill = fill
    }
  },
)

// A command recovery's admission refused before the admitted command runs wrote nothing: the
// hook dropped the marker, and the command runs only once the mod admits it.
test.each(["its draft not restored", "newer input in the composer", "a turn started"] as const)(
  "a command admission refused after %s is a refusal that wrote nothing",
  async (change) => {
    const { engine, promptSubmit, server, turnStart, turnComplete } = started()
    const token = randomUUID()
    const saved = { text: "Unsent draft", cursor: 5 }
    const fill = engine.prompt.fill
    draft = saved
    expect(
      await server.request("composer.prepare", {
        token,
        deadline: Date.now() + 3_000,
        recovery: { kind: "command", command: "context", args: "", text: "/context" },
      }),
    ).toEqual({})
    expect(await server.request("composer.ready", { token })).toEqual({ ready: true })
    const marker = draft.text
    draft = { text: "", cursor: 0 }
    expect(
      await promptSubmit(engine, { text: marker, origin: { kind: "composer" } }, async () => {
        throw new Error("a command marker must not reach the model")
      }),
    ).toEqual({ drop: "Dispatch is submitting your command." })
    if (change === "its draft not restored") {
      engine.prompt.fill = async (box) =>
        box === saved ? { ...draft, isFilled: false } : await fill(box)
    }
    if (change === "newer input in the composer") draft = { text: "Newer input", cursor: 3 }
    if (change === "a turn started") {
      await turnStart(engine, { text: "go", turnId: "turn-before-admission" }, async (e) => ({
        turnId: e.turnId,
      }))
    }
    try {
      expect(await server.request("composer.finish", { token, sent: true })).toEqual({
        kind: "refused",
        reason: {
          "its draft not restored": "Claude Code did not restore the previous draft",
          "newer input in the composer": "the composer changed before draft restoration",
          "a turn started": "Claude Code is not idle at its composer",
        }[change],
        wrote: "nothing",
      })
    } finally {
      engine.prompt.fill = fill
      if (change === "a turn started") {
        await turnComplete(
          engine,
          {
            answer: "done",
            durationMs: 1,
            isAborted: false,
            reason: "answer",
            turnId: "turn-before-admission",
          },
          async (e) => ({ text: e.answer }),
        )
      }
    }
  },
)

/** Drive the real router, session, socket and mod together; only the native engine is a fixture. */
async function commandDelivery(
  submit: (marker: string) => Promise<void>,
  options: {
    readonly commandWaitingMs?: number
    readonly leaveMarker?: boolean
    readonly commandEchoMs?: number
  } = {},
) {
  const { server } = started()
  const calls: { call: string; args: unknown }[] = []
  const posts: Parameters<UserTurnRouterOptions["reply"]>[1][] = []
  const markers: string[] = []
  const session = modSession({
    link: {
      connected: () => server.connected(),
      request: (call, args, options) => {
        calls.push({ call, args })
        return server.request(call, args, options)
      },
    },
    warn: () => undefined,
    commandEchoMs: options.commandEchoMs ?? 10,
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        const marker = draft.text
        markers.push(marker)
        if (options.leaveMarker !== true) draft = { text: "", cursor: 0 }
        await submit(marker)
        return true
      },
    },
  })
  const file = join(commandStateRoot, `${fixtureSecret("router")}.json`)
  const router = createUserTurnRouter({
    taken: async () => undefined,
    session,
    state: userTurnState(file, await readUserTurnState(file)),
    sessionId: () => SESSION_ID,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => ({
          message_id: MESSAGE,
          body: "/cost",
          delivery: "steer",
        }),
      }) as unknown as DispatchClient,
    reply: async (_, result) => {
      posts.push(result)
      return undefined
    },
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    warn: () => undefined,
    ...(options.commandWaitingMs === undefined
      ? {}
      : { commandWaitingMs: options.commandWaitingMs }),
  })
  const topic = `notifications.agent.${SESSION_ID}`
  const rendered = renderInbound(
    JSON.stringify({
      event_id: fixtureSecret("cmdevent"),
      source: "dispatch",
      source_event_id: "command-source",
      topic,
      dedupe_key: `agent.${SESSION_ID}.${MESSAGE}:steer`,
      issued_at: Date.now(),
      payload_summary: "/cost",
      payload: JSON.stringify({
        event: {
          actor: { id: "alice", kind: "user" },
          issue_key: null,
          type: "message.created",
          payload: {
            author: { id: "alice", kind: "user" },
            body: "/cost",
            created_at: "2026-12-05T00:00:00Z",
            deliveries: [],
            id: MESSAGE,
            in_reply_to: null,
            issue_key: null,
            target: `session:${SESSION_ID}`,
          },
        },
        delivery: { attempt: 1, mode: "steer" },
      }),
      trace_id: "command-trace",
    }),
    SESSION_ID,
    topic,
  )
  const prepared = await router.prepare(
    rendered,
    () => undefined,
    () => undefined,
  )
  expect(prepared?.acceptedKind).toBe("command")
  await prepared?.handoff()
  return { calls, markers, posts, session }
}

test("/cost has the same no-output router reply before and after Stop while the native hook receives usage", async () => {
  const { engine, commandRun } = started()
  const originalRun = engine.command.run
  const hooks: CommandRunInput[] = []
  const replies: (string | undefined)[] = []
  const markers: string[] = []
  const sent = submits.length
  const stored = appends.length
  engine.command.run = async (args) => {
    if (stoppedCommand) return await originalRun(args)
    expect(args.command).toBe("cost")
    return await commandRun(
      engine,
      // Native 2.1.310 resolves /cost to usage before command.run, even when it prints nothing.
      { command: "usage", args: args.args ?? "", origin: { kind: "plugin" } },
      async (e) => {
        hooks.push(e)
        return {}
      },
    )
  }
  try {
    for (const stopped of [false, true, true]) {
      stoppedCommand = stopped
      const delivery = await commandDelivery(async (marker) => {
        stoppedCommand = false
        expect(
          await started().promptSubmit(
            engine,
            { text: marker, origin: { kind: "composer" } },
            async () => {
              throw new Error("a command marker must not reach the model")
            },
          ),
        ).toEqual({ drop: "Dispatch is submitting your command." })
      })
      await until("the alias command's router reply", () => delivery.posts.length === 1)
      expect(delivery.posts[0]?.error).toBeUndefined()
      replies.push(delivery.posts[0]?.body)
      markers.push(...delivery.markers)
    }
    expect(replies).toEqual(Array(3).fill(commandPrintedNothing("/cost")))
    expect(hooks.map(({ command, args }) => ({ command, args }))).toEqual(
      Array(3).fill({ command: "usage", args: "" }),
    )
    expect(markers).toHaveLength(2)
    expect(new Set(markers).size).toBe(2)
    expect(markers.every((marker) => marker.startsWith(RECOVERY_MARKER_PREFIX))).toBe(true)
    expect(submits).toHaveLength(sent)
    expect(appends).toHaveLength(stored)
  } finally {
    stoppedCommand = false
    engine.command.run = originalRun
  }
})

test.each(["changed marker", "replacement slash command", "changed arguments"] as const)(
  "command recovery reports a delivery error for %s without executing a command",
  async (change) => {
    const { engine, promptSubmit, commandRun } = started()
    const originalRun = engine.command.run
    let executed = 0
    engine.command.run = async (args) => {
      if (stoppedCommand) return await originalRun(args)
      executed += 1
      return {}
    }
    stoppedCommand = true
    try {
      const delivery = await commandDelivery(async (marker) => {
        const text = change === "changed arguments" ? `${marker} extra` : `${marker}-changed`
        if (change === "replacement slash command") {
          await commandRun(
            engine,
            { command: "usage", args: "", origin: { kind: "composer" } },
            async () => {
              throw new Error("a replacement slash command must not run")
            },
          )
        } else {
          draft = { text, cursor: 3 }
          await promptSubmit(engine, { text, origin: { kind: "composer" } }, async () => {
            throw new Error("changed input must not reach the model")
          })
        }
      })
      await until("the changed command's delivery error", () => delivery.posts.length === 1)
      const reason =
        change === "replacement slash command"
          ? "the command changed before the guarded Dispatch Send"
          : "the prompt changed before the guarded Dispatch Send"
      expect(delivery.posts[0]?.body).toBe(`/cost was not run: ${reason}`)
      expect(delivery.posts[0]?.error).toBeUndefined()
      expect(executed).toBe(0)
    } finally {
      stoppedCommand = false
      engine.command.run = originalRun
    }
  },
)

test("a command admitted before the proof deadline keeps the ordinary waiting reply and completes once after that deadline", async () => {
  const { engine } = started()
  const originalRun = engine.command.run
  const entered = Promise.withResolvers<void>()
  const output = Promise.withResolvers<CommandRunResult>()
  let executed = 0
  engine.command.run = async (args) => {
    if (stoppedCommand) return await originalRun(args)
    executed += 1
    entered.resolve()
    return await output.promise
  }
  stoppedCommand = true
  let clock: { mockRestore(): void } | undefined
  try {
    const delivery = await commandDelivery(
      async (marker) => {
        stoppedCommand = false
        await started().promptSubmit(
          engine,
          { text: marker, origin: { kind: "composer" } },
          async () => {
            throw new Error("a command marker must not reach the model")
          },
        )
      },
      { commandWaitingMs: 1 },
    )
    await entered.promise
    const prepared = delivery.calls.find(({ call }) => call === "composer.prepare")
    expect(prepared?.args).toMatchObject({ deadline: expect.any(Number) })
    const args = prepared?.args
    if (typeof args !== "object" || args === null || !("deadline" in args)) {
      throw new Error("the command recovery was not prepared")
    }
    const deadline = Number(args.deadline)
    clock = jest.spyOn(Date, "now").mockReturnValue(deadline + 1)
    await until("the held command's waiting reply", () => delivery.posts.length === 1)
    expect(delivery.posts[0]?.body).toBe(commandStillRunning("/cost"))
    expect(delivery.posts[0]?.error).toBeUndefined()
    output.resolve({})
    await until("the held command's final reply", () => delivery.posts.length === 2)
    expect(delivery.posts[1]).toMatchObject({
      body: commandPrintedNothing("/cost"),
      followUp: true,
    })
    expect(executed).toBe(1)
  } finally {
    clock?.mockRestore()
    output.resolve({})
    stoppedCommand = false
    engine.command.run = originalRun
  }
})

test.each(["unprocessed marker", "lost admission reply"] as const)(
  "an unanswered command admission fails delivery and revokes its marker: %s",
  async (failure) => {
    const { engine, promptSubmit, server } = started()
    const originalRun = engine.command.run
    const saved = { text: "Keep this unsent draft", cursor: 7 }
    const held = {
      call: "composer.finish" as const,
      reached: Promise.withResolvers<void>(),
      release: Promise.withResolvers<void>(),
    }
    let executed = 0
    engine.command.run = async (args) => {
      if (stoppedCommand) return await originalRun(args)
      executed += 1
      return {}
    }
    draft = saved
    stoppedCommand = true
    if (failure === "lost admission reply") heldCallResult = held
    try {
      const delivery = await commandDelivery(
        async (marker) => {
          if (failure === "unprocessed marker") return
          await promptSubmit(engine, { text: marker, origin: { kind: "composer" } }, async () => {
            throw new Error("a command marker must not reach the model")
          })
        },
        { leaveMarker: failure === "unprocessed marker" },
      )
      if (failure === "lost admission reply") await held.reached.promise
      await waitUntil(
        "the unanswered admission's failed delivery",
        () => delivery.posts.length === 1,
      )
      expect(delivery.posts[0]?.body?.startsWith("/cost was not run: ")).toBe(true)
      expect(delivery.posts[0]?.followUp).not.toBe(true)
      expect(delivery.calls.some(({ call }) => call === "composer.run")).toBe(false)
      expect(executed).toBe(0)
      await waitUntil("the expired composer restoring the draft", () => draft === saved)
      expect((await server.request("session.state", undefined)).idle).toBe(true)
      const prepared = delivery.calls.find(({ call }) => call === "composer.prepare")?.args
      if (typeof prepared !== "object" || prepared === null || !("token" in prepared)) {
        throw new Error("the unanswered admission has no token")
      }
      await expect(
        server.request("composer.run", { token: String(prepared.token) }),
      ).rejects.toThrow("expired")
      expect(
        await promptSubmit(
          engine,
          { text: delivery.markers[0] ?? "", origin: { kind: "composer" } },
          async () => {
            throw new Error("an expired marker must not submit")
          },
        ),
      ).toMatchObject({ drop: expect.any(String) })
      held.release.resolve()
      delivery.session.observe({ kind: "command-complete", token: String(prepared.token) })
      delivery.session.observe({
        kind: "append",
        door: "command",
        uuid: "terminal-after-unanswered-admission",
        origin: { kind: "engine" },
        message: {
          type: "user",
          content: [{ type: "text", text: "<command-name>/config</command-name>" }],
        },
      })
      expect(delivery.session.runsCommandRow("terminal-after-unanswered-admission")).toBe(false)
      expect(executed).toBe(0)
    } finally {
      held.release.resolve()
      heldCallResult = undefined
      stoppedCommand = false
      engine.command.run = originalRun
    }
  },
)

test.each(["ordinary", "recovered"] as const)(
  "the mod's completion event claims %s stdout before its held result reaches the router",
  async (kind) => {
    const { engine, promptSubmit, appended } = started()
    const originalRun = engine.command.run
    const nativeOutput = Promise.withResolvers<CommandRunResult>()
    const entered = Promise.withResolvers<void>()
    const held = {
      call: kind === "recovered" ? ("composer.run" as const) : ("command.run" as const),
      reached: Promise.withResolvers<void>(),
      release: Promise.withResolvers<void>(),
    }
    heldCallResult = held
    engine.command.run = async (args) => {
      if (stoppedCommand) return await originalRun(args)
      expect("token" in args).toBe(false)
      entered.resolve()
      return await nativeOutput.promise
    }
    stoppedCommand = kind === "recovered"
    try {
      const delivery = await commandDelivery(
        async (marker) => {
          stoppedCommand = false
          await promptSubmit(engine, { text: marker, origin: { kind: "composer" } }, async () => {
            throw new Error("a command marker must not reach the model")
          })
        },
        { commandEchoMs: 1_000 },
      )
      await entered.promise
      const prepared = delivery.calls.find(
        ({ call }) => call === (kind === "recovered" ? "composer.prepare" : "command.run"),
      )?.args
      if (typeof prepared !== "object" || prepared === null || !("token" in prepared)) {
        throw new Error("the command has no token")
      }
      nativeOutput.resolve({})
      await held.reached.promise
      const completed = await eventsThrough(
        (event) => event.kind === "command-complete" && event.token === prepared.token,
      )
      for (const event of completed) delivery.session.observe(event)
      for (const [uuid, text] of [
        ["native-late-echo", "<command-name>/usage</command-name>"],
        ["native-late-stdout", "<local-command-stdout>real late stdout</local-command-stdout>"],
      ] as const) {
        await appended(
          engine,
          {
            door: "command",
            origin: { kind: "engine" },
            uuid,
            message: { type: "user", content: [{ type: "text", text }] },
          },
          async (e) => ({ message: e.message, uuid: e.uuid }),
        )
      }
      const rows = await eventsThrough(
        (event) => event.kind === "append" && event.uuid === "native-late-stdout",
      )
      for (const event of rows) delivery.session.observe(event)
      expect(delivery.session.runsCommandRow("native-late-echo")).toBe(true)
      expect(delivery.posts).toEqual([])
      held.release.resolve()
      await waitUntil("the real event-owned stdout reply", () => delivery.posts.length === 1)
      expect(delivery.posts[0]?.body).toBe("real late stdout")
    } finally {
      nativeOutput.resolve({})
      held.release.resolve()
      heldCallResult = undefined
      stoppedCommand = false
      engine.command.run = originalRun
    }
  },
)

test.each(["newer input", "refused restoration"] as const)(
  "command admission releases the composer without execution after %s",
  async (failure) => {
    const { engine, promptSubmit, server } = started()
    const originalRun = engine.command.run
    const originalFill = engine.prompt.fill
    const saved = { text: "Original unsent draft", cursor: 4 }
    const newer = { text: "Newer terminal input", cursor: 6 }
    let executed = false
    draft = saved
    stoppedCommand = true
    engine.command.run = async (args) => {
      if (stoppedCommand) return await originalRun(args)
      executed = true
      return {}
    }
    engine.prompt.fill = async (box) => {
      if (failure === "refused restoration" && box === saved) {
        return { ...draft, isFilled: false }
      }
      return await originalFill(box)
    }
    try {
      const delivery = await commandDelivery(async (marker) => {
        stoppedCommand = false
        await promptSubmit(engine, { text: marker, origin: { kind: "composer" } }, async () => {
          throw new Error("a command marker must not reach the model")
        })
        if (failure === "newer input") draft = newer
      })
      await waitUntil("the refused admission's delivery error", () => delivery.posts.length === 1)
      expect(delivery.posts[0]?.body?.startsWith("/cost was not run: ")).toBe(true)
      expect(delivery.calls.some(({ call }) => call === "composer.run")).toBe(false)
      expect(executed).toBe(false)
      expect((await server.request("session.state", undefined)).idle).toBe(true)
      if (failure === "newer input") expect(draft).toEqual(newer)
      else expect(draft.text.includes(RECOVERY_MARKER_PREFIX)).toBe(false)
    } finally {
      stoppedCommand = false
      engine.command.run = originalRun
      engine.prompt.fill = originalFill
    }
  },
)

// Measured on 2.1.311 with a mod beside this one: an SDK client's prompt whose whole text is a
// `!` command's output reaches `session.append` by the `command` door, `unclassified`, as Claude
// Code's own output row of the same words does, and only the prompt runs `prompt.submit` first,
// under `{"kind":"sdk"}`. The mod stamps the row of the prompt being submitted, so the live view
// keeps it the prompt it is.
test("a prompt an SDK client submits is stamped on its row, and a `!` command's output of the same words is not", async () => {
  const { appended, engine, promptSubmit } = started()
  const words = "<bash-stdout>PROBE-BASH-OUT</bash-stdout><bash-stderr></bash-stderr>"
  const row = (uuid: string): Parameters<SessionAppendHook>[1] => ({
    door: "command",
    message: { content: [{ text: words, type: "text" }], role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid,
  })
  const stored: Parameters<SessionAppendHook>[2] = async (e) => ({
    message: e.message,
    uuid: e.uuid,
  })
  await promptSubmit(engine, { origin: { kind: "sdk" }, text: words }, async (e) => {
    await appended(engine, row("sdk-prompt"), stored)
    return { text: e.text }
  })
  await appended(engine, row("bash-output"), stored)

  expect((await rowReported("sdk-prompt")).submitted).toBe(true)
  expect((await rowReported("bash-output")).submitted).toBeUndefined()
})

// A person's Send this session takes as a card: the Send was accepted, its relay closed before
// Claude Code took it, and the moved reply left the frame for Envoy to send again
// (`./envoy-channel-server.test.ts`), so the attempt is spent and the copy keeps its card
// (`acceptUserTurn`). The card's delivery names the message, and the mod stamps that id on the
// row the card becomes, the prompt of an idle session's new turn or a row of the turn running.
// The live view draws that row as the person's own, in the words they sent, tagged with that
// message, which is what the Agents page places its stored copy by. The card is still what the
// model reads. A person's issue message, whose card carries the same words and whose delivery
// names no message, stays the card it is.
test("a person's Send the session takes as a card is drawn as their tagged row, idle and in a turn", async () => {
  const { engine, server, turnStart, turnComplete } = started()
  const idle = {
    body: "Ship the release.\n\n  Keep **this** line, and [that] one.",
    eventId: "evt-card-take-idle",
    messageId: "55555555-5555-4555-8555-555555555555",
  }
  const running = {
    body: "Hold the deploy.\nThen tell me why.",
    eventId: "evt-card-take-turn",
    messageId: "66666666-6666-4666-8666-666666666666",
  }
  const file = join(commandStateRoot, `${randomUUID()}.json`)
  const state = userTurnState(file, {
    commands: [],
    handled: [handledAttemptKey(idle.messageId, 1), handledAttemptKey(running.messageId, 1)],
    rows: [],
  })
  const claude = modSession({ link: server, warn: () => undefined })
  const warned: string[] = []
  const router = createUserTurnRouter({
    dispatch: async () => undefined,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session: claude,
    sessionId: () => SESSION_ID,
    state,
    taken: async () => undefined,
    warn: (text) => void warned.push(text),
  })
  // The router records each row it recognises without waiting for the write (`record`,
  // `../src/user-turn-router.ts`). The test waits for those writes as a stop does (`idle`), pass
  // or fail, so none is still running when `temporaryDirectory`'s afterAll removes
  // `commandStateRoot`: a later write's `mkdir -p` (`writeAtomicStateFile`) would make the
  // directory again.
  onTestFinished(() => router.idle())
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION_ID, "/tmp"),
    notifier: terminalNotifier(claude),
    reply: async () => undefined,
    routing: () => ({ router, state }),
    stderr: () => undefined,
  })
  const open = { isOpen: () => true, started: () => undefined, replyOnClose: () => undefined }
  const publisher = new AgentStreamPublisher({ now: Date.now, publish: () => undefined })
  publisher.noteViewer()
  const stream = createClaudeAgentStream({
    appendedRow: (row) => claude.appendedRow(row),
    isPane: false,
    now: Date.now,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
    tagFor: (row) => state.messageOf(row),
  })
  // The server hands each of the mod's events to the session and the router before the live
  // view records it (`../src/envoy-channel-server.ts`, `startAgentStream`'s `observe`).
  const draw = (event: ModEvent): void => {
    claude.observe(event)
    router.observe(event)
    stream.record(agentStreamFramesSubject(SESSION_ID), event)
  }
  const topic = legacyAgentSubject(SESSION_ID)

  // Nothing is running, so the first card is the prompt of a new turn.
  expect((await server.request("session.state", undefined)).idle).toBe(true)
  const sent = submits.length
  const idleRow = `prompt-row-${promptRows + 1}`
  const idleFrame = personSendFrame({ ...idle, session: SESSION_ID })
  expect(await delivery.enqueue({ subject: topic, raw: idleFrame }, open)).toBe(true)
  draw(await rowReported(idleRow))
  // The idle session took the card itself as its prompt, not the person's words as theirs.
  expect(submits[sent]).toEqual({
    asUser: false,
    text: renderInbound(idleFrame, SESSION_ID, topic).content,
  })

  const turnRow = appendedRow(appends.length + 1)
  const issueRow = appendedRow(appends.length + 2)
  await turnStart(engine, { text: "go", turnId: "turn-card-take" }, async (e) => ({
    turnId: e.turnId,
  }))
  const turnFrame = personSendFrame({ ...running, session: SESSION_ID })
  expect(await delivery.enqueue({ subject: topic, raw: turnFrame }, open)).toBe(true)
  const issueFrame = issueMessageFrame({
    body: running.body,
    eventId: "evt-card-take-issue",
    messageId: "77777777-7777-4777-8777-777777777777",
  })
  expect(await delivery.enqueue({ subject: ISSUE_MESSAGE_TOPIC, raw: issueFrame }, open)).toBe(true)
  await runStep({ turnId: "turn-card-take", index: 0, model: MODEL_WITH_EFFORT, messageCount: 4 })
  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-card-take" },
    async (e) => ({ text: e.answer }),
  )
  draw(await rowReported(turnRow))
  draw(await rowReported(issueRow))
  const issueCard = renderInbound(issueFrame, SESSION_ID, ISSUE_MESSAGE_TOPIC).content
  // The running turn's rows are the cards as they were rendered.
  expect(appends.slice(-2)).toEqual([
    { text: renderInbound(turnFrame, SESSION_ID, topic).content, uuid: turnRow },
    { text: issueCard, uuid: issueRow },
  ])

  const shown = publisher
    .replay(SESSION_ID)
    .frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
  expect(shown.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    [
      `u:${idleRow}`,
      idle.messageId,
      [
        { text: "Envoy message from alice:", type: "text" },
        { text: idle.body, type: "text" },
      ],
    ],
    [
      `u:${turnRow}`,
      running.messageId,
      [
        { text: "Envoy message from alice:", type: "text" },
        { text: running.body, type: "text" },
      ],
    ],
    [
      `e:${issueRow}`,
      undefined,
      [
        { text: "Envoy message from dispatch:", type: "text" },
        { text: issueCard, type: "text" },
      ],
    ],
  ])
  expect(warned).toEqual(
    [idle, running].map(
      ({ messageId }) =>
        `a frame names the Dispatch attempt 1 of message ${messageId}, which this session has already delivered; it arrives as a card`,
    ),
  )
})

/** The chunks of a model's answer of 9 MiB of text, as `bound-8mib-plain` has the stand-in send
 *  one: its token first, so the part of it the live view shows holds the token. */
function nineMiB(token: string): string[] {
  const mebibyte = "x".repeat(1024 * 1024)
  return [`${token} `, ...Array.from({ length: 9 }, () => mebibyte)]
}

/** The messages the live view publishes of `event`, made by the session's own stream and
 *  publisher (`createClaudeAgentStream`, `AgentStreamPublisher`): the one reader of a step's
 *  text. */
function published(event: ModEvent): unknown[] {
  const publisher = new AgentStreamPublisher({ now: Date.now, publish: () => undefined })
  publisher.noteViewer()
  const stream = createClaudeAgentStream({
    isPane: false,
    now: Date.now,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  stream.record(agentStreamFramesSubject(SESSION_ID), event)
  return publisher
    .replay(SESSION_ID)
    .frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
}

/** A row of the model's answer holding `text`, through the mod's `session.append` hook. */
async function responseRow(uuid: string, text: string): Promise<void> {
  const { appended, engine } = started()
  await appended(
    engine,
    {
      door: "response",
      uuid,
      origin: { kind: "model", model: MODEL_WITH_EFFORT },
      message: { type: "assistant", role: "assistant", content: [{ type: "text", text }] },
    },
    async (e) => ({ message: e.message, uuid: e.uuid }),
  )
}

// A step's snapshot holds its whole text so far, and Claude Code refuses a post over its limit,
// so a whole last snapshot of a step longer than that would never reach the server, and the live
// view would never draw the step's end. The live view shows each part up to its own cut
// (`capAgentStreamText`), so a snapshot carries no more of a part than that.
test("a 9 MiB step's last snapshot reaches the server in a post under Claude Code's limit, and the live view publishes it as it would the whole step", async () => {
  const { engine, step } = started()
  const turnId = "turn-nine-mib"
  const chunks = nineMiB("STEP-NINE-MIB")
  const whole = chunks.join("")
  const first = postedChars.length
  const beneath = (e: TurnStepInput): HookStream<TurnStepChunk, TurnStepResult> => {
    const result: TurnStepResult = { turnId: e.turnId, index: e.index, stopReason: "end_turn" }
    const stream = (async function* (): AsyncGenerator<TurnStepChunk, TurnStepResult> {
      for (const text of chunks) yield { kind: "text", index: 0, text }
      return result
    })()
    return Object.assign(stream, { result: Promise.resolve(result) })
  }
  const passed: TurnStepChunk[] = []
  const input = { turnId, index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 }
  for await (const chunk of step(engine, input, beneath)) passed.push(chunk)
  expect(passed).toHaveLength(chunks.length)

  const last = await eventWithin(
    (event): event is Extract<ModEvent, { kind: "step" }> =>
      event.kind === "step" && event.turnId === turnId && event.done,
    10_000,
  )
  expect(Math.max(...postedChars.slice(first))).toBeLessThanOrEqual(CLAUDE_CODE_POST_LIMIT)
  if (last === undefined) throw new Error("the step's last snapshot never reached the server")
  expect(last.parts).toEqual([
    { type: "text", text: capAgentStreamText(whole, AGENT_STREAM_LIMITS.partChars) },
  ])
  expect(published(last)).toEqual(published({ ...last, parts: [{ type: "text", text: whole }] }))
})

// A row is read whole: the server tells a person's row by its words, and a pane's card by the
// digest of its text. So a row too long for one post crosses in pieces that each fit.
test("a 9 MiB row reaches the server whole, in posts under Claude Code's limit", async () => {
  const whole = nineMiB("ROW-NINE-MIB").join("")
  const first = postedChars.length
  await responseRow("row-nine-mib", whole)

  const row = await eventWithin(
    (event): event is Extract<ModEvent, { kind: "append" }> =>
      event.kind === "append" && event.uuid === "row-nine-mib",
    10_000,
  )
  expect(Math.max(...postedChars.slice(first))).toBeLessThanOrEqual(CLAUDE_CODE_POST_LIMIT)
  expect(row?.message.content).toEqual([{ type: "text", text: whole }])
})

// What a post whose fetch threw carried cannot reach the server, so the mod tells the server of
// the post, and the server says on its stderr that it failed, what was lost and Claude Code's
// error. The body fits the mod's limit, so the line names no limit but in Claude Code's error.
test("a post Claude Code refuses is logged on the server's stderr with its size, the limit and Claude Code's reason", async () => {
  const first = postedChars.length
  const warned = linkWarnings.length
  hostPostLimit = 3_000
  try {
    await responseRow("row-refused", "y".repeat(5_000))
    await until("Claude Code to refuse the row's post", () =>
      postedChars.slice(first).some((chars) => chars > 3_000),
    )
  } finally {
    hostPostLimit = CLAUDE_CODE_POST_LIMIT
  }
  const size = postedChars.slice(first).find((chars) => chars > 3_000)
  await until("the server's line of the refused post", () => linkWarnings.length > warned)
  const line = linkWarnings.slice(warned).join("\n")
  expect(line).toContain(`${size} characters`)
  expect(line).toContain("from this session's mod failed")
  expect(line).toContain("over the 3000-character limit")
  expect(line).not.toContain(`${CLAUDE_CODE_POST_LIMIT}`)
})

// A post that fits fails for another cause, such as a socket a plugin restart closed: the line
// says it failed, with Claude Code's error, and names no limit the post was never over.
test("a post that fits and fails is logged on the server's stderr with its size and Claude Code's error, and no limit", async () => {
  const warned = linkWarnings.length
  const closed = new Error(`${MOD_PLUGIN_NAME}: $.http.fetch: the socket closed`)
  failingPost = { marker: "row-socket-closed", error: closed }
  try {
    await responseRow("row-socket-closed", "a row whose post meets a closed socket")
    await until("the row's post to fail", () => failingPost === undefined)
  } finally {
    failingPost = undefined
  }
  await until("the server's line of the failed post", () => linkWarnings.length > warned)
  const line = linkWarnings.slice(warned).join("\n")
  expect(line).toMatch(
    /^a post of \d+ characters from this session's mod failed, so the \d+ events or answers it carried are lost: /,
  )
  expect(line).toEndWith(closed.message)
  expect(line).not.toContain("limit")
})

// An answer Claude Code refused to post would leave the server's request waiting out its bound
// with no word of why; the mod answers it with the reason, in a post that fits.
test("an answer too long for a post is answered with its size and the limit, in a post under Claude Code's limit", async () => {
  const { engine, server } = started()
  const list = engine.command.list
  const first = postedChars.length
  engine.command.list = async () => [
    { name: "long", description: "z".repeat(CLAUDE_CODE_POST_LIMIT), source: "plugin" },
  ]
  try {
    const answered = server.request("command.list", undefined, { timeoutMs: 10_000 })
    await expect(answered).rejects.toThrow(`characters, more than the ${CLAUDE_CODE_POST_LIMIT}`)
  } finally {
    engine.command.list = list
  }
  expect(Math.max(...postedChars.slice(first))).toBeLessThanOrEqual(CLAUDE_CODE_POST_LIMIT)
})

// The reason an answer cannot be posted can stand in for a write's answer, a row the session
// holds, so it may have written.
test("a message whose answer is too long for a post is answered with a failure that may have written", async () => {
  const { engine, turnStart, turnComplete } = started()
  const append = engine.session.append
  const turnId = "turn-answer-too-long"
  engine.session.append = async (args) => ({
    message: { ...args.message, isMeta: true, role: "user" } as const,
    uuid: "u".repeat(CLAUDE_CODE_POST_LIMIT),
  })
  await turnStart(engine, { text: "go", turnId }, async (e) => ({ turnId: e.turnId }))
  try {
    expect(await failure(message("a card whose row id is too long to answer"))).toEqual({
      message: expect.stringContaining(`more than the ${CLAUDE_CODE_POST_LIMIT} Claude Code posts`),
      wrote: "maybe",
    })
  } finally {
    engine.session.append = append
    await runStep({ turnId, index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })
    await turnComplete(
      engine,
      { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId },
      async (e) => ({ text: e.answer }),
    )
    // The row's append crosses in pieces, one post each. The mod posts in queue order, so its
    // turn's end reaching the server means every piece has, and the next row's posts are its own.
    await eventsThrough((event) => event.kind === "turn-complete" && event.turnId === turnId)
  }
})

// The mod holds at most 2048 events while it cannot post them, and drops the oldest past that, so
// the server never reads them; the next post says how many went, of which kinds, and the server
// says it on its stderr.
test("events the mod's queue drops past its 2048 are logged on the server's stderr by count and kind", async () => {
  const warned = linkWarnings.length
  const hold = { reached: Promise.withResolvers<void>(), release: Promise.withResolvers<void>() }
  heldEventsPost = hold
  try {
    await responseRow("row-before-the-hold", "held in flight")
    await hold.reached.promise
    for (let row = 0; row < 2_100; row += 1) await responseRow(`row-past-the-cap-${row}`, "queued")
  } finally {
    hold.release.resolve()
  }
  await until("the server's line of the dropped events", () => linkWarnings.length > warned)
  const line = linkWarnings.slice(warned).join("\n")
  expect(line).toContain("52 oldest events")
  expect(line).toContain("append 52")
  expect(line).toContain("2048")
})
