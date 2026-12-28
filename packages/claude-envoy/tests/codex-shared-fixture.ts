import { afterEach } from "bun:test"
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { setCodexThreadAdmission } from "@legion/envoy-client/codex-dispatch"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { useRowGuard } from "@legion/test-fixtures/deadline"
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
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories"
import { LONGEST_TIMER_MS, settled, until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { processStarted } from "../src/codex/codex-process-reads"
import {
  codexSessionRecordFile,
  markSharedCodexThreadEnded,
  recordSharedCodexRegistration,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { afterKill, runStops, type Stop, stopEach, throwFirst } from "./cleanup-sequence"
import { appServerStandIn } from "./codex-app-server-stand-in"
import { codexFixtureRelay, codexShellFixture } from "./codex-launch-fixture"
import { FakeNatsServer } from "./fake-nats-server"
import { type Collected, collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

export const A = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
export const B = "019b7e21-6c2f-7e3b-8d5a-1c2e3f4a5b6c"
const socketPrefix = "codex-shared-socket"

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

interface Registration {
  readonly session: string
  readonly title: string
  readonly dir: string
  readonly plugin: string
  readonly instance: string | undefined
}

interface Deregistration {
  readonly session: string
  readonly instance: string | null
}

function standbysOf(pid: number, started: string): Owned[] {
  return processesWhere((each) => {
    const args = commandLine(each)
    const at = args.indexOf("--codex-standby")
    return at >= 0 && args[at + 1] === String(pid) && args[at + 2] === started
  })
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
    readonly beforeDeregister?: (session: string) => Promise<void>
    readonly failFirstDeregister?: boolean
    readonly preload?: string
    readonly endingCatchUps?: number
  } = {},
) {
  const root = makeDirectory()
  const state = join(root, "state")
  mkdirSync(state, { recursive: true })
  const hub = new FakeNatsServer({ host: loopbackHost() })
  const registrations: Registration[] = []
  const deregistrations: Deregistration[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    idleTimeout: 0,
    fetch: async (request) => {
      const url = new URL(request.url)
      if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const body = read.body as {
          session_id: string
          topics: string[]
          title: string
          dir: string
          plugin: string
          client_instance_id?: string
        }
        registrations.push({
          dir: body.dir,
          instance: body.client_instance_id,
          plugin: body.plugin,
          session: body.session_id,
          title: body.title,
        })
        return Response.json({
          session_id: body.session_id,
          machine_id: "test",
          dir: body.dir,
          topics: body.topics,
          delivery: consumerDelivery(body.session_id),
        })
      }
      if (request.method === "DELETE" && url.pathname.startsWith("/v1/sessions/")) {
        const session = decodeURIComponent(url.pathname.slice("/v1/sessions/".length))
        deregistrations.push({
          instance: url.searchParams.get("client_instance_id"),
          session,
        })
        await options.beforeDeregister?.(session)
        if (options.failFirstDeregister && deregistrations.length === 1)
          return new Response(null, { status: 503 })
        return new Response(null, { status: 200 })
      }
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  const queuedDirectory = join(root, "queued")
  mkdirSync(queuedDirectory)
  const codex = join(root, "codex")
  writeFileSync(
    codex,
    appServerStandIn(`const call = mkdtempSync(join(${JSON.stringify(queuedDirectory)}, "line-"));
      writeFileSync(join(call, "args.part"), [threadId, text, clientId].map((field) => field + "\\0").join(""));
      renameSync(join(call, "args.part"), join(call, "args"));`),
  )
  chmodSync(codex, 0o755)
  const shell = codexShellFixture(makeSocketDirectory())
  stops.push(codexFixtureRelay(shell.directory, codex))
  const env = {
    ...shell.env,
    PATH: process.env["PATH"] ?? "",
    HOME: root,
    TMPDIR: makeSocketDirectory(),
    ENVOY_NATS_URL: hub.url,
    ENVOY_URL: listener.url.origin,
    PLUGIN_DATA: state,
    XDG_RUNTIME_DIR: root,
    ENVOY_SESSION_TITLE: "the shared app server's own title",
    TMUX: "/tmp/tmux-test/default,1,0",
    TMUX_PANE: "%999",
    ...NO_TRANSPILER_CACHE,
  }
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
      const timeout = AbortSignal.timeout.bind(AbortSignal)
      spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
        if (ms !== 1_000) return timeout(ms)
        held("delete")
        return new AbortController().signal
      })
      if (process.argv.includes("--codex-standby") && ${!options.failFirstDeregister})
        spyOn(performance, "now").mockReturnValue(0).mockImplementationOnce(() => {
          held("standby")
          return 0
        })
      const delay = timers.setTimeout
      let ending = ${options.endingCatchUps ?? 0}
      spyOn(timers, "setTimeout").mockImplementation((ms, value, options) => {
        if (ms !== 1_000 || options?.signal === undefined || ending-- > 0)
          return delay(ms, value, options)
        held("catch-up")
        return delay(${LONGEST_TIMER_MS}, value, options)
      })
    `,
  )
  const app = Bun.spawn(
    [
      shell.command,
      "-c",
      shell.script(
        options.standby === true
          ? 'read -r started; "$2" --preload "$5" "$3" --codex-standby "$$" "$started" & read -r _; wait'
          : // biome-ignore lint/suspicious/noTemplateCurlyInString: `${4:+…}` is the shell's parameter expansion, not a template.
            'exec 3<&0; i=0; while [ "$i" -lt "$1" ]; do "$2" --preload "$5" ${4:+--preload "$4"} "$3" --host codex <&3 & i=$((i + 1)); done; wait',
      ),
      options.legacy === true ? "codex-exec" : "app-server",
      String(servers),
      process.execPath,
      channelEntry,
      options.preload ?? "",
      limits,
    ],
    {
      cwd: state,
      env,
      stdin: "pipe",
      stdout: "ignore",
      stderr: "pipe",
      detached: true,
    },
  )
  const appGroup = groupLeader(app.pid)
  const appStderr = read(app.stderr)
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
    listener.stop(true)
    await settled("the stand-in NATS hub to stop", hub.stop())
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
      await appStderr.ended
    } catch (error) {
      failures.push(error)
    } finally {
      stopEach([() => app.stdin.end(), () => hub.stopNow(), () => listener.stop(true)], failures)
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
    transcriptPath: string | null = null,
  ): Promise<void> => {
    const cwd = join(root, directory)
    mkdirSync(cwd, { recursive: true })
    setCodexThreadAdmission(shell.directory, thread, true)
    const generation = crypto.randomUUID()
    generations.set(thread, generation)
    const value = {
      codex_executable: codex,
      codex_home: join(root, "codex-home"),
      codex_started: started,
      cwd,
      session_id: thread,
      source,
      transcript_path: transcriptPath,
    }
    if (options.legacy === true) {
      await writeCodexSessionRecord(codexSessionRecordFile(state, app.pid), value)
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
    recordSharedCodexRegistration(
      join(threads, `${thread}.json`),
      generations.get(thread) ?? "",
      instance,
    )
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
    return `registrations ${JSON.stringify(registrations)}; deregistrations ${JSON.stringify(deregistrations)}; queued ${calls}; stderr:\n${stderr()}`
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
  const send = (thread: string, seq: number, text: string, reply: string): void => {
    hub.deliverRelay(thread, {
      subject: legacyAgentSubject(thread),
      seq,
      payload: JSON.stringify({
        event_id: `evt-${reply}`,
        source: "agent",
        source_session: "ses_peer",
        topic: legacyAgentSubject(thread),
        dedupe_key: `delivery-${reply}`,
        issued_at: 1_760_000_000_000,
        payload_summary: text,
      }),
      reply,
    })
  }
  const relaySubscribed = (thread: string): boolean =>
    hub.subscribed.includes(deliverSubject(thread))
  const live = (thread: string): boolean =>
    relaySubscribed(thread) && registrations.some((each) => each.session === thread)
  const spawnStandby = (preload?: string) => {
    const standby = Bun.spawn(
      [
        process.execPath,
        "--preload",
        limits,
        ...(preload === undefined ? [] : ["--preload", preload]),
        channelEntry,
        "--codex-standby",
        String(app.pid),
        started,
      ],
      {
        cwd: state,
        env: { ...env, ...NO_TRANSPILER_CACHE },
        stdin: "ignore",
        stdout: "ignore",
        stderr: "pipe",
        detached: true,
      },
    )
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
    deregistrations,
    end,
    hub,
    live,
    leaveRegistration,
    load,
    queued,
    record,
    registrations,
    root,
    send,
    serversDirectory,
    serversInOrder,
    settled: settledFact,
    spawnStandby,
    startStandby: () => app.stdin.write(`${started}\n`),
    stderr,
    toolSignal: stopped.signal,
    until: untilFact,
  }
}
