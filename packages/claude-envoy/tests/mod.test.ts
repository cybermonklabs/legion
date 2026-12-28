import { afterAll, beforeAll, expect, jest, onTestFinished, test } from "bun:test"
import { AsyncLocalStorage } from "node:async_hooks"
import { randomUUID } from "node:crypto"
import { rm } from "node:fs/promises"
import { request as httpRequest } from "node:http"
import { join } from "node:path"
import { agentStreamFramesSubject, legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn as loopTurn } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled, until as waitUntil } from "@legion/test-fixtures/wait"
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
  HOST_STOPPED,
  MOD_INSTANCE_HEADER,
  MOD_MIN_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  type ModAppendOrigin,
  type ModCallResults,
  type ModEvent,
  type ModEventsBody,
  type ModRequestsBody,
  type ModResultsBody,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  RECOVERY_MARKER_PREFIX,
  unreadRowPrompt,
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

const SESSION_ID = "mod-step"

const MODEL_WITH_EFFORT = "claude-opus-5-5"

const MODEL_WITHOUT_EFFORT = "claude-haiku-4-5"

const appendedRow = (at: number): string => `appended-row-${at}`

const MESSAGE = "33333333-3333-4333-8333-333333333333"
const appends: { readonly uuid: string; readonly text: string }[] = []
const submits: { readonly text: string; readonly asUser: boolean }[] = []
let dropNextPrompt: string | undefined
let holdNextPrompt: PromiseWithResolvers<void> | undefined
let draft: PromptBox = { text: "", cursor: 0 }
let stoppedCommand = false
let holdNextAppend: PromiseWithResolvers<void> | undefined
const store = new Map<string, string>()
const storedPrompts: string[] = []
let attributeRow = async (_row: ModRowAttribution): Promise<ModRowAttributionAnswer> => ({
  saved: false,
})

let session: Session | undefined
let scratch: string | undefined

interface HeldSleep {
  readonly due: number
  readonly ms: number
  readonly wake: () => void
}

const ASK_AGAIN_MS = 250

function createHeldHostClock() {
  let now = 0
  let released = false
  const held: HeldSleep[] = []
  return {
    sleep: (ms: number): Promise<void> => {
      if (released) return Promise.resolve()
      const { promise, resolve } = Promise.withResolvers<void>()
      const due = now + ms
      const later = held.findIndex((sleep) => sleep.due > due)
      const sleep: HeldSleep = { due, ms, wake: resolve }
      held.splice(later === -1 ? held.length : later, 0, sleep)
      if (ms <= ASK_AGAIN_MS) {
        setTimeout(() => {
          const at = held.indexOf(sleep)
          if (at !== -1) held.splice(at, 1)
          resolve()
        }, ms)
      }
      return promise
    },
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
    release: (): void => {
      released = true
      for (const sleep of held.splice(0)) sleep.wake()
    },
  }
}

const hostClock = createHeldHostClock()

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

const requested: { readonly method: string; readonly instance: string | undefined }[] = []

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
let heldCallResult:
  | {
      readonly call: "composer.finish" | "composer.run" | "command.run" | "session.withdraw-cancel"
      id?: string
      readonly reached: PromiseWithResolvers<void>
      readonly release: PromiseWithResolvers<void>
    }
  | undefined

async function fetchFromContext(url: string, init?: HttpInit): Promise<HttpResponse> {
  let boundary = transportBoundary
  const route = new URL(url).pathname
  let signal = nativeCancellation.getStore()
  let heldEvent = false
  const heldResult = heldCallResult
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
      append: async (args) => {
        const heldAppend = holdNextAppend
        holdNextAppend = undefined
        if (heldAppend !== undefined) await heldAppend.promise
        const uuid = appendedRow(appends.length + 1)
        appends.push({ text: rowText(args.message.content), uuid })
        return { message: { ...args.message, isMeta: true, role: "user" }, uuid }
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
        if (args.text.startsWith("/"))
          throw new Error("a text beginning with / would run a command (host check)")
        submits.push({ asUser: args.asUser === true, text: args.text })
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
      fetch: (url, init) => {
        requested.push({
          method: init?.method ?? "GET",
          instance: init?.headers?.[MOD_INSTANCE_HEADER],
        })
        return fetchFromContext(url, init)
      },
    },
    env: { get: async (name) => (name === "XDG_RUNTIME_DIR" ? directory : undefined) },
    clock: { sleep: hostClock.sleep },
    store: {
      get: async (key) => {
        const held = store.get(key)
        return held === undefined ? undefined : JSON.parse(held)
      },
      set: async (key, value) => {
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
    async (e) => {
      storedPrompts.push(e.uuid)
      return { message: e.message, uuid: e.uuid }
    },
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
    const next = await settled("a whole step event from the mod", server.events.next())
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
    const next = await settled(`the mod's append event of row ${uuid}`, server.events.next())
    if (next.done === true) throw new Error("the link ended before the row arrived")
    if (next.value.kind === "append" && next.value.uuid === uuid) return next.value
  }
}

async function eventsThrough(holds: (event: ModEvent) => boolean): Promise<ModEvent[]> {
  const { server } = started()
  const seen: ModEvent[] = []
  for (;;) {
    const next = await settled(
      "the mod's next event, on the way to the one awaited",
      server.events.next(),
    )
    if (next.done === true) throw new Error("the link ended before the event arrived")
    seen.push(next.value)
    if (holds(next.value)) return seen
  }
}

async function until(what: string, holds: () => boolean): Promise<void> {
  for (let attempt = 0; attempt < 400; attempt += 1) {
    if (holds()) return
    await Bun.sleep(5)
  }
  throw new Error(`timed out waiting for ${what}`)
}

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
  attributionToken?: string,
): Promise<ModCallResults["session.message"]> {
  const { server } = started()
  return server.request("session.message", {
    content: [{ text, type: "text" }],
    message: kind === "card" ? { kind, text } : { kind, messageId: MESSAGE, text },
    ...(eventId === undefined ? {} : { eventId }),
    ...(attributionToken === undefined ? {} : { attributionToken }),
  })
}

function status(text: string): Promise<ModCallResults["session.message"]> {
  const { server } = started()
  return server.request("session.message", {
    content: [{ text, type: "text" }],
    message: { kind: "status", text },
  })
}

/** Sends a card after what came before it, and checks that its prompt is the first one since `sent`. */
async function nextPromptIsCard(sent: number, text: string, turnId: string): Promise<void> {
  expect(await message(text)).toEqual({ as: "prompt" })
  await turn(turnId, 1)
  expect(submits.slice(sent)).toEqual([{ asUser: false, text }])
}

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
    env: { XDG_RUNTIME_DIR: directory },
    attribute: (row) => attributeRow(row),
  })
  const hooks = new Map<string, unknown>()
  const collect: On = (pattern: string, ...rest: unknown[]) => {
    hooks.set(pattern, rest[rest.length - 1])
    return { catch: () => undefined }
  }
  register(collect)
  const engine = engineOn(directory)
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
  await waitUntil("the mod's first poll of the link", () => server.connected())
}, 150_000)

afterAll(async () => {
  hostClock.release()
  await session?.server.close()
  session = undefined
  if (scratch !== undefined) await rm(scratch, { recursive: true, force: true })
}, 150_000)

test("every post the mod makes names the one instance this process's mod is", () => {
  const posts = requested.filter(({ method }) => method === "POST")
  expect(posts.length).toBeGreaterThan(0)
  const instances = new Set(posts.map(({ instance }) => instance))
  expect(instances.size).toBe(1)
  expect([...instances][0]).toMatch(/^[0-9a-z]+-[0-9a-z]+$/)
  const probes = requested.filter(({ method }) => method === "GET")
  expect(probes.length).toBeGreaterThan(0)
  expect(probes.every(({ instance }) => instance === undefined)).toBe(true)
})

test("a step of a model with no effort of its own runs and reports none, pick or no pick", async () => {
  const { server } = started()
  expect(await server.request("set-effort", { effort: "low" })).toEqual({ effort: "low" })

  const requested = await runStep({
    turnId: "turn-1",
    index: 0,
    model: MODEL_WITHOUT_EFFORT,
    messageCount: 2,
  })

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

test("a message handed to a running turn is a row, reported as the row this plugin wrote", async () => {
  const card = "Dispatch message from alice: the migration is approved."
  const { engine, turnStart, turnComplete } = started()
  await turnStart(engine, { text: "go", turnId: "turn-row" }, async (e) => ({ turnId: e.turnId }))
  await runStep({ turnId: "turn-row", index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })

  const written = await message(card)
  expect(written).toEqual({ as: "row", uuid: appendedRow(1) })

  const row = await rowReported(appendedRow(1))
  expect(row.at).toEqual(expect.any(Number))
  expect(row.door).toBe("note")
  expect(row.origin).toEqual({ kind: "plugin", name: "claude-envoy" })
  expect(row.wrote).toBe("message")
  expect(row.message).toEqual({
    content: [{ text: card, type: "text" }],
    isMeta: true,
    role: "user",
    type: "user",
  })

  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-row" },
    async (e) => ({ text: e.answer }),
  )
  expect(submits).toHaveLength(1)
  expect(submits[0]?.asUser).toBe(false)
  expect(promptLike(submits[0]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: card }])),
  )
  expect((await rowReported("prompt-row-1")).wrote).toBe("pointer")
  await turn("turn-after-pointer", 1)
})

// If this test fails because it is brittle, delete it.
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
  expect(submits).toHaveLength(2)
  await turn("turn-after-once", 1)
})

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
  expect(await prompting).toEqual({ as: "prompt", deny: "a UserPromptSubmit hook blocked it" })

  expect(submits).toHaveLength(sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: behind }])),
  )
  await turn("turn-after-dropped", 1)
})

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
  expect(await prompting).toEqual({ as: "prompt", deny: "a UserPromptSubmit hook blocked it" })
  heldRow.resolve()
  expect((await storing).as).toBe("row")

  expect(submits).toHaveLength(sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: behind }])),
  )
  await turn("turn-after-strand", 1)
})

test("an idle session takes the message as its prompt, answered as a prompt and no row", async () => {
  const sent = submits.length
  const stored = appends.length
  const card = "a teammate's message, to an idle session"

  expect(await message(card)).toEqual({ as: "prompt" })
  expect(appends.length).toBe(stored)
  const row = await rowReported(`prompt-row-${promptRows}`)
  expect(row.wrote).toBe("message")
  expect(row.at).toEqual(expect.any(Number))
  expect(submits[sent]).toEqual({ asUser: false, text: card })
  await turn("turn-after-card", 1)

  expect((await message("ship it", undefined, "person")).as).toBe("prompt")
  expect(submits[sent + 1]).toEqual({ asUser: true, text: "ship it" })
  await turn("turn-after-person", 1)
})

test("a status line to an idle session is a row, and no prompt goes out for it", async () => {
  const sent = submits.length
  const stored = appends.length
  const line = "envoy:\n  notice: Envoy inbound unavailable\n  error: The operation timed out."

  expect(await status(line)).toEqual({ as: "row", uuid: appendedRow(stored + 1) })
  expect(appends[stored]).toEqual({ text: line, uuid: appendedRow(stored + 1) })
  expect((await rowReported(appendedRow(stored + 1))).wrote).toBe("message")
  await nextPromptIsCard(sent, "the first card after an idle status line", "turn-after-status")
})
test("a status line stored after a turn's last request is quoted by no prompt", async () => {
  const sent = submits.length
  await turn("turn-status-unread", 2, async () => {
    expect((await status("envoy:\n  notice: Envoy inbound restored")).as).toBe("row")
  })
  await nextPromptIsCard(sent, "the first card after an unread status line", "turn-after-unread")
})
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

  expect((await message(card)).as).toBe("row")

  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-main" },
    async (e) => ({ text: e.answer }),
  )
  expect(submits).toHaveLength(sent + 1)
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
  expect(submits).toHaveLength(sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "card", text: card }])),
  )

  const stream = await eventsThrough(
    (event) => event.kind === "turn-complete" && event.turnId === "turn-pick",
  )
  expect(stream.filter((event) => "turnId" in event && event.turnId === "turn-pick-sub")).toEqual(
    [],
  )
  await turn("turn-after-pick", 1)
})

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
  expect(submits).toHaveLength(sent + 1)
  expect(promptLike(submits[sent]?.text)).toBe(
    promptLike(unreadRowPrompt([{ kind: "person", messageId: MESSAGE, text: words }])),
  )
  await turn("turn-after-resend", 1)
})

test("a prompt the session took is recorded, so the resend of its event writes nothing", async () => {
  const words = "the staging box is yours for the afternoon"
  const sent = submits.length
  const stored = appends.length

  expect(await message(words, "evt-taken", "person")).toEqual({ as: "prompt" })
  expect(submits[sent]).toEqual({ asUser: true, text: words })

  expect(await message(words, "evt-taken")).toEqual({ as: "prompt" })
  expect(submits.length).toBe(sent + 1)
  expect(appends.length).toBe(stored)
  await turn("turn-after-taken", 1)
})

test("a pointer prompt the engine holds past the row window still has its row stamped pointer", async () => {
  useRowGuard(20_000)
  const card = "the deploy window moved to Thursday"
  const sent = submits.length
  const { engine, turnStart, turnComplete } = started()
  await turnStart(engine, { text: "go", turnId: "turn-slow" }, async (e) => ({ turnId: e.turnId }))
  await runStep({ turnId: "turn-slow", index: 0, model: MODEL_WITH_EFFORT, messageCount: 2 })
  expect((await message(card)).as).toBe("row")

  const held = Promise.withResolvers<void>()
  holdNextPrompt = held
  await turnComplete(
    engine,
    { answer: "done", durationMs: 1, isAborted: false, reason: "answer", turnId: "turn-slow" },
    async (e) => ({ text: e.answer }),
  )
  expect(holdNextPrompt).toBeUndefined()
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
  expect(dropNextPrompt).toBeUndefined()
  expect(submits.length).toBe(sent)
  expect((await server.request("session.state", undefined)).unread).toEqual([])
  await turn("person-resumed", 0)
  expect(submits).toHaveLength(sent + 1)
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
        const pendingState = server.request("session.state", undefined)
        await settled("the requests poll reaching the held response", boundary.poll.promise)
        await appendResponse(boundary.eventUuid)
        await settled("the append event reaching the held event request", boundary.event.promise)
        cancellation.abort(new Error("user-cancel"))
        if (boundary.eventFailure !== undefined) failure.abort(new Error("event socket closed"))
        boundary.releaseEvent.resolve()
        expect(await boundary.eventSettled.promise).toBe(cause === "turn-context cancellation")
        const uuid = `${turnId}-after-cancel`
        await appendResponse(uuid)
        const stored = appends.length
        await turnComplete(
          engine,
          { answer: "", durationMs: 1, isAborted: true, reason: "aborted", turnId },
          async (e) => ({ text: e.answer }),
        )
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
  150_000,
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
    expect(submits).toHaveLength(sent + 1)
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
    const stop = { token: turnId, withdrawn: [MESSAGE] }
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
    expect(await message(text, undefined, "person")).toMatchObject({ deny: HOST_STOPPED })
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
  },
  150_000,
)

function heldAttribution(): {
  readonly asked: Promise<ModRowAttribution>
  readonly answer: (answer: ModRowAttributionAnswer) => void
} {
  const asked = Promise.withResolvers<ModRowAttribution>()
  const answered = Promise.withResolvers<ModRowAttributionAnswer>()
  attributeRow = (row) => {
    asked.resolve(row)
    return answered.promise
  }
  return { asked: asked.promise, answer: answered.resolve }
}

test("an idle person's prompt row waits until its UUID is saved", async () => {
  const { asked, answer } = heldAttribution()
  const sending = message("words for an idle session", undefined, "person", "idle-token")
  const row = await asked
  if (row.phase !== "before-next") throw new Error(`the mod asked in the phase ${row.phase}`)
  expect(row).toMatchObject({ token: "idle-token", door: "prompt" })
  expect(storedPrompts).not.toContain(row.uuid)
  answer({ saved: true })
  expect(await sending).toEqual({ as: "prompt" })
  expect(storedPrompts).toContain(row.uuid)
  await turn("turn-after-attributed-prompt", 1)
})

test("an event whose prompt row was refused is written when it comes again", async () => {
  attributeRow = async () => ({ saved: false })
  const words = "words a stopped server never saved"
  const sent = submits.length
  const stored = storedPrompts.length
  await message(words, "evt-refused", "person", "unknown-token")
  expect(storedPrompts.length).toBe(stored)
  await turn("turn-after-refused-prompt", 1)
  expect(await message(words, "evt-refused")).toEqual({ as: "prompt" })
  expect(submits.length).toBe(sent + 2)
  expect(storedPrompts.length).toBe(stored + 1)
  await turn("turn-after-repeated-prompt", 1)
})

test("a person's note in a running turn waits for its save, is answered once its UUID is saved, and an unsaved one never enters", async () => {
  const sent = submits.length
  const stored = appends.length
  await turn("turn-attributed-note", 1, async () => {
    attributeRow = async () => ({ saved: false })
    expect(await message("words not saved", undefined, "person", "unsaved-token")).toEqual({
      as: "row",
      deny: "the record of this Dispatch message could not be saved",
    })
    expect(appends.length).toBe(stored)

    const before = heldAttribution()
    const sending = message("words for a running turn", undefined, "person", "note-token")
    const uuid = appendedRow(stored + 1)
    expect(await before.asked).toEqual({
      token: "note-token",
      door: "note",
      phase: "before-write",
    })
    expect(appends.length).toBe(stored)
    const after = heldAttribution()
    before.answer({ saved: true })
    expect(await after.asked).toEqual({
      token: "note-token",
      door: "note",
      phase: "after-write",
      uuid,
    })
    expect(appends.at(-1)).toEqual({ text: "words for a running turn", uuid })
    let answered = false
    void sending.then(() => {
      answered = true
    })
    await loopTurn()
    expect(answered).toBe(false)
    after.answer({ saved: true })
    expect(await sending).toEqual({ as: "row", uuid })
    expect(appends.length).toBe(stored + 1)
  })
  await until("the prompt at the unread row", () => submits.length === sent + 1)
  await turn("turn-after-attributed-note", 1)
})

test("a save that the link fails to answer is asked for again, and the note is written once", async () => {
  const sent = submits.length
  const stored = appends.length
  await turn("turn-unanswered-save", 1, async () => {
    const asked: ModRowAttribution[] = []
    attributeRow = async (row) => {
      asked.push(row)
      if (asked.filter(({ phase }) => phase === row.phase).length === 1) {
        throw new Error("the link failed")
      }
      return { saved: true }
    }
    const sending = message("words saved late", undefined, "person", "late-token")
    for (const phase of ["before-write", "after-write"]) {
      await until(`the first ask ${phase}`, () => asked.at(-1)?.phase === phase)
    }
    expect(await sending).toEqual({ as: "row", uuid: appendedRow(stored + 1) })
    expect(asked.map(({ phase }) => phase)).toEqual([
      "before-write",
      "before-write",
      "after-write",
      "after-write",
    ])
    expect(appends.length).toBe(stored + 1)
  })
  await until("the prompt at the unread row", () => submits.length === sent + 1)
  await turn("turn-after-unanswered-save", 1)
})

test("a Stop takes back a note that still waits for its save, and does not wait for the store", async () => {
  const { engine, turnStart, turnComplete } = started()
  const stored = appends.length
  const turnId = "withdraw-unwritten"
  await turnStart(engine, { text: "go", turnId }, async (e) => ({ turnId: e.turnId }))
  const { asked, answer } = heldAttribution()
  const sending = message("words that wait", undefined, "person", "waiting-token")
  await asked
  expect(await armWithdrawal(turnId)).toEqual({ armed: true })
  await turnComplete(
    engine,
    { answer: "", durationMs: 1, isAborted: true, reason: "aborted", turnId },
    async (e) => ({ text: e.answer }),
  )
  expect(await sending).toEqual({ as: "row", deny: expect.any(String), withdrawn: true })
  expect(
    (await eventsThrough((e) => e.kind === "turn-complete" && e.turnId === turnId)).at(-1),
  ).toMatchObject({ stop: { token: turnId, withdrawn: [MESSAGE] } })
  answer({ saved: true })
  await turn("turn-after-unwritten", 0, async () => {
    attributeRow = async () => ({ saved: true })
    expect((await message("the next words", undefined, "person", "next-token")).as).toBe("row")
  })
  expect(appends.slice(stored).map(({ text }) => text)).toEqual(["the next words"])
  await turn("turn-reads-next-words", 1)
})

test("a guarded composer row waits until its UUID is saved", async () => {
  const { appended, engine, promptSubmit, server } = started()
  const token = "attributed-composer"
  const text = "words through the composer"
  const marker = `${RECOVERY_MARKER_PREFIX}${randomUUID()}`
  draft = { text: "Unsent draft", cursor: 5 }
  expect(
    await server.request("composer.prepare", {
      token,
      deadline: Date.now() + 3_000,
      recovery: {
        kind: "prompt",
        marker,
        text,
        messageId: MESSAGE,
        attributionToken: "composer-token",
      },
    }),
  ).toEqual({})
  expect(await server.request("composer.ready", { token })).toEqual({ ready: true })
  const finishing = server.request("composer.finish", { token, sent: true })
  draft = { text: "", cursor: 0 }
  await promptSubmit(engine, { text: marker, origin: { kind: "composer" } }, async (e) => ({
    text: e.text,
  }))

  const { asked, answer } = heldAttribution()
  const uuid = "attributed-composer-row"
  const written: string[] = []
  const appending = appended(
    engine,
    {
      door: "prompt",
      origin: { kind: "composer" },
      uuid,
      message: { type: "user", content: [{ type: "text", text }] },
    },
    async (e) => {
      written.push(e.uuid)
      return { message: e.message, uuid: e.uuid }
    },
  )
  expect(await asked).toMatchObject({
    token: "composer-token",
    uuid,
    door: "prompt",
    phase: "before-next",
  })
  expect(written).toEqual([])
  answer({ saved: true })
  await appending
  expect(written).toEqual([uuid])
  expect(await finishing).toEqual({ kind: "prompt", uuid })
  expect((await rowReported(uuid)).dispatchMessageId).toBe(MESSAGE)
  await turn("turn-after-attributed-composer", 1)
})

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
  150_000,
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
    await settled("the recovered command entering engine.command.run", entered.promise)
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
      if (failure === "lost admission reply") {
        await settled("the lost admission's reply at the held boundary", held.reached.promise)
      }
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
  150_000,
)

// If this test fails because it is brittle, delete it.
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
      await settled("the command entering native execution", entered.promise)
      const prepared = delivery.calls.find(
        ({ call }) => call === (kind === "recovered" ? "composer.prepare" : "command.run"),
      )?.args
      if (typeof prepared !== "object" || prepared === null || !("token" in prepared)) {
        throw new Error("the command has no token")
      }
      nativeOutput.resolve({})
      await settled("the completed command's result at the held boundary", held.reached.promise)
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
  150_000,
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
  150_000,
)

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
  const draw = (event: ModEvent): void => {
    claude.observe(event)
    router.observe(event)
    stream.record(agentStreamFramesSubject(SESSION_ID), event)
  }
  const topic = legacyAgentSubject(SESSION_ID)

  expect((await server.request("session.state", undefined)).idle).toBe(true)
  const sent = submits.length
  const idleRow = `prompt-row-${promptRows + 1}`
  const idleFrame = personSendFrame({ ...idle, session: SESSION_ID })
  expect(await delivery.enqueue({ subject: topic, raw: idleFrame }, open)).toBe(true)
  draw(await rowReported(idleRow))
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

test("the row by which a prompt of this plugin enters a turn names its Dispatch message, and a line with the same words from elsewhere does not", async () => {
  const { appended, engine, turnComplete, turnStart } = started()
  const turnId = "turn-of-an-entered-row"
  const held = Promise.withResolvers<void>()
  holdNextPrompt = held
  const words = "Not that file, as I said."
  const written = message(words, undefined, "person")
  await until("the submit to be in flight", () => holdNextPrompt === undefined)
  const row = async (uuid: string, origin: ModAppendOrigin) => {
    await appended(
      engine,
      {
        door: "delivery",
        origin,
        uuid,
        message: {
          type: "user",
          content: [{ type: "text", text: `The user sent a new message:\n${words}` }],
        },
      },
      async (e) => ({ message: e.message, uuid: e.uuid }),
    )
    return await rowReported(uuid)
  }
  try {
    expect((await row("typed-row", { kind: "composer" })).dispatchMessageId).toBeUndefined()
    expect(
      await row("entered-row", { kind: "plugin", name: MOD_PLUGIN_NAME, asUser: true }),
    ).toMatchObject({ dispatchMessageId: MESSAGE, wrote: "message" })
  } finally {
    held.resolve()
    await written
    await turnStart(engine, { text: words, turnId }, async (e) => ({ turnId: e.turnId }))
    await turnComplete(
      engine,
      { answer: "", durationMs: 1, isAborted: false, reason: "answer", turnId },
      async (e) => ({ text: e.answer }),
    )
  }
})
