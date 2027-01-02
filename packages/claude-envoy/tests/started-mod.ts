import { onTestFinished, spyOn } from "bun:test"
import { rm } from "node:fs/promises"
import { join } from "node:path"
import { until } from "@legion/test-fixtures/wait"
import type {
  EngineInterface,
  HookStream,
  HttpInit,
  On,
  PromptBox,
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendHook,
  SessionAppendInput,
  SessionAppendResult,
  TurnStepChunk,
  TurnStepInput,
  TurnStepResult,
} from "claude-code"
import type { register } from "../hooks/mod"
import {
  MOD_ANSWER_MS,
  MOD_PLUGIN_NAME,
  MOD_POLL_ANSWER_MS,
  MOD_POLL_HOLD_MS,
  MOD_ROUTE_EVENTS,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModEvent,
} from "../hooks/mod-protocol"
import {
  MOD_APART_READ_MS,
  MOD_POLL_HOLD_VARIABLE,
  type ModLinkOptions,
  type ModLinkTimers,
  type StartedModLink,
  startModLink,
} from "../src/mod-link"
import { writeSessionHandoff } from "../src/session-identity"
import { modSocketScratch } from "./mod-socket-scratch"

export const STARTED_SESSION = "mod-switch"

const OWN_MOD = "../hooks/mod.ts?started-mod"
const MODEL = "claude-opus-5-5"
let mods = 0

type Hook = ($: EngineInterface, e: unknown, next: (e: unknown) => Promise<unknown>) => unknown
type StepHook = (
  $: EngineInterface,
  e: TurnStepInput,
  next: (e: TurnStepInput) => HookStream<TurnStepChunk, TurnStepResult>,
) => AsyncIterable<TurnStepChunk>

async function fetchOverSocket(url: string, init: HttpInit = {}, signal?: AbortSignal) {
  const response = await fetch(url, {
    unix: init.socketPath,
    method: init.method,
    headers: init.headers,
    body: init.body,
    ...(signal === undefined ? {} : { signal }),
  } as RequestInit)
  return { status: response.status, ok: response.ok, headers: {}, text: await response.text() }
}

async function* onePiece(): AsyncGenerator<TurnStepChunk, void> {
  yield { kind: "text", index: 0, text: "ready" }
}

const answering =
  (pieces: typeof onePiece) =>
  (e: TurnStepInput): HookStream<TurnStepChunk, TurnStepResult> => {
    const result: TurnStepResult = { turnId: e.turnId, index: e.index, stopReason: "end_turn" }
    const stream = (async function* (): AsyncGenerator<TurnStepChunk, TurnStepResult> {
      yield* pieces()
      return result
    })()
    return Object.assign(stream, { result: Promise.resolve(result) })
  }

interface Wait {
  readonly due: number
  readonly wake: () => void
}

export const isAnswerLimit = (ms: number): boolean =>
  ms === MOD_ANSWER_MS || ms === MOD_POLL_ANSWER_MS

const neverOver = (): Promise<void> => Promise.withResolvers<void>().promise

export function startClock(): EngineInterface["clock"] {
  let now = Date.now()
  const waits: Wait[] = []
  const time = spyOn(Date, "now").mockImplementation(() => now)
  onTestFinished(() => {
    time.mockRestore()
  })
  return {
    sleep(ms, { signal } = {}) {
      if (isAnswerLimit(ms)) return neverOver()
      const { promise, resolve, reject } = Promise.withResolvers<void>()
      const due = now + ms
      const wait: Wait = { due, wake: resolve }
      const later = waits.findIndex((each) => each.due > due)
      waits.splice(later === -1 ? waits.length : later, 0, wait)
      signal?.addEventListener("abort", () => {
        const at = waits.indexOf(wait)
        if (at === -1) return
        waits.splice(at, 1)
        reject(new Error("the wait was aborted"))
      })
      setImmediate(() => {
        const next = waits.shift()
        if (next === undefined) return
        now = Math.max(now, next.due)
        next.wake()
      })
      return promise
    },
  }
}

const HELD_WAIT_MS = 1_000
const FOLLOWING_TICK_MS = 10

interface HeldWait {
  due: number
  readonly wake: () => void
  readonly stop: (error: Error) => void
}

interface HeldLook {
  readonly look: () => void
  readonly every?: number
  due: number
}

interface HeldClockRig {
  readonly holdsLooks?: boolean
  readonly limitsAnswers?: boolean
  readonly monotonic?: () => number
  readonly ticks?: (tick: () => void) => () => void
}

const followingTicks = (tick: () => void): (() => void) => {
  const timer = setInterval(tick, FOLLOWING_TICK_MS)
  return () => clearInterval(timer)
}

export function heldClock({
  holdsLooks = false,
  limitsAnswers = false,
  monotonic = () => performance.now(),
  ticks = followingTicks,
}: HeldClockRig = {}) {
  let now = Date.now()
  let offset: number | undefined
  let waits: readonly HeldWait[] = []
  const limits = new Map<HeldWait, number>()
  const looks = new Map<unknown, HeldLook>()
  const current = (): number => (offset === undefined ? now : Math.floor(monotonic() + offset))
  const moves = (ms: number): void => {
    if (offset === undefined) now += ms
    else offset += ms
  }
  const time = spyOn(Date, "now").mockImplementation(current)
  onTestFinished(() => {
    time.mockRestore()
  })
  const timers: ModLinkTimers = {
    setInterval: (look, ms) => {
      if (!holdsLooks || ms !== MOD_POLL_HOLD_MS) return setInterval(look, ms)
      const timer = setInterval(() => undefined, ms)
      looks.set(timer, { look, every: ms, due: current() + ms })
      return timer
    },
    clearInterval: (timer) => {
      looks.delete(timer)
      clearInterval(timer)
    },
    setTimeout: (look, ms) => {
      if (!holdsLooks || ms !== MOD_APART_READ_MS) return setTimeout(look, ms)
      const timer = setTimeout(() => undefined, ms)
      looks.set(timer, { look, due: current() + ms })
      return timer
    },
    clearTimeout: (timer) => {
      looks.delete(timer)
      clearTimeout(timer)
    },
  }
  const clock: EngineInterface["clock"] = {
    sleep(ms, { signal } = {}) {
      const { promise, resolve, reject } = Promise.withResolvers<void>()
      const wait: HeldWait = {
        due: current() + ms,
        wake() {
          signal?.removeEventListener("abort", abort)
          resolve()
        },
        stop(error) {
          signal?.removeEventListener("abort", abort)
          reject(error)
        },
      }
      const abort = (): void => {
        waits = waits.filter((each) => each !== wait)
        limits.delete(wait)
        reject(new Error("the wait was aborted"))
      }
      if (signal?.aborted) {
        abort()
        return promise
      }
      signal?.addEventListener("abort", abort, { once: true })
      const holds = (): void => {
        waits = [...waits, wait]
      }
      if (!limitsAnswers && offset === undefined && isAnswerLimit(ms)) {
        limits.set(wait, monotonic() + ms)
      } else if (ms >= HELD_WAIT_MS || offset !== undefined) {
        holds()
      } else {
        setImmediate(() => {
          if (signal?.aborted) return
          if (offset !== undefined) return holds()
          now = Math.max(now, wait.due)
          wait.wake()
        })
      }
      return promise
    },
  }
  const passes = (ms: number): void => {
    moves(ms)
    const at = current()
    const over = waits.filter(({ due }) => due <= at)
    waits = waits.filter(({ due }) => due > at)
    for (const { wake } of over) wake()
    for (const [timer, each] of looks) {
      if (each.due > at) continue
      if (each.every === undefined) looks.delete(timer)
      else each.due = at + each.every
      each.look()
    }
  }
  return {
    clock,
    timers,
    waiting: (): number => waits.length,
    looksSoon: (): boolean => [...looks.values()].some(({ every }) => every === undefined),
    passes,
    follows(): void {
      if (offset !== undefined) return
      const real = monotonic()
      offset = now - Math.floor(real)
      for (const [wait, endsAt] of limits) {
        wait.due = now + Math.max(0, Math.ceil(endsAt) - Math.floor(real))
      }
      waits = [...waits, ...limits.keys()]
      limits.clear()
      onTestFinished(ticks(() => passes(0)))
    },
    breaks(ms: number): void {
      moves(ms)
      const broken = waits
      waits = []
      for (const { stop } of broken) stop(new Error("the turn was aborted"))
    },
  }
}

export const A_SECOND_MS = 1_000
export const A_MINUTE_MS = 60_000

export async function untilItComes(
  passes: (ms: number) => void,
  isThere: () => boolean,
): Promise<void> {
  let left = A_MINUTE_MS
  let looked = performance.now()
  await until("what the row waits for, while the mod's time passes", () => {
    const now = performance.now()
    passes(left > 0 ? A_SECOND_MS : now - looked)
    left -= A_SECOND_MS
    looked = now
    return isThere()
  })
}

export async function comesWithinAMinute(
  passes: (ms: number) => void,
  isThere: () => boolean,
): Promise<boolean> {
  let left = A_MINUTE_MS
  await until("a minute of the mod's time", () => {
    passes(A_SECOND_MS)
    left -= A_SECOND_MS
    return isThere() || left <= 0
  })
  return isThere()
}

export function losesOnePost(
  { http }: EngineInterface,
  route: string = MOD_ROUTE_EVENTS,
): () => boolean {
  const { fetch } = http
  let isLost = false
  http.fetch = async (url, init) => {
    if (isLost || !url.endsWith(route)) return await fetch(url, init)
    isLost = true
    throw new Error("the server does not answer")
  }
  return () => isLost
}

export function holdsAnswer({ http }: EngineInterface, route: string, { reaches = true } = {}) {
  const { fetch } = http
  const { promise, resolve } = Promise.withResolvers<void>()
  let isHeld = false
  http.fetch = async (url, init) => {
    if (isHeld || !url.endsWith(route)) return await fetch(url, init)
    isHeld = true
    const answered = reaches ? fetch(url, init) : undefined
    await promise
    return await (answered ?? fetch(url, init))
  }
  return { isHeld: () => isHeld, goesOn: () => resolve() }
}

export function holdsRequest(
  { http }: EngineInterface,
  route: string,
  socketPath: string,
  carries = "",
) {
  const { fetch } = http
  const { promise, resolve } = Promise.withResolvers<void>()
  let isHeld = false
  http.fetch = async (url, init = {}) => {
    const { body = "" } = init
    const isMeant = url.endsWith(route) && init.socketPath === socketPath && body.includes(carries)
    if (!isHeld && isMeant) {
      isHeld = true
      await promise
    }
    return await fetch(url, init)
  }
  return { isHeld: () => isHeld, goesOn: () => resolve() }
}

const OWN = { kind: "plugin", name: MOD_PLUGIN_NAME } as const

interface EnteringLine extends Pick<SessionAppendInput, "uuid"> {
  readonly text: string
  readonly door?: "prompt" | "delivery"
  readonly origin?: SessionAppendInput["origin"]
  readonly stores?: () => Promise<void>
}

interface ClaudeHooks {
  readonly enters: (line: EnteringLine) => Promise<string>
  readonly run: (pattern: string, e: unknown) => Promise<unknown>
}

interface ModRig extends Pick<ModLinkOptions, "attribute" | "timers" | "warn"> {
  readonly beside?: { readonly directory: string; readonly server: StartedModLink }
  readonly killed?: AbortSignal
  readonly holdMs?: number
  readonly readsHandoff?: boolean
  readonly sessionId?: () => string
  readonly version?: string
  readonly append?: (
    args: SessionAppendArgs,
    hooks: ReadonlyMap<string, unknown>,
  ) => Promise<SessionAppendResult>
  readonly submit?: (args: PromptSubmitArgs, claude: ClaudeHooks) => Promise<PromptSubmitResult>
  readonly messages?: EngineInterface["session"]["messages"]
  readonly observe?: (event: ModEvent) => void
  readonly clock?: EngineInterface["clock"]
}

export async function startMod({
  sessionId = () => STARTED_SESSION,
  version = MOD_TURN_PROMPT_CLAUDE_VERSION,
  append = () => Promise.reject(new Error("no call of this test")),
  submit = () => Promise.withResolvers<PromptSubmitResult>().promise,
  messages = () => Promise.reject(new Error("no call of this test")),
  observe = () => undefined,
  attribute,
  timers,
  warn,
  beside,
  killed,
  holdMs = MOD_POLL_HOLD_MS,
  readsHandoff = true,
  clock = startClock(),
}: ModRig = {}) {
  const directory = beside?.directory ?? (await modSocketScratch("mod-switch-"))
  const servers: StartedModLink[] = []
  onTestFinished(async () => {
    for (const each of servers) await each.close()
    await rm(directory, { recursive: true, force: true })
  })
  const events: ModEvent[] = []
  const handoffFile = join(directory, beside === undefined ? "session-id" : "session-id-beside")
  await writeSessionHandoff(handoffFile, STARTED_SESSION)
  const startServer = async (
    serves = sessionId(),
    file = readsHandoff ? handoffFile : undefined,
  ): Promise<StartedModLink> => {
    const started = await startModLink({
      sessionId: serves,
      env: { XDG_RUNTIME_DIR: directory, [MOD_POLL_HOLD_VARIABLE]: String(holdMs) },
      ...(file === undefined ? {} : { handoffFile: file }),
      ...(attribute === undefined ? {} : { attribute }),
      ...(timers === undefined ? {} : { timers }),
      ...(warn === undefined ? {} : { warn }),
    })
    servers.push(started)
    void (async () => {
      for await (const event of started.events) {
        events.push(event)
        observe(event)
      }
    })()
    return started
  }
  const server = beside?.server ?? (await startServer())
  const submits: PromptSubmitArgs[] = []
  const aborted: string[] = []
  let box: PromptBox = { text: "", cursor: 0 }
  const store = new Map<string, unknown>()
  const hooks = new Map<string, unknown>()
  let named = STARTED_SESSION
  const unused = (): Promise<never> => Promise.reject(new Error("no call of this test"))
  const engine: EngineInterface = {
    session: {
      id: async () => {
        named = sessionId()
        return named
      },
      version: async () => ({ version }),
      model: async () => MODEL,
      append: async (args) => await append(args, hooks),
      messages,
    },
    turn: { abort: async ({ turnId }) => void aborted.push(turnId) },
    prompt: {
      read: async () => box,
      fill: async (filled) => {
        box = filled
        return { ...filled, isFilled: true }
      },
      submit: (args) => {
        submits.push(args)
        return submit(args, { enters, run })
      },
    },
    command: { list: unused, run: unused },
    config: { list: unused, set: unused },
    model: { fork: unused },
    http: { fetch: (url, init) => fetchOverSocket(url, init, killed) },
    env: { get: async (name) => (name === "XDG_RUNTIME_DIR" ? directory : undefined) },
    clock,
    store: {
      get: async (key) => store.get(key),
      set: async (key, value) => void store.set(key, value),
      delete: async (key) => void store.delete(key),
      keys: async () => [...store.keys()],
    },
  }
  const collect: On = (pattern: string, ...rest: unknown[]) => {
    hooks.set(pattern, rest.at(-1))
    return { catch: () => undefined }
  }
  const loadsMod = async (): Promise<void> => {
    const mod: { readonly register: typeof register } = await import(`${OWN_MOD}-${++mods}`)
    mod.register(collect)
  }
  await loadsMod()
  let current = engine
  const runsOn = (its: EngineInterface): void => {
    current = its
  }
  const run = async (pattern: string, e: unknown) => {
    const event = pattern === "session.end" ? { sessionId: named, ...(e as object) } : e
    return await (hooks.get(pattern) as Hook)(current, event, async (passed) => passed)
  }
  const enters: ClaudeHooks["enters"] = async ({
    door = "prompt",
    origin = OWN,
    stores,
    text,
    uuid,
  }) => {
    let kept = text
    const row: SessionAppendInput = {
      door,
      uuid,
      origin,
      message: { type: "user", role: "user", content: [{ type: "text", text }] },
    }
    await (hooks.get("session.append") as SessionAppendHook)(current, row, async (passed) => {
      kept = passed.message.content.map((block) => String(block["text"])).join("\n")
      await stores?.()
      return passed
    })
    return kept
  }
  const request = async (turnId: string, pieces = onePiece): Promise<void> => {
    const step = { turnId, index: 0, model: MODEL, messageCount: 1 }
    const chunks = (hooks.get("turn.step") as StepHook)(current, step, answering(pieces))
    for await (const _ of chunks);
  }
  return {
    aborted,
    directory,
    engine,
    enters,
    events,
    handoffFile,
    hooks,
    loadsMod,
    request,
    run,
    runsOn,
    server,
    startServer,
    submits,
  }
}
