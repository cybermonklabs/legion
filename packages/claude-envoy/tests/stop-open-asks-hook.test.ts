import { afterEach, expect, test } from "bun:test"
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { TRADE_ATTEMPT_MS } from "@legion/cipher-client/token-client"
import { LIST_KEPT_CHANGING } from "@legion/envoy-client/dispatch-http"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { STALE_ASK_LEDGER_FILE } from "@legion/envoy-client/stale-asks"
import {
  type AskMembers,
  askListResponse,
  askListThatKeepsMoving,
  askListThatStopsAfterAPage,
} from "@legion/envoy-client/test/ask-answers"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import type { Server, Subprocess } from "bun"
import { OPEN_ASKS_TIMEOUT_MS } from "../hooks/open-asks-bounds"
import { version as packageVersion } from "../package.json" with { type: "json" }
import { markUpdateAnswered } from "../src/update-answered-marker"
import { hostKillsWaitingHook } from "./device-login-hooks"
import type { Census } from "./hook-timed-waits"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const hookEntry = resolve(packageRoot, "hooks", "session-hook.ts")
const timedWaitsPreload = resolve(import.meta.dir, "hook-timed-waits.ts")
const DISPATCH_TOKEN = fixtureSecret("dsp")

const makeScratch = temporaryDirectories("claude-envoy-stop-open-asks-")

const servers: Server<undefined>[] = []
afterEach(async () => {
  for (const server of servers.splice(0).reverse()) await server.stop(true)
}, 150_000)

function openAsk(id: string, ageSeconds: number, asOf: string): AskMembers {
  return {
    id,
    issue_key: "LEGION-42",
    issue: { key: "LEGION-42", title: "Turn-end stale-ask check", assignee: null },
    question: "Should the stop check keep the 24-hour default?",
    kind: "question",
    urgency: "med",
    created_at: new Date(Date.parse(asOf) - ageSeconds * 1000).toISOString(),
    priority: 1,
    resolved_priority: 1,
    waiting_on: "human",
    waiting_on_person: "alex@example.com",
  }
}

interface Snapshot {
  readonly asOf: string
  readonly asks: readonly AskMembers[]
}

interface DispatchStandin {
  base: string
  readonly requests: {
    readonly path: string
    readonly authorization: string | null
    readonly userAgent: string | null
  }[]
  snapshot: Snapshot
}

function serveDispatch(initial: Snapshot): DispatchStandin {
  const standin: DispatchStandin = { base: "", requests: [], snapshot: initial }
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const url = new URL(request.url)
      standin.requests.push({
        path: `${url.pathname}${url.search}`,
        authorization: request.headers.get("authorization"),
        userAgent: request.headers.get("user-agent"),
      })
      if (url.pathname === "/api/v2/asks") {
        return askListResponse(standin.snapshot.asks, url, standin.snapshot.asOf)
      }
      return new Response("not found", { status: 404 })
    },
  })
  servers.push(server)
  standin.base = server.url.origin
  return standin
}

function neverAnswers(): string {
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () => new Promise<Response>(() => {}),
  })
  servers.push(server)
  return server.url.origin
}

async function hookOutcome(
  run: Subprocess & {
    readonly stdout: ReadableStream<Uint8Array>
    readonly stderr: ReadableStream<Uint8Array>
  },
  what: string,
): Promise<{ readonly exitCode: number; readonly stdout: string; readonly stderr: string }> {
  const stdout = collected(run.stdout)
  const stderr = collected(run.stderr)
  let exitCode: number
  try {
    exitCode = await settled(`${what}'s exit`, run.exited)
  } catch (error) {
    run.kill("SIGKILL")
    throw new Error(
      `${error instanceof Error ? error.message : String(error)}: stdout=${JSON.stringify(stdout.text())}, stderr=${JSON.stringify(stderr.text())}`,
      { cause: error },
    )
  }
  const [out, err] = await settled(
    `${what}'s stdout and stderr to end`,
    Promise.all([stdout.ended, stderr.ended]),
  )
  return { exitCode, stdout: out, stderr: err }
}

async function runStopHook(
  input: Record<string, unknown> | string,
  env: Record<string, string> & { readonly HOME: string },
  options: { readonly preload?: string; readonly extraArgs?: readonly string[] } = {},
): Promise<{ readonly exitCode: number; readonly stdout: string; readonly stderr: string }> {
  const preloading = options.preload === undefined ? [] : ["--preload", options.preload]
  const payload = typeof input === "string" ? input : JSON.stringify({ cwd: env.HOME, ...input })
  const run = Bun.spawn(
    [process.execPath, ...preloading, hookEntry, "stop-open-asks", ...(options.extraArgs ?? [])],
    {
      env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
      stdin: new TextEncoder().encode(payload),
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  return hookOutcome(run, "the stop-open-asks hook")
}

// If this test fails because it is brittle, delete it.
test("blocks once with ages on a 25-hour ask, stays quiet until T+24h-1s, and prompts again at T+24h", async () => {
  const scratch = makeScratch("cooldown")
  const stateRoot = join(scratch, "state")
  const sessionId = "ses-stop-1"
  const t0 = "2026-12-01T12:00:00.000Z"
  const tBefore = "2026-12-02T11:59:59.000Z"
  const tAgain = "2026-12-02T12:00:00.000Z"
  const hour = 3600
  const dispatch = serveDispatch({ asOf: t0, asks: [openAsk("ask-old", 25 * hour, t0)] })
  const env = {
    HOME: scratch,
    DISPATCH_STATE_DIR: stateRoot,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }
  const input = {
    session_id: sessionId,
    hook_event_name: "Stop",
    stop_hook_active: false,
    transcript_path: join(scratch, "transcript.jsonl"),
    last_assistant_message: "All set.",
  }

  const first = await runStopHook(input, env)
  expect(first.exitCode).toBe(0)
  expect(first.stderr).toBe("")
  const firstJson = JSON.parse(first.stdout) as { decision: string; reason: string }
  expect(firstJson.decision).toBe("block")
  expect(firstJson.reason).toContain("1d 1h")
  expect(firstJson.reason).toContain("ask-old")
  expect(dispatch.requests).toEqual([
    {
      path: `/api/v2/asks?author_session=${sessionId}&sort=created_at&limit=200&offset=0`,
      authorization: `Bearer ${DISPATCH_TOKEN}`,
      userAgent: `claude-envoy-hooks/${packageVersion}`,
    },
  ])
  const ledgerFile = join(sessionDirectory(env, sessionId), STALE_ASK_LEDGER_FILE)
  expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({
    prompted: { "ask-old": t0 },
  })

  dispatch.snapshot = { asOf: tBefore, asks: [openAsk("ask-old", 49 * hour - 1, tBefore)] }
  const second = await runStopHook(input, env)
  expect(second).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({
    prompted: { "ask-old": t0 },
  })

  dispatch.snapshot = { asOf: tAgain, asks: [openAsk("ask-old", 49 * hour, tAgain)] }
  const third = await runStopHook(input, env)
  expect(third.exitCode).toBe(0)
  expect(third.stderr).toBe("")
  const thirdJson = JSON.parse(third.stdout) as { decision: string; reason: string }
  expect(thirdJson.decision).toBe("block")
  expect(thirdJson.reason).toContain("2d 1h")
  expect(thirdJson.reason).toContain("ask-old")
  expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({
    prompted: { "ask-old": tAgain },
  })

  dispatch.snapshot = { asOf: "2026-12-02T13:00:00.000Z", asks: [] }
  const afterClose = await runStopHook(input, env)
  expect(afterClose).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({ prompted: {} })
})

test("stays quiet on a young ask and obeys a custom ENVOY_STALE_ASK_HOURS", async () => {
  const scratch = makeScratch("threshold")
  const stateRoot = join(scratch, "state")
  const sessionId = "ses-young"
  const now = "2026-12-01T12:00:00.000Z"
  const dispatch = serveDispatch({ asOf: now, asks: [openAsk("ask-3h", 3 * 3600, now)] })
  const env = {
    HOME: scratch,
    DISPATCH_STATE_DIR: stateRoot,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }

  const defaultRun = await runStopHook({ session_id: sessionId, stop_hook_active: false }, env)
  expect(defaultRun).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(existsSync(join(sessionDirectory(env, sessionId), STALE_ASK_LEDGER_FILE))).toBe(false)

  const customRun = await runStopHook(
    { session_id: sessionId, stop_hook_active: false },
    { ...env, ENVOY_STALE_ASK_HOURS: "2" },
  )
  expect(customRun.exitCode).toBe(0)
  expect(customRun.stderr).toBe("")
  const parsed = JSON.parse(customRun.stdout) as { decision: string; reason: string }
  expect(parsed.decision).toBe("block")
  expect(parsed.reason).toContain("ask-3h")
  expect(parsed.reason).toContain("3h")
})

// If this test fails because it is brittle, delete it.
test("stop_hook_active, ENVOY_STALE_ASK_HOURS=0 and update-answered each skip config, token command and HTTP", async () => {
  const scratch = makeScratch("guards")
  const stateRoot = join(scratch, "state")
  const sessionId = "ses-guards"
  const now = "2026-12-01T12:00:00.000Z"
  const dispatch = serveDispatch({ asOf: now, asks: [openAsk("ask-guard", 25 * 3600, now)] })
  const tokenRanFile = join(scratch, "token-command-ran")
  const configDir = join(scratch, "claude-config")
  mkdirSync(configDir, { recursive: true })
  writeFileSync(
    join(configDir, "envoy.json"),
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: dispatch.base,
        token: `!printf ran > ${JSON.stringify(tokenRanFile)} && printf '%s' ${JSON.stringify(DISPATCH_TOKEN)}`,
      },
    }),
  )
  const baseEnv = {
    HOME: scratch,
    CLAUDE_CONFIG_DIR: configDir,
    DISPATCH_STATE_DIR: stateRoot,
  }

  const activeRun = await runStopHook({ session_id: sessionId, stop_hook_active: true }, baseEnv)
  expect(activeRun).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(existsSync(tokenRanFile)).toBe(false)
  expect(dispatch.requests).toEqual([])

  const disabledRun = await runStopHook(
    { session_id: sessionId, stop_hook_active: false },
    { ...baseEnv, ENVOY_STALE_ASK_HOURS: "0" },
  )
  expect(disabledRun).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(existsSync(tokenRanFile)).toBe(false)
  expect(dispatch.requests).toEqual([])

  const stateDir = sessionDirectory(baseEnv, sessionId)
  markUpdateAnswered(stateDir)
  const markedRun = await runStopHook({ session_id: sessionId, stop_hook_active: false }, baseEnv)
  expect(markedRun).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(existsSync(tokenRanFile)).toBe(false)
  expect(dispatch.requests).toEqual([])

  const controlRun = await runStopHook(
    { session_id: "ses-guards-open", stop_hook_active: false },
    baseEnv,
  )
  expect(controlRun.exitCode).toBe(0)
  expect(controlRun.stderr).toBe("")
  expect(existsSync(tokenRanFile)).toBe(true)
  expect(dispatch.requests).toHaveLength(1)
  const controlBlock = JSON.parse(controlRun.stdout) as { decision: string; reason: string }
  expect(controlBlock.decision).toBe("block")
})

async function stopWith(list: (url: URL) => Response | Promise<Response>) {
  const scratch = makeScratch("pages")
  const offsets: (string | null)[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const url = new URL(request.url)
      if (url.pathname !== "/api/v2/asks") return new Response("not found", { status: 404 })
      offsets.push(url.searchParams.get("offset"))
      return list(url)
    },
  })
  servers.push(server)
  const censusFile = join(scratch, "census.json")
  const env = {
    HOME: scratch,
    DISPATCH_STATE_DIR: join(scratch, "state"),
    DISPATCH_URL: server.url.origin,
    DISPATCH_TOKEN,
    HOOK_TIMED_WAITS: censusFile,
  }
  const result = await runStopHook({ session_id: "ses-pages", stop_hook_active: false }, env, {
    preload: timedWaitsPreload,
  })
  const census = JSON.parse(readFileSync(censusFile, "utf8")) as Census
  const ledgerFile = join(sessionDirectory(env, "ses-pages"), STALE_ASK_LEDGER_FILE)
  return { ...result, offsets, census, prompted: existsSync(ledgerFile) }
}

test("open asks that move in each of three readings end the turn with no reminder", async () => {
  const stopped = await stopWith(askListThatKeepsMoving("2026-12-01T12:00:00.000Z"))

  expect(stopped.offsets).toEqual(["0", "199", "0", "199", "0", "199"])
  expect(stopped).toMatchObject({
    exitCode: 0,
    stdout: "",
    stderr: `envoy: the turn-end stale-ask check sent no reminder — ${LIST_KEPT_CHANGING}\n`,
    prompted: false,
  })
})

test("all the pages of the open asks are held to one limit, and a turn that meets it ends with no reminder", async () => {
  const stopped = await stopWith(askListThatStopsAfterAPage("2026-12-01T12:00:00.000Z"))

  expect(stopped.offsets).toEqual(["0", "199"])
  expect(stopped).toMatchObject({ exitCode: 0, stdout: "", prompted: false })
  expect(stopped.stderr).toStartWith("envoy: the turn-end stale-ask check sent no reminder — ")
  const [limit, ...within] = stopped.census.waits.filter(
    (wait) => wait.kind === "AbortSignal.timeout",
  )
  if (limit === undefined) throw new Error("the hook set no limit on its reads")
  expect(limit).toMatchObject({ ms: OPEN_ASKS_TIMEOUT_MS, outcome: "fired" })
  const end = limit.armedAt + limit.ms
  expect(within.filter((wait) => wait.armedAt + wait.ms > end)).toEqual([])
})

// If this test fails because it is brittle, delete it.
test("a hanging /api/v2/asks exits 0 within the read bound with empty stdout", async () => {
  const scratch = makeScratch("hang-http")
  const reads: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      reads.push(new URL(request.url).pathname)
      return new Promise<Response>(() => {})
    },
  })
  servers.push(server)
  const censusFile = join(scratch, "census.json")
  const result = await runStopHook(
    { session_id: "ses-hang", stop_hook_active: false },
    {
      HOME: scratch,
      DISPATCH_STATE_DIR: join(scratch, "state"),
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN,
      HOOK_TIMED_WAITS: censusFile,
    },
    { preload: timedWaitsPreload },
  )
  expect(result.exitCode).toBe(0)
  expect(result.stdout).toBe("")
  expect(result.stderr).toStartWith("envoy: ")
  expect(reads).toEqual(["/api/v2/asks"])
  const census = JSON.parse(readFileSync(censusFile, "utf8")) as Census
  expect(
    census.waits.some(
      (wait) =>
        wait.kind === "AbortSignal.timeout" &&
        wait.ms === OPEN_ASKS_TIMEOUT_MS &&
        wait.outcome === "fired",
    ),
  ).toBe(true)
  expect(census.waits.filter((wait) => wait.ms > OPEN_ASKS_TIMEOUT_MS)).toEqual([])
})

// If this test fails because it is brittle, delete it.
test("a hanging broker credential trade with no device-login lock is cut on exit well inside 20 s", async () => {
  const scratch = makeScratch("hang-broker")
  const silentBroker = neverAnswers()
  const dispatch = serveDispatch({ asOf: "2026-12-01T12:00:00.000Z", asks: [] })
  const projectedToken = join(scratch, "projected-token")
  writeFileSync(projectedToken, `${fixtureSecret("proj")}\n`)
  const censusFile = join(scratch, "census.json")
  const result = await runStopHook(
    { session_id: "ses-broker", stop_hook_active: false },
    {
      HOME: scratch,
      DISPATCH_STATE_DIR: join(scratch, "state"),
      DISPATCH_URL: dispatch.base,
      AGENT_SECRETS_URL: silentBroker,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projectedToken,
      HOOK_TIMED_WAITS: censusFile,
    },
    { preload: timedWaitsPreload },
  )
  expect(result.exitCode).toBe(0)
  expect(result.stdout).toBe("")
  expect(result.stderr).toStartWith("envoy: ")
  const census = JSON.parse(readFileSync(censusFile, "utf8")) as Census
  const trade = census.waits.find(
    (wait) => wait.kind === "AbortSignal.timeout" && wait.ms === TRADE_ATTEMPT_MS,
  )
  expect(trade).toBeDefined()
  expect(trade?.outcome).toBe("armed")
  expect(census.exitedAt).toBeLessThan(20_000)
})

test("a hook whose read uses the device login sends the broker nothing, and a kill of its process tree while it waits on the reader leaves the login whole", async () => {
  const scratch = makeScratch("held-refresh")
  const dispatch = serveDispatch({ asOf: "2026-12-01T12:00:00.000Z", asks: [] })
  await hostKillsWaitingHook({
    name: "the stop-open-asks hook",
    args: [hookEntry, "stop-open-asks"],
    input: { session_id: "ses-held", stop_hook_active: false, cwd: scratch },
    scratch,
    dispatchUrl: dispatch.base,
    session: "ses-held",
    kill: "tree",
  })
})

// If this test fails because it is brittle, delete it.
test("exits 0 with empty stdout when Dispatch is off, or when stdin or session_id is invalid", async () => {
  const scratch = makeScratch("off-and-bad")
  const baseEnv = {
    HOME: scratch,
    DISPATCH_STATE_DIR: join(scratch, "state"),
  }
  expect(await runStopHook({ session_id: "ses-off", stop_hook_active: false }, baseEnv)).toEqual({
    exitCode: 0,
    stdout: "",
    stderr: "",
  })
  const configDir = join(scratch, "claude-config")
  mkdirSync(configDir, { recursive: true })
  writeFileSync(join(configDir, "envoy.json"), JSON.stringify({ dispatch: { enabled: false } }))
  expect(
    await runStopHook(
      { session_id: "ses-disabled", stop_hook_active: false },
      { ...baseEnv, CLAUDE_CONFIG_DIR: configDir },
    ),
  ).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  const badId = await runStopHook({ session_id: "../escape", stop_hook_active: false }, baseEnv)
  expect(badId.exitCode).toBe(0)
  expect(badId.stdout).toBe("")
  expect(badId.stderr).toStartWith("envoy: ")
  const badJson = await runStopHook("{not json", baseEnv)
  expect(badJson.exitCode).toBe(0)
  expect(badJson.stdout).toBe("")
  expect(badJson.stderr).toStartWith("envoy: ")
})
