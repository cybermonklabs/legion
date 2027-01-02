import { afterEach } from "bun:test"
import {
  appendFileSync,
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { pathGrant } from "@legion/envoy-client/test/native-modules"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { cipherTokenResponse, unregisteredPodResponse } from "@legion/test-fixtures/cipher-exchange"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import {
  commandLine,
  groupLeader,
  groupOf,
  killGroupOf,
  killProcess,
  type Owned,
  processesWhere,
  runs,
} from "@legion/test-fixtures/process-end"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { LONGEST_TIMER_MS, settled, until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { mcpServers } from "../codex/.codex-plugin/plugin.json" with { type: "json" }
import { processStarted } from "../src/codex/codex-process-reads"
import {
  codexSessionRecordFile,
  markSharedCodexThreadEnded,
  recordSharedCodexRegistration,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { callSharedCodexTool } from "../src/codex/codex-tool-link"
import { afterKill, runStops, type Stop, stopEach, throwFirst } from "./cleanup-sequence"
import type { NativeEvent, NativeSettings } from "./codex-native-build"
import { NativeLink, type SentFrame } from "./codex-native-link"
import { queueAppServer, queuedCalls } from "./codex-queue-standin"
import type { TokenRequest } from "./codex-record-fixture"
import { FakeNatsServer } from "./fake-nats-server"
import { type Collected, collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const nativeEntry = resolve(import.meta.dir, "codex-native-entry.ts")

export const A = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
export const B = "019b7e21-6c2f-7e3b-8d5a-1c2e3f4a5b6c"
export const POD_SESSION = "019c0000-1234-7000-8000-000000000001"
const socketPrefix = "codex-shared-socket"

export function threadWhoami(
  run: { readonly serversDirectory: string; readonly toolSignal: AbortSignal },
  thread: string,
) {
  return callSharedCodexTool(
    run.serversDirectory,
    { args: {}, name: "envoy_whoami", thread },
    run.toolSignal,
  )
}

export function sideCodex(
  root: string,
  mayAnswer?: string,
): { readonly codex: string; readonly fork: string } {
  const fork = join(root, "fork.json")
  const codex = join(root, "side-codex")
  writeFileSync(
    codex,
    `#!${process.execPath}
    import { existsSync, renameSync, writeFileSync } from "node:fs"
    import { createInterface } from "node:readline"
    const mayAnswer = ${JSON.stringify(mayAnswer ?? null)}
    for await (const line of createInterface({ input: process.stdin })) {
      const { id, method, params } = JSON.parse(line)
      if (method === "initialize") console.log(JSON.stringify({ jsonrpc: "2.0", id, result: {} }))
      if (method === "thread/fork") {
        writeFileSync(${JSON.stringify(`${fork}.part`)}, JSON.stringify(params))
        renameSync(${JSON.stringify(`${fork}.part`)}, ${JSON.stringify(fork)})
        while (mayAnswer !== null && !existsSync(mayAnswer)) await Bun.sleep(20)
        console.log(JSON.stringify({ jsonrpc: "2.0", id, error: { code: -32603, message: "probe stops at fork" } }))
        break
      }
    }
    `,
    { mode: 0o755 },
  )
  return { codex, fork }
}

export function sharedCodexFixture() {
  const stops: Stop[] = []
  afterEach(async () => {
    useRowGuard(60_000)
    await runStops(stops)
  }, 60_000)
  const makeDirectory = temporaryDirectories("codex-shared")
  const makePreloadDirectory = temporaryDirectories("codex-shared-preload", {
    root: bunModuleRoot(),
  })
  const makeSocketDirectory = temporaryDirectories(socketPrefix, {
    root: socketRoot("the shared-Codex fixture's tool socket", (parent) =>
      socketPathRefusal(join(parent, `${socketPrefix}-XXXXXX`, "codex-envoy-XXXXXX", "tools.sock")),
    ),
  })
  return {
    makeDirectory,
    makePreloadDirectory,
    stops,
    startSharedAppServer: startSharedAppServer.bind(null, {
      makeDirectory,
      makePreloadDirectory,
      makeSocketDirectory,
      stops,
    }),
  }
}

const ServerEntry = z.object({ pid: z.number() })
const RegisteredServer = z.object({ pid: z.number(), started: z.string() })

export interface OpenedSession extends NativeEvent {
  readonly isOpen: boolean
}

function standbysOf(pid: number, started: string): Owned[] {
  return processesWhere((each) => {
    const args = commandLine(each)
    const at = args.indexOf("--codex-standby")
    return at >= 0 && args[at + 1] === String(pid) && args[at + 2] === started
  })
}

interface PathBroker {
  readonly nativeUrl: string
  readonly onNative: string
  readonly trades: TokenRequest[]
}

interface CodexServices {
  readonly ENVOY_NATS_URL: string
  readonly ENVOY_URL: string
  readonly [name: string]: string
}

async function startSharedAppServer(
  {
    makeDirectory,
    makePreloadDirectory,
    makeSocketDirectory,
    stops,
  }: {
    makeDirectory: TemporaryDirectoryMaker
    makePreloadDirectory: TemporaryDirectoryMaker
    makeSocketDirectory: TemporaryDirectoryMaker
    stops: Stop[]
  },
  servers: number,
  options: {
    readonly standby?: boolean
    readonly legacy?: boolean
    readonly keepAppRunning?: boolean
    readonly preload?: string
    readonly endingCatchUps?: number
    readonly podSession?: string
    readonly requestedSession?: string
    readonly projectedTokenContents?: string
    readonly dispatch?: (request: Request) => Promise<Response>
    readonly program?: "plugin"
    readonly paths?: PathBroker
  } = {},
) {
  const root = makeDirectory()
  const podSession = options.podSession
  const { paths } = options
  const hub = new FakeNatsServer({ host: loopbackHost(), nonce: "pod-nonce" })
  const machineToken = fixtureSecret("pod")
  const accessToken = podSession === undefined ? undefined : fixtureSecret("cipher")
  let exchangeAttempts = 0
  let tradedSession: string | null = null
  const refusedSessions: (string | null)[] = []
  const exchangeResponses = new Map<string | null, { status: number; reason: string | undefined }>()
  const lookups: string[] = []
  const tokenFile = join(root, "projected-token")
  writeFileSync(tokenFile, options.projectedTokenContents ?? `${machineToken}\n`)
  const listener = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    idleTimeout: 0,
    fetch: async (request) => {
      const url = new URL(request.url)
      if (podSession === undefined && url.pathname === "/v1/oauth/token") {
        const form = new URLSearchParams(await request.text())
        const session = form.get("session")
        const trade = { session, paths: form.get("envoy_paths"), token: fixtureSecret("cipher") }
        paths?.trades.push(trade)
        if (trade.paths === null) {
          return cipherTokenResponse(trade.token, 900, { credential_id: "shared" })
        }
        const isOnNative = paths === undefined || session === paths.onNative
        return Response.json(
          pathGrant(trade.token, { envoy_path: isOnNative ? "native" : "legacy" }),
        )
      }
      const proved =
        tradedSession !== null &&
        request.headers.get("authorization") === `DPoP ${accessToken}` &&
        request.headers.has("dpop")
      if (
        podSession !== undefined &&
        request.method === "POST" &&
        url.pathname === "/v1/oauth/token"
      ) {
        exchangeAttempts += 1
        const form = new URLSearchParams(await request.text())
        const session = form.get("session")
        let response: Response
        if (form.get("subject_token") !== machineToken) {
          response = Response.json({ error: "invalid_grant" }, { status: 400 })
        } else if (session !== podSession) {
          refusedSessions.push(session)
          response = unregisteredPodResponse(session ?? "")
        } else {
          tradedSession = session
          if (accessToken === undefined) throw new Error("pod exchange has no access token")
          response =
            form.get("envoy_paths") === null
              ? cipherTokenResponse(accessToken, 900, { credential_id: "pod-credential" })
              : Response.json(pathGrant(accessToken, { envoy_path: "native" }))
        }
        const body = (await response.clone().json()) as { error_description?: string }
        exchangeResponses.set(session, {
          status: response.status,
          reason: body.error_description?.split(":", 1)[0],
        })
        return response
      }
      if (
        podSession !== undefined &&
        request.method === "GET" &&
        url.pathname === "/api/v1/whoami"
      ) {
        return proved
          ? Response.json({
              kind: "agent",
              owner: "ada@example.com",
              service: null,
              session: tradedSession,
            })
          : Response.json({ error: "unauthorized" }, { status: 401 })
      }
      if (podSession !== undefined && proved && request.method === "GET") {
        const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname)
        if (
          answers?.[1] === podSession ||
          (url.pathname === "/api/v1/asks/open" &&
            url.searchParams.get("author_session") === podSession)
        ) {
          lookups.push(url.pathname)
          return Response.json({ items: [], total: 0 })
        }
      }
      return (
        (await options.dispatch?.(request)) ??
        Response.json({ error: "not found" }, { status: 404 })
      )
    },
  })
  stops.push(async () => {
    listener.stop(true)
    try {
      await settled("the stand-in NATS hub to stop", hub.stop())
    } catch (error) {
      hub.stopNow()
      throw error
    }
  })
  const podEnv = {
    ...(podSession === undefined
      ? {}
      : {
          AGENT_SESSION_OMP_ID: options.requestedSession ?? podSession,
          CODEX_ENVOY_POD_REGISTRATION_PID: "self",
        }),
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    AGENT_SECRETS_URL: listener.url.origin,
    DISPATCH_STATE_DIR: join(root, "dispatch-state"),
    DISPATCH_TOKEN_BROKER: "1",
    DISPATCH_URL: listener.url.origin,
    NATS_AUTH: "broker",
  }
  const services: CodexServices = {
    ENVOY_NATS_URL: hub.url,
    ENVOY_NATIVE_NATS_URL: paths?.nativeUrl ?? hub.url,
    ENVOY_URL: listener.url.origin,
    ...podEnv,
  }
  const start = startCodex.bind(null, { makePreloadDirectory, makeSocketDirectory, stops })
  const runsPlugin = paths !== undefined || options.program === "plugin"
  const codex = start(root, servers, services, { ...options, runsPlugin })
  const give = (thread: string, payload: string): SentFrame => codex.native.give(thread, payload)
  const send = (thread: string, text: string, name: string): SentFrame =>
    give(
      thread,
      JSON.stringify({
        event_id: `evt-${name}`,
        source: "agent",
        source_session: "ses_peer",
        topic: legacyAgentSubject(thread),
        dedupe_key: `delivery-${name}`,
        issued_at: 1_760_000_000_000,
        payload_summary: text,
      }),
    )
  return {
    ...codex,
    lookups,
    exchangeAttempts: () => exchangeAttempts,
    exchangeResponses,
    env: { ...codex.env, ...podEnv },
    give,
    hub,
    refusedSessions,
    accessToken,
    send,
    startSecondCodex: (second: { readonly legacy?: boolean } = {}) =>
      start(
        makeDirectory(),
        1,
        { ...services, CODEX_ENVOY_POD_REGISTRATION_PID: String(codex.app.pid) },
        { ...second, runsPlugin: false },
      ),
  }
}

function startCodex(
  {
    makePreloadDirectory,
    makeSocketDirectory,
    stops,
  }: {
    makePreloadDirectory: TemporaryDirectoryMaker
    makeSocketDirectory: TemporaryDirectoryMaker
    stops: Stop[]
  },
  root: string,
  servers: number,
  services: CodexServices,
  options: {
    readonly standby?: boolean
    readonly legacy?: boolean
    readonly keepAppRunning?: boolean
    readonly preload?: string
    readonly endingCatchUps?: number
    readonly runsPlugin: boolean
  },
) {
  const native = new NativeLink()
  const entry = options.runsPlugin ? channelEntry : nativeEntry
  const hasLink = servers === 1 && !options.runsPlugin
  const events = join(root, "native-events.jsonl")
  const settings: NativeSettings = { path: "native", events }
  const state = join(root, "state")
  mkdirSync(state, { recursive: true })
  const queuedDirectory = join(root, "queued")
  mkdirSync(queuedDirectory)
  const codex = join(root, "codex")
  writeFileSync(
    codex,
    [
      "#!/bin/sh",
      queueAppServer(queuedDirectory),
      `call=$(mktemp -d '${queuedDirectory}/XXXXXX') || exit 1`,
      `for arg in "$@"; do printf '%s\\0' "$arg"; done > "$call/args.part" || exit 1`,
      `mv "$call/args.part" "$call/args"`,
      "",
    ].join("\n"),
  )
  chmodSync(codex, 0o755)
  const env = {
    PATH: process.env["PATH"] ?? "",
    HOME: root,
    TMPDIR: makeSocketDirectory(),
    ENVOY_NATS_URL: services.ENVOY_NATS_URL,
    ENVOY_URL: services.ENVOY_URL,
    PLUGIN_DATA: state,
    XDG_RUNTIME_DIR: root,
    ENVOY_SESSION_TITLE: "the shared app server's own title",
    TMUX: "/tmp/tmux-test/default,1,0",
    TMUX_PANE: "%999",
    ...NO_TRANSPILER_CACHE,
  }
  const mcpEnv: Record<string, string | undefined> = {
    ...env,
    ...Object.fromEntries(
      Object.entries(services).filter(([name]) => mcpServers.envoy.env_vars.includes(name)),
    ),
    LEGION_TEST_CODEX_NATIVE: JSON.stringify(settings),
  }
  const bindAppPid =
    'if [ "$CODEX_ENVOY_POD_REGISTRATION_PID" = self ]; then export CODEX_ENVOY_POD_REGISTRATION_PID=$$; fi; '
  const readers: Collected[] = []
  const read = (stream: ReadableStream<Uint8Array>): Collected => {
    const reader = collected(stream)
    reader.ended.catch(() => undefined)
    readers.push(reader)
    return reader
  }
  const stderr = (): string => readers.map((reader) => reader.text()).join("")
  const limits = join(makePreloadDirectory(), "held-limits.ts")
  writeFileSync(
    limits,
    `
      import { spyOn } from "bun:test"
      import { writeFileSync } from "node:fs"
      import * as timers from "node:timers/promises"
      const held = (limit) => writeFileSync(${JSON.stringify(join(root, "held-"))} + limit, "")
      if (process.argv.includes("--codex-standby"))
        spyOn(performance, "now").mockReturnValue(0).mockImplementationOnce(() => {
          held("standby")
          return 0
        })
      const delay = timers.setTimeout
      let ending = ${options.endingCatchUps ?? 0}
      spyOn(timers, "setTimeout").mockImplementation((ms, value, options) => {
        const catchUp = ms === 1_000 && value === undefined && options?.signal !== undefined
        if (!catchUp || ending-- > 0) return delay(ms, value, options)
        held("catch-up")
        return delay(${LONGEST_TIMER_MS}, value, options)
      })
    `,
  )
  const app = Bun.spawn(
    [
      "/bin/sh",
      "-c",
      bindAppPid +
        (options.standby === true
          ? 'read -r started; "$2" --preload "$5" "$3" --codex-standby "$$" "$started" & read -r _; wait'
          : // biome-ignore lint/suspicious/noTemplateCurlyInString: `${4:+…}` is the shell's parameter expansion, not a template.
            'exec 9<&0; i=0; while [ "$i" -lt "$1" ]; do "$2" --preload "$5" ${4:+--preload "$4"} "$3" --host codex <&9 & i=$((i + 1)); done; wait' +
            (options.keepAppRunning === true ? "; read -r _" : "")),
      options.legacy === true ? "codex-exec" : "app-server",
      String(servers),
      process.execPath,
      entry,
      options.preload ?? "",
      limits,
    ],
    {
      cwd: state,
      env: { ...mcpEnv, SHELL_APP_SOURCE: "active-codex" },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      detached: true,
      ...(hasLink ? { ipc: native.answered } : {}),
    },
  )
  if (hasLink) native.opened((call) => app.send(call))
  const appGroup = groupLeader(app.pid)
  const appStderr = read(app.stderr)
  const appStdout = collected(app.stdout)
  appStdout.ended.catch(() => undefined)
  const started = processStarted(app.pid)
  if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
  const threads = join(state, "codex-sessions", String(app.pid))
  const serversDirectory = join(state, "codex-servers", String(app.pid))
  const stopped = new AbortController()
  let failed = false
  const stopGracefully = async (): Promise<void> => {
    app.stdin.end()
    await settled("the stand-in app server's exit", app.exited)
    await until(
      "the standbys of the stand-in app server to end",
      () => standbysOf(app.pid, started).length === 0,
    )
    await settled("the stand-in app server's stderr to end", appStderr.ended)
    await settled("the stand-in app server's stdout to end", appStdout.ended)
  }
  const killEverything = (): Owned[] => {
    const members = groupOf(appGroup)
    killGroupOf(appGroup)
    const killed = [...members, ...registered(), ...standbysOf(app.pid, started)]
    for (const each of killed) killProcess(each)
    return killed
  }
  const stopByKill = async (failures: unknown[]): Promise<void> => {
    try {
      const killed = killEverything()
      await app.exited
      await afterKill(() => {
        if (killed.some(runs)) return false
        const found = standbysOf(app.pid, started)
        for (const standby of found) killProcess(standby)
        killed.push(...found)
        return found.length === 0
      })
      appStderr.cancel()
      appStdout.cancel()
      await Promise.all([appStderr.ended, appStdout.ended])
    } catch (error) {
      failures.push(error)
    } finally {
      stopEach([() => app.stdin.end()], failures)
    }
  }
  stops.push(async () => {
    stopped.abort()
    const failures: unknown[] = []
    if (!failed) {
      try {
        await stopGracefully()
        return
      } catch (error) {
        failures.push(failedWith(error))
      }
    }
    await stopByKill(failures)
    throwFirst(failures)
  })

  const generations = new Map<string, string>()
  const record = async (
    thread: string,
    directory: string,
    source = "startup",
    transcriptPath?: string,
    executable = codex,
  ): Promise<void> => {
    const cwd = join(root, directory)
    mkdirSync(cwd, { recursive: true })
    const defaultPath = join(root, `${thread}.jsonl`)
    if (transcriptPath === undefined) appendFileSync(defaultPath, "")
    const generation = crypto.randomUUID()
    generations.set(thread, generation)
    const value = {
      codex_executable: executable,
      codex_home: join(root, "codex-home"),
      codex_started: started,
      cwd,
      session_id: thread,
      source,
      transcript_path: transcriptPath ?? defaultPath,
    }
    if (options.legacy === true) {
      await settledFact(
        `the record of the embedded Codex thread ${thread} written`,
        writeCodexSessionRecord(codexSessionRecordFile(state, app.pid), value),
      )
    } else {
      await settledFact(
        `the shared record of thread ${thread} written`,
        writeSharedCodexRecord(
          join(threads, `${thread}.json`),
          { ...value, generation },
          stopped.signal,
        ),
      )
    }
  }
  const end = (thread: string): Promise<void> =>
    markSharedCodexThreadEnded(join(threads, `${thread}.json`), generations.get(thread) ?? "")
  const load = (thread: string, directory: string): Promise<void> =>
    record(thread, directory, "resume")
  const leaveRegistration = (thread: string, instance: string): Promise<void> =>
    recordSharedCodexRegistration(join(threads, `${thread}.json`), instance)
  const opened = (): readonly OpenedSession[] => {
    const all: NativeEvent[] = existsSync(events)
      ? completeLines(readFileSync(events, "utf8")).map((line) => JSON.parse(line))
      : []
    const closed = new Set(
      all.flatMap(({ kind, process: instance }) => (kind === "closed" ? [instance] : [])),
    )
    return all.flatMap((event) =>
      event.kind === "opened" ? [{ ...event, isOpen: !closed.has(event.process) }] : [],
    )
  }
  const live = (thread: string): boolean =>
    opened().some(({ session, isOpen }) => session === thread && isOpen)
  const queued = (): string[][] =>
    readdirSync(queuedDirectory)
      .sort()
      .flatMap((call) => {
        let args: string
        try {
          args = readFileSync(join(queuedDirectory, call, "args"), "utf8")
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code === "ENOENT") return []
          throw error
        }
        return [args.split("\0").slice(0, -1)]
      })
  const serverEntries = (): unknown[] => {
    let names: string[] = []
    try {
      names = readdirSync(serversDirectory).filter((name) => /^\d+\.json$/.test(name))
    } catch {
      return []
    }
    return names
      .sort((a, b) => Number.parseInt(a, 10) - Number.parseInt(b, 10))
      .flatMap((name) => {
        try {
          return [JSON.parse(readFileSync(join(serversDirectory, name), "utf8")) as unknown]
        } catch {
          return []
        }
      })
  }
  const serversInOrder = (): number[] =>
    serverEntries().flatMap((entry) => {
      const parsed = ServerEntry.safeParse(entry)
      return parsed.success ? [parsed.data.pid] : []
    })
  const registered = (): Owned[] =>
    serverEntries().flatMap((entry) => {
      const parsed = RegisteredServer.safeParse(entry)
      return parsed.success ? [{ pid: parsed.data.pid, start: parsed.data.started }] : []
    })
  const describeState = (): string => {
    let calls: string
    try {
      calls = JSON.stringify(queued())
    } catch (error) {
      calls = `(state unreadable: ${error instanceof Error ? error.message : String(error)})`
    }
    return `opened ${JSON.stringify(opened())}; queued ${calls}; stderr:\n${stderr()}`
  }
  const failedWith = (error: unknown): Error => {
    const message = error instanceof Error ? error.message : String(error)
    return new Error(`${message}; ${describeState()}`, { cause: error })
  }
  const untilFact = async (
    what: string,
    probe: () => boolean | Promise<boolean>,
  ): Promise<void> => {
    try {
      await until(what, probe)
    } catch (error) {
      failed = true
      throw failedWith(error)
    }
  }
  const settledFact = async <T>(what: string, promise: PromiseLike<T>): Promise<T> => {
    let outcome: { readonly value: T } | { readonly error: unknown }
    try {
      outcome = await settled(
        what,
        Promise.resolve(promise).then(
          (value) => ({ value }),
          (error: unknown) => ({ error }),
        ),
      )
    } catch (error) {
      failed = true
      throw failedWith(error)
    }
    if ("error" in outcome) throw outcome.error
    return outcome.value
  }
  let requests = 0
  let readThrough = 0
  const request = async (method: string, params: unknown): Promise<unknown> => {
    const id = ++requests
    app.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`)
    await settledFact(`the plugin server to receive ${method}`, Promise.resolve(app.stdin.flush()))
    let reply: unknown
    await untilFact(`the plugin server's answer to ${method}`, () => {
      const output = appStdout.text()
      for (
        let end = output.indexOf("\n", readThrough);
        end !== -1;
        end = output.indexOf("\n", readThrough)
      ) {
        const line = output.slice(readThrough, end)
        readThrough = end + 1
        const message = JSON.parse(line) as { id?: unknown }
        if (message.id !== id) continue
        reply = message
        return true
      }
      return false
    })
    return reply
  }
  let initialized: Promise<void> | undefined
  const callTool = async (name: string, thread: string): Promise<unknown> => {
    if (servers !== 1 || options.standby === true) {
      throw new Error("a tool call needs the one plugin server that reads the app server's input")
    }
    initialized ??= request("initialize", {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "codex-shared-fixture", version: "0" },
    }).then(() => {
      app.stdin.write('{"jsonrpc":"2.0","method":"notifications/initialized"}\n')
    })
    await initialized
    return request("tools/call", { name, arguments: {}, _meta: { threadId: thread } })
  }
  const spawnStandby = (preload?: string) => {
    const standby = Bun.spawn(
      [
        process.execPath,
        "--preload",
        limits,
        ...(preload === undefined ? [] : ["--preload", preload]),
        entry,
        "--codex-standby",
        String(app.pid),
        started,
      ],
      {
        cwd: state,
        env: {
          ...mcpEnv,
          ...(mcpEnv["CODEX_ENVOY_POD_REGISTRATION_PID"] === "self"
            ? { CODEX_ENVOY_POD_REGISTRATION_PID: String(app.pid) }
            : {}),
        },
        stdin: "ignore",
        stdout: "ignore",
        stderr: "pipe",
        detached: true,
        ...(servers === 0 ? { ipc: native.answered } : {}),
      },
    )
    if (servers === 0) native.opened((call) => standby.send(call))
    const standbyGroup = groupLeader(standby.pid)
    const standbyStderr = read(standby.stderr)
    stops.push(async () => {
      killGroupOf(standbyGroup)
      await standby.exited
      await standbyStderr.ended
    })
    return standby
  }
  return {
    app,
    callTool,
    end,
    env,
    leaveRegistration,
    live,
    load,
    native,
    opened,
    queued,
    record,
    root,
    serversDirectory,
    serversInOrder,
    settled: settledFact,
    spawnStandby,
    startStandby: () => app.stdin.write(`${started}\n`),
    stderr,
    toolSignal: stopped.signal,
    until: untilFact,
    waitingIn: (thread: string): readonly string[] =>
      queuedCalls(queuedDirectory).flatMap((queued) =>
        queued.thread === thread ? [queued.text] : [],
      ),
  }
}
