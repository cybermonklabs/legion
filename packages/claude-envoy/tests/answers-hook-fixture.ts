import { afterAll, afterEach, beforeAll, test as bunTest, expect } from "bun:test"
import { AsyncLocalStorage } from "node:async_hooks"
import { existsSync, readFileSync } from "node:fs"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import type { SessionAnswer } from "@legion/contracts"
import {
  renderSessionAnswers,
  SESSION_ANSWERS_DEADLINE_MS,
  type SessionAnswersCache,
  sessionAnswersFailureLine,
} from "@legion/envoy-client/session-answers"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { parseProcStat } from "@legion/test-fixtures/process-end"
import { until } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { buildBundles } from "../scripts/build"
import { shellQuote } from "./channel-session-harness"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
let bundle = ""
let bundleDirectory = ""
let timingDirectory = ""

export function sessionHookBundle(): string {
  return bundle
}

export const SESSION = "11111111-2222-4333-8444-555555555555"
export const DISPATCH_TOKEN = fixtureSecret("dsp")
export const COMMAND_TOKEN = fixtureSecret("dsp")
export const BEFORE_TOKEN = fixtureSecret("dsp")

interface Row {
  ended: boolean
  settled: Promise<void>
  readonly hooks: { readonly process: Subprocess; readonly settled: Promise<void> }[]
  readonly timings: string[]
  readonly steps: (() => Promise<void>)[]
}

const rowContext = new AsyncLocalStorage<Row | undefined>()
let lastRow: Row | undefined

export function currentRow(): Row {
  const current = rowContext.getStore()
  if (current === undefined) throw new Error("this step runs only in a row's body")
  return current
}

export const cleanup = {
  push(step: () => Promise<void>): void {
    currentRow().steps.push(step)
  },
}

export function test(name: string, body: () => Promise<void>): void {
  bunTest(
    name,
    () => {
      const current: Row = {
        ended: false,
        settled: Promise.resolve(),
        hooks: [],
        timings: [],
        steps: [],
      }
      lastRow = current
      const run = rowContext.run(current, body).catch((error: unknown) => {
        if (!current.ended) throw error
      })
      current.settled = run.catch(() => {})
      return run
    },
    60_000,
  )
}

export function rowGoesOn(): void {
  if (rowContext.getStore()?.ended === true) throw new Error("the row ended before this step")
}

export function answersHookFixture(): void {
  beforeAll(async () => {
    timingDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-answers-timing-"))
    if (process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]) {
      bundle = join(packageRoot, "dist", "session-hook.js")
      return
    }
    bundleDirectory = await mkdtemp(join(bunModuleRoot(), "claude-envoy-answers-bundle-"))
    await buildBundles(bundleDirectory)
    bundle = join(bundleDirectory, "session-hook.js")
  }, 60_000)

  afterAll(async () => {
    if (bundleDirectory) await rm(bundleDirectory, { recursive: true, force: true })
    await rm(timingDirectory, { recursive: true, force: true })
  })

  afterEach(async () => {
    const current = lastRow
    lastRow = undefined
    if (current === undefined) return
    current.ended = true
    for (const hook of current.hooks) hook.process.kill("SIGKILL")
    await Promise.all(current.hooks.map((hook) => hook.settled))
    await current.settled
    let failure: { readonly error: unknown } | undefined
    await rowContext.run(undefined, async () => {
      for (const step of current.steps.splice(0).reverse()) {
        try {
          await step()
        } catch (error) {
          failure ??= { error }
        }
      }
    })
    if (failure !== undefined) throw failure.error
  })
}

type Route =
  | { readonly kind: "list"; readonly items: readonly SessionAnswer[] }
  | { readonly kind: "hang" }
  | { readonly kind: "missing" }
  | { readonly kind: "not-a-list" }
  | { readonly kind: "proxy-404" }

export function standinDispatch(): {
  readonly base: string
  readonly requests: string[]
  route: Route
} {
  const state = {
    base: "",
    requests: [] as string[],
    route: { kind: "list", items: [] } as Route,
  }
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      const url = new URL(request.url)
      state.requests.push(`${request.headers.get("authorization")} ${url.pathname}`)
      if (url.pathname !== `/api/v2/agents/${SESSION}/answers`) {
        return new Response("not found", { status: 404 })
      }
      const { route } = state
      if (route.kind === "hang") return new Promise<Response>(() => {})
      if (route.kind === "missing") {
        return Response.json(
          {
            code: "NOT_FOUND",
            error: `no route for GET ${url.pathname}`,
            hint: "GET /api/v1 lists every route",
          },
          { status: 404 },
        )
      }
      if (route.kind === "not-a-list") return Response.json({ session_id: SESSION, topics: [] })
      if (route.kind === "proxy-404") {
        return new Response("<html><body><h1>404 Not Found</h1><hr>nginx</body></html>", {
          status: 404,
          headers: { "Content-Type": "text/html" },
        })
      }
      return Response.json({
        session_id: SESSION,
        from: new Date(Date.now() - 72 * 3_600_000).toISOString(),
        to: null,
        items: route.items,
        total: route.items.length,
        limit: 200,
        offset: 0,
      })
    },
  })
  cleanup.push(async () => {
    await server.stop(true)
  })
  state.base = server.url.origin
  return state
}

export function answer(id: string, text: string, minutesAgo: number): SessionAnswer {
  return {
    kind: "answer",
    relation: "answered_your_ask",
    id,
    at: new Date(Date.now() - minutesAgo * 60_000).toISOString(),
    author: { kind: "user", id: "alice@example.com" },
    text,
    selected: ["The second way"],
    ask: { id, question: "Which way should the fix go?" },
    owner: { issue: { key: "LEGION-1", title: "The work" } },
    ref: `dispatch://LEGION-1/ask/${id}`,
    href: `/issues/LEGION-1#ask-${id}`,
  }
}

export async function scratch(): Promise<{
  readonly home: string
  readonly state: string
  readonly config: string
  readonly tmp: string
}> {
  const root = await mkdtemp(join(tmpdir(), "claude-envoy-answers-"))
  const owner = currentRow()
  cleanup.push(async () => {
    await refreshersEnded(owner)
    await rm(root, { recursive: true, force: true })
  })
  const home = join(root, "home")
  const state = join(root, "state")
  const config = join(root, "claude")
  const tmp = join(root, "tmp")
  for (const directory of [home, state, config, tmp]) await mkdir(directory, { recursive: true })
  return { home, state, config, tmp }
}

export async function refresherFinished(state: string, since: number): Promise<void> {
  const directory = join(state, "sessions", SESSION)
  await until(`a refresher's outcome from ${since} on, its lock gone`, async () => {
    rowGoesOn()
    const outcome = await readFile(join(directory, "answers-refresh.json"), "utf8").then(
      (text): { finished_at: number } => JSON.parse(text),
      () => undefined,
    )
    return (
      outcome !== undefined &&
      outcome.finished_at >= since &&
      !existsSync(join(directory, "answers-refresh.lock"))
    )
  })
}

export async function fileWritten(file: string): Promise<void> {
  await until(`the mark ${file}`, () => {
    if (existsSync(file)) return true
    rowGoesOn()
    return false
  })
}

async function textOf(file: string): Promise<string | undefined> {
  return readFile(file, "utf8").catch((error: NodeJS.ErrnoException) => {
    if (error.code === "ENOENT") return undefined
    throw error
  })
}

interface StartedProcess {
  readonly pid: number
  readonly started: string | null
}

const PROC = existsSync("/proc/self/stat")

function procState(pid: number): { readonly state: string; readonly start: string } | undefined {
  let stat: string
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8")
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code
    if (code === "ENOENT" || code === "ESRCH") return undefined
    throw error
  }
  return parseProcStat(stat)
}

function ended(known: StartedProcess): boolean {
  if (!PROC) {
    try {
      process.kill(known.pid, 0)
      return false
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ESRCH") return true
      throw error
    }
  }
  if (known.started === null) throw new Error(`no start was read for process ${known.pid}`)
  const now = procState(known.pid)
  return (
    now === undefined ||
    now.state.startsWith("Z") ||
    now.state.startsWith("X") ||
    now.start !== known.started
  )
}

export async function processEnded(known: StartedProcess): Promise<void> {
  await until(`process ${known.pid} to end`, () => {
    if (ended(known)) return true
    rowGoesOn()
    return false
  })
}

const startsRead = new Map<string, string | null>()

async function namedRefreshers(owner: Row = currentRow()): Promise<StartedProcess[]> {
  const named: StartedProcess[] = []
  for (const file of owner.timings) {
    const text = await textOf(file)
    if (text === undefined) continue
    const { refresher }: Pick<HookTiming, "refresher"> = JSON.parse(text)
    if (refresher === null) continue
    if (refresher.started !== null || !PROC) {
      named.push(refresher)
      continue
    }
    if (!startsRead.has(file)) startsRead.set(file, procState(refresher.pid)?.start ?? null)
    const started = startsRead.get(file) ?? null
    if (started !== null) named.push({ pid: refresher.pid, started })
  }
  return named
}

export async function refreshersEnded(owner: Row = currentRow()): Promise<void> {
  for (const refresher of await namedRefreshers(owner)) await processEnded(refresher)
}

export async function refresherHoldsLock(state: string): Promise<void> {
  const lock = join(state, "sessions", SESSION, "answers-refresh.lock")
  await until("one named refresher to hold the session's lock, the others ended", async () => {
    rowGoesOn()
    const named = await namedRefreshers()
    const pid = Number((await textOf(lock)) ?? "")
    const holder = named.find((refresher) => refresher.pid === pid && !ended(refresher))
    if (holder !== undefined && named.every((other) => other === holder || ended(other))) {
      return true
    }
    if (named.every(ended)) {
      throw new Error("every refresher the hooks started ended, and none took the lock")
    }
    return false
  })
}

export async function readerHoldingLock(state: string): Promise<StartedProcess> {
  const lock = join(state, "sessions", SESSION, "answers-refresh.lock")
  const pid = await until("a reader to hold the session's lock", async () => {
    rowGoesOn()
    return Number((await textOf(lock)) ?? "")
  })
  return { pid, started: PROC ? (procState(pid)?.start ?? null) : null }
}

export function leftBehind(file: string, home: string): string {
  return `(while [ -d ${shellQuote(home)} ]; do sleep 0.02; done) >/dev/null 2>&1 & echo $! > ${shellQuote(`${file}.part`)} && mv ${shellQuote(`${file}.part`)} ${shellQuote(file)}; `
}

export async function leftBehindStarted(file: string): Promise<StartedProcess> {
  await fileWritten(file)
  const pid = Number(await readFile(file, "utf8"))
  return { pid, started: PROC ? (procState(pid)?.start ?? null) : null }
}

export async function preloadAfterRefresher(state: string, signal: string): Promise<string> {
  const directory = join(state, "sessions", SESSION)
  const outcome = JSON.stringify(join(directory, "answers-refresh.json"))
  const lock = JSON.stringify(join(directory, "answers-refresh.lock"))
  const preloadDirectory = await mkdtemp(join(bunModuleRoot(), "claude-envoy-answers-preload-"))
  cleanup.push(() => rm(preloadDirectory, { recursive: true, force: true }))
  const preload = join(preloadDirectory, "after-refresher.ts")
  await writeFile(
    preload,
    [
      `import { existsSync, readFileSync, writeFileSync } from "node:fs"`,
      `const startedAt = Date.now() - performance.now()`,
      `writeFileSync(${JSON.stringify(signal)}, "")`,
      `for (;;) {`,
      `  let finishedAt = 0`,
      `  try {`,
      `    finishedAt = JSON.parse(readFileSync(${outcome}, "utf8")).finished_at`,
      `  } catch {}`,
      `  if (finishedAt >= startedAt && !existsSync(${lock})) break`,
      `  Bun.sleepSync(20)`,
      `}`,
      "",
    ].join("\n"),
  )
  return preload
}

interface ArmedWait {
  readonly kind: "refresher" | "read" | "settle"
  readonly at: number
  readonly ms: number
  readonly limit: number
}

interface HookTiming {
  readonly began: number
  readonly printed: number | null
  readonly ended: number
  readonly deadline: number
  readonly waits: readonly ArmedWait[]
  readonly refresher: StartedProcess | null
}

export interface HookRun {
  readonly exitCode: number
  readonly stdout: string
  readonly stderr: string
  readonly timing: HookTiming
}

let hookCount = 0

const COMMAND_BOUND_MS = 60_000

export function runHook(
  env: Record<string, string>,
  input: Record<string, unknown>,
  options: { readonly preload?: string; readonly host?: "claude" | "codex" } = {},
): Promise<HookRun> {
  rowGoesOn()
  const owner = currentRow()
  hookCount += 1
  const timingFile = join(timingDirectory, `hook-${hookCount}.json`)
  owner.timings.push(timingFile)
  const preload = options.preload === undefined ? [] : ["--preload", options.preload]
  const run = Bun.spawn(
    [process.execPath, ...preload, bundle, "answers", "--host", options.host ?? "claude"],
    {
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        CLAUDE_PLUGIN_ROOT: packageRoot,
        ENVOY_ANSWERS_TIMING_FILE: timingFile,
        ENVOY_COMMAND_TIMEOUT_MS: String(COMMAND_BOUND_MS),
        ...env,
      },
      stdin: new TextEncoder().encode(JSON.stringify(input)),
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  const finished = (async (): Promise<HookRun> => {
    const [exitCode, stdout, stderr] = await Promise.all([
      run.exited,
      new Response(run.stdout).text(),
      new Response(run.stderr).text(),
    ])
    const timing: HookTiming = JSON.parse(await readFile(timingFile, "utf8"))
    return { exitCode, stdout, stderr, timing }
  })()
  owner.hooks.push({
    process: run,
    settled: finished.then(
      () => {},
      () => {},
    ),
  })
  return finished
}

export function printDeadline(run: HookRun): number {
  return Math.max(SESSION_ANSWERS_DEADLINE_MS, run.timing.began + 150)
}

export function notFinishedReason(run: HookRun): string {
  return `a "!" command in envoy.json had not finished ${Math.round(printDeadline(run))} ms after the hook started`
}

export function expectWithinDeadline(run: HookRun): void {
  const { deadline, printed, waits } = run.timing
  expect(deadline).toBe(printDeadline(run))
  expect(printed).not.toBeNull()
  for (const wait of waits) {
    const limit = wait.kind === "settle" ? deadline + 50 : deadline
    const least = wait.kind === "read" ? 150 : 0
    expect({ kind: wait.kind, limit: wait.limit }).toEqual({ kind: wait.kind, limit })
    expect(wait.ms).toBeLessThanOrEqual(Math.max(least, Math.round(wait.limit - wait.at)))
    if (wait.kind === "refresher") expect(wait.at).toBeLessThan(wait.limit)
  }
  expect(waits.filter((wait) => wait.kind === "settle")).toHaveLength(1)
}

export function expectReadBudget(run: HookRun, waitedMs: number): void {
  expect(waitedMs).toBeGreaterThanOrEqual(150)
  expect(waitedMs).toBeLessThanOrEqual(
    Math.max(150, Math.round(printDeadline(run) - run.timing.began)),
  )
}

export const READ_MISSED = /^Dispatch did not answer within \d+ ms$/

export const READ_MISSED_LEAST_WAIT =
  /^Dispatch did not answer within (1[5-9]\d|[2-9]\d\d|\d{4,}) ms$/

export function refresherMissed(run: HookRun): RegExp {
  return new RegExp(`^${notFinishedReason(run).replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`)
}

export function allowedOutcome(
  context: string,
  items: readonly SessionAnswer[],
  reason: RegExp,
): "fresh" | "cached" | "failure" {
  const fresh = renderSessionAnswers(items, { now: Date.now(), total: items.length }).text as string
  if (context === fresh) return "fresh"
  const lines = context.split("\n")
  const header = /^As read at \S+; this read failed: (.*?)\.?$/.exec(lines[1] ?? "")
  if (header !== null && [lines[0], ...lines.slice(2)].join("\n") === fresh) {
    expect(header[1]).toMatch(reason)
    return "cached"
  }
  const prefix = sessionAnswersFailureLine("\u0000").split("\u0000")
  expect(context.startsWith(prefix[0] as string) && context.endsWith(prefix[1] as string)).toBe(
    true,
  )
  expect(context.slice((prefix[0] as string).length, -(prefix[1] as string).length)).toMatch(reason)
  return "failure"
}

export function sessionStart(source: string, cwd: string): Record<string, unknown> {
  return { session_id: SESSION, source, cwd, hook_event_name: "SessionStart" }
}

export function contextOf(run: HookRun, event: string): string {
  expect(run.exitCode).toBe(0)
  expect({ stdout: run.stdout === "" ? "" : "printed", stderr: run.stderr }).toMatchObject({
    stdout: "printed",
  })
  const output = JSON.parse(run.stdout)
  expect(output.hookSpecificOutput.hookEventName).toBe(event)
  const context: string = output.hookSpecificOutput.additionalContext
  expect(context.length).toBeLessThan(10_000)
  return context
}

export async function answersRead(
  state: string,
  dispatchUrl: string,
  items: readonly SessionAnswer[],
  readAt?: string,
): Promise<void> {
  const directory = join(state, "sessions", SESSION)
  await mkdir(directory, { recursive: true })
  const cache: SessionAnswersCache = {
    dispatch_url: dispatchUrl,
    read_at: readAt ?? new Date().toISOString(),
    total: items.length,
    items,
  }
  await writeFile(join(directory, "answers.json"), JSON.stringify(cache))
}
