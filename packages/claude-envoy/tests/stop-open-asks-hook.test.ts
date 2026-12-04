import { afterEach, expect, test } from "bun:test"
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { TRADE_ATTEMPT_MS } from "@legion/cipher-client/token-client"
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { STALE_ASK_LEDGER_FILE } from "@legion/envoy-client/stale-asks"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import type { Server, Subprocess } from "bun"
import { OPEN_ASKS_TIMEOUT_MS } from "../hooks/open-asks-bounds"
import { version as packageVersion } from "../package.json" with { type: "json" }
import { markUpdateAnswered } from "../src/update-answered-marker"
import type { Census } from "./hook-timed-waits"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const hookEntry = resolve(packageRoot, "hooks", "session-hook.ts")
const timedWaitsPreload = resolve(import.meta.dir, "hook-timed-waits.ts")
const DISPATCH_TOKEN = fixtureSecret("dsp")
const CODEX_DISPATCH_TOKEN = fixtureSecret("codex")
const CLAUDE_DISPATCH_TOKEN = fixtureSecret("claude")

const makeScratch = temporaryDirectories("claude-envoy-stop-open-asks-")

const servers: Server<undefined>[] = []
afterEach(async () => {
  for (const server of servers.splice(0).reverse()) await server.stop(true)
})

/** One open ask authored by the session, aged `ageSeconds` at `asOf`. */
function openAsk(
  id: string,
  ageSeconds: number,
  asOf: string,
  overrides: Partial<OpenAsk> = {},
): OpenAsk {
  const createdAt = new Date(Date.parse(asOf) - ageSeconds * 1000).toISOString()
  return {
    id,
    ref: `/issues/LEGION-42#ask-${id}`,
    question: "Should the stop check keep the 24-hour default?",
    kind: "decision",
    urgency: "med",
    created_at: createdAt,
    age_seconds: ageSeconds,
    priority: 1,
    priority_from: null,
    resolved_priority: 1,
    owner: { issue: { key: "LEGION-42", title: "Turn-end stale-ask check", assignee: null } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
    waiting_on_person: "alex@example.com",
    ...overrides,
  }
}

/** One `/api/v1/asks/open` snapshot as Dispatch answers it. */
function snapshotOf(sessionId: string, asOf: string, asks: readonly OpenAsk[]): OpenAsksResponse {
  return {
    session_id: sessionId,
    as_of: asOf,
    opened_since: false,
    count: asks.length,
    waiting_on_human: asks.filter((ask) => ask.waiting_on === "human").length,
    waiting_on_agent: asks.filter((ask) => ask.waiting_on === "agent").length,
    asks: [...asks],
  }
}

interface DispatchStandin {
  base: string
  readonly requests: {
    readonly path: string
    readonly authorization: string | null
    readonly userAgent: string | null
  }[]
  snapshot: OpenAsksResponse
}

/** A stand-in Dispatch serving `/api/v1/asks/open` on a loopback address of its own. */
function serveDispatch(initial: OpenAsksResponse): DispatchStandin {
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
      if (url.pathname === "/api/v1/asks/open") {
        return Response.json(standin.snapshot)
      }
      return new Response("not found", { status: 404 })
    },
  })
  servers.push(server)
  standin.base = server.url.origin
  return standin
}

/** A server that accepts every request and never answers it, for hanging-read and broker rows. */
function neverAnswers(): string {
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () => new Promise<Response>(() => {}),
  })
  servers.push(server)
  return server.url.origin
}

/** `run`'s exit code and streams once it exits, bounded by the row's guard (`settled`). */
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

/** Runs `hooks/session-hook.ts stop-open-asks` as a process with `env` as its whole environment. */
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

test("blocks once with ages on a 25-hour ask, stays quiet until T+24h-1s, and prompts again at T+24h", async () => {
  const scratch = makeScratch("cooldown")
  const stateRoot = join(scratch, "state")
  const sessionId = "ses-stop-1"
  const t0 = "2026-12-01T12:00:00.000Z"
  const tBefore = "2026-12-02T11:59:59.000Z"
  const tAgain = "2026-12-02T12:00:00.000Z"
  const hour = 3600
  const dispatch = serveDispatch(snapshotOf(sessionId, t0, [openAsk("ask-old", 25 * hour, t0)]))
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

  // At T: 25 h ask is due -> blocks with `1d 1h` and the ask id, and stamps stale-asks.json.
  const first = await runStopHook(input, env)
  expect(first.exitCode).toBe(0)
  expect(first.stderr).toBe("")
  const firstJson = JSON.parse(first.stdout) as { decision: string; reason: string }
  expect(firstJson.decision).toBe("block")
  expect(firstJson.reason).toContain("1d 1h")
  expect(firstJson.reason).toContain("ask-old")
  expect(dispatch.requests).toEqual([
    {
      path: `/api/v1/asks/open?author_session=${sessionId}`,
      authorization: `Bearer ${DISPATCH_TOKEN}`,
      userAgent: `claude-envoy-hooks/${packageVersion}`,
    },
  ])
  const ledgerFile = join(sessionDirectory(env, sessionId), STALE_ASK_LEDGER_FILE)
  expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({
    prompted: { "ask-old": t0 },
  })

  // At T+24h-1s (49h-1s age): still inside cooldown -> empty stdout, exit 0, stamp unchanged.
  dispatch.snapshot = snapshotOf(sessionId, tBefore, [openAsk("ask-old", 49 * hour - 1, tBefore)])
  const second = await runStopHook(input, env)
  expect(second).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({
    prompted: { "ask-old": t0 },
  })

  // At T+24h (49h age): cooldown elapsed -> blocks again with `2d 1h`, stamp advances to T+24h.
  dispatch.snapshot = snapshotOf(sessionId, tAgain, [openAsk("ask-old", 49 * hour, tAgain)])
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

  // Once the ask is closed, a later stop prunes its id from the ledger and prints nothing.
  dispatch.snapshot = snapshotOf(sessionId, "2026-12-02T13:00:00.000Z", [])
  const afterClose = await runStopHook(input, env)
  expect(afterClose).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({ prompted: {} })
})

test("stays quiet on a young ask and obeys a custom ENVOY_STALE_ASK_HOURS", async () => {
  const scratch = makeScratch("threshold")
  const stateRoot = join(scratch, "state")
  const sessionId = "ses-young"
  const now = "2026-12-01T12:00:00.000Z"
  const dispatch = serveDispatch(snapshotOf(sessionId, now, [openAsk("ask-3h", 3 * 3600, now)]))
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

// Each short-circuit guard runs before Dispatch resolution, so neither the `!` token command nor
// any HTTP request runs. A final run with no guard proves the same `!` token command does run and
// produce a block once the guards are clear.
test("stop_hook_active, ENVOY_STALE_ASK_HOURS=0 and update-answered each skip config, token command and HTTP", async () => {
  const scratch = makeScratch("guards")
  const stateRoot = join(scratch, "state")
  const sessionId = "ses-guards"
  const now = "2026-12-01T12:00:00.000Z"
  const dispatch = serveDispatch(snapshotOf(sessionId, now, [openAsk("ask-guard", 25 * 3600, now)]))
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

  // 1. stop_hook_active: true
  const activeRun = await runStopHook({ session_id: sessionId, stop_hook_active: true }, baseEnv)
  expect(activeRun).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(existsSync(tokenRanFile)).toBe(false)
  expect(dispatch.requests).toEqual([])

  // 2. ENVOY_STALE_ASK_HOURS=0
  const disabledRun = await runStopHook(
    { session_id: sessionId, stop_hook_active: false },
    { ...baseEnv, ENVOY_STALE_ASK_HOURS: "0" },
  )
  expect(disabledRun).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(existsSync(tokenRanFile)).toBe(false)
  expect(dispatch.requests).toEqual([])

  // 3. Present update-answered marker
  const stateDir = sessionDirectory(baseEnv, sessionId)
  markUpdateAnswered(stateDir)
  const markedRun = await runStopHook({ session_id: sessionId, stop_hook_active: false }, baseEnv)
  expect(markedRun).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  expect(existsSync(tokenRanFile)).toBe(false)
  expect(dispatch.requests).toEqual([])

  // Control: with a fresh session id (no marker) and no guard set, the same envoy.json runs the
  // `!` token command, reads Dispatch and returns a block.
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

test("a hanging /api/v1/asks/open exits 0 within the read bound with empty stdout", async () => {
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
  expect(reads).toEqual(["/api/v1/asks/open"])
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

test("a hanging broker credential trade with no device-login lock is cut on exit well inside 20 s", async () => {
  const scratch = makeScratch("hang-broker")
  const silentBroker = neverAnswers()
  const dispatch = serveDispatch(snapshotOf("ses-broker", "2026-12-01T12:00:00.000Z", []))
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
  // The broker trade armed its 30 s attempt, and endOnceWritten exited before it fired: the hook
  // did not wait past the 3 s read bound for a background trade holding no device-login lock.
  const trade = census.waits.find(
    (wait) => wait.kind === "AbortSignal.timeout" && wait.ms === TRADE_ATTEMPT_MS,
  )
  expect(trade).toBeDefined()
  expect(trade?.outcome).toBe("armed")
  expect(census.exitedAt).toBeLessThan(20_000)
})

test("exits 0 with empty stdout when Dispatch is off, or when stdin or session_id is invalid", async () => {
  const scratch = makeScratch("off-and-bad")
  const baseEnv = {
    HOME: scratch,
    DISPATCH_STATE_DIR: join(scratch, "state"),
  }
  // Unconfigured Dispatch: quiet no-op.
  expect(await runStopHook({ session_id: "ses-off", stop_hook_active: false }, baseEnv)).toEqual({
    exitCode: 0,
    stdout: "",
    stderr: "",
  })
  // Explicit dispatch.enabled: false in envoy.json: quiet no-op.
  const configDir = join(scratch, "claude-config")
  mkdirSync(configDir, { recursive: true })
  writeFileSync(join(configDir, "envoy.json"), JSON.stringify({ dispatch: { enabled: false } }))
  expect(
    await runStopHook(
      { session_id: "ses-disabled", stop_hook_active: false },
      { ...baseEnv, CLAUDE_CONFIG_DIR: configDir },
    ),
  ).toEqual({ exitCode: 0, stdout: "", stderr: "" })
  // Session id refused by sessionDirectory: stderr line, empty stdout, exit 0.
  const badId = await runStopHook({ session_id: "../escape", stop_hook_active: false }, baseEnv)
  expect(badId.exitCode).toBe(0)
  expect(badId.stdout).toBe("")
  expect(badId.stderr).toStartWith("envoy: ")
  // Unparseable stdin: stderr line, empty stdout, exit 0.
  const badJson = await runStopHook("{not json", baseEnv)
  expect(badJson.exitCode).toBe(0)
  expect(badJson.stdout).toBe("")
  expect(badJson.stderr).toStartWith("envoy: ")
})

// Runs the exact Stop command from the built Codex plugin's `hooks/hooks.json` with PLUGIN_ROOT
// substituted, against distinct Claude and Codex envoy.json files, proving `--host codex` reads
// Codex's config rather than Claude Code's and prints Codex's `dispatch` MCP tool guidance.
test("the packed Codex Stop hook command queries Codex's envoy.json and prints MCP tool guidance", async () => {
  const scratch = makeScratch("packed-codex")
  const codexPluginDir = join(scratch, "codex-envoy")
  const build = Bun.spawn(
    [process.execPath, join(packageRoot, "scripts", "build.ts"), "--codex-out", codexPluginDir],
    { cwd: scratch, stdout: "pipe", stderr: "pipe" },
  )
  const buildResult = await hookOutcome(build, "scripts/build.ts --codex-out")
  expect({ exitCode: buildResult.exitCode, stderr: buildResult.stderr }).toEqual({
    exitCode: 0,
    stderr: "",
  })

  const hooksJson = JSON.parse(
    readFileSync(join(codexPluginDir, "hooks", "hooks.json"), "utf8"),
  ) as {
    hooks: { Stop?: { hooks: { command: string; timeout: number }[] }[] }
  }
  const stopEntries = (hooksJson.hooks.Stop ?? []).flatMap((group) => group.hooks)
  expect(stopEntries).toHaveLength(1)
  const stopEntry = stopEntries[0]
  expect(stopEntry).toBeDefined()
  if (stopEntry === undefined) throw new Error("expected one Stop entry in codex hooks.json")
  expect(stopEntry.timeout).toBe(20)
  expect(stopEntry.command).toContain(`\${PLUGIN_ROOT}`)
  expect(stopEntry.command).toContain("--host codex")

  const now = "2026-12-01T12:00:00.000Z"
  const codexSession = "codex-thread-99"
  const claudeStandin = serveDispatch(
    snapshotOf(codexSession, now, [openAsk("ask-wrong-host", 25 * 3600, now)]),
  )
  const codexStandin = serveDispatch(
    snapshotOf(codexSession, now, [openAsk("ask-codex-1", 25 * 3600, now)]),
  )

  // Claude Code reads `$CLAUDE_CONFIG_DIR/envoy.json`; Codex ignores `CLAUDE_CONFIG_DIR` and reads
  // `${XDG_CONFIG_HOME}/legion/envoy.json`.
  const claudeConfigDir = join(scratch, "claude-config")
  const xdgConfigHome = join(scratch, "xdg-config")
  mkdirSync(claudeConfigDir, { recursive: true })
  mkdirSync(join(xdgConfigHome, "legion"), { recursive: true })
  writeFileSync(
    join(claudeConfigDir, "envoy.json"),
    JSON.stringify({
      dispatch: { enabled: true, serverUrl: claudeStandin.base, token: CLAUDE_DISPATCH_TOKEN },
    }),
  )
  writeFileSync(
    join(xdgConfigHome, "legion", "envoy.json"),
    JSON.stringify({
      dispatch: { enabled: true, serverUrl: codexStandin.base, token: CODEX_DISPATCH_TOKEN },
    }),
  )

  const command = stopEntry.command.replaceAll(`\${PLUGIN_ROOT}`, codexPluginDir)
  const run = Bun.spawn(["/bin/sh", "-c", command], {
    env: {
      PATH: process.env["PATH"] ?? "",
      ...NO_TRANSPILER_CACHE,
      HOME: scratch,
      CLAUDE_CONFIG_DIR: claudeConfigDir,
      XDG_CONFIG_HOME: xdgConfigHome,
      DISPATCH_STATE_DIR: join(scratch, "state"),
    },
    stdin: new TextEncoder().encode(
      JSON.stringify({
        session_id: codexSession,
        cwd: scratch,
        hook_event_name: "Stop",
        stop_hook_active: false,
        turn_id: "turn-1",
        model: "gpt-5",
      }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  const outcome = await hookOutcome(run, "the packed Codex Stop hook")
  expect(outcome.exitCode).toBe(0)
  expect(outcome.stderr).toBe("")
  expect(claudeStandin.requests).toEqual([])
  expect(codexStandin.requests).toEqual([
    {
      path: `/api/v1/asks/open?author_session=${codexSession}`,
      authorization: `Bearer ${CODEX_DISPATCH_TOKEN}`,
      userAgent: `claude-envoy-hooks/${packageVersion}`,
    },
  ])
  const parsed = JSON.parse(outcome.stdout) as { decision: string; reason: string }
  expect(parsed.decision).toBe("block")
  expect(parsed.reason).toContain("1d 1h")
  expect(parsed.reason).toContain("ask-codex-1")
  expect(parsed.reason).toContain("`dispatch` tool")
  expect(parsed.reason).toContain("args: [")
})
