import { expect, onTestFinished, spyOn, test } from "bun:test"
import { stat } from "node:fs/promises"
import { tmpdir } from "node:os"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import type { EngineInterface } from "claude-code"
import { MOD_POLL_HOLD_MS, MOD_ROUTE_LEAVE } from "../hooks/mod-protocol"
import type { StartedModLink } from "../src/mod-link"
import { readSessionHandoff, writeSessionHandoff } from "../src/session-identity"
import { STARTED_SESSION, startMod } from "./started-mod"

const SESSIONS = { X: STARTED_SESSION, Y: "session-y", Z: "session-z" } as const

type SessionName = keyof typeof SESSIONS
type TerminalName = "A" | "B"

interface Act {
  readonly to?: SessionName
  readonly hearsLate?: "mod" | "server"
  readonly ends?: "server" | "terminal"
}

const ACTS = {
  "goes to X": { to: "X" },
  "goes to Y": { to: "Y" },
  "goes to Z": { to: "Z" },
  "goes to X and its mod hears of it late": { to: "X", hearsLate: "mod" },
  "goes to Y and its mod hears of it late": { to: "Y", hearsLate: "mod" },
  "goes to Z and its mod hears of it late": { to: "Z", hearsLate: "mod" },
  "goes to X and its server hears of it late": { to: "X", hearsLate: "server" },
  "goes to Y and its server hears of it late": { to: "Y", hearsLate: "server" },
  "goes to Z and its server hears of it late": { to: "Z", hearsLate: "server" },
  "gets a new server": { ends: "server" },
  "stands still for two looks": {},
  closes: { ends: "terminal" },
} as const satisfies Readonly<Record<string, Act>>

type ActName = keyof typeof ACTS
export type Step = `${TerminalName} ${ActName}`
export type Order = readonly Step[]

const inWords = (order: Order): string => order.join(", then ")

const TERMINALS: readonly TerminalName[] = ["A", "B"]
const STEPS = TERMINALS.flatMap((name) =>
  (Object.keys(ACTS) as ActName[]).map((act): Step => `${name} ${act}`),
)

const nameOf = (step: Step): TerminalName => (step.startsWith("A") ? "A" : "B")
const actOf = (step: Step): Act => ACTS[step.slice(2) as ActName]

function isPossible(before: Order, step: Step): boolean {
  const own = before.filter((each) => nameOf(each) === nameOf(step)).map(actOf)
  if (own.some(({ ends }) => ends === "terminal")) return false
  const { to } = actOf(step)
  if (to === undefined) return true
  const open = own.findLast((act) => act.to !== undefined)?.to ?? "X"
  return to !== open && (to !== "Z" || before.some((each) => actOf(each).to === "Y"))
}

export const nextSteps = (before: Order): readonly Order[] =>
  STEPS.filter((step) => isPossible(before, step)).map((step) => [...before, step])

const PARTS = 4

const STEP_MS = 500
const LATE_MS = 13_600
const STILL_MS = MOD_POLL_HOLD_MS * 5
const LIMIT_MS = 120_000
const PAUSES_MS = [2_000, 20_000] as const
const QUIET_TURNS = 10
const ROUNDS_MAX = 40

interface SocketInit extends RequestInit {
  readonly unix?: string
}

interface Wait {
  readonly due: number
  readonly every?: number
  readonly isPoll?: boolean
  readonly run: () => void
}

function steppedClock() {
  let now = Date.now()
  let acts = 0
  let running = 0
  const waits = new Map<unknown, Wait>()
  const asked: string[] = []
  const { clearInterval, clearTimeout, fetch, setInterval, setTimeout } = globalThis
  const waitsFor = (key: unknown, wait: Wait): void => {
    acts += 1
    waits.set(key, wait)
  }
  const mocks = [
    spyOn(Date, "now").mockImplementation(() => now),
    spyOn(globalThis, "setInterval").mockImplementation(((run: () => void, ms = 0) => {
      if (ms < STEP_MS) return setInterval(run, ms)
      const timer = setInterval(() => undefined, ms)
      waitsFor(timer, { due: now + ms, every: ms, run })
      return timer
    }) as unknown as typeof setInterval),
    spyOn(globalThis, "setTimeout").mockImplementation(((run: () => void, ms = 0) => {
      if (ms < STEP_MS) return setTimeout(run, ms)
      const timer = setTimeout(() => undefined, ms)
      waitsFor(timer, { due: now + ms, isPoll: ms <= MOD_POLL_HOLD_MS, run })
      return timer
    }) as unknown as typeof setTimeout),
    spyOn(globalThis, "clearInterval").mockImplementation((timer) => {
      waits.delete(timer)
      if (typeof timer !== "string") clearInterval(timer)
    }),
    spyOn(globalThis, "clearTimeout").mockImplementation((timer) => {
      waits.delete(timer)
      if (typeof timer !== "string") clearTimeout(timer)
    }),
    spyOn(globalThis, "fetch").mockImplementation((async (url: string, init: SocketInit) => {
      if (url.endsWith(MOD_ROUTE_LEAVE)) asked.push(init.unix ?? "")
      acts += 1
      running += 1
      try {
        return await fetch(url, init)
      } finally {
        acts += 1
        running -= 1
      }
    }) as unknown as typeof fetch),
  ]
  onTestFinished(() => {
    for (const mock of mocks) mock.mockRestore()
  })
  const sleep: EngineInterface["clock"]["sleep"] = (ms, { signal } = {}) => {
    const { promise, resolve, reject } = Promise.withResolvers<void>()
    const stop = (): void => reject(new Error("the wait was aborted"))
    const key = {}
    if (signal?.aborted === true) stop()
    else waitsFor(key, { due: now + ms, run: resolve })
    signal?.addEventListener("abort", () => {
      if (waits.delete(key)) stop()
    })
    return promise
  }
  return {
    sleep,
    questionsIn: (directory: string): number =>
      asked.filter((path) => path.startsWith(directory)).length,
    passes(): void {
      now += STEP_MS
      for (const [key, wait] of [...waits]) {
        if (wait.due > now || !waits.delete(key)) continue
        if (wait.every !== undefined) waits.set(key, { ...wait, due: now + wait.every })
        wait.run()
      }
    },
    async settles(): Promise<void> {
      for (let round = 0; round < ROUNDS_MAX; round += 1) {
        const before = acts
        for (let turn = 0; turn < QUIET_TURNS; turn += 1) {
          await stat(tmpdir())
          await new Promise((resolve) => setImmediate(resolve))
        }
        const held = [...waits.values()].filter(({ isPoll }) => isPoll === true).length
        if (acts === before && running <= held) return
      }
    },
  }
}

type Clock = ReturnType<typeof steppedClock>

interface Terminal {
  readonly name: TerminalName
  readonly mod: Awaited<ReturnType<typeof startMod>>
  readonly state: { id: string; stands: Promise<unknown> }
  open: SessionName
  startHook: Promise<void>
  server: StartedModLink
  isClosed: boolean
}

async function startTerminal(
  { sleep }: Clock,
  name: TerminalName,
  beside?: Terminal,
): Promise<Terminal> {
  const state: Terminal["state"] = { id: SESSIONS.X, stands: Promise.resolve() }
  const mod = await startMod({
    clock: {
      async sleep(ms, options) {
        await sleep(ms, options)
        await state.stands
      },
    },
    sessionId: () => state.id,
    submit: async ({ text }) => ({ text }),
    warn: () => undefined,
    ...(beside && { beside: { directory: beside.mod.directory, server: beside.server } }),
  })
  const { http } = mod.engine
  const { fetch } = http
  http.fetch = async (url, init) => {
    await state.stands
    const response = await fetch(url, init)
    await state.stands
    return response
  }
  const server = beside ? await mod.startServer(SESSIONS.X) : mod.server
  await mod.run("session.start", { cwd: mod.directory, isInteractive: true })
  return { name, mod, state, open: "X", startHook: Promise.resolve(), server, isClosed: false }
}

async function closes(terminal: Terminal): Promise<void> {
  terminal.isClosed = true
  terminal.state.stands = Promise.withResolvers<void>().promise
  await terminal.server.close()
}

async function plays(
  clock: Clock,
  order: Order,
  pauseMs: number,
  terminals: readonly [Terminal, Terminal],
): Promise<string | undefined> {
  const been = new Set<SessionName>(["X"])

  const goes = async (terminal: Terminal, to: SessionName, late: Act["hearsLate"]) => {
    await terminal.startHook
    const { mod, state } = terminal
    const ended = { reason: been.has(to) ? "resume" : "clear", sessionId: SESSIONS[terminal.open] }
    been.add(to)
    terminal.open = to
    const next = SESSIONS[to]
    const hears = {
      mod: async () => {
        state.id = next
      },
      server: () => writeSessionHandoff(mod.handoffFile, next),
    }
    for (const part of ["mod", "server"] as const) {
      if (part !== late) await hears[part]()
      else terminal.startHook = clock.sleep(LATE_MS).then(hears[part])
    }
    await mod.run("session.end", ended)
  }

  const takes = async (step: Step): Promise<void> => {
    const terminal = terminals[nameOf(step) === "A" ? 0 : 1]
    const { ends, hearsLate, to } = actOf(step)
    await terminal.state.stands
    if (to !== undefined) await goes(terminal, to, hearsLate)
    else if (ends === "terminal") await closes(terminal)
    else if (ends === "server") {
      await terminal.server.close()
      terminal.server = await terminal.mod.startServer(
        await readSessionHandoff(terminal.mod.handoffFile),
      )
    } else terminal.state.stands = clock.sleep(STILL_MS)
  }

  const comes = async (isThere: () => boolean): Promise<boolean> => {
    for (let left = LIMIT_MS; left > 0 && !isThere(); left -= STEP_MS) await clock.sleep(STEP_MS)
    return isThere()
  }

  await clock.sleep(MOD_POLL_HOLD_MS * 2)
  for (const step of order) {
    await takes(step)
    await clock.sleep(pauseMs)
  }
  const open = terminals.filter(({ isClosed }) => !isClosed)
  await Promise.all(open.flatMap(({ startHook, state }) => [startHook, state.stands]))
  const isShared = open.length === 2 && open[0]?.open === open[1]?.open
  const isServed = ({ open: session, server }: Terminal): boolean =>
    server.connected() && server.sessionId() === SESSIONS[session]
  const isRight = (): boolean => (isShared ? open.some(isServed) : open.every(isServed))
  if (!(await comes(isRight))) {
    return `no server for ${open.flatMap((each) => (isServed(each) ? [] : [each.name])).join(", ")}`
  }
  const shown = (): readonly string[] =>
    open.map(({ mod, name }) => `${name} shows ${mod.submits.map(({ text }) => text).join(", ")}`)
  const awaited = isShared ? shown() : open.map(({ name }) => `${name} shows mail for ${name}`)
  if (!isShared) {
    for (const { name, open: session, server } of open) {
      const text = `mail for ${name}`
      const message = { kind: "person", messageId: text, text } as const
      const content = [{ type: "text", text }] as const
      const sessionId = SESSIONS[session]
      void server
        .request("session.message", { content, eventId: text, message, sessionId })
        .catch(() => undefined)
    }
  }
  await comes(() => open.every(({ mod }) => isShared || mod.submits.length > 0))
  const { directory } = terminals[0].mod
  const before = clock.questionsIn(directory)
  await clock.sleep(MOD_POLL_HOLD_MS * 2)
  const questions = clock.questionsIn(directory) - before
  if (shown().join("; ") !== awaited.join("; ")) return shown().join("; ")
  const isQuiet = questions <= (isShared ? 3 : 0)
  return isQuiet ? undefined : `the servers ask each other ${questions} times in two looks`
}

async function faultsOf(orders: readonly Order[]): Promise<readonly string[]> {
  const clock = steppedClock()
  const found: string[] = []
  const pairs = await Promise.all(
    orders
      .flatMap((order) => PAUSES_MS.map((pauseMs) => ({ order, pauseMs })))
      .map(async (played) => {
        const first = await startTerminal(clock, "A")
        return { ...played, terminals: [first, await startTerminal(clock, "B", first)] as const }
      }),
  )
  let left = pairs.length
  for (const { order, pauseMs, terminals } of pairs) {
    void plays(clock, order, pauseMs, terminals)
      .catch((error: unknown) => String(error))
      .then(async (fault) => {
        if (fault !== undefined) {
          found.push(`${inWords(order)}, ${pauseMs / 1_000} s apart: ${fault}`)
        }
        for (const terminal of terminals) await closes(terminal)
        left -= 1
      })
  }
  while (left > 0) {
    clock.passes()
    await clock.settles()
  }
  return found
}

export function playsOrders(orders: readonly Order[]): void {
  test.each(orders.map((order) => [inWords(order), order] as const))(
    "each terminal has its server and its mail after this order: %s",
    async (_, order) => {
      useRowGuard(30_000)
      expect(await faultsOf([order])).toEqual([])
    },
  )
}

export function playsPartOfAllOrders(part: number): void {
  const pairs = nextSteps([]).flatMap((order) => nextSteps(order))
  const played = pairs.filter((_, at) => at % PARTS === part)
  test.each(played.map((order) => [inWords(order), order] as const))(
    "each terminal has its server and its mail after two events, and after each third one: %s",
    async (_, order) => {
      useRowGuard(30_000)
      expect(await faultsOf([order, ...nextSteps(order)])).toEqual([])
    },
  )
}
