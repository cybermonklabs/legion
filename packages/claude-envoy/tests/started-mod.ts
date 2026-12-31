import { onTestFinished, spyOn } from "bun:test"
import { rm } from "node:fs/promises"
import type {
  EngineInterface,
  HookStream,
  HttpInit,
  On,
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendResult,
  TurnStepChunk,
  TurnStepInput,
  TurnStepResult,
} from "claude-code"
import type { register } from "../hooks/mod"
import { MOD_TURN_PROMPT_CLAUDE_VERSION, type ModEvent } from "../hooks/mod-protocol"
import { type ModLinkOptions, startModLink } from "../src/mod-link"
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

async function fetchOverSocket(url: string, init: HttpInit = {}) {
  const response = await fetch(url, {
    unix: init.socketPath,
    method: init.method,
    headers: init.headers,
    body: init.body,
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

export function startClock(): EngineInterface["clock"] {
  let now = Date.now()
  const waits: Wait[] = []
  const time = spyOn(Date, "now").mockImplementation(() => now)
  onTestFinished(() => {
    time.mockRestore()
  })
  return {
    sleep(ms) {
      const { promise, resolve } = Promise.withResolvers<void>()
      const due = now + ms
      const later = waits.findIndex((wait) => wait.due > due)
      waits.splice(later === -1 ? waits.length : later, 0, { due, wake: resolve })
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

interface ModRig extends Pick<ModLinkOptions, "attribute"> {
  readonly sessionId?: () => string
  readonly version?: string
  readonly append?: (
    args: SessionAppendArgs,
    hooks: ReadonlyMap<string, unknown>,
  ) => Promise<SessionAppendResult>
  readonly submit?: (args: PromptSubmitArgs) => Promise<PromptSubmitResult>
  readonly messages?: EngineInterface["session"]["messages"]
  readonly observe?: (event: ModEvent) => void
}

export async function startMod({
  sessionId = () => STARTED_SESSION,
  version = MOD_TURN_PROMPT_CLAUDE_VERSION,
  append = () => Promise.reject(new Error("no call of this test")),
  submit = () => Promise.withResolvers<PromptSubmitResult>().promise,
  messages = () => Promise.reject(new Error("no call of this test")),
  observe = () => undefined,
  attribute,
}: ModRig = {}) {
  const directory = await modSocketScratch("mod-switch-")
  const server = await startModLink({
    sessionId: STARTED_SESSION,
    env: { XDG_RUNTIME_DIR: directory },
    ...(attribute === undefined ? {} : { attribute }),
  })
  onTestFinished(async () => {
    await server.close()
    await rm(directory, { recursive: true, force: true })
  })
  const events: ModEvent[] = []
  void (async () => {
    for await (const event of server.events) {
      events.push(event)
      observe(event)
    }
  })()
  const submits: PromptSubmitArgs[] = []
  const aborted: string[] = []
  const store = new Map<string, unknown>()
  const hooks = new Map<string, unknown>()
  const unused = (): Promise<never> => Promise.reject(new Error("no call of this test"))
  const engine: EngineInterface = {
    session: {
      id: async () => sessionId(),
      version: async () => ({ version }),
      model: async () => MODEL,
      append: async (args) => await append(args, hooks),
      messages,
    },
    turn: { abort: async ({ turnId }) => void aborted.push(turnId) },
    prompt: {
      read: unused,
      fill: unused,
      submit: (args) => {
        submits.push(args)
        return submit(args)
      },
    },
    command: { list: unused, run: unused },
    config: { list: unused, set: unused },
    model: { fork: unused },
    http: { fetch: fetchOverSocket },
    env: { get: async (name) => (name === "XDG_RUNTIME_DIR" ? directory : undefined) },
    clock: startClock(),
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
  const mod: { readonly register: typeof register } = await import(`${OWN_MOD}-${++mods}`)
  mod.register(collect)
  const run = async (pattern: string, e: unknown) =>
    await (hooks.get(pattern) as Hook)(engine, e, async (passed) => passed)
  const request = async (turnId: string, pieces = onePiece): Promise<void> => {
    const step = { turnId, index: 0, model: MODEL, messageCount: 1 }
    const chunks = (hooks.get("turn.step") as StepHook)(engine, step, answering(pieces))
    for await (const _ of chunks);
  }
  return { aborted, directory, engine, events, hooks, request, run, server, submits }
}
