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
import { COMMAND_TIMEOUT_MS } from "@legion/envoy-client/envoy-config"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { refusingOrigin } from "@legion/test-fixtures/refused-port"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { version as codexPackageVersion } from "../codex/package.json" with { type: "json" }
import { READER_OUTCOME } from "../hooks/detached-reader"
import {
  JJ_BASE_CHAIN_TIMEOUT_MS,
  JJ_BASE_CHAIN_TIMEOUT_VARIABLE,
  OPEN_ASKS_TIMEOUT_MS,
  OPEN_ASKS_TIMEOUT_VARIABLE,
} from "../hooks/open-asks-bounds"
import { version as packageVersion } from "../package.json" with { type: "json" }
import { hostKillsWaitingHook, readerDone } from "./device-login-hooks"
import type { Census, TimedWait } from "./hook-timed-waits"
import { reachedModules, type WaitSite, waitSites } from "./hook-wait-sites"
import { collected, rowStarted } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"
import { unresolvedNames } from "./unresolved-names"

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`
}

const hookEntry = resolve(import.meta.dir, "..", "hooks", "session-hook.ts")
const DISPATCH_TOKEN = fixtureSecret("dsp")

beforeEach(rowStarted)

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
})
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
      return Response.json({
        session_id: "s-1",
        as_of: "2026-09-14T00:00:00Z",
        opened_since: false,
        count: 1,
        waiting_on_human: 1,
        waiting_on_agent: 0,
        asks: [
          {
            id: "ask-9",
            ref: "/issues/LEGION-9#ask-9",
            question: "Ship the bundle?",
            kind: "decision",
            urgency: "med",
            created_at: "2026-09-14T00:00:00Z",
            age_seconds: 90,
            priority: 1,
            owner: { issue: { key: "LEGION-9", title: "Bundle" } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
          },
        ],
      })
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
    expect(requests).toEqual([`Bearer ${DISPATCH_TOKEN} /api/v1/asks/open?author_session=s-1`])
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
        return Response.json({
          session_id: "s-1",
          as_of: "2026-09-14T00:00:00Z",
          opened_since: false,
          count: 0,
          waiting_on_human: 0,
          waiting_on_agent: 0,
          asks: [],
        })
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
      expect(sent).toEqual([{ path: "/api/v1/asks/open", userAgent: `${program}/${version}` }])
    } finally {
      server.stop(true)
      await rm(scratch, { recursive: true, force: true })
    }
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

test("the open-asks hook takes no open asks a reader read before the hook started", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-reader-stale-"))
  const state = join(scratch, "state")
  const openAsksOf = (question: string) => ({
    session_id: "s-1",
    as_of: new Date().toISOString(),
    opened_since: false,
    count: 1,
    waiting_on_human: 1,
    waiting_on_agent: 0,
    asks: [
      {
        id: "ask-9",
        ref: "/issues/LEGION-9#ask-9",
        question,
        kind: "decision",
        urgency: "med",
        created_at: "2026-09-12T00:00:00Z",
        age_seconds: 86_400,
        priority: 1,
        owner: { issue: { key: "LEGION-9", title: "Bundle" } },
        human_replied: false,
        last_reply: null,
        waiting_on: "human",
      },
    ],
  })
  const dispatch = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      const { pathname } = new URL(request.url)
      if (pathname === "/api/v1/asks/open") {
        return Response.json(openAsksOf("Asked after the hook started?"))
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
          snapshot: openAsksOf("Asked before the hook started?"),
          as_of: null,
          started_at: planted - 60_000,
        },
      }),
      { mode: 0o600 },
    )
    const result = await runHook(hookInput, {
      HOME: scratch,
      DISPATCH_STATE_DIR: state,
      DISPATCH_URL: dispatchUrl,
      AGENT_SECRETS_URL: broker.url,
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      AGENT_SECRETS_DEVICE_LOGIN_FILE: login,
    })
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
      const answer = Response.json({
        session_id: "s-1",
        as_of: cut,
        opened_since: false,
        count: 1,
        waiting_on_human: 1,
        waiting_on_agent: 0,
        asks: [
          {
            id: "ask-9",
            ref: "/issues/LEGION-9#ask-9",
            question: "Ship the bundle?",
            kind: "decision",
            urgency: "med",
            created_at: "2026-09-12T00:00:00Z",
            age_seconds: 86_400,
            priority: 1,
            owner: { issue: { key: "LEGION-9", title: "Bundle" } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
          },
        ],
      })
      answer.headers.set("Dispatch-As-Of", cut)
      answer.headers.set("Dispatch-As-Of-Absent", "/asks/0/waiting_on_person")
      return answer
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
    expect(requests).toEqual(["/api/v1/asks/open?author_session=s-1"])
  } finally {
    server.stop(true)
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a summary larger than a pipe holds arrives whole before the hook ends its process", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-hook-large-"))
  const asks = Array.from({ length: 2_000 }, (_, index) => ({
    id: `ask-${index}`,
    ref: `/issues/LEGION-9#ask-${index}`,
    question: `Ship part ${index} of the large summary, ${"long ".repeat(200)}?`,
    kind: "decision",
    urgency: "med",
    created_at: "2026-09-14T00:00:00Z",
    age_seconds: 90,
    priority: 1,
    owner: { issue: { key: "LEGION-9", title: "Bundle" } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
  }))
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () =>
      Response.json({
        session_id: "s-1",
        as_of: "2026-09-14T00:00:00Z",
        opened_since: false,
        count: asks.length,
        waiting_on_human: asks.length,
        waiting_on_agent: 0,
        asks,
      }),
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
      return Response.json({
        session_id: "s-1",
        as_of: "2026-09-14T00:00:00Z",
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      })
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
  const rename = `envoy: ${old} is not read: mkdir -p ${join(checkout, ".envoy")} && mv ${old} ${join(checkout, ".envoy", "envoy.json")}\n`
  try {
    const result = await runHook(
      { ...hookInput, cwd: checkout },
      { HOME: scratch, CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data") },
    )

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toStartWith(`${rename}Dispatch authored-ask summary:\n`)
    expect(result.stdout.split(rename)).toHaveLength(2)
    expect(requests).toEqual([`Bearer ${DISPATCH_TOKEN} /api/v1/asks/open`])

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
      return Response.json({
        session_id: "s-1",
        as_of: "2026-09-14T00:00:00Z",
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      })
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
    expect(requests).toEqual([`Bearer ${DISPATCH_TOKEN} /api/v1/asks/open?author_session=s-1`])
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
    fetch: () =>
      Response.json({
        session_id: "s-1",
        as_of: "2026-09-14T00:00:00Z",
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      }),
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

const HOOK_START_ALLOWANCE_MS = 2_000

test("the hook's start-up and its jj, token command and Dispatch bounds end inside the timeout hooks.json gives open-asks", async () => {
  const config = JSON.parse(
    await readFile(resolve(import.meta.dir, "..", "hooks", "hooks.json"), "utf8"),
  ) as { hooks: Record<string, { hooks: { args?: string[]; timeout?: number }[] }[]> }
  const timeouts = Object.values(config.hooks)
    .flat()
    .flatMap((group) => group.hooks)
    .filter((hook) => hook.args?.at(-1) === "open-asks")
    .map((hook) => hook.timeout)
  expect(timeouts).toHaveLength(1)
  const spent = {
    startUp: HOOK_START_ALLOWANCE_MS,
    jj: JJ_BASE_CHAIN_TIMEOUT_MS,
    tokenCommand: COMMAND_TIMEOUT_MS,
    dispatchRead: OPEN_ASKS_TIMEOUT_MS,
  }
  const total = Object.values(spent).reduce((sum, ms) => sum + ms, 0)
  expect(total, JSON.stringify(spent)).toBeLessThan((timeouts[0] ?? 0) * 1000)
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
      return Response.json({
        session_id: "s-1",
        as_of: "2026-09-14T00:00:00Z",
        opened_since: false,
        count: 1,
        waiting_on_human: 1,
        waiting_on_agent: 0,
        asks: [
          {
            id: "ask-9",
            ref: "/issues/LEGION-9#ask-9",
            question: "Ship the bundle?",
            kind: "decision",
            urgency: "med",
            created_at: "2026-09-14T00:00:00Z",
            age_seconds: 90,
            priority: 1,
            owner: { issue: { key: "LEGION-9", title: "Bundle" } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
          },
        ],
      })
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

// global Bun.spawn and Bun.spawnSync (`hook-timed-waits.ts`). A Bun that stopped would leave the
test("the census sees each child a script starts through node:child_process", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-census-routing-"))
  const script = join(moduleDirectory("census-routing"), "starts.ts")
  await writeFile(
    script,
    [
      'import { execFile, execFileSync, spawn, spawnSync } from "node:child_process"',
      'spawnSync("true")',
      'execFileSync("true")',
      'await new Promise((done) => spawn("true").on("exit", done))',
      'await new Promise((done) => execFile("true", () => done(undefined)))',
      "",
    ].join("\n"),
  )
  const record = join(scratch, "census.json")
  try {
    const run = Bun.spawn([process.execPath, "--preload", timedWaitsPreload, script], {
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: scratch,
        HOOK_TIMED_WAITS: record,
        ...NO_TRANSPILER_CACHE,
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    const stderr = collected(run.stderr)
    expect(await exitOf(run, "the routing script", () => stderr.text())).toBe(0)
    const census: Census = JSON.parse(await readFile(record, "utf8"))
    expect(census.waits.map((wait) => `${wait.kind} ${wait.command}`)).toEqual([
      "Bun.spawnSync true",
      "Bun.spawnSync true",
      "Bun.spawn true",
      "Bun.spawn true",
    ])
  } finally {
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

const REVIEWED_WAIT_SITES: readonly {
  file: string
  text: string
  kind?: string
  count: number
  bound: string
}[] = [
  {
    file: "packages/claude-envoy/hooks/detached-reader.ts",
    text: 'Bun.spawn([process.execPath, "-e", START_DETACHED',
    count: 1,
    bound:
      "startReader's one-line `bun -e` starter, which starts the detached reader (stdio ignored, a " +
      "session of its own) and exits once it has written the reader's pid",
  },
  {
    file: "packages/claude-envoy/hooks/detached-reader.ts",
    text: "new Response(starter.stdout)",
    count: 1,
    bound: "the starter's stdout, the reader's pid, which ends as the starter exits",
  },
  {
    file: "packages/claude-envoy/hooks/detached-reader.ts",
    text: "Bun.spawn(reader, {",
    count: 1,
    bound:
      "startReader's direct start of the reader for a read whose `!` command alone it takes (stdio " +
      "ignored, a session of its own, unref'd), which no hook waits on",
  },
  {
    file: "packages/claude-envoy/hooks/session-hook.ts",
    text: "Bun.stdin.text",
    count: 1,
    bound:
      "Claude Code's input, which it writes and closes as it starts the hook; nothing of the " +
      "hook's bounds it, and a hook whose input never closes is ended by Claude Code's own timeout",
  },
  {
    file: "packages/pi-shared/src/jj-attribution.ts",
    text: 'Bun.spawn(["jj", "config", "path", "--user"]',
    count: 1,
    bound:
      "raced with userConfigChain's setTimeout(timeoutMs), which kills jj's process group: the " +
      "jj wait the census holds",
  },
  {
    file: "packages/pi-shared/src/jj-attribution.ts",
    text: "new Response(child.",
    count: 2,
    bound: "jj's stdout and stderr, read inside the same race with userConfigChain's setTimeout",
  },
  {
    file: "packages/envoy-client/src/dispatch-http.ts",
    text: 'fetchImpl(input, { ...init, redirect: "manual" })',
    count: 1,
    bound:
      "the fetch behind the client's #fetch, whose every request is made in #sendOnce with a signal " +
      "this scan traces to AbortSignal.timeout, or in #attempt, reviewed below; `init` is that " +
      "request's own",
  },
  {
    file: "packages/envoy-client/src/dispatch-http.ts",
    text: "this.#fetch(url, { method, signal: AbortSignal.any([limit, cut.signal])",
    count: 1,
    bound:
      "#attempt's fetch of one write attempt, under the `limit` #sendWrite passes it: the client's " +
      "#signal (requestSignal's AbortSignal.timeout of the client's deadline), taken again after " +
      "#extendOnce, so a `let` this scan does not trace. #extendOnce returns at once for a client " +
      "whose maker named a deadline, and the hook's DispatchClient names OPEN_ASKS_TIMEOUT_MS, so " +
      "#signal stays AbortSignal.timeout(OPEN_ASKS_TIMEOUT_MS); openAsks makes no write in any case",
  },
  {
    file: "packages/envoy-client/src/process-group.ts",
    text: 'Bun.spawn<"pipe", Out, Err>(groupWatchedBy(argv)',
    count: 1,
    bound:
      "spawnWatched's start of a command in a group of its own; the caller that awaits it bounds " +
      "the wait: the `!` token command's runner (envoy-config.ts's runCommand) ends the group at " +
      "setTimeout(`commandTimeoutMs(env)`), COMMAND_TIMEOUT_MS's 10 s unless a test sets " +
      "ENVOY_COMMAND_TIMEOUT_MS, as the census's command row does to run the timer to its end " +
      "sooner; that row holds the timer at exactly the bound it names, in the hook's own process",
  },
  {
    file: "packages/envoy-client/src/dispatch-cwd.ts",
    text: "execFileAsync(file, args, { cwd, signal })",
    count: 1,
    bound:
      "its signal is tryExec's controller, which a setTimeout(limitMs) aborts: a timer " +
      "the census sees, REMOTE_LOOKUP_MS at its callers",
  },
  {
    file: "packages/envoy-client/src/nats-credential.ts",
    text: "for await (const status of statuses)",
    count: 3,
    bound:
      "three loops over a NATS connection's statuses: keepNatsCredential's and " +
      "watchFileCredential's each run in a `void` task no caller awaits, stopped as the " +
      "connection closes; followNatsCredential's is awaited only in a race with `late`, which " +
      "AbortSignal.timeout(reconnectMs) rejects. The open-asks hook opens no NATS connection",
  },
  {
    file: "packages/cipher-client/src/broker-request.ts",
    text: "proved.fetch(url, requestInit(options, signal, headers, proved.progress?.sent))",
    count: 1,
    bound:
      "requestInit merges openid-client's own signal and `signal` into the request's (:152); its " +
      "callers pass AbortSignal.timeout(BROKER_REQUEST_MS) (device-login.ts, brokerConfiguration) and the trade's " +
      "AbortSignal.any([closed, attempt]) (token-client.ts:730), attempt being " +
      "AbortSignal.timeout(this.#attemptMs) (token-client.ts:725)",
  },
  {
    file: "packages/cipher-client/src/device-login.ts",
    text: "fetchImpl(url, requestInit(options, deadline, options.headers))",
    count: 1,
    bound:
      "requestInit (broker-request.ts:152) merges `deadline`, AbortSignal.timeout(BROKER_REQUEST_MS), armed just before it in brokerConfiguration's customFetch",
  },
  {
    file: "packages/cipher-client/src/person-identity.ts",
    text: "send(url, requestInit(init, signal, init.headers))",
    count: 1,
    bound:
      "openid-client calls it with the signal of its own `timeout` (ISSUER_TIMEOUT_SECONDS, :122), " +
      "which requestInit merges with the caller's (broker-request.ts:152)",
  },
  {
    file: "packages/claude-envoy/hooks/detached-reader.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "the fetch handed to the DispatchClient of readOpenAsks, the one open-asks read of the hooks and the reader, whose every request is made in dispatch-http.ts's #sendOnce under a signal this scan traces to AbortSignal.timeout, or in #attempt, whose bound is reviewed above",
  },
  {
    file: "packages/envoy-client/src/dispatch-http.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "DispatchClient's default fetchImpl (its constructor's `fetchImpl = fetch`), called by #fetch for the requests of #sendOnce and #attempt",
  },
  {
    file: "packages/envoy-client/src/dispatch-http.ts",
    text: "fetchImpl(input, init)",
    count: 1,
    bound:
      "readingTokenExpiry's wrapper forwards init, and so the caller's signal, to the fetchImpl it wraps; every DispatchClient request passes its deadline signal in init (#sendOnce and #attempt), and the open-asks mode does not reach readingTokenExpiry",
  },
  {
    file: "packages/envoy-client/src/session-answers.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "the answers mode's DispatchClient (readSessionAnswers), whose requests are made in dispatch-http.ts's #sendOnce and #attempt under the client's own deadline; the open-asks mode does not reach it",
  },
  {
    file: "packages/envoy-client/src/dispatch-commands/context.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "the dispatch command's fetchImpl (sessionContext's `input.fetchImpl ?? fetch`), handed to the same DispatchClient; the open-asks mode does not reach it",
  },
  {
    file: "packages/envoy-client/src/delivery.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "the fetch postDeliveryReply hands its DispatchClient with the host's userAgent, whose requests are made in dispatch-http.ts's #sendOnce and #attempt under the client's own deadline; the open-asks mode does not reach it",
  },
  {
    file: "packages/envoy-client/src/dispatch-file-text.ts",
    text: "readFileSync(0)",
    count: 1,
    bound:
      "readFileText's default readStdin (:129), which reads stdin for a path of `-`; its one " +
      "caller is the dispatch command's entry (bin/dispatch.ts:21). The hook reaches this module " +
      "only through stored-text.ts:17, for fileTextBytes and unstorableBytes, and never calls " +
      "readFileText: the open-asks mode does not reach it",
  },
  {
    file: "packages/envoy-client/src/dispatch-command.ts",
    text: '"/dev/stdin"',
    kind: "stream read",
    count: 1,
    bound:
      "a member of STDIN_PATHS, the set parseCommand compares a flag's path with so that it " +
      "refuses a second stdin reader; nothing opens or reads the literal here. The read of such a " +
      "path is readFileText's (dispatch-file-text.ts), the artifact upload's (artifactCommand) or " +
      "an --image picture's (localPicture in dispatch-picture-tools.ts), in the dispatch " +
      "command's entry (bin/dispatch.ts): the open-asks mode does not reach it",
  },
  {
    file: "packages/envoy-client/src/dispatch-command.ts",
    text: '"/dev/fd/0"',
    kind: "stream read",
    count: 1,
    bound:
      "a member of STDIN_PATHS, the set parseCommand compares a flag's path with so that it " +
      "refuses a second stdin reader; nothing opens or reads the literal here. The read of such a " +
      "path is readFileText's (dispatch-file-text.ts), the artifact upload's (artifactCommand) or " +
      "an --image picture's (localPicture in dispatch-picture-tools.ts), in the dispatch " +
      "command's entry (bin/dispatch.ts): the open-asks mode does not reach it",
  },
  {
    file: "packages/envoy-client/src/dispatch-cwd.ts",
    text: "execFile",
    kind: "child_process handed on as a value",
    count: 1,
    bound: "promisified into execFileAsync (:12), whose one call (:28) is reviewed beside it",
  },
  {
    file: "packages/cipher-client/src/token-client.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "the broker client's default fetch (:463), handed to each trade's request (:1151) and called at " +
      "broker-request.ts:253 under the trade's signal",
  },
  {
    file: "packages/cipher-client/src/device-login.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 3,
    bound:
      "a device login's default fetch (startDeviceLogin, finishDeviceLogin and refreshDeviceLogin), handed to brokerConfiguration, whose customFetch makes each request under AbortSignal.timeout(BROKER_REQUEST_MS)",
  },
  {
    file: "packages/cipher-client/src/person-identity.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "a person sign-in's default fetch (:100), called only at :110 under openid-client's timeout",
  },
  {
    file: "packages/cipher-client/src/pool-identity.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "the pool identity's default fetch (:151), called only at :177 under AbortSignal.timeout(POOL_TIMEOUT_MS)",
  },
  {
    file: "packages/cipher-client/src/signin-pass-over.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "the sign-in pass-over check's default fetch (:63), called only at :82 under AbortSignal.any of AbortSignal.timeout(ENROLLMENT_CHECK_MS) and the caller's signal (:76-79), which also bounds the read of its body",
  },
  {
    file: "packages/cipher-client/src/github-actions-identity.ts",
    text: "fetch",
    kind: "fetch handed on as a value",
    count: 1,
    bound:
      "a GitHub Actions run's identity's default fetch (:83), called only at :90 under AbortSignal.timeout(TIMEOUT_MS) (:87)",
  },
  {
    file: "packages/cipher-client/src/metadata-identity.ts",
    text: "request(",
    count: 1,
    bound:
      "node:http's `timeout: TIMEOUT_MS` (:85), on which the call destroys itself (:103): an idle " +
      "bound of the socket, which the census does not see",
  },
]

const SCAN_ROW_LIMIT_MS = 240_000

const packageTsconfig = resolve(import.meta.dir, "..", "tsconfig.json")

test(
  "every place the open-asks hook's code can wait on a process, a fetch, a socket or a stream carries a bound the census sees, or a reviewed one",
  async () => {
    const modules = reachedModules(hookEntry, repositoryRoot)
    const config = JSON.parse(
      await readFile(resolve(import.meta.dir, "..", "hooks", "hooks.json"), "utf8"),
    ) as { hooks: Record<string, { hooks: { args?: string[]; timeout?: number }[] }[]> }
    const budgetSeconds = Object.values(config.hooks)
      .flat()
      .flatMap((group) => group.hooks)
      .find((hook) => hook.args?.at(-1) === "open-asks")?.timeout
    expect(budgetSeconds).toBeGreaterThan(0)
    const sites = await waitSites(
      modules,
      repositoryRoot,
      packageTsconfig,
      (budgetSeconds ?? 0) * 1000,
      SCAN_ROW_LIMIT_MS,
    )
    expect(
      sites
        .filter((site) => site.boundedBy !== undefined)
        .map((site) => `${site.file} ${site.kind}`),
    ).toEqual(
      expect.arrayContaining([
        "packages/envoy-client/src/dispatch-http.ts fetch",
        "packages/cipher-client/src/pool-identity.ts fetch",
      ]),
    )
    const unbounded = sites.filter((site) => site.boundedBy === undefined)
    const reviewedBy = (site: WaitSite) =>
      REVIEWED_WAIT_SITES.find(
        (entry) =>
          entry.file === site.file &&
          site.text.includes(entry.text) &&
          (entry.kind === undefined || entry.kind === site.kind),
      )
    const named = (site: WaitSite) => `${site.file}:${site.line} ${site.kind}: ${site.text}`
    expect(
      {
        unreviewed: unbounded.filter((site) => reviewedBy(site) === undefined).map(named),
        miscounted: REVIEWED_WAIT_SITES.flatMap((entry) => {
          const held = unbounded.filter((site) => reviewedBy(site) === entry)
          return held.length === entry.count
            ? []
            : [
                `${entry.file}: ${entry.text}: ${held.length} sites, not ${entry.count}: ${held.map(named).join("; ")}`,
              ]
        }),
      },
      `wait sites with no bound the census sees, of ${sites.length} in ${modules.length} modules`,
    ).toEqual({ unreviewed: [], miscounted: [] })
  },
  SCAN_ROW_LIMIT_MS,
)
