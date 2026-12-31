import { afterEach, beforeEach, expect, test } from "bun:test"
import { mkdtempSync, readFileSync, realpathSync, rmSync } from "node:fs"
import { chmod, mkdir, mkdtemp, readdir, readFile, realpath, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, relative, resolve } from "node:path"
import {
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins"
import { signedIn, writeSignIn } from "@legion/cipher-client/test/sign-ins"
import { TRADE_ATTEMPT_MS } from "@legion/cipher-client/token-client"
import { LIST_KEPT_CHANGING } from "@legion/envoy-client/dispatch-http"
import { shellQuote as shellWord } from "@legion/envoy-client/shell-quote"
import {
  askListResponse,
  askListThatKeepsMoving,
  askListThatStopsAfterAPage,
} from "@legion/envoy-client/test/ask-answers"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { refusingOrigin } from "@legion/test-fixtures/refused-port"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { version as codexPackageVersion } from "../codex/package.json" with { type: "json" }
import { READER_LOCK, READER_OUTCOME } from "../hooks/detached-reader"
import {
  JJ_BASE_CHAIN_TIMEOUT_MS,
  JJ_BASE_CHAIN_TIMEOUT_VARIABLE,
  OPEN_ASKS_TIMEOUT_MS,
  OPEN_ASKS_TIMEOUT_VARIABLE,
} from "../hooks/open-asks-bounds"
import { version as packageVersion } from "../package.json" with { type: "json" }
import { readForkedFrom, readSessionHandoff, sessionHandoffFile } from "../src/session-identity"
import { hostKillsWaitingHook, readerDone } from "./device-login-hooks"
import type { Census, TimedWait } from "./hook-timed-waits"
import { collected, rowStarted } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"
import { unresolvedNames } from "./unresolved-names"

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`
}

const hookEntry = resolve(import.meta.dir, "..", "hooks", "session-hook.ts")
const DISPATCH_TOKEN = fixtureSecret("dsp")

beforeEach(rowStarted, 150_000)

const hangingJjPidDirectories: string[] = []

afterEach(() => {
  for (const directory of hangingJjPidDirectories.splice(0)) {
    let pid = 0
    try {
      pid = Number(readFileSync(join(directory, "pid"), "utf8").trim())
    } catch {}
    if (Number.isInteger(pid) && pid > 0) {
      try {
        process.kill(pid, "SIGKILL")
      } catch {}
    }
    rmSync(directory, { recursive: true, force: true })
  }
}, 150_000)
const moduleDirectory = temporaryDirectories("claude-envoy-hook-module", { root: bunModuleRoot() })

async function exitOf(child: Subprocess, what: string, wrote: () => string): Promise<number> {
  try {
    return await settled(`${what}'s exit`, child.exited)
  } catch (error) {
    child.kill("SIGKILL")
    throw new Error(`${error instanceof Error ? error.message : String(error)}: ${wrote()}`, {
      cause: error,
    })
  }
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
  const exitCode = await exitOf(
    run,
    what,
    () =>
      `it wrote ${JSON.stringify(stdout.text())} to stdout, ${JSON.stringify(stderr.text())} to stderr`,
  )
  const [out, err] = await settled(
    `${what}'s stdout and stderr to end`,
    Promise.all([stdout.ended, stderr.ended]),
  )
  return { exitCode, stdout: out, stderr: err }
}

async function runHook(
  input: Record<string, unknown>,
  env: Record<string, string> & { readonly HOME: string },
  options: { readonly preload?: string | readonly string[] } = {},
): Promise<{ readonly exitCode: number; readonly stdout: string; readonly stderr: string }> {
  const preloading = [options.preload ?? []].flat().flatMap((file) => ["--preload", file])
  const run = Bun.spawn([process.execPath, ...preloading, hookEntry, "open-asks"], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: new TextEncoder().encode(JSON.stringify({ cwd: env.HOME, ...input })),
    stdout: "pipe",
    stderr: "pipe",
  })
  return hookOutcome(run, "the open-asks hook")
}

const hookInput = {
  session_id: "s-1",
  source: "startup",
  hook_event_name: "SessionStart",
}

test("summarises the session's open asks into context and records the session id for its Claude process", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-"))
  const requests: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      requests.push(
        `${request.headers.get("authorization")} ${new URL(request.url).pathname}?${new URL(request.url).searchParams}`,
      )
      return askListResponse(
        [
          {
            id: "ask-9",
            question: "Ship the bundle?",
            kind: "question",
            urgency: "med",
            created_at: "2026-09-14T00:00:00Z",
            priority: 1,
            issue: { key: "LEGION-9", title: "Bundle", assignee: null },
            waiting_on: "human",
          },
        ],
        new URL(request.url),
        "2026-09-14T00:00:00Z",
      )
    },
  })
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN,
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith(
      "Dispatch authored-ask summary:\n1 unanswered ask you authored",
    )
    expect(result.stdout).toContain("Ship the bundle?")
    expect(requests).toEqual([
      `Bearer ${DISPATCH_TOKEN} /api/v2/asks?author_session=s-1&sort=created_at&limit=200&offset=0`,
    ])
    expect(
      await readFile(
        join(scratch, "plugin-data", "sessions", String(process.pid), "session-id"),
        "utf8",
      ),
    ).toBe("s-1\n")
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

const codexHookEntry = resolve(import.meta.dir, "..", "hooks", "codex-hook.ts")

const SESSION_START_HOOKS = [
  {
    name: "the open-asks hook",
    program: "claude-envoy-hooks",
    version: packageVersion,
    args: [hookEntry, "open-asks"],
    input: (home: string) => ({ ...hookInput, cwd: home }),
    kill: "tree",
  },
  {
    name: "the Codex session-start hook",
    program: "codex-envoy-hooks",
    version: codexPackageVersion,
    args: [codexHookEntry, "session-start"],
    input: (home: string) => ({ session_id: "s-1", cwd: home }),
    kill: "group",
  },
] as const

test.each(SESSION_START_HOOKS.map((hook) => [hook.name, hook] as const))(
  "%s names itself to Dispatch as its program and release",
  async (name, { program, version, args, input }) => {
    const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-agent-"))
    const sent: { readonly path: string; readonly userAgent: string | null }[] = []
    const server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: (request) => {
        sent.push({
          path: new URL(request.url).pathname,
          userAgent: request.headers.get("user-agent"),
        })
        return askListResponse([], new URL(request.url), "2026-09-14T00:00:00Z")
      },
    })
    try {
      const result = await hookOutcome(
        Bun.spawn([process.execPath, ...args], {
          env: {
            PATH: process.env["PATH"] ?? "",
            ...NO_TRANSPILER_CACHE,
            HOME: scratch,
            CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
            DISPATCH_URL: server.url.origin,
            DISPATCH_TOKEN,
          },
          stdin: new TextEncoder().encode(JSON.stringify(input(scratch))),
          stdout: "pipe",
          stderr: "pipe",
        }),
        name,
      )

      expect(result.exitCode).toBe(0)
      expect(sent).toEqual([{ path: "/api/v2/asks", userAgent: `${program}/${version}` }])
    } finally {
      server.stop(true)
      await rm(scratch, { recursive: true, force: true })
    }
  },
)

async function startWith(
  { name, args, input }: (typeof SESSION_START_HOOKS)[number],
  list: (url: URL) => Response | Promise<Response>,
): Promise<{
  readonly exitCode: number
  readonly stdout: string
  readonly offsets: readonly (string | null)[]
  readonly census: Census
}> {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-pages-"))
  const record = join(scratch, "timed-waits.json")
  const offsets: (string | null)[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      const url = new URL(request.url)
      if (url.pathname !== "/api/v2/asks") return new Response("not found", { status: 404 })
      offsets.push(url.searchParams.get("offset"))
      return list(url)
    },
  })
  try {
    const { exitCode, stdout } = await hookOutcome(
      Bun.spawn([process.execPath, "--preload", timedWaitsPreload, ...args], {
        env: {
          PATH: process.env["PATH"] ?? "",
          ...NO_TRANSPILER_CACHE,
          HOME: scratch,
          CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
          DISPATCH_URL: server.url.origin,
          DISPATCH_TOKEN,
          HOOK_TIMED_WAITS: record,
        },
        stdin: new TextEncoder().encode(JSON.stringify(input(scratch))),
        stdout: "pipe",
        stderr: "pipe",
      }),
      name,
    )
    return { exitCode, stdout, offsets, census: JSON.parse(await readFile(record, "utf8")) }
  } finally {
    await server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
}

test.each(SESSION_START_HOOKS.map((hook) => [hook.name, hook] as const))(
  "%s starts the session, and says why it has no summary, when the open asks move in each of three readings",
  async (_name, hook) => {
    const started = await startWith(hook, askListThatKeepsMoving("2026-09-14T00:00:00Z"))

    expect(started.exitCode).toBe(0)
    expect(started.offsets).toEqual(["0", "199", "0", "199", "0", "199"])
    expect(started.stdout).toContain(
      `Dispatch authored-ask summary unavailable: ${LIST_KEPT_CHANGING}\n`,
    )
    expect(started.stdout).not.toContain("unanswered ask")
  },
)

test.each(SESSION_START_HOOKS.map((hook) => [hook.name, hook] as const))(
  "%s holds all the pages of the open asks to one limit",
  async (_name, hook) => {
    const started = await startWith(hook, askListThatStopsAfterAPage("2026-09-14T00:00:00Z"))

    expect(started.exitCode).toBe(0)
    expect(started.offsets).toEqual(["0", "199"])
    expect(started.stdout).toContain("Dispatch authored-ask summary unavailable: ")
    expect(started.stdout).not.toContain("unanswered ask")
    const [limit, ...within] = started.census.waits.filter(
      (wait) => wait.kind === "AbortSignal.timeout",
    )
    if (limit === undefined) throw new Error("the hook set no limit on its reads")
    expect(limit.outcome).toBe("fired")
    expect(limit.ms).toBeLessThanOrEqual(OPEN_ASKS_TIMEOUT_MS)
    const end = limit.armedAt + limit.ms
    expect(within.filter((wait) => wait.armedAt + wait.ms > end)).toEqual([])
  },
)

test.each(SESSION_START_HOOKS.map((hook) => [hook.name, hook] as const))(
  "%s sends the broker nothing, and its host's kill while it waits on the reader leaves the device login whole",
  async (name, { args, input, kill }) => {
    const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-reader-"))
    const dispatch = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: () => new Response("not found", { status: 404 }),
    })
    try {
      await hostKillsWaitingHook({
        name,
        args,
        input: input(scratch),
        scratch,
        dispatchUrl: dispatch.url.origin,
        session: "s-1",
        kill,
      })
    } finally {
      dispatch.stop(true)
      await rm(scratch, { recursive: true, force: true })
    }
  },
)

test("the open-asks hook whose read uses the device login prints its summary line and exits 0 where the reader cannot run", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-reader-error-"))
  try {
    const stateFile = join(scratch, "state-is-a-file")
    await writeFile(stateFile, "")
    const result = await runHook(hookInput, {
      HOME: scratch,
      DISPATCH_STATE_DIR: stateFile,
      DISPATCH_URL: "http://127.0.0.1:9",
      AGENT_SECRETS_URL: "http://127.0.0.1:9",
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      AGENT_SECRETS_DEVICE_LOGIN_FILE: join(scratch, "legion", "device-login.json"),
    })
    expect({
      exitCode: result.exitCode,
      line: result.stdout.startsWith("Dispatch authored-ask summary unavailable: "),
    }).toEqual({ exitCode: 0, line: true })
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

const readerTimeoutDirectory = temporaryDirectories("claude-envoy-hook-reader-timeout")

test("the open-asks hook reports when its detached read reaches the deadline", async () => {
  const scratch = readerTimeoutDirectory("held-reader")
  const state = join(scratch, "state")
  const directory = join(state, "sessions", hookInput.session_id)
  await mkdir(directory, { recursive: true })
  await writeFile(join(directory, READER_LOCK), String(process.pid))
  const origin = refusingOrigin()
  const result = await runHook(hookInput, {
    HOME: scratch,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: origin,
    AGENT_SECRETS_URL: origin,
    AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
    AGENT_SECRETS_DEVICE_LOGIN_FILE: join(scratch, "legion", "device-login.json"),
    [OPEN_ASKS_TIMEOUT_VARIABLE]: "1",
  })
  expect(result.exitCode).toBe(0)
  expect(result.stdout).toMatch(
    /^Dispatch authored-ask summary unavailable: .* had not finished \d+ ms after the hook started/,
  )
})

test("the open-asks hook takes no open asks a reader read before the hook started", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-reader-stale-"))
  const state = join(scratch, "state")
  const askOf = (question: string) => ({
    id: "ask-9",
    issue: { key: "LEGION-9", title: "Bundle", assignee: null },
    question,
    kind: "question",
    urgency: "med",
    created_at: "2026-09-12T00:00:00Z",
    priority: 1,
    waiting_on: "human",
  })
  const dispatch = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      const { pathname } = new URL(request.url)
      if (pathname === "/api/v2/asks") {
        return askListResponse(
          [askOf("Asked after the hook started?")],
          new URL(request.url),
          new Date().toISOString(),
        )
      }
      if (pathname === "/api/v1/agents/s-1/answers") {
        return Response.json({
          session_id: "s-1",
          since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
          total: 0,
          items: [],
        })
      }
      return new Response("not found", { status: 404 })
    },
  })
  const broker = stubDeviceLoginBroker()
  try {
    const login = join(scratch, "legion", "device-login.json")
    await writeDeviceLoginFile(login, broker.url)
    const dispatchUrl = dispatch.url.origin
    const directory = join(state, "sessions", "s-1")
    await mkdir(directory, { recursive: true, mode: 0o700 })
    const planted = Date.now()
    await writeFile(
      join(directory, READER_OUTCOME),
      JSON.stringify({
        finished_at: planted + 60_000,
        dispatch_url: dispatchUrl,
        text: null,
        open_asks: {
          snapshot: {
            as_of: new Date(planted).toISOString(),
            count: 1,
            asks: [
              {
                ...askOf("Asked before the hook started?"),
                ref: "/issues/LEGION-9/asks/ask-9",
                age_seconds: 86_400,
                owner: { issue: { key: "LEGION-9", title: "Bundle", assignee: null } },
              },
            ],
          },
          as_of: null,
          started_at: planted - 60_000,
        },
      }),
      { mode: 0o600 },
    )
    const result = await runHook(
      hookInput,
      {
        HOME: scratch,
        DISPATCH_STATE_DIR: state,
        DISPATCH_URL: dispatchUrl,
        AGENT_SECRETS_URL: broker.url,
        AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
        AGENT_SECRETS_DEVICE_LOGIN_FILE: login,
      },
      { preload: join(import.meta.dir, "await-detached-reader.ts") },
    )
    await readerDone(state, "s-1")
    expect(result.exitCode).toBe(0)
    expect(result.stdout).toContain("Asked after the hook started?")
    expect(result.stdout).not.toContain("Asked before the hook started?")
  } finally {
    broker.stop()
    dispatch.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("under a token that carries a cut, an ask whose person the answer left out is asked of a person left out at the cut", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-cut-"))
  const cut = "2026-09-13T00:00:00.000000Z"
  const requests: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      requests.push(`${new URL(request.url).pathname}?${new URL(request.url).searchParams}`)
      return askListResponse(
        [
          {
            id: "ask-9",
            question: "Ship the bundle?",
            kind: "question",
            urgency: "med",
            created_at: "2026-09-12T00:00:00Z",
            priority: 1,
            issue: { key: "LEGION-9", title: "Bundle", assignee: null },
            waiting_on: "human",
          },
        ],
        new URL(request.url),
        cut,
        ["/items/*/waiting_on_person"],
      )
    },
  })
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN,
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith(
      "Dispatch authored-ask summary:\n1 unanswered ask you authored",
    )
    expect(result.stdout).toContain(`· asked of (left out at ${cut}) · Ship the bundle? ·`)
    expect(result.stdout).not.toContain("asked of nobody")
    expect(requests).toEqual(["/api/v2/asks?author_session=s-1&sort=created_at&limit=200&offset=0"])
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a summary larger than a pipe holds arrives whole before the hook ends its process", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-large-"))
  const asks = Array.from({ length: 2_000 }, (_, index) => ({
    id: `ask-${index}`,
    question: `Ship part ${index} of the large summary, ${"long ".repeat(200)}?`,
    kind: "question",
    urgency: "med",
    created_at: "2026-09-14T00:00:00Z",
    priority: 1,
    issue: { key: "LEGION-9", title: "Bundle", assignee: null },
    waiting_on: "human",
  }))
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => askListResponse(asks, new URL(request.url), "2026-09-14T00:00:00Z"),
  })
  try {
    const run = Bun.spawn([process.execPath, hookEntry, "open-asks"], {
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        HOME: scratch,
        CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
        DISPATCH_URL: server.url.origin,
        DISPATCH_TOKEN,
      },
      stdin: new TextEncoder().encode(JSON.stringify({ cwd: scratch, ...hookInput })),
      stdout: "pipe",
      stderr: "pipe",
    })
    const stderr = collected(run.stderr)
    const read = (async () => {
      let text = ""
      const decoder = new TextDecoder()
      for await (const chunk of run.stdout) {
        text += decoder.decode(chunk, { stream: true })
        await Bun.sleep(5)
      }
      return text + decoder.decode()
    })()
    const exitCode = await exitOf(run, "the open-asks hook", () => stderr.text())
    const stdout = await settled("the open-asks hook's large summary to finish draining", read)

    expect(exitCode).toBe(0)
    expect(Buffer.byteLength(stdout)).toBeGreaterThan(2_000_000)
    expect(stdout.match(/Ship part \d+ of the large summary/g)?.length).toBe(asks.length)
    expect(stdout).toContain("Ship part 1999 of the large summary")
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("reports an unreachable Dispatch as unavailable, still exits 0, and still records the session id", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-down-"))
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      DISPATCH_URL: refusingOrigin(),
      DISPATCH_TOKEN,
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith("Dispatch authored-ask summary unavailable: ")
    expect(result.stdout).toContain("ECONNREFUSED")
    expect(
      await readFile(
        join(scratch, "plugin-data", "sessions", String(process.pid), "session-id"),
        "utf8",
      ),
    ).toBe("s-1\n")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("names an unreachable Dispatch whose password holds an '@' by no part of the password", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-at-"))
  const tail = `Tail${crypto.randomUUID().slice(0, 8)}`
  try {
    const names = await unresolvedNames(moduleDirectory("unresolved-names"))
    const result = await runHook(
      hookInput,
      {
        HOME: scratch,
        CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
        DISPATCH_URL: `https://user-7f2a:p@ssword${tail}.invalid`,
        DISPATCH_TOKEN,
      },
      { preload: names.preload },
    )

    expect(await names.asked()).toEqual([`ssword${tail}.invalid`.toLowerCase()])
    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith(
      "Dispatch authored-ask summary unavailable: Dispatch at the configured Dispatch URL (not printed: it carries a credential or is not a plain http(s) URL) is unreachable: ",
    )
    for (const text of [result.stdout, result.stderr]) {
      expect(text.toLowerCase()).not.toContain(tail.toLowerCase())
    }
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a SessionStart of a fork names the session it came from for the channel server, and one of a /clear names none", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-fork-"))
  const pluginData = join(scratch, "plugin-data")
  const file = sessionHandoffFile(pluginData, process.pid)
  const start = async (session: string, source: string): Promise<number> => {
    const input = { ...hookInput, session_id: session, source }
    return (await runHook(input, { HOME: scratch, CLAUDE_PLUGIN_DATA: pluginData })).exitCode
  }
  try {
    expect(await start("s-1", "startup")).toBe(0)
    expect(await start("s-fork", "fork")).toBe(0)
    expect(await readSessionHandoff(file)).toBe("s-fork")
    expect(await readForkedFrom(file, "s-fork")).toEqual(["s-1"])

    expect(await start("s-cleared", "clear")).toBe(0)
    expect(await readSessionHandoff(file)).toBe("s-cleared")
    expect(await readForkedFrom(file, "s-cleared")).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a SessionStart carrying a session title records it, and one carrying none removes it", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-title-"))
  const pluginData = join(scratch, "plugin-data")
  const titleFile = join(pluginData, "titles", "s-1.txt")
  try {
    const named = await runHook(
      { ...hookInput, session_title: "review the listener" },
      { HOME: scratch, CLAUDE_PLUGIN_DATA: pluginData },
    )

    expect(named.exitCode).toBe(0)
    expect(await readFile(titleFile, "utf8")).toBe("review the listener\n")

    const unnamed = await runHook(hookInput, { HOME: scratch, CLAUDE_PLUGIN_DATA: pluginData })

    expect(unnamed.exitCode).toBe(0)
    expect(await readdir(join(pluginData, "titles"))).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("adds nothing to context when Dispatch is not configured", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-off-"))
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toBe("")
    expect(
      await readFile(
        join(scratch, "plugin-data", "sessions", String(process.pid), "session-id"),
        "utf8",
      ),
    ).toBe("s-1\n")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

// If this test fails because it is brittle, delete it.
test("summarises a missing Claude profile file with where its unread old file belongs", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-profile-off-"))
  const configDirectory = join(scratch, "claude-config")
  const old = join(scratch, ".config", "opencode", "envoy.json")
  await mkdir(configDirectory)
  await mkdir(join(scratch, ".config", "opencode"), { recursive: true })
  await writeFile(
    old,
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: "old-token",
      },
    }),
  )
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_CONFIG_DIR: configDirectory,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
    })
    const chosen = join(configDirectory, "envoy.json")

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toBe(
      `Dispatch authored-ask summary unavailable: no envoy.json at ${chosen}: Dispatch is off; ${old} is not read for this profile; copy or link it to ${chosen}, or write that file\n`,
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

// If this test fails because it is brittle, delete it.
test("a DISPATCH_TOKEN_FILE with no DISPATCH_URL names the lost URL and still where the old file belongs", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-lost-url-"))
  const configDirectory = join(scratch, "claude-config")
  const old = join(scratch, ".config", "opencode", "envoy.json")
  const tokenFile = join(scratch, "DISPATCH_TOKEN")
  await mkdir(configDirectory)
  await mkdir(join(scratch, ".config", "opencode"), { recursive: true })
  await writeFile(old, JSON.stringify({ dispatch: { serverUrl: "https://old.dispatch.example" } }))
  await writeFile(tokenFile, `${fixtureSecret("pointer")}\n`)
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_CONFIG_DIR: configDirectory,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      DISPATCH_TOKEN_FILE: tokenFile,
    })
    const chosen = join(configDirectory, "envoy.json")

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toBe(
      `Dispatch authored-ask summary unavailable: DISPATCH_TOKEN_FILE is set and DISPATCH_URL is not, so Dispatch is off: this shell lost the DISPATCH_URL it started with. Export DISPATCH_URL again, set to the Dispatch server that token is for; ${old} is not read for this profile; copy or link it to ${chosen}, or write that file\n`,
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("says nothing of the unread old user file when a checkout's enabled: false turns Dispatch off", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-checkout-off-"))
  const checkout = join(scratch, "checkout")
  const old = join(scratch, ".config", "opencode", "envoy.json")
  await mkdir(join(checkout, ".envoy"), { recursive: true })
  await writeFile(
    join(checkout, ".envoy", "envoy.json"),
    JSON.stringify({ dispatch: { enabled: false } }),
  )
  await mkdir(join(scratch, ".config", "opencode"), { recursive: true })
  await writeFile(
    old,
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: "old-token",
      },
    }),
  )
  try {
    const result = await runHook({ ...hookInput, cwd: checkout }, { HOME: scratch })
    expect(result.exitCode).toBe(0)
    expect(result.stdout).toBe("")

    await rm(old)
    const withoutOld = await runHook({ ...hookInput, cwd: checkout }, { HOME: scratch })
    expect(withoutOld.exitCode).toBe(0)
    expect(withoutOld.stdout).toBe(result.stdout)
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("names a checkout's unread .opencode/envoy.json and still summarises the asks from the user file's server", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-old-checkout-"))
  const checkout = join(scratch, "checkout")
  const old = join(checkout, ".opencode", "envoy.json")
  const checkoutToken = fixtureSecret("dsp")
  const requests: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      requests.push(`${request.headers.get("authorization")} ${new URL(request.url).pathname}`)
      return askListResponse([], new URL(request.url), "2026-09-14T00:00:00Z")
    },
  })
  await mkdir(join(scratch, ".config", "legion"), { recursive: true })
  await writeFile(
    join(scratch, ".config", "legion", "envoy.json"),
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: server.url.origin,
        token: DISPATCH_TOKEN,
      },
    }),
  )
  await mkdir(join(checkout, ".opencode"), { recursive: true })
  await writeFile(
    old,
    JSON.stringify({
      dispatch: { enabled: true, serverUrl: "http://127.0.0.1:1", token: checkoutToken },
    }),
  )
  const rename = `envoy: ${old} is not read: mkdir -p ${shellWord(join(checkout, ".envoy"))} && mv ${shellWord(old)} ${shellWord(join(checkout, ".envoy", "envoy.json"))}\n`
  try {
    const result = await runHook(
      { ...hookInput, cwd: checkout },
      { HOME: scratch, CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data") },
    )

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith(`${rename}Dispatch authored-ask summary:\n`)
    expect(result.stdout.split(rename)).toHaveLength(2)
    expect(requests).toEqual([`Bearer ${DISPATCH_TOKEN} /api/v2/asks`])

    await rm(join(scratch, ".config", "legion", "envoy.json"))
    const off = await runHook(
      { ...hookInput, cwd: checkout },
      { HOME: scratch, CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data") },
    )
    expect(off.exitCode).toBe(0)
    expect(off.stdout).toBe(rename)
    expect(requests).toHaveLength(1)
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("names Claude Code as the dispatch host and hands on the session's envoy.json in CLAUDE_ENV_FILE, after whatever other hooks wrote", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-env-"))
  const envFile = join(scratch, "session-env.sh")
  await writeFile(envFile, "export FROM_ANOTHER_HOOK=1\n")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
    })

    expect(result.exitCode).toBe(0)
    expect(await readFile(envFile, "utf8")).toBe(
      [
        "export FROM_ANOTHER_HOOK=1",
        "export DISPATCH_HOST=claude",
        `export ENVOY_CONFIG_FILE=${shellQuote(`${scratch}/.config/legion/envoy.json`)}`,
        "",
      ].join("\n"),
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("hands on the CLAUDE_CONFIG_DIR envoy.json, single-quoted so the shell reads the path as written", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-config-"))
  const configDirectory = join(scratch, "it's claude")
  await mkdir(configDirectory)
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_CONFIG_DIR: configDirectory,
      CLAUDE_ENV_FILE: envFile,
    })

    expect(result.exitCode).toBe(0)
    const file = join(configDirectory, "envoy.json")
    expect(await readFile(envFile, "utf8")).toBe(
      `export DISPATCH_HOST=claude\nexport ENVOY_CONFIG_FILE=${shellQuote(file)}\n`,
    )
    const sourced = Bun.spawnSync([
      "bash",
      "-c",
      `. "$1"; printf %s "$ENVOY_CONFIG_FILE"`,
      "-",
      envFile,
    ])
    expect(sourced.stdout.toString()).toBe(file)
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("reads and hands on Claude Code's own envoy.json, never the ENVOY_CONFIG_FILE or omp profile it inherited", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-harness-"))
  const requests: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      const url = new URL(request.url)
      requests.push(`${request.headers.get("authorization")} ${url.pathname}?${url.searchParams}`)
      return askListResponse([], new URL(request.url), "2026-09-14T00:00:00Z")
    },
  })
  const configDirectory = join(scratch, "claude-config")
  await mkdir(configDirectory)
  await writeFile(
    join(configDirectory, "envoy.json"),
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: server.url.origin,
        token: DISPATCH_TOKEN,
      },
    }),
  )
  const decoy = join(scratch, "decoy")
  await mkdir(decoy)
  await writeFile(join(decoy, "envoy.json"), "{not json")
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      CLAUDE_CONFIG_DIR: configDirectory,
      ENVOY_CONFIG_FILE: join(decoy, "envoy.json"),
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: decoy,
    })

    expect(result.exitCode).toBe(0)
    expect(requests).toEqual([
      `Bearer ${DISPATCH_TOKEN} /api/v2/asks?author_session=s-1&sort=created_at&limit=200&offset=0`,
    ])
    expect(await readFile(envFile, "utf8")).toContain(
      `export ENVOY_CONFIG_FILE=${shellQuote(join(configDirectory, "envoy.json"))}`,
    )
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("with a relative XDG_CONFIG_HOME, hands on no envoy.json, says why Dispatch is unavailable, and still exits 0", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-xdg-"))
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      XDG_CONFIG_HOME: "relative/config",
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
    })

    expect(result.exitCode).toBe(0)
    expect(await readFile(envFile, "utf8")).toBe("export DISPATCH_HOST=claude\n")
    expect(result.stdout).toBe(
      "Dispatch authored-ask summary unavailable: XDG_CONFIG_HOME is relative/config, which is not an absolute path\n",
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("writes the host and envoy.json lines once however many SessionStarts write the same env file", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-env-twice-"))
  const envFile = join(scratch, "session-env.sh")
  await writeFile(envFile, "export FROM_ANOTHER_HOOK=1\n")
  try {
    const env = {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
    }
    expect((await runHook(hookInput, env)).exitCode).toBe(0)
    expect((await runHook(hookInput, env)).exitCode).toBe(0)
    expect(await readFile(envFile, "utf8")).toBe(
      [
        "export FROM_ANOTHER_HOOK=1",
        "export DISPATCH_HOST=claude",
        `export ENVOY_CONFIG_FILE=${shellQuote(`${scratch}/.config/legion/envoy.json`)}`,
        "",
      ].join("\n"),
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("writes no environment line anywhere when Claude Code names no env file", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-no-env-"))
  const envFile = join(scratch, "session-env.sh")
  await writeFile(envFile, "export FROM_ANOTHER_HOOK=1\n")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).not.toContain("DISPATCH_HOST")
    expect(result.stdout).not.toContain("ENVOY_CONFIG_FILE")
    expect(await readFile(envFile, "utf8")).toBe("export FROM_ANOTHER_HOOK=1\n")
    const written = (await readdir(scratch)).filter((entry) => entry !== ".bun").sort()
    expect(written).toEqual(["plugin-data", "session-env.sh"])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

async function jjDirectory(scratch: string, body: string): Promise<string> {
  const bin = join(scratch, "bin")
  await mkdir(bin, { recursive: true })
  const jj = join(bin, "jj")
  await writeFile(jj, `#!/bin/sh\n${body}\n`)
  await chmod(jj, 0o755)
  return bin
}

async function hangingJjDirectory(scratch: string): Promise<string> {
  const pidDirectory = mkdtempSync(join(tmpdir(), "claude-envoy-hook-jj-pid-"))
  hangingJjPidDirectories.push(pidDirectory)
  const pidFile = join(pidDirectory, "pid")
  return jjDirectory(scratch, `echo $$ > ${shellQuote(pidFile)} && exec sleep 600`)
}

function openAsksServer() {
  return Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => askListResponse([], new URL(request.url), "2026-09-14T00:00:00Z"),
  })
}

function unscopedTable(role?: string, email?: string): string {
  const withRole = role !== undefined
  return [
    "[templates]",
    `commit_trailers = '"Omp-Session: s-1${withRole ? `\\nLegion-Role: ${role}` : ""}"'`,
    "revert_description = '''",
    "concat(",
    `  'Revert "' ++ description.first_line() ++ '"' ++ "\\n",`,
    `  "\\n",`,
    `  "This reverts commit " ++ commit_id ++ ".\\n",`,
    `  "\\n",`,
    `  "Omp-Session: s-1\\n",`,
    ...(withRole ? [`  "Legion-Role: ${role}\\n",`] : []),
    ")",
    "'''",
    "duplicate_description = '''",
    "concat(",
    "  description,",
    email === undefined
      ? '  if(description && trailers.any(|t| t.key() == "Legion-Role"), concat('
      : `  if(description && (trailers.any(|t| t.key() == "Legion-Role") || author.email() == "${email}"), concat(`,
    `    if(!trailers, "\\n"),`,
    `    if(!trailers.any(|t| t.key() == "Omp-Session" && t.value() == "s-1"), "Omp-Session: s-1\\n"),`,
    ...(withRole
      ? [
          `    if(!trailers.any(|t| t.key() == "Legion-Role" && t.value() == "${role}"), "Legion-Role: ${role}\\n"),`,
        ]
      : []),
    "  )),",
    ")",
    "'''",
    "",
  ].join("\n")
}

// If this test fails because it is brittle, delete it.
test("writes the pane's attribution overlay and exports the chain layering it over jj's own config", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const workspace = join(scratch, "workspace")
  await mkdir(join(workspace, ".jj", "repo"), { recursive: true })
  const userConfig = join(scratch, "jj-user.toml")
  const bin = await jjDirectory(scratch, `printf '%s\\n' ${shellQuote(userConfig)}`)
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
      LEGION_ISSUE_TRAILER: "ACME-7",
      LEGION_WORKSPACE: workspace,
    })

    expect(result.exitCode).toBe(0)
    const overlay = join(stateDir, "omp-attribution-s-1.toml")
    expect(await readFile(envFile, "utf8")).toBe(
      [
        "export DISPATCH_HOST=claude",
        `export ENVOY_CONFIG_FILE=${shellQuote(`${scratch}/.config/legion/envoy.json`)}`,
        `export JJ_CONFIG=${shellQuote(`${userConfig}:${overlay}`)}`,
        "",
      ].join("\n"),
    )
    expect(await readFile(overlay, "utf8")).toBe(
      unscopedTable() +
        `\n[[--scope]]\n--when.repositories = [${JSON.stringify(await realpath(join(workspace, ".jj", "repo")))}]\n` +
        `[--scope.templates]\ncommit_trailers = '"Omp-Session: s-1\\nDispatch: ACME-7"'\n`,
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("writes the pane's role after the session line, in the unscoped table and the scoped one", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-role-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const workspace = join(scratch, "workspace")
  await mkdir(join(workspace, ".jj", "repo"), { recursive: true })
  const userConfig = join(scratch, "jj-user.toml")
  const bin = await jjDirectory(scratch, `printf '%s\\n' ${shellQuote(userConfig)}`)
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
      LEGION_ISSUE_TRAILER: "ACME-7",
      LEGION_WORKSPACE: workspace,
      LEGION_ROLE: "implementer",
    })

    expect(result.exitCode).toBe(0)
    const overlay = join(stateDir, "omp-attribution-s-1.toml")
    expect(await readFile(envFile, "utf8")).toContain(
      `export JJ_CONFIG=${shellQuote(`${userConfig}:${overlay}`)}\n`,
    )
    expect(await readFile(overlay, "utf8")).toBe(
      unscopedTable("implementer") +
        `\n[[--scope]]\n--when.repositories = [${JSON.stringify(await realpath(join(workspace, ".jj", "repo")))}]\n[--scope.templates]\n` +
        `commit_trailers = '"Omp-Session: s-1\\nLegion-Role: implementer\\nDispatch: ACME-7"'\n`,
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("writes the pane's JJ_EMAIL into the duplicate template's author test", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-email-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const userConfig = join(scratch, "jj-user.toml")
  const bin = await jjDirectory(scratch, `printf '%s\\n' ${shellQuote(userConfig)}`)
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
      LEGION_ROLE: "implementer",
      JJ_EMAIL: "pane@example.invalid",
    })

    expect(result.exitCode).toBe(0)
    const overlay = join(stateDir, "omp-attribution-s-1.toml")
    expect(await readFile(envFile, "utf8")).toContain(
      `export JJ_CONFIG=${shellQuote(`${userConfig}:${overlay}`)}\n`,
    )
    expect(await readFile(overlay, "utf8")).toBe(
      unscopedTable("implementer", "pane@example.invalid"),
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("writes the session line alone when the pane names no workspace", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-no-ws-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const userConfig = join(scratch, "jj-user.toml")
  const bin = await jjDirectory(scratch, `printf '%s\\n' ${shellQuote(userConfig)}`)
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
      LEGION_ISSUE_TRAILER: "ACME-7",
    })

    expect(result.exitCode).toBe(0)
    expect(await readFile(join(stateDir, "omp-attribution-s-1.toml"), "utf8")).toBe(unscopedTable())
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("writes the session line alone when the daemon named no issue key", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-no-key-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const userConfig = join(scratch, "jj-user.toml")
  const bin = await jjDirectory(scratch, `printf '%s\\n' ${shellQuote(userConfig)}`)
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
    })

    expect(result.exitCode).toBe(0)
    const overlay = join(stateDir, "omp-attribution-s-1.toml")
    expect(await readFile(envFile, "utf8")).toContain(
      `export JJ_CONFIG=${shellQuote(`${userConfig}:${overlay}`)}\n`,
    )
    expect(await readFile(overlay, "utf8")).toBe(unscopedTable())
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("writes no overlay and no JJ_CONFIG for a session that is no Legion pane", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-off-"))
  const bin = await jjDirectory(
    scratch,
    `printf '%s\\n' ${shellQuote(join(scratch, "jj-user.toml"))}`,
  )
  const envFile = join(scratch, "session-env.sh")
  const server = openAsksServer()
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN,
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith("Dispatch authored-ask summary:\n")
    expect(await readFile(envFile, "utf8")).toBe(
      [
        "export DISPATCH_HOST=claude",
        `export ENVOY_CONFIG_FILE=${shellQuote(`${scratch}/.config/legion/envoy.json`)}`,
        "",
      ].join("\n"),
    )
    const written = (await readdir(scratch)).filter((entry) => entry !== ".bun").sort()
    expect(written).toEqual(["bin", "plugin-data", "session-env.sh"])
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("keeps one JJ_CONFIG export, naming the chain this run resolved, when the same id runs again", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-twice-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const userConfig = join(scratch, "jj-user.toml")
  const laterConfig = join(scratch, "jj-user-later.toml")
  const bin = await jjDirectory(scratch, `printf '%s\\n' ${shellQuote(userConfig)}`)
  const laterBin = await jjDirectory(
    join(scratch, "later"),
    `printf '%s\\n' ${shellQuote(laterConfig)}`,
  )
  const envFile = join(scratch, "session-env.sh")
  await writeFile(envFile, "export FROM_ANOTHER_HOOK=1\n")
  try {
    const env = {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
    }
    expect((await runHook(hookInput, env)).exitCode).toBe(0)
    expect(
      (await runHook(hookInput, { ...env, PATH: `${laterBin}:${process.env["PATH"] ?? ""}` }))
        .exitCode,
    ).toBe(0)

    expect(await readFile(envFile, "utf8")).toBe(
      [
        "export FROM_ANOTHER_HOOK=1",
        "export DISPATCH_HOST=claude",
        `export ENVOY_CONFIG_FILE=${shellQuote(`${scratch}/.config/legion/envoy.json`)}`,
        `export JJ_CONFIG=${shellQuote(`${laterConfig}:${join(stateDir, `omp-attribution-${hookInput.session_id}.toml`)}`)}`,
        "",
      ].join("\n"),
    )
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("single-quotes the chain, so a shell sourcing the file reads a state directory path whole", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-quoted-"))
  const stateDir = join(scratch, "it's a state dir")
  await mkdir(stateDir)
  const userConfig = join(scratch, "jj-user.toml")
  const bin = await jjDirectory(scratch, `printf '%s\\n' ${shellQuote(userConfig)}`)
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
    })

    expect(result.exitCode).toBe(0)
    const overlay = join(stateDir, "omp-attribution-s-1.toml")
    const sourced = Bun.spawnSync(["bash", "-c", `. "$1"; printf %s "$JJ_CONFIG"`, "-", envFile])
    expect(sourced.stdout.toString()).toBe(`${userConfig}:${overlay}`)
    expect(await readFile(overlay, "utf8")).toBe(unscopedTable())
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

// If this test fails because it is brittle, delete it.
test("gives up on a jj that never answers, keeping the other exports and the summary", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-hangs-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const late = join(scratch, "jj-user.toml")
  const answersAfter = (4 * JJ_BASE_CHAIN_TIMEOUT_MS) / 1000
  const bin = await jjDirectory(
    scratch,
    `sleep ${answersAfter}; printf '%s\\n' ${shellQuote(late)}`,
  )
  const envFile = join(scratch, "session-env.sh")
  const server = openAsksServer()
  try {
    const result = await runHook(hookInput, {
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
      LEGION_ISSUE_TRAILER: "ACME-7",
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN,
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith("Dispatch authored-ask summary:\n")
    expect(await readFile(envFile, "utf8")).toBe(
      [
        "export DISPATCH_HOST=claude",
        `export ENVOY_CONFIG_FILE=${shellQuote(`${scratch}/.config/legion/envoy.json`)}`,
        "",
      ].join("\n"),
    )
    expect(await readdir(stateDir)).toEqual([])
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("keeps the session's own export when a later run of the same id has no jj to answer", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-jj-resume-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const userConfig = join(scratch, "jj-user.toml")
  const envFile = join(scratch, "session-env.sh")
  try {
    const env = (bin: string) => ({
      HOME: scratch,
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
      CLAUDE_ENV_FILE: envFile,
      LEGION_STATE_DIR: stateDir,
      LEGION_ISSUE_TRAILER: "ACME-7",
    })
    const overlay = join(stateDir, "omp-attribution-s-1.toml")
    const working = await jjDirectory(
      join(scratch, "working"),
      `printf '%s\\n' ${shellQuote(userConfig)}`,
    )
    expect((await runHook(hookInput, env(working))).exitCode).toBe(0)
    expect(await readFile(envFile, "utf8")).toContain(
      `export JJ_CONFIG=${shellQuote(`${userConfig}:${overlay}`)}\n`,
    )

    const hanging = await hangingJjDirectory(join(scratch, "hanging"))
    expect((await runHook(hookInput, env(hanging))).exitCode).toBe(0)

    expect(await readFile(envFile, "utf8")).toBe(
      [
        "export DISPATCH_HOST=claude",
        `export ENVOY_CONFIG_FILE=${shellQuote(`${scratch}/.config/legion/envoy.json`)}`,
        `export JJ_CONFIG=${shellQuote(`${userConfig}:${overlay}`)}`,
        "",
      ].join("\n"),
    )
    expect(await readdir(stateDir)).toEqual(["omp-attribution-s-1.toml"])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

const timedWaitsPreload = resolve(import.meta.dir, "hook-timed-waits.ts")
const repositoryRoot = resolve(import.meta.dir, "..", "..", "..")

type CensusEntry = {
  readonly file: string
  readonly kind: string
  readonly command?: string
  readonly cut?: true
} & ({ readonly ms: number } | { readonly atMost: number; readonly inside?: CensusEntry })

function madeIn(wait: TimedWait): string {
  const path = /\(?(\/[^():]+):\d+:\d+\)?$/.exec(wait.at)?.[1]
  if (path === undefined) return wait.at
  let real = path
  try {
    real = realpathSync(path)
  } catch {}
  return relative(realpathSync(repositoryRoot), real)
}

function censusKey(entry: CensusEntry): string {
  const bound =
    "ms" in entry
      ? `${entry.ms} ms`
      : `at most ${entry.atMost} ms${entry.inside === undefined ? "" : ` inside (${censusKey(entry.inside)})`}`
  const cut = entry.cut === true ? ", cut at the exit" : ""
  return `${entry.kind}${entry.command === undefined ? "" : ` ${entry.command}`} ${bound} in ${entry.file}${cut}`
}

async function runToItsTimedWaits(
  scratch: string,
  env: Record<string, string> & { readonly HOME: string },
  expected: readonly CensusEntry[],
  ceilings: {
    readonly zeroLengthTimers: number
    readonly clockReads: number
    readonly cpuMs: number
  },
  preloads: readonly string[] = [],
  input: Record<string, unknown> = hookInput,
): Promise<{
  readonly exitCode: number
  readonly stdout: string
  readonly stderr: string
  readonly census: Census
}> {
  const record = join(scratch, "timed-waits.json")
  const result = await runHook(
    input,
    { ...env, HOOK_TIMED_WAITS: record },
    { preload: [timedWaitsPreload, ...preloads] },
  )
  const recorded = await readFile(record, "utf8").catch((error: unknown) => {
    throw new Error(
      `the hook, exit ${result.exitCode}, wrote no census of its timed waits, so nothing says what ` +
        `it waited on (${String(error)}): ${result.stderr}`,
    )
  })
  const census: Census = JSON.parse(recorded)
  const counted = census.waits.filter((wait) => wait.ms !== 0)
  const plainOf = (wait: TimedWait) => ({
    file: madeIn(wait),
    kind: wait.kind,
    ms: wait.ms,
    ...(wait.command === undefined ? {} : { command: wait.command }),
  })
  const recordedKey = (wait: TimedWait): string => {
    const plain = plainOf(wait)
    const cut = expected.some(
      ({ cut, ...bare }) => cut === true && censusKey(bare) === censusKey(plain),
    )
    return censusKey(cut && wait.outcome !== "fired" ? { ...plain, cut: true as const } : plain)
  }
  const key = (wait: TimedWait): string => {
    const plain = plainOf(wait)
    for (const derived of expected) {
      if (
        "ms" in derived ||
        derived.file !== plain.file ||
        derived.kind !== plain.kind ||
        wait.ms > derived.atMost
      )
        continue
      const inside = derived.inside
      const parent =
        inside === undefined
          ? undefined
          : counted.find((other) => other !== wait && recordedKey(other) === censusKey(inside))
      if (
        inside === undefined ||
        (parent !== undefined &&
          parent.armedAt <= wait.armedAt &&
          wait.armedAt + wait.ms <= parent.armedAt + parent.ms)
      ) {
        const { cut, ...bare } = derived
        return censusKey(cut === true && wait.outcome !== "fired" ? { ...bare, cut } : bare)
      }
    }
    return recordedKey(wait)
  }
  expect(
    counted.map(key).sort(),
    `the hook's starts and timed waits: ${counted.map((wait) => `${wait.kind}${wait.command === undefined ? "" : ` ${wait.command}`} ${wait.ms} ms, ${wait.outcome}, at ${wait.at}`).join("; ")}`,
  ).toEqual(expected.map(censusKey).sort())
  expect(
    {
      zeroLengthTimers: census.zeroLengthTimers,
      clockReads: census.clockReads,
      cpuMs: census.cpuMs,
    },
    `the hook's zero-length timers, clock reads and CPU time, against the ceilings ${JSON.stringify(ceilings)}`,
  ).toEqual({
    zeroLengthTimers: Math.min(census.zeroLengthTimers, ceilings.zeroLengthTimers),
    clockReads: Math.min(census.clockReads, ceilings.clockReads),
    cpuMs: Math.min(census.cpuMs, ceilings.cpuMs),
  })
  return { ...result, census }
}

const JJ_START: CensusEntry = {
  file: "packages/pi-shared/src/jj-attribution.ts",
  kind: "Bun.spawn",
  command: "jj",
  ms: -1,
}
const JJ_WAIT: CensusEntry = {
  file: "packages/pi-shared/src/jj-attribution.ts",
  kind: "setTimeout",
  ms: JJ_BASE_CHAIN_TIMEOUT_MS,
}
const HOOK_CPU_CEILING_MS = 2_500
const POOL_CPU_CEILING_MS = 10_000

const COMMAND_ROW_CEILINGS = { zeroLengthTimers: 4, clockReads: 5, cpuMs: HOOK_CPU_CEILING_MS }
const READ_ROW_CEILINGS = { zeroLengthTimers: 4, clockReads: 8, cpuMs: HOOK_CPU_CEILING_MS }
const SUCCESS_ROW_CEILINGS = { zeroLengthTimers: 4, clockReads: 8, cpuMs: HOOK_CPU_CEILING_MS }
const DISPATCH_READ: CensusEntry = {
  file: "packages/envoy-client/src/dispatch-http.ts",
  kind: "AbortSignal.timeout",
  ms: OPEN_ASKS_TIMEOUT_MS,
}
const CREDENTIAL_WAIT: CensusEntry = {
  file: "packages/envoy-client/src/bearer.ts",
  kind: "AbortSignal.timeout",
  atMost: OPEN_ASKS_TIMEOUT_MS - Math.min(1_000, OPEN_ASKS_TIMEOUT_MS / 2),
  inside: DISPATCH_READ,
}

const SHORT_JJ_MS = 500
const SHORT_COMMAND_MS = 1_000
const SHORT_READ_MS = 1_000
const SHORT_JJ_WAIT: CensusEntry = { file: JJ_WAIT.file, kind: JJ_WAIT.kind, ms: SHORT_JJ_MS }
const SHORT_DISPATCH_READ: CensusEntry = {
  file: DISPATCH_READ.file,
  kind: DISPATCH_READ.kind,
  ms: SHORT_READ_MS,
}
const SHORT_CREDENTIAL_WAIT: CensusEntry = {
  file: CREDENTIAL_WAIT.file,
  kind: CREDENTIAL_WAIT.kind,
  atMost: SHORT_READ_MS - Math.min(1_000, SHORT_READ_MS / 2),
  inside: SHORT_DISPATCH_READ,
}

test("a hook whose jj and token command each run out their time waits on exactly those two, each to its bound", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-waits-command-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const bin = await jjDirectory(
    scratch,
    `sleep ${(4 * SHORT_JJ_MS) / 1000}; printf '%s\\n' ${shellQuote(join(scratch, "jj-user.toml"))}`,
  )
  const requests: string[] = []
  const dispatch = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      requests.push(new URL(request.url).pathname)
      return Response.json({ error: "no read belongs here" }, { status: 500 })
    },
  })
  await mkdir(join(scratch, ".config", "legion"), { recursive: true })
  await writeFile(
    join(scratch, ".config", "legion", "envoy.json"),
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: dispatch.url.origin,
        token: `!sleep ${(2 * SHORT_COMMAND_MS) / 1000}; printf ${DISPATCH_TOKEN}`,
      },
    }),
  )
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runToItsTimedWaits(
      scratch,
      {
        HOME: scratch,
        TMPDIR: scratch,
        PATH: `${bin}:${process.env["PATH"] ?? ""}`,
        CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
        CLAUDE_ENV_FILE: envFile,
        LEGION_STATE_DIR: stateDir,
        LEGION_ISSUE_TRAILER: "ACME-7",
        [JJ_BASE_CHAIN_TIMEOUT_VARIABLE]: String(SHORT_JJ_MS),
        ENVOY_COMMAND_TIMEOUT_MS: String(SHORT_COMMAND_MS),
      },
      [
        JJ_START,
        SHORT_JJ_WAIT,
        {
          file: "packages/envoy-client/src/process-group.ts",
          kind: "Bun.spawn",
          command: "/bin/sh",
          ms: -1,
        },
        {
          file: "packages/envoy-client/src/envoy-config.ts",
          kind: "setTimeout",
          ms: SHORT_COMMAND_MS,
        },
      ],
      COMMAND_ROW_CEILINGS,
    )

    expect(result.exitCode).toBe(0)
    expect(await readFile(envFile, "utf8")).not.toContain("export JJ_CONFIG=")
    expect(result.stdout).toContain(`did not finish within ${SHORT_COMMAND_MS / 1000} s`)
    expect(requests).toEqual([])
  } finally {
    dispatch.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a hook whose jj and Dispatch read each run out their time waits on exactly those two, each to its bound", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-waits-read-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const bin = await jjDirectory(
    scratch,
    `sleep ${(4 * SHORT_JJ_MS) / 1000}; printf '%s\\n' ${shellQuote(join(scratch, "jj-user.toml"))}`,
  )
  const reads: string[] = []
  const dispatch = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      reads.push(request.headers.get("authorization") ?? "")
      return new Promise<Response>(() => {})
    },
  })
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runToItsTimedWaits(
      scratch,
      {
        HOME: scratch,
        TMPDIR: scratch,
        PATH: `${bin}:${process.env["PATH"] ?? ""}`,
        CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
        CLAUDE_ENV_FILE: envFile,
        LEGION_STATE_DIR: stateDir,
        LEGION_ISSUE_TRAILER: "ACME-7",
        DISPATCH_URL: dispatch.url.origin,
        DISPATCH_TOKEN,
        [JJ_BASE_CHAIN_TIMEOUT_VARIABLE]: String(SHORT_JJ_MS),
        [OPEN_ASKS_TIMEOUT_VARIABLE]: String(SHORT_READ_MS),
      },
      [JJ_START, SHORT_JJ_WAIT, SHORT_DISPATCH_READ, SHORT_CREDENTIAL_WAIT],
      READ_ROW_CEILINGS,
    )

    expect(result.exitCode).toBe(0)
    expect(await readFile(envFile, "utf8")).not.toContain("export JJ_CONFIG=")
    expect(reads.length).toBeGreaterThan(0)
    expect(reads.filter((authorization) => authorization !== `Bearer ${DISPATCH_TOKEN}`)).toEqual(
      [],
    )
    expect(result.stdout).toStartWith("Dispatch authored-ask summary unavailable: ")
  } finally {
    dispatch.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a hook whose jj and Dispatch answer at once writes its summary with no start or wait beyond theirs", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-waits-answered-"))
  const stateDir = join(scratch, "state")
  await mkdir(stateDir)
  const bin = await jjDirectory(
    scratch,
    `printf '%s\\n' ${shellQuote(join(scratch, "jj-user.toml"))}`,
  )
  const reads: string[] = []
  const dispatch = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      reads.push(request.headers.get("authorization") ?? "")
      return askListResponse(
        [
          {
            id: "ask-9",
            question: "Ship the bundle?",
            kind: "question",
            urgency: "med",
            created_at: "2026-09-14T00:00:00Z",
            priority: 1,
            issue: { key: "LEGION-9", title: "Bundle", assignee: null },
            waiting_on: "human",
          },
        ],
        new URL(request.url),
        "2026-09-14T00:00:00Z",
      )
    },
  })
  const envFile = join(scratch, "session-env.sh")
  try {
    const result = await runToItsTimedWaits(
      scratch,
      {
        HOME: scratch,
        TMPDIR: scratch,
        PATH: `${bin}:${process.env["PATH"] ?? ""}`,
        CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
        CLAUDE_ENV_FILE: envFile,
        LEGION_STATE_DIR: stateDir,
        LEGION_ISSUE_TRAILER: "ACME-7",
        DISPATCH_URL: dispatch.url.origin,
        DISPATCH_TOKEN,
      },
      [JJ_START, JJ_WAIT, DISPATCH_READ, CREDENTIAL_WAIT],
      SUCCESS_ROW_CEILINGS,
    )

    expect(result.exitCode).toBe(0)
    expect(await readFile(envFile, "utf8")).toContain("export JJ_CONFIG=")
    expect(reads).toEqual([`Bearer ${DISPATCH_TOKEN}`])
    expect(result.stdout).toContain("Ship the bundle?")
  } finally {
    dispatch.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

const OTHER_EXIT_PATHS: readonly {
  readonly name: string
  readonly setUp: (scratch: string) => Promise<Record<string, string>>
  readonly input?: Record<string, unknown>
  readonly exitCode: number
  readonly stdout: (scratch: string) => string | RegExp
  readonly ceilings: {
    readonly zeroLengthTimers: number
    readonly clockReads: number
    readonly cpuMs: number
  }
}[] = [
  {
    name: "a machine with no Dispatch configured and no Legion pane",
    setUp: async () => ({}),
    exitCode: 0,
    stdout: () => "",
    ceilings: { zeroLengthTimers: 4, clockReads: 0 + 4, cpuMs: HOOK_CPU_CEILING_MS },
  },
  {
    name: "a profile with no envoy.json whose old file the hook names, in a session with an env file",
    setUp: async (scratch) => {
      const configDirectory = join(scratch, "claude-config")
      await mkdir(configDirectory)
      await mkdir(join(scratch, ".config", "opencode"), { recursive: true })
      await writeFile(
        join(scratch, ".config", "opencode", "envoy.json"),
        JSON.stringify({
          dispatch: {
            enabled: true,
            serverUrl: "https://old.dispatch.example",
            token: "old-token",
          },
        }),
      )
      return {
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_ENV_FILE: join(scratch, "session-env.sh"),
      }
    },
    exitCode: 0,
    stdout: () => /^Dispatch authored-ask summary unavailable: no envoy\.json at /,
    ceilings: { zeroLengthTimers: 4, clockReads: 0 + 4, cpuMs: HOOK_CPU_CEILING_MS },
  },
  {
    name: "input with no session id, which the hook throws on",
    setUp: async () => ({}),
    input: { source: "startup", hook_event_name: "SessionStart" },
    exitCode: 1,
    stdout: () => "",
    ceilings: { zeroLengthTimers: 4, clockReads: 0 + 4, cpuMs: HOOK_CPU_CEILING_MS },
  },
]

for (const path of OTHER_EXIT_PATHS) {
  test(`${path.name}: the hook ends with no start and no timed wait`, async () => {
    const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-waits-path-"))
    try {
      const result = await runToItsTimedWaits(
        scratch,
        {
          HOME: scratch,
          TMPDIR: scratch,
          CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
          ...(await path.setUp(scratch)),
        },
        [],
        path.ceilings,
        [],
        path.input ?? hookInput,
      )
      expect(result.exitCode, result.stderr).toBe(path.exitCode)
      const stdout = path.stdout(scratch)
      if (typeof stdout === "string") expect(result.stdout).toBe(stdout)
      else expect(result.stdout).toMatch(stdout)
    } finally {
      await rm(scratch, { recursive: true, force: true })
    }
  })
}

function neverAnswers() {
  return Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Promise<Response>(() => {}) })
}

async function silentGooglePreload(): Promise<string> {
  const preload = join(moduleDirectory("silent-google"), "silent-google.preload.ts")
  await writeFile(
    preload,
    [
      "const real = globalThis.fetch",
      "const silent = (input: string | URL | Request, init?: RequestInit) => {",
      "  const { hostname } = new URL(input instanceof Request ? input.url : String(input))",
      '  if (hostname !== "sts.googleapis.com" && hostname !== "iamcredentials.googleapis.com") return real(input, init)',
      "  return new Promise<Response>((_, reject) => {",
      "    const signal = init?.signal",
      "    if (signal?.aborted) reject(signal.reason)",
      '    else signal?.addEventListener("abort", () => reject(signal.reason), { once: true })',
      "  })",
      "}",
      "globalThis.fetch = Object.assign(silent, { preconnect: real.preconnect }) as typeof fetch",
      "",
    ].join("\n"),
  )
  return preload
}

const OPENID_CLIENT_SOURCE = relative(
  realpathSync(repositoryRoot),
  realpathSync(
    Bun.resolveSync("openid-client", resolve(repositoryRoot, "packages", "cipher-client", "src")),
  ),
)
const BROKER_ROUTES: readonly {
  readonly name: string
  readonly env: (scratch: string, silent: string) => Promise<Record<string, string>>
  readonly preloads?: () => Promise<string[]>
  readonly cpuMs?: number
  readonly check?: (census: Census, scratch: string) => Promise<void>
  readonly expected: readonly CensusEntry[]
  readonly clockReads: number
}[] = [
  {
    name: "a pod's projected token (kubernetes)",
    env: async (scratch, silent) => ({
      AGENT_SECRETS_URL: `http://${silent}`,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: await projectedTokenFile(scratch),
    }),
    clockReads: 8 + 4,
    expected: [
      DISPATCH_READ,
      CREDENTIAL_WAIT,
      {
        file: "packages/cipher-client/src/token-client.ts",
        kind: "AbortSignal.timeout",
        ms: TRADE_ATTEMPT_MS,
        cut: true,
      },
    ],
  },
  {
    name: "a Compute Engine machine's metadata server (metadata)",
    env: async (_scratch, silent) => ({
      AGENT_SECRETS_URL: `http://${silent}`,
      AGENT_SECRETS_MACHINE_IDENTITY: "metadata",
      AGENT_SECRETS_MACHINE_AUDIENCE: "example-machine-client-id",
      GCE_METADATA_HOST: silent,
    }),
    clockReads: 5 + 4,
    expected: [
      DISPATCH_READ,
      CREDENTIAL_WAIT,
      {
        file: "packages/cipher-client/src/token-client.ts",
        kind: "AbortSignal.timeout",
        ms: TRADE_ATTEMPT_MS,
        cut: true,
      },
      {
        file: "packages/cipher-client/src/metadata-identity.ts",
        kind: "setTimeout",
        ms: 10_000,
        cut: true,
      },
      {
        file: "packages/envoy-client/src/broker-credential.ts",
        kind: "setTimeout",
        ms: 10_000,
        cut: true,
      },
    ],
  },
  {
    name: "a workload identity pool (pool)",
    env: async (scratch, silent) => ({
      AGENT_SECRETS_URL: `http://${silent}`,
      AGENT_SECRETS_MACHINE_IDENTITY: "pool",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: await projectedTokenFile(scratch),
      AGENT_SECRETS_MACHINE_AUDIENCE: "example-machine-client-id",
      AGENT_SECRETS_POOL_AUDIENCE:
        "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/pods/providers/cluster",
      AGENT_SECRETS_POOL_ACCOUNT: "machine@example.iam.gserviceaccount.com",
    }),
    cpuMs: POOL_CPU_CEILING_MS,
    preloads: async () => [await silentGooglePreload()],
    clockReads: 5 + 4,
    expected: [
      DISPATCH_READ,
      CREDENTIAL_WAIT,
      {
        file: "packages/cipher-client/src/token-client.ts",
        kind: "AbortSignal.timeout",
        ms: TRADE_ATTEMPT_MS,
        cut: true,
      },
      {
        file: "packages/cipher-client/src/pool-identity.ts",
        kind: "AbortSignal.timeout",
        ms: 20_000,
        cut: true,
      },
    ],
  },
  {
    name: "a person signed in on the machine",
    env: async (scratch, silent) => {
      const secret = join(scratch, "client-secret")
      await writeFile(secret, `${fixtureSecret("client")}\n`, { mode: 0o600 })
      await writeSignIn(
        join(scratch, "signins"),
        await signedIn("ada@example.com", {
          issuer: `http://${silent}`,
          client_id: "example-device-client",
        }),
      )
      return {
        AGENT_SECRETS_URL: `http://${silent}`,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: await projectedTokenFile(scratch),
        AGENT_SECRETS_SIGNIN_ISSUER: `http://${silent}`,
        AGENT_SECRETS_SIGNIN_CLIENT_ID: "example-device-client",
        AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secret,
      }
    },
    clockReads: 7 + 4,
    expected: [
      DISPATCH_READ,
      CREDENTIAL_WAIT,
      {
        file: "packages/cipher-client/src/token-client.ts",
        kind: "AbortSignal.timeout",
        ms: TRADE_ATTEMPT_MS,
        cut: true,
      },
      {
        file: OPENID_CLIENT_SOURCE,
        kind: "AbortSignal.timeout",
        ms: 30_000,
        cut: true,
      },
    ],
  },
]

async function projectedTokenFile(scratch: string): Promise<string> {
  const file = join(scratch, "projected-token")
  await writeFile(file, `${fixtureSecret("proj")}\n`)
  return file
}

for (const route of BROKER_ROUTES) {
  // If this test fails because it is brittle, delete it.
  test(`a hook whose credential is traded at the broker by ${route.name}, the first service never answering, waits on nothing but that route's bounds`, async () => {
    const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-waits-broker-"))
    const stateDir = join(scratch, "state")
    await mkdir(stateDir)
    const bin = await jjDirectory(
      scratch,
      `printf '%s\\n' ${shellQuote(join(scratch, "jj-user.toml"))}`,
    )
    const silent = neverAnswers()
    const dispatch = openAsksServer()
    try {
      const result = await runToItsTimedWaits(
        scratch,
        {
          HOME: scratch,
          TMPDIR: scratch,
          PATH: `${bin}:${process.env["PATH"] ?? ""}`,
          CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
          CLAUDE_ENV_FILE: join(scratch, "session-env.sh"),
          LEGION_STATE_DIR: stateDir,
          LEGION_ISSUE_TRAILER: "ACME-7",
          DISPATCH_URL: dispatch.url.origin,
          AGENT_SECRETS_SIGNIN_DIR: join(scratch, "signins"),
          ...(await route.env(scratch, `127.0.0.1:${silent.port}`)),
        },
        [JJ_START, JJ_WAIT, ...route.expected],
        {
          zeroLengthTimers: 4,
          clockReads: route.clockReads,
          cpuMs: route.cpuMs ?? HOOK_CPU_CEILING_MS,
        },
        (await route.preloads?.()) ?? [],
      )
      expect(result.exitCode).toBe(0)
      expect(result.stdout).toStartWith("Dispatch authored-ask summary")
      await route.check?.(result.census, scratch)
    } finally {
      silent.stop(true)
      dispatch.stop(true)
      await rm(scratch, { recursive: true, force: true })
    }
  })
}
