// The Codex plugin under Codex's shared app server, which runs one session per thread in a single
// `codex app-server` process (plain `codex` on Codex 0.170.0 and 0.171.0, and `codex agents`).
//
// A shell whose arguments name `app-server` stands in for that process: the plugin tells it apart
// by its command line (`sharedAppServer`). The plugin's hook and its MCP servers run as that
// shell's children, as Codex runs them as the app server's, with a stand-in listener, a stand-in
// NATS hub and a stand-in `codex` binary that writes each `codex queue` it is asked for to a file.
// The thread records are written where the hook writes them, `codex-sessions/<app server pid>/
// <thread id>.json`, and the hook's own rows run the hook itself.
import { afterEach, describe, expect, test } from "bun:test"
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
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { killGroup } from "@legion/envoy-client/process-group"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { z } from "zod"
import {
  codexInboxDirectory,
  inboxContext,
  inboxDeliveries,
  takeInbox,
  takenBy,
} from "../src/codex/codex-inbox"
import {
  acceptingCodexOwner,
  codexServersDirectory,
  registerServer,
  unregisterServer,
} from "../src/codex/codex-owner"
import {
  codexSessionRecordFile,
  markSharedCodexThreadEnded,
  readSharedCodexState,
  recordSharedCodexRegistration,
  sharedCodexMutationDirectory,
  sharedCodexRecordFile,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { callSharedCodexTool } from "../src/codex/codex-tool-link"
import { transcriptReader } from "../src/codex/codex-transcript"
import { processStarted, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  afterKill,
  killProcess,
  type Owned,
  ownedNow,
  procStat,
  runStops,
  runs,
  type Stop,
  throwFirst,
} from "./cleanup-sequence"
import { FakeNatsServer } from "./fake-nats-server"
import { recordedTakes } from "./recorded-takes"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const hookEntry = resolve(import.meta.dir, "..", "hooks", "codex-hook.ts")

/** Bun's timeout of the cleanup hook, and the row guard its stops' named waits end by: one value,
 *  so that a stop's named wait gives up by name before Bun ends the hook, and that stop's kill,
 *  with its plain waits for what the kill makes certain, still ends before it. */
const CLEANUP_GUARD_MS = 60_000
// Registered before the directory makers: Bun runs a file's `afterEach` hooks in the order they
// were registered, and a server still running when its directory is removed writes its state back
// into it (`state/codex-servers/<pid>`), which outlives the row.
const stops: Stop[] = []
afterEach(async () => {
  // The preload's mark at the row body's end forgets the row's guard, so a stop's named waits
  // (`settled`, `until`) end by this hook's own guard, naming what they waited for. A stop whose
  // named wait fails, or whose fixture failed, kills what it started and then waits plainly only
  // for what that kill makes certain.
  useRowGuard(CLEANUP_GUARD_MS)
  await runStops(stops)
}, CLEANUP_GUARD_MS)

const makeDirectory = temporaryDirectories("codex-shared")
const makePreloadDirectory = temporaryDirectories("codex-read-preload", { root: bunModuleRoot() })

/** Two Codex thread ids, in the shape Codex gives one, whose short ids differ. */
const A = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
const B = "019b7e21-6c2f-7e3b-8d5a-1c2e3f4a5b6c"

/** A plugin server's entry among the app server's servers (`../src/codex/codex-owner`). */
const ServerEntry = z.object({ pid: z.number() })
/** An entry with the start its server registered with, which a kill checks the pid against. */
const RegisteredServer = z.object({ pid: z.number(), started: z.string() })

/** One registration the listener was sent. */
interface Registration {
  readonly session: string
  readonly title: string
  readonly dir: string
  readonly plugin: string
  readonly instance: string | undefined
}

/** One deregistration the listener was sent. */
interface Deregistration {
  readonly session: string
  readonly instance: string | null
}

/** Process `pid`'s children, from each `/proc/<pid>/task/<tid>/children`. */
function childrenOf(pid: number): Owned[] {
  let tasks: string[]
  try {
    tasks = readdirSync(`/proc/${pid}/task`)
  } catch {
    return []
  }
  return tasks.flatMap((task) => {
    let children: string
    try {
      children = readFileSync(`/proc/${pid}/task/${task}/children`, "utf8")
    } catch {
      return []
    }
    return (children.match(/\d+/g) ?? []).map(Number).flatMap(ownedNow)
  })
}

/** Kills `child` if it still runs, its own children first: they leave its tree once it is gone. */
function killNow(child: Subprocess): void {
  if (child.exitCode !== null || child.signalCode !== null) return
  for (const each of childrenOf(child.pid)) killProcess(each)
  child.kill("SIGKILL")
}

/** The processes of process group `group` but its zombies, from each `/proc/<pid>/stat`. */
function groupOf(group: number): Owned[] {
  return readdirSync("/proc").flatMap((name) => {
    if (!/^\d+$/.test(name)) return []
    const stat = procStat(Number(name))
    return stat?.group === group && stat.state !== "Z"
      ? [{ pid: Number(name), start: stat.start }]
      : []
  })
}

/** Whether process `pid` is a separate standby (`--codex-standby`), from its command line. */
function isSeparateStandby(pid: number): boolean {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").includes("--codex-standby")
  } catch {
    return false
  }
}

/** The separate standbys of the app server that is process `pid`, started at `started`
 *  (`--codex-standby <pid> <started>`), from /proc: the start tells it from a later process that
 *  took the pid. One a plugin server starts itself (`spawnCodexEnvoyStandby`) is detached, so it is
 *  no child of the app, and in no group of the app's. */
function standbysOf(pid: number, started: string): Owned[] {
  return readdirSync("/proc").flatMap((name) => {
    if (!/^\d+$/.test(name)) return []
    let args: string[]
    try {
      args = readFileSync(`/proc/${name}/cmdline`, "utf8").split("\0")
    } catch {
      return []
    }
    const at = args.indexOf("--codex-standby")
    return at >= 0 && args[at + 1] === String(pid) && args[at + 2] === started
      ? ownedNow(Number(name))
      : []
  })
}

/**
 * The stand-in shared app server, running `servers` plugin MCP servers as its children, each
 * reading the shell's standard input as Codex keeps each server's MCP pipe open, against a stand-in
 * listener and NATS hub.
 */
async function startSharedAppServer(
  servers: number,
  options: {
    readonly standby?: boolean
    /** Use the single-session process record and command line that `codex exec` uses. */
    readonly legacy?: boolean
    readonly beforeDeregister?: (session: string) => Promise<void>
    /** A module each plugin server preloads (`bun --preload`). */
    readonly preload?: string
  } = {},
) {
  const root = makeDirectory()
  const state = join(root, "state")
  mkdirSync(state, { recursive: true })
  const hub = new FakeNatsServer()
  const registrations: Registration[] = []
  const deregistrations: Deregistration[] = []
  // The stand-in listener listens at an address of its own, out of reach on Linux of a client of
  // another test that still dials its port at 127.0.0.1, and refuses by name a POST body that is
  // no JSON object before it records the registration (`loopbackHost`, `readStandinBody`).
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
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
        return new Response(null, { status: 200 })
      }
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  // The stand-in `codex`. Each call reserves a directory of its own under `queuedDirectory`,
  // writes its arguments there, each followed by a NUL, under a temporary name, and then renames
  // that file to `args`. So two calls at once never write into one file, and since a rename is
  // atomic, the reader sees all of a call's arguments or none of them.
  const queuedDirectory = join(root, "queued")
  mkdirSync(queuedDirectory)
  const codex = join(root, "codex")
  writeFileSync(
    codex,
    [
      "#!/bin/sh",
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
    ENVOY_NATS_URL: hub.url,
    ENVOY_URL: listener.url.origin,
    PLUGIN_DATA: state,
    XDG_RUNTIME_DIR: root,
    // One process serves every thread, so its environment's title names none of them.
    ENVOY_SESSION_TITLE: "the shared app server's own title",
    TMUX: "/tmp/tmux-test/default,1,0",
    TMUX_PANE: "%999",
    ...NO_TRANSPILER_CACHE,
  }
  const readers: { readonly text: () => string; readonly ended: Promise<string> }[] = []
  /** Reads `stream` from the spawn on (`collected`). A read that fails fails the stop's wait for
   *  its end, as a hook's failed read fails `hookExit`; until then it is held, not unhandled. */
  const read = (stream: ReadableStream<Uint8Array>): Promise<string> => {
    const reader = collected(stream)
    reader.ended.catch(() => undefined)
    readers.push(reader)
    return reader.ended
  }
  /** Everything the stand-in app server's processes and the spawned standbys wrote to stderr. */
  const stderr = (): string => readers.map((reader) => reader.text()).join("")
  // `sh -c <script> app-server …`: the arguments after the script start with `app-server`, which
  // is what names Codex's shared app server. `exec 3<&0` keeps the shell's standard input for the
  // servers, since a background job's own is /dev/null. `$4` names a module each server preloads.
  const app = Bun.spawn(
    [
      "sh",
      "-c",
      options.standby === true
        ? 'read -r started; "$2" "$3" --codex-standby "$$" "$started" & read -r _; wait'
        : // biome-ignore lint/suspicious/noTemplateCurlyInString: `${4:+…}` is the shell's parameter expansion, not a template.
          'exec 3<&0; i=0; while [ "$i" -lt "$1" ]; do "$2" ${4:+--preload "$4"} "$3" --host codex <&3 & i=$((i + 1)); done; wait',
      options.legacy === true ? "codex-exec" : "app-server",
      String(servers),
      process.execPath,
      channelEntry,
      options.preload ?? "",
    ],
    {
      cwd: state,
      env,
      stdin: "pipe",
      stdout: "ignore",
      stderr: "pipe",
      // A process group of its own, which each plugin server and its children stay in when the
      // shell dies first and they are re-parented: the stop's kill of the group reaches them all.
      detached: true,
    },
  )
  const appStderr = read(app.stderr)
  const started = processStarted(app.pid)
  if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
  const threads = join(state, "codex-sessions", String(app.pid))
  const serversDirectory = join(state, "codex-servers", String(app.pid))
  // The signal of every tool call a row makes through this fixture, aborted at its stop.
  const toolCalls = new AbortController()
  // Set when a wait of this fixture gave up (`failedWith`): its stop then kills at once.
  let failed = false
  /** Ends the stand-in as Codex ends it, and waits for each end by name until the row's
   *  deadline. */
  const stopGracefully = async (): Promise<void> => {
    // Each plugin server reads the end of its MCP pipe and stops, and the stand-in exits once its
    // input ends.
    app.stdin.end()
    await settled("the stand-in app server's exit", app.exited)
    // A standby a plugin server started ends only after the app server has, and writes its last
    // entry into the row's state as it ends (`state/codex-servers/<pid>`); the row's directory goes
    // after it. A standby is no child of this process, so no promise settles at its end: /proc is
    // read at each look.
    await until(
      "the standbys of the stand-in app server to end",
      () => standbysOf(app.pid, started).length === 0,
    )
    await settled("the stand-in app server's stderr to end", appStderr)
    listener.stop(true)
    await settled("the stand-in NATS hub to stop", hub.stop())
  }
  /**
   * Kills every process the stand-in owns, whether or not the shell still runs, and gives each
   * back: its process group, which holds every plugin server and the children each started however
   * they were re-parented; each registered server by the pid and start its entry names, since one
   * that calls `setsid` leaves the group; and each standby, which runs in a group of its own.
   */
  const killEverything = (): Owned[] => {
    const members = groupOf(app.pid)
    killGroup(app.pid)
    const killed = [...members, ...registered(), ...standbysOf(app.pid, started)]
    for (const each of killed) killProcess(each)
    return killed
  }
  /**
   * Kills every process the stand-in owns (`killEverything`), then waits plainly only for what
   * that kill makes certain: the shell's exit; the end of each killed process, and then a look
   * that kills any standby a killed server started before it died, until a look finds none; and
   * the end of the shell's stderr, every holder of which is then gone. The hub and the listener
   * then stop, waiting on nothing a client does, whatever an earlier step threw. Each failure goes
   * into `failures`, behind those already there.
   */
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
      await appStderr
    } catch (error) {
      failures.push(error)
    } finally {
      for (const stop of [() => app.stdin.end(), () => hub.stopNow(), () => listener.stop(true)]) {
        try {
          stop()
        } catch (error) {
          failures.push(error)
        }
      }
    }
  }
  stops.push(async () => {
    toolCalls.abort()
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

  /** Records thread `thread`, working in a directory named `directory`, as `SessionStart` does. */
  const generations = new Map<string, string>()
  const record = async (
    thread: string,
    directory: string,
    source = "startup",
    transcriptPath: string | null = null,
  ): Promise<void> => {
    const cwd = join(root, directory)
    mkdirSync(cwd, { recursive: true })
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
      await writeSharedCodexRecord(join(threads, `${thread}.json`), { ...value, generation })
    }
  }
  /** Leaves thread `thread`'s ended marker for its load, as `SessionEnd` does when Codex unloads it. */
  const end = (thread: string): Promise<void> =>
    markSharedCodexThreadEnded(join(threads, `${thread}.json`), generations.get(thread) ?? "")
  /** Loads thread `thread` again, as `SessionStart` with `source: "resume"` does: a new load. */
  const load = (thread: string, directory: string): Promise<void> =>
    record(thread, directory, "resume")
  /** A registration a previous owner left, for the successor's client-instance guarded cleanup. */
  const leaveRegistration = (thread: string, instance: string): Promise<void> =>
    recordSharedCodexRegistration(
      join(threads, `${thread}.json`),
      generations.get(thread) ?? "",
      instance,
    )
  /**
   * Each `codex queue` call's arguments, one entry per call, in the order of the call directories'
   * random names. A call whose arguments are not yet renamed to `args` is left out, so no entry
   * ever holds part of a call's arguments.
   */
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
  /** The entries in the app server's servers directory that parse, in their order of
   *  publication. */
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
  /** The pids of the plugin servers in their order of publication: the first is the owner. */
  const serversInOrder = (): number[] =>
    serverEntries().flatMap((entry) => {
      const parsed = ServerEntry.safeParse(entry)
      return parsed.success ? [parsed.data.pid] : []
    })
  /** Each registered plugin server and standby, by the pid and start its entry names. */
  const registered = (): Owned[] =>
    serverEntries().flatMap((entry) => {
      const parsed = RegisteredServer.safeParse(entry)
      return parsed.success ? [{ pid: parsed.data.pid, start: parsed.data.started }] : []
    })
  /** The fixture's state, for a failure's message. A failed read of the queued calls is text in
   *  it, so that it never takes the failure's place. */
  const describeState = (): string => {
    let calls: string
    try {
      calls = JSON.stringify(queued())
    } catch (error) {
      calls = `(state unreadable: ${error instanceof Error ? error.message : String(error)})`
    }
    return `registrations ${JSON.stringify(registrations)}; deregistrations ${JSON.stringify(deregistrations)}; queued ${calls}; stderr:\n${stderr()}`
  }
  /** Marks this fixture failed, so its stop ends its processes at once, and gives `error` back with
   *  the fixture's state after its message, the original as its cause. */
  const failedWith = (error: unknown): Error => {
    failed = true
    const message = error instanceof Error ? error.message : String(error)
    return new Error(`${message}; ${describeState()}`, { cause: error })
  }
  /** Waits for a fact of this fixture until the row's deadline (`until`). One that never holds
   *  fails the fixture (`failedWith`), naming its state. */
  const untilFact = async (
    what: string,
    probe: () => boolean | Promise<boolean>,
  ): Promise<void> => {
    try {
      await until(what, probe)
    } catch (error) {
      throw failedWith(error)
    }
  }
  /** Waits for `promise` until the row's deadline (`settled`), as `untilFact` waits for a fact.
   *  Its rejection comes back as it is: it is the promise's own outcome, not a wait that gave
   *  up. */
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
      throw failedWith(error)
    }
    if ("error" in outcome) throw outcome.error
    return outcome.value
  }
  /** Relays one message to thread `thread`'s session, as the listener relays its consumer. */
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
  /** Thread `thread`'s session is registered and its relay subject subscribed. */
  const live = (thread: string): boolean =>
    relaySubscribed(thread) && registrations.some((each) => each.session === thread)
  /** Starts a separate standby for this app server outside it, with the command and environment
   *  the shell's `--codex-standby` uses, preloading module `preload` if one is named. It runs in a
   *  process group of its own, as one a plugin server starts does (`spawnCodexEnvoyStandby`). */
  const spawnStandby = (preload?: string) => {
    const standby = Bun.spawn(
      [
        process.execPath,
        ...(preload === undefined ? [] : ["--preload", preload]),
        channelEntry,
        "--codex-standby",
        String(app.pid),
        started,
      ],
      // `env` already turns the cache off; naming it here lets the transpiler-cache guard see so.
      {
        cwd: state,
        env: { ...env, ...NO_TRANSPILER_CACHE },
        stdin: "ignore",
        stdout: "ignore",
        stderr: "pipe",
        detached: true,
      },
    )
    const standbyStderr = read(standby.stderr)
    // The kill of its group ends it and every child it started, the holders of its stderr, so
    // both plain waits end.
    stops.push(async () => {
      killGroup(standby.pid)
      await standby.exited
      await standbyStderr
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
    relaySubscribed,
    root,
    send,
    serversDirectory,
    serversInOrder,
    settled: settledFact,
    spawnStandby,
    startStandby: () => app.stdin.write(`${started}\n`),
    stderr,
    toolSignal: toolCalls.signal,
    until: untilFact,
  }
}

describe("Codex delivery transcript synchronization", () => {
  for (const legacy of [true, false]) {
    test(`${legacy ? "codex exec" : "the shared runtime"} reads beyond an in-flight size snapshot and refreshes again after initial replay`, async () => {
      const files = makeDirectory()
      const transcript = join(files, "rollout.jsonl")
      const snapshotTaken = join(files, "snapshot-taken")
      const readRequested = join(files, "read-requested")
      const line = (type: string, turn: string): string =>
        `${JSON.stringify({ type: "event_msg", payload: { type, turn_id: turn } })}\n`
      writeFileSync(
        transcript,
        line("task_started", "historical") + line("task_complete", "historical"),
      )
      const release = Promise.withResolvers<void>()
      // An address of its own, out of reach on Linux of a client of another test that still dials
      // its port at 127.0.0.1 (`loopbackHost`): only this row's preload holds its read here.
      const gate = Bun.serve({
        port: 0,
        hostname: loopbackHost(),
        fetch: async () => {
          await release.promise
          return new Response("released")
        },
      })
      stops.push(async () => {
        release.resolve()
        gate.stop(true)
      })
      const preload = join(makePreloadDirectory(), "transcript-read.ts")
      writeFileSync(
        preload,
        `
          import { spyOn } from "bun:test"
          import * as fs from "node:fs"
          import * as promises from "node:fs/promises"
          import * as transcripts from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-transcript.ts"))}
          const path = ${JSON.stringify(transcript)}
          const open = promises.open
          let held = false
          spyOn(promises, "open").mockImplementation(async (...args) => {
            const handle = await open(...args)
            if (String(args[0]) !== path) return handle
            const stat = handle.stat.bind(handle)
            handle.stat = async (...args) => {
              const snapshot = await stat(...args)
              if (!held) {
                held = true
                fs.writeFileSync(${JSON.stringify(snapshotTaken)}, "")
                await fetch(${JSON.stringify(gate.url.href)})
              }
              return snapshot
            }
            return handle
          })
          // Neither a watch callback nor a poll may repair a stale delivery read in this row.
          const watch = fs.watch
          spyOn(fs, "watch").mockImplementation((file, ...args) =>
            String(file) === path ? watch(file, () => undefined) : watch(file, ...args),
          )
          const follow = transcripts.followTranscript
          spyOn(transcripts, "followTranscript").mockImplementation((path, onLine, options) => {
            const follower = follow(path, onLine, { ...options, pollMs: 3_600_000 })
            const read = follower.read
            follower.read = (signal) => {
              fs.writeFileSync(${JSON.stringify(readRequested)}, "")
              return read(signal)
            }
            return follower
          })
        `,
      )
      const run = await startSharedAppServer(1, { legacy, preload })
      stops.push(async () => release.resolve())
      await run.record(A, "alpha", "resume", transcript)
      // Registration must not wait for the held replay.
      await run.until(
        "the registered session and its held transcript size snapshot",
        () => run.live(A) && existsSync(snapshotTaken),
      )
      appendFileSync(transcript, line("task_started", "resumed"))
      run.send(A, 1, "card-after-stale-snapshot", "_INBOX.snapshot")
      await run.until("the delivery's fresh read request", () => existsSync(readRequested))
      release.resolve()

      const inbox = codexInboxDirectory(join(run.root, "state"), A)
      const waiting = (): boolean => {
        try {
          return readdirSync(join(inbox, "waiting")).length > 0
        } catch {
          return false
        }
      }
      const answered = (reply: string): boolean =>
        run.hub.published.some(
          (frame) =>
            frame.subject === reply && (frame.payload === "done" || frame.payload === "nak"),
        )
      const takeCard = async (nonce: string, reply: string): Promise<void> => {
        await run.until(
          "the running turn's card, or an incorrect completed delivery",
          () => waiting() || answered(reply),
        )
        expect(run.queued().some((args) => args.join(" ").includes(nonce))).toBe(false)
        const cards = await takeInbox(inbox, "hook")
        expect(cards).toHaveLength(1)
        expect(inboxContext(cards.map(({ item }) => item))).toContain(nonce)
        expect(await takenBy(inbox, cards[0]?.name ?? "")).toBe("hook")
        await run.until("the hook-taken card's delivery answer", () => answered(reply))
        expect(
          run.hub.published
            .filter((frame) => frame.subject === reply)
            .map((frame) => frame.payload),
        ).toContain("done")
      }
      await takeCard("card-after-stale-snapshot", "_INBOX.snapshot")
      expect(run.queued()).toEqual([])

      // Finish that turn and prove idle delivery still queues. Then append another start with
      // notifications disabled: a completed initial replay cannot classify the next delivery.
      appendFileSync(transcript, line("task_complete", "resumed"))
      run.send(A, 2, "idle-between-turns", "_INBOX.idle")
      await run.until("the idle delivery's answer", () => answered("_INBOX.idle"))
      expect(run.queued()).toHaveLength(1)
      expect(run.queued()[0]?.join(" ")).toContain("idle-between-turns")
      appendFileSync(transcript, line("task_started", "next"))
      run.send(A, 3, "card-after-initial-replay", "_INBOX.refresh")
      await takeCard("card-after-initial-replay", "_INBOX.refresh")
      expect(run.queued()).toHaveLength(1)
    })
  }

  test("a legacy handoff after the fresh read refuses delivery until the new binding is read", async () => {
    const files = makeDirectory()
    const idleTranscript = join(files, "idle.jsonl")
    const runningTranscript = join(files, "running.jsonl")
    writeFileSync(idleTranscript, "")
    writeFileSync(
      runningTranscript,
      '{"type":"event_msg","payload":{"type":"task_started","turn_id":"new-binding"}}\n',
    )
    const releaseRead = Promise.withResolvers<void>()
    const releaseNewBinding = Promise.withResolvers<void>()
    let synchronized = false
    let newBindingRead = false
    // An address of its own, out of reach on Linux of a client of another test that still dials
    // its port at 127.0.0.1 (`loopbackHost`): a request it takes sets this row's flags.
    const gate = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: async (request) => {
        if (new URL(request.url).pathname === "/read") {
          synchronized = true
          await releaseRead.promise
        } else {
          newBindingRead = true
          await releaseNewBinding.promise
        }
        return new Response("released")
      },
    })
    stops.push(async () => {
      releaseRead.resolve()
      releaseNewBinding.resolve()
      gate.stop(true)
    })
    const preload = join(makePreloadDirectory(), "binding-handoff.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import * as promises from "node:fs/promises"
        import * as deliveries from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-delivery.ts"))}
        const create = deliveries.createCodexDelivery
        spyOn(deliveries, "createCodexDelivery").mockImplementation((options) => {
          const synchronize = options.synchronize
          let held = false
          return create({
            ...options,
            synchronize: async () => {
              const bindingCurrent = await synchronize()
              if (!held) {
                held = true
                await fetch(${JSON.stringify(new URL("read", gate.url).href)})
              }
              return bindingCurrent
            },
          })
        })
        // The new binding's follower holds at its first open of the new transcript, so the move
        // to it has begun and its transcript is not read yet.
        const open = promises.open
        let opened = false
        spyOn(promises, "open").mockImplementation(async (...args) => {
          if (!opened && String(args[0]) === ${JSON.stringify(runningTranscript)}) {
            opened = true
            await fetch(${JSON.stringify(new URL("new-binding", gate.url).href)})
          }
          return open(...args)
        })
      `,
    )
    const run = await startSharedAppServer(1, { legacy: true, preload })
    // Release both holds before the fixture stops any process, including after a failed row.
    stops.push(async () => {
      releaseRead.resolve()
      releaseNewBinding.resolve()
    })
    await run.record(A, "alpha", "resume", idleTranscript)
    await run.until("the idle legacy session registered", () => run.live(A))
    run.send(A, 1, "must-not-queue-to-new-binding", "_INBOX.before-binding")
    await run.until("the completed fresh read held before classification", () => synchronized)
    await run.record(B, "beta", "startup", runningTranscript)
    await run.until("the new legacy record's follower before its first read", () => newBindingRead)
    releaseRead.resolve()
    await run.until("the delivery's binding decision", () =>
      run.hub.published.some(
        (frame) =>
          frame.subject === "_INBOX.before-binding" &&
          (frame.payload === "done" || frame.payload === "nak"),
      ),
    )
    expect(run.queued()).toEqual([])
    expect(
      run.hub.published
        .filter((frame) => frame.subject === "_INBOX.before-binding")
        .map((frame) => frame.payload),
    ).toContain("nak")
    const inbox = codexInboxDirectory(join(run.root, "state"), B)
    expect(await takeInbox(inbox, "hook")).toEqual([])

    releaseNewBinding.resolve()
    await writeSessionHandoff(sessionHandoffFile(join(run.root, "state"), run.app.pid), B)
    await run.until("the new legacy session registered", () => run.live(B))
    run.send(B, 1, "card-for-new-binding", "_INBOX.after-binding")
    await run.until("the new binding's card, or an incorrect completed delivery", () => {
      if (
        run.hub.published.some(
          (frame) =>
            frame.subject === "_INBOX.after-binding" &&
            (frame.payload === "done" || frame.payload === "nak"),
        )
      ) {
        return true
      }
      try {
        return readdirSync(join(inbox, "waiting")).length > 0
      } catch {
        return false
      }
    })
    expect(run.queued()).toEqual([])
    const cards = await takeInbox(inbox, "hook")
    expect(cards).toHaveLength(1)
    expect(inboxContext(cards.map(({ item }) => item))).toContain("card-for-new-binding")
    expect(await takenBy(inbox, cards[0]?.name ?? "")).toBe("hook")
    await run.until("the new binding's hook-taken delivery completed", () =>
      run.hub.published.some(
        (frame) => frame.subject === "_INBOX.after-binding" && frame.payload === "done",
      ),
    )
    expect(run.queued()).toEqual([])
  })
})

describe("under Codex's shared app server", () => {
  test("the owner registers each recorded thread as its own session, titled by its directory and short id, before any tool call", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    const registered = (thread: string) => run.registrations.find((each) => each.session === thread)
    await run.until(
      "a registration of each thread",
      () => registered(A) !== undefined && registered(B) !== undefined,
    )
    expect(registered(A)).toMatchObject({
      dir: join(run.root, "alpha"),
      plugin: "@sjawhar/codex-envoy",
      title: "alpha 019a0f3c",
    })
    expect(registered(B)).toMatchObject({
      dir: join(run.root, "beta"),
      plugin: "@sjawhar/codex-envoy",
      title: "beta 019b7e21",
    })
    // Each thread is a session of its own, with a client instance of its own.
    expect(registered(A)?.instance).toBeDefined()
    expect(registered(A)?.instance).not.toBe(registered(B)?.instance)
    expect([...new Set(run.registrations.map((each) => each.session))].sort()).toEqual([A, B])
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
  })

  test("a message to each thread goes into that thread alone, through codex queue for its id", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    run.send(A, 1, "nonce-for-alpha", "_INBOX.alpha")
    run.send(B, 1, "nonce-for-beta", "_INBOX.beta")
    const holding = (nonce: string): string[] =>
      run
        .queued()
        .filter((call) => call.some((arg) => arg.includes(nonce)))
        .map((call) => call[2] ?? "")
    await run.until(
      "each nonce queued",
      () => holding("nonce-for-alpha").length > 0 && holding("nonce-for-beta").length > 0,
    )
    expect(holding("nonce-for-alpha")).toEqual([A])
    expect(holding("nonce-for-beta")).toEqual([B])
    for (const call of run.queued()) expect(call.slice(0, 2)).toEqual(["queue", "--thread"])
    const answers = (reply: string): string[] =>
      run.hub.published.filter((frame) => frame.subject === reply).map((frame) => frame.payload)
    await run.until(
      "both frames answered done",
      () => answers("_INBOX.alpha").includes("done") && answers("_INBOX.beta").includes("done"),
    )
  })

  // `codex queue`'s return says only that Codex stored a message: the session takes it at the row
  // Codex writes for that run, which carries the version-7 client id the run made. With no
  // Dispatch here to accept it, a person's Send arrives as a card, which carries a take and the
  // Send's tag.
  test("a card codex queue hands an idle thread is taken at its own row, tagged with its Send, and never at a typed row of the same words", async () => {
    const run = await startSharedAppServer(1)
    const state = join(run.root, "state")
    const transcript = join(run.root, "idle-transcript.jsonl")
    writeFileSync(transcript, "")
    await run.record(A, "alpha", "startup", transcript)
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const sendAsCard = (seq: number, messageId: string, body: string): void =>
      run.hub.deliverRelay(A, {
        subject: legacyAgentSubject(A),
        seq,
        reply: `_INBOX.card${seq}`,
        payload: JSON.stringify({
          event_id: `evt-card-${seq}`,
          source: "dispatch",
          source_event_id: `src-card-${seq}`,
          topic: legacyAgentSubject(A),
          dedupe_key: `agent.${A}.${messageId}:steer`,
          issued_at: 1_760_000_000_000,
          payload_summary: body,
          payload: JSON.stringify({
            event: {
              actor: { id: "alice", kind: "user" },
              issue_key: null,
              payload: {
                author: { id: "alice", kind: "user" },
                body,
                created_at: "2026-09-30T00:00:00Z",
                deliveries: [],
                id: messageId,
                in_reply_to: null,
                issue_key: null,
                target: `session:${A}`,
              },
              type: "message.created",
            },
            delivery: { attempt: 1, mode: "steer" },
          }),
          trace_id: `trace-card-${seq}`,
        }),
      })
    /** The text `codex queue` was handed for the card of `body`, and a version-7 client id made
     *  after its run started, as the run makes one. */
    const queuedRun = async (body: string): Promise<{ text: string; clientId: string }> => {
      const argument = (): string | undefined =>
        run.queued().find((args) => args.some((arg) => arg.includes(body)))?.[3]
      await run.until(`the card of ${body} queued`, () => argument() !== undefined)
      const time = Date.now().toString(16).padStart(12, "0")
      return {
        text: (argument() ?? "").slice("--message=".length),
        clientId: `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`,
      }
    }
    const userRow = (id: string, words: string, clientId: string): string =>
      `${JSON.stringify({
        payload: {
          item: {
            client_id: clientId,
            content: [{ text: words, type: "text" }],
            id,
            type: "UserMessage",
          },
          type: "item_completed",
        },
        timestamp: new Date().toISOString(),
        type: "event_msg",
      })}\n`
    const takenWhen = (messageId: string, what: string): Promise<void> =>
      run.until(what, async () => (await recordedTakes(state, A)).has(messageId))
    const first = "11111111-1111-4111-8111-111111111111"
    const second = "22222222-2222-4222-8222-222222222222"

    sendAsCard(1, first, "Ship the first build")
    const firstRun = await queuedRun("Ship the first build")
    sendAsCard(2, second, "Ship the second build")
    const secondRun = await queuedRun("Ship the second build")
    expect(await recordedTakes(state, A)).toEqual(new Set())

    // The follower reads lines in order, so once the second card's take is recorded it has read
    // the typed row before it, which holds the first card's very words.
    appendFileSync(
      transcript,
      userRow("typed", firstRun.text, "8b73ada1-99dd-4315-9f41-a8da79cae2a5") +
        userRow("second-row", secondRun.text, secondRun.clientId),
    )
    await takenWhen(second, "the second card's take at its own row")
    expect(await recordedTakes(state, A)).toEqual(new Set([second]))
    appendFileSync(transcript, userRow("first-row", firstRun.text, firstRun.clientId))
    await takenWhen(first, "the first card's take at its own row")

    const read = transcriptReader(inboxDeliveries(codexInboxDirectory(state, A)))
    const rows = readFileSync(transcript, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .flatMap((line) => read(line))
      .map((event) =>
        event.kind === "user" ? [event.id, event.dispatchMessageId, event.text] : [event.kind],
      )
    expect(rows).toEqual([
      ["typed", undefined, firstRun.text],
      ["second-row", second, "Ship the second build"],
      ["first-row", first, "Ship the first build"],
    ])
  })

  test("an unreadable transcript rejects repeated deliveries, then replays a late file before delivering", async () => {
    const run = await startSharedAppServer(1)
    const transcript = join(run.root, "late-transcript.jsonl")
    await run.record(A, "alpha", "startup", transcript)
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    for (const seq of [1, 2]) {
      const reply = `_INBOX.unreadable${seq}`
      run.send(A, seq, `unreadable-${seq}`, reply)
      await run.until("the unreadable transcript's delivery refused", () =>
        run.hub.published.some((frame) => frame.subject === reply && frame.payload === "nak"),
      )
    }
    expect(run.queued()).toEqual([])

    writeFileSync(
      transcript,
      '{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}\n',
    )
    run.send(A, 3, "after-late-replay", "_INBOX.late")
    const waiting = join(codexInboxDirectory(join(run.root, "state"), A), "waiting")
    await run.until("the delivery waiting for the transcript's active turn", () => {
      try {
        return readdirSync(waiting).length === 1
      } catch {
        return false
      }
    })
    expect(run.queued()).toEqual([])
    appendFileSync(
      transcript,
      '{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1"}}\n',
    )
    await run.until("the late transcript's delivery completed", () =>
      run.hub.published.some(
        (frame) => frame.subject === "_INBOX.late" && frame.payload === "done",
      ),
    )
    const queued = run.queued()
    expect(queued).toHaveLength(1)
    expect(queued[0]?.slice(0, 3)).toEqual(["queue", "--thread", A])
    expect(queued[0]?.join(" ")).toContain("after-late-replay")
  })

  test("a thread ending while its transcript is unreadable cancels its delivery before a late file appears", async () => {
    const run = await startSharedAppServer(1)
    const transcript = join(run.root, "ended-transcript.jsonl")
    await run.record(A, "alpha", "startup", transcript)
    await run.record(B, "beta")
    await run.until("both threads registered", () => run.live(A) && run.live(B))
    run.send(A, 1, "not-for-ended-thread", "_INBOX.ended")
    await run.until("thread A's delivery received", () =>
      run.hub.published.some(
        (frame) => frame.subject === "_INBOX.ended" && frame.payload === "received",
      ),
    )
    await run.end(A)
    await run.until("thread A deregistered", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    writeFileSync(transcript, "{}\n")
    run.send(B, 1, "only-live-thread", "_INBOX.live")
    await run.until("thread B's delivery completed", () =>
      run.hub.published.some(
        (frame) => frame.subject === "_INBOX.live" && frame.payload === "done",
      ),
    )
    const queued = run.queued()
    expect(queued).toHaveLength(1)
    expect(queued[0]?.slice(0, 3)).toEqual(["queue", "--thread", B])
    expect(queued[0]?.join(" ")).toContain("only-live-thread")
  })

  test("a thread's end deregisters its session alone, and loading it again registers it under the same id", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    expect(run.deregistrations).toEqual([{ instance: instanceOfA ?? null, session: A }])
    const before = run.registrations.length

    await run.load(A, "alpha")
    await run.until("thread A registered again", () =>
      run.registrations.slice(before).some((each) => each.session === A),
    )
    const again = run.registrations.slice(before).find((each) => each.session === A)
    expect(again).toMatchObject({ title: "alpha 019a0f3c" })
    expect(again?.instance).not.toBe(instanceOfA)
    // B kept its session throughout.
    expect(run.deregistrations.filter((each) => each.session === B)).toEqual([])
  })

  test("an Envoy tool call another server sends to the owner acts as the thread it names", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    const whoami = (thread: string) =>
      callSharedCodexTool(
        run.serversDirectory,
        { args: {}, name: "envoy_whoami", thread },
        run.toolSignal,
      )
    // A runtime answers "starting" until its start has ended.
    await run.until("thread B's runtime to answer", () =>
      whoami(B).then(
        () => true,
        () => false,
      ),
    )
    await run.until("thread A's runtime to answer", () =>
      whoami(A).then(
        () => true,
        () => false,
      ),
    )
    expect(await run.settled("thread B's answer", whoami(B))).toMatchObject({
      session_id: B,
      dir: join(run.root, "beta"),
    })
    expect(await run.settled("thread A's answer", whoami(A))).toMatchObject({
      session_id: A,
      dir: join(run.root, "alpha"),
    })
    await expect(
      run.settled("an unknown thread's answer", whoami("019c0000-0000-7000-8000-000000000000")),
    ).rejects.toThrow("has no active session")
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    await expect(run.settled("the ended thread A's answer", whoami(A))).rejects.toThrow(
      "has no active session",
    )
  })

  test("when Codex stops the owner's server, the next server registers every live thread again, and an ended one stays ended", async () => {
    const run = await startSharedAppServer(2)
    await run.until("both servers' entries", () => run.serversInOrder().length === 2)
    const [owner, next] = run.serversInOrder()
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    const first = run.registrations.find((each) => each.session === B)?.instance
    // Codex unloads A, whose server is the owner: its marker, then the owner's server stops.
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    const before = run.registrations.length
    process.kill(owner ?? 0, "SIGTERM")
    // The owner hands off: it keeps B's listener entry, so B never leaves the Agents page, and the
    // next server registers B under a client instance of its own, which replaces the entry.
    const takenOver = () =>
      run.registrations.slice(before).find((each) => each.session === B && each.instance !== first)
    await run.until("thread B registered again by the next server", () => takenOver() !== undefined)
    expect(takenOver()?.title).toBe("beta 019b7e21")
    expect(run.deregistrations.filter((each) => each.session === B)).toEqual([])
    // Only A's ended session is deregistered, the next server clearing its old route again.
    expect(new Set(run.deregistrations.map((each) => each.session))).toEqual(new Set([A]))
    // The next server read A's marker before it started any session: A stays ended.
    expect(run.registrations.slice(before).filter((each) => each.session === A)).toEqual([])
    await run.until(
      "the stopped owner's entry removed",
      () => !run.serversInOrder().includes(owner ?? 0),
    )
    // The next server owns, and only the separate standby the owner kept stands by behind it.
    const [successor, ...behind] = run.serversInOrder()
    expect(successor).toBe(next ?? 0)
    for (const pid of behind) expect(isSeparateStandby(pid)).toBe(true)
    // And B's tool calls reach it there.
    await run.until(
      "thread B's relay subject on the next server",
      () =>
        run.relaySubscribed(B) &&
        run.hub.subscribed.filter((each) => each === deliverSubject(B)).length === 2,
    )
    const whoami = () =>
      callSharedCodexTool(
        run.serversDirectory,
        { args: {}, name: "envoy_whoami", thread: B },
        run.toolSignal,
      )
    await run.until("thread B's runtime on the next server to answer", () =>
      whoami().then(
        () => true,
        () => false,
      ),
    )
    expect(await run.settled("thread B's answer on the next server", whoami())).toMatchObject({
      session_id: B,
    })
  })

  test("beside a live sibling server, the owner still starts a separate standby once a thread is recorded", async () => {
    const run = await startSharedAppServer(2)
    await run.until("both servers' entries", () => run.serversInOrder().length === 2)
    const servers = run.serversInOrder()
    await run.record(A, "alpha")
    // The sibling can take over while the app server runs, but it stops with the app server, so
    // only a separate standby is left to deregister A after a stop.
    await run.until("a separate standby's live entry", () =>
      run.serversInOrder().some(isSeparateStandby),
    )
    expect(run.serversInOrder().slice(0, 2)).toEqual(servers)
    for (const pid of servers) expect(process.kill(pid, 0)).toBe(true)
  })

  test("beside a live sibling server, the owner deregisters a recorded thread when no separate standby can start at its stop", async () => {
    // Each plugin server records every separate standby start it tries, and whether its stop had
    // begun then: a server writes no warning of its own once its stop has begun (`gatedStderr`),
    // so a start that fails at the stop leaves nothing in stderr.
    const directory = makeDirectory()
    const starts = join(directory, "standby-starts.jsonl")
    const preload = join(directory, "standby-starts.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import { appendFileSync } from "node:fs"
        import * as standbys from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-standby.ts"))}
        const spawn = standbys.spawnCodexEnvoyStandby
        spyOn(standbys, "spawnCodexEnvoyStandby").mockImplementation((...args) => {
          const start = { pid: process.pid, stopping: process.stdin.readableEnded }
          appendFileSync(${JSON.stringify(starts)}, JSON.stringify(start) + "\\n")
          return spawn(...args)
        })
      `,
    )
    const run = await startSharedAppServer(2, { preload })
    await run.until("both servers' entries", () => run.serversInOrder().length === 2)
    const [owner] = run.serversInOrder()
    if (owner === undefined) throw new Error("the owner has no entry")
    // The sibling stops with the app server, so the owner can still read its entry at the stop.
    // An entry for the app server's own process holds that reading: it stays live until the app
    // server exits, as the sibling's does.
    await registerServer(run.serversDirectory, run.app.pid, processStarted(run.app.pid) ?? null)
    // A directory where the standby's log goes fails every separate standby start at its spawn.
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    // The owner's start from its poll failed, and said so, before any stop began.
    await run.until("the owner's failed standby start", () =>
      run.stderr().includes("could not start the Codex Envoy standby"),
    )
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    // Each plugin server reads the end of its MCP pipe and stops. The stand-in app server waits
    // for them, so it still runs when the owner decides.
    run.app.stdin.end()
    await run.until("the app server's exit", () => run.app.exitCode !== null)
    // No process outlives the app server to deregister A: the owner did, before it stopped.
    expect(run.deregistrations).toEqual([{ instance: instanceOfA ?? null, session: A }])
    // At its stop, the owner tried to start a separate standby again: it did not keep A for the
    // sibling.
    const tried = readFileSync(starts, "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line))
    expect(tried).toContainEqual({ pid: owner, stopping: true })
  })

  test("a separate standby that starts after its app server exited deregisters the thread a killed owner left registered", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    const [owner] = run.serversInOrder()
    if (owner === undefined) throw new Error("the owner has no entry")
    // A directory where the standby's log goes fails the owner's own standby starts.
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    // Codex's group SIGKILL ends the owner before it deregisters A, and the stand-in app server,
    // whose only server it was, exits with it.
    process.kill(owner, "SIGKILL")
    await run.until("the app server's exit", () => run.app.exitCode !== null)
    expect(run.deregistrations).toEqual([])
    // The stop overtook the standby's start: the standby starts only now.
    const standby = run.spawnStandby()
    await run.until("the standby's exit", () => standby.exitCode !== null)
    expect(standby.exitCode).toBe(0)
    expect(run.deregistrations).toEqual([{ instance: instanceOfA ?? null, session: A }])
  })

  test("a standby that cannot read at its start whether its app server exited sends no DELETE, keeps the registrations and warns", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    // A directory where the standby's log goes fails the owner's own standby starts.
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    if (instanceOfA === undefined) throw new Error("thread A's registration names no instance")
    const started = processStarted(run.app.pid)
    if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
    // The app server runs, but this standby cannot read its start: at its start it can tell
    // neither that the app server runs nor that it exited (`sharedAppServerExit` reads unknown).
    const preload = join(run.root, "unreadable-start.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import * as identity from ${JSON.stringify(resolve(import.meta.dir, "../src/session-identity.ts"))}
        const processStarted = identity.processStarted
        spyOn(identity, "processStarted").mockImplementation((pid) =>
          pid === ${run.app.pid} ? undefined : processStarted(pid),
        )
      `,
    )
    const standby = run.spawnStandby(preload)
    await run.until("the standby's exit", () => standby.exitCode !== null)
    expect(standby.exitCode).toBe(0)
    const warning = `could not read whether Codex app server ${run.app.pid} exited; its threads' registrations stay`
    await run.until("the standby's warning that the registrations stay", () =>
      run.stderr().includes(warning),
    )
    expect(run.deregistrations).toEqual([])
    // A's registration stays recorded, for the cleanup once the app server has exited.
    const { liveRegistrations } = await readSharedCodexState(
      join(run.root, "state"),
      run.app.pid,
      started,
    )
    expect(
      liveRegistrations.map(({ record, clientInstanceID }) => [
        record.session_id,
        clientInstanceID,
      ]),
    ).toEqual([[A, instanceOfA]])
  })

  test("a first prompt recorded after an idle standby's empty scan is registered by its successor", async () => {
    const clearing = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    let held = false
    const run = await startSharedAppServer(0, {
      standby: true,
      beforeDeregister: async (session) => {
        if (session !== A || held) return
        held = true
        clearing.resolve()
        await release.promise
      },
    })
    try {
      const previousInstance = "a".repeat(32)
      await run.record(A, "alpha")
      await run.leaveRegistration(A, previousInstance)
      await run.end(A)
      run.startStandby()
      // No runtime was started for A. Its old registration's DELETE holds the idle owner's
      // cleanup after its empty scan, precisely where a first prompt could be missed.
      await run.settled("the idle standby to enter registration cleanup", clearing.promise)
      await run.record(B, "beta")
      // SessionStart writes the record before this check. Seeing this owner, it starts no helper.
      const departing = await acceptingCodexOwner(run.serversDirectory)
      expect(departing).toBeDefined()
      release.resolve()
      await run.until("the late first prompt registered by a successor", () => run.live(B))
      await run.until(
        "the idle standby's entry removed",
        () => !run.serversInOrder().includes(departing?.pid ?? 0),
      )
      const whoami = () =>
        callSharedCodexTool(
          run.serversDirectory,
          { args: {}, name: "envoy_whoami", thread: B },
          run.toolSignal,
        )
      await run.until("the late first prompt's runtime to answer", () =>
        whoami().then(
          () => true,
          () => false,
        ),
      )
      expect(await run.settled("the late first prompt's answer", whoami())).toMatchObject({
        session_id: B,
      })
      // A replacement must keep the newly live runtime, not clean it as an ended registration.
      expect(run.deregistrations).toEqual([{ instance: previousInstance, session: A }])
    } finally {
      release.resolve()
    }
  })
})

/** A hook's exit code and everything it wrote to stderr. */
interface HookExit {
  readonly code: number
  readonly stderr: string
}

/**
 * The exit of a hook process the row started, waited for until the row's deadline. Before the
 * wait, the hook joins the row's cleanup, which kills it and its children if it still runs
 * (`killNow`), and then awaits its exit and the end of its stderr, which that kill makes certain.
 * Its stderr is read from its spawn, so a wait that gives up says what it wrote, and a read that
 * fails fails the wait.
 */
async function hookExit(
  hook: Subprocess & { readonly stderr: ReadableStream<Uint8Array> },
  what: string,
): Promise<HookExit> {
  const stderr = collected(hook.stderr)
  const exited = Promise.all([hook.exited, stderr.ended])
  stops.push(async () => {
    killNow(hook)
    await hook.exited
    await stderr.ended
  })
  try {
    const [code] = await settled(`${what} to exit`, exited)
    return { code, stderr: stderr.text() }
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error)
    throw new Error(`${message}; it wrote to stderr: ${stderr.text() || "nothing"}`, {
      cause: error,
    })
  }
}

describe("the SessionStart and SessionEnd hooks under Codex's shared app server", () => {
  test("record each thread on its own, end only its captured load, resume it, and record no fork", async () => {
    const root = makeDirectory()
    const state = join(root, "state")
    const endedState = join(root, "ended-state")
    const work = join(root, "work")
    mkdirSync(join(root, ".config", "legion"), { recursive: true })
    mkdirSync(work, { recursive: true })
    writeFileSync(
      join(root, ".config", "legion", "envoy.json"),
      JSON.stringify({ envoy: { enabled: false }, dispatch: { enabled: false } }),
    )
    const transcript = join(root, `rollout-${A}.jsonl`)
    const input = (session: string, source: string, transcriptPath: string | null) =>
      JSON.stringify({ cwd: work, session_id: session, source, transcript_path: transcriptPath })
    writeFileSync(join(root, "start.json"), input(A, "startup", transcript))
    writeFileSync(join(root, "end.json"), JSON.stringify({ session_id: A }))
    writeFileSync(join(root, "resume.json"), input(A, "resume", transcript))
    writeFileSync(join(root, "fork.json"), input(B, "startup", null))
    // Every hook runs as a child of one stand-in app server, as Codex runs them as its own: `$$`
    // is that shell, whose pid names the directory of its thread records.
    const liveOwner = JSON.stringify({
      pid: process.pid,
      started: processStarted(process.pid) ?? null,
    })
    const script = [
      'cd "$1"',
      `mkdir -p "$6/$$"; printf '%s' '${liveOwner}' > "$6/$$/1.json"`,
      '"$2" "$3" session-start < start.json > start.out',
      `cp "$4/$$/${A}.json" before-end.json`,
      '"$2" "$3" session-end < end.json',
      'mkdir -p "$5/codex-sessions"; cp -R "$4/$$" "$5/codex-sessions/$$"',
      '"$2" "$3" session-start < resume.json > resume.out',
      '"$2" "$3" session-start < fork.json > fork.out',
      "echo $$ > pid",
    ].join("; ")
    const hooks = Bun.spawn(
      [
        "sh",
        "-c",
        script,
        "app-server",
        root,
        process.execPath,
        hookEntry,
        join(state, "codex-sessions"),
        endedState,
        join(state, "codex-servers"),
      ],
      {
        env: {
          PATH: process.env["PATH"] ?? "",
          HOME: root,
          PLUGIN_DATA: state,
          ...NO_TRANSPILER_CACHE,
        },
        stdout: "ignore",
        stderr: "pipe",
      },
    )
    const hooksExit = await hookExit(
      hooks,
      "the hooks of the stand-in app server (SessionStart, SessionEnd, the resume and the fork)",
    )
    expect(hooksExit.code).toBe(0)
    const read = (name: string): string => readFileSync(join(root, name), "utf8")
    expect(read("fork.out")).toContain("keeps no transcript")
    expect(read("start.out")).not.toContain("does not register")
    const pid = read("pid").trim()
    const recorded = JSON.parse(
      readFileSync(join(state, "codex-sessions", pid, `${A}.json`), "utf8"),
    ) as Record<string, unknown>
    const beforeEnd = JSON.parse(read("before-end.json")) as {
      codex_started: string
      generation: string
    }
    const ended = await readSharedCodexState(endedState, Number(pid), beforeEnd.codex_started)
    expect(ended.live.size).toBe(0)
    expect(ended.endedRecords.map(({ generation }) => generation)).toEqual([beforeEnd.generation])
    const resumed = await readSharedCodexState(state, Number(pid), beforeEnd.codex_started)
    expect([...resumed.live.keys()]).toEqual([A])
    expect(resumed.live.get(A)?.generation).not.toBe(beforeEnd.generation)
    expect(resumed.endedRecords).toEqual([])
    // The unrecorded fork has not moved or added any live session.
    expect(resumed.live.has(B)).toBe(false)
    expect(recorded).toMatchObject({
      cwd: work,
      session_id: A,
      source: "resume",
      transcript_path: transcript,
    })
    // No record of the process as a whole: that is a process of its own's.
    expect(readdirSync(join(state, "codex-sessions"))).toEqual([pid])
  })

  test("a blocked SessionStart reports its gate deadline, exits normally, and never records the timed-out thread", async () => {
    const root = makeDirectory()
    const state = join(root, "state")
    const started = processStarted(process.pid)
    if (started === undefined) throw new Error("the test process's start cannot be read")
    const file = sharedCodexRecordFile(state, process.pid, A)
    const gate = sharedCodexMutationDirectory(file, started)
    const holder = await registerServer(gate, process.pid, started)
    // Released after the hook's own stop, which the cleanup runs first.
    stops.push(() => unregisterServer(gate, holder))
    // The hook notes its gate acquisition as it goes, on its own clock: the signal
    // `writeSharedCodexRecord` takes is the acquisition's, so the preload notes the duration that
    // signal was made with, its abort, the error the write rejects with, the gate report and the
    // hook's exit, in the order the hook meets them. The row reads the gate's deadline and what
    // follows it from those notes, so the time the hook's start takes is in none of them.
    const acquisition = join(root, "acquisition.jsonl")
    const preload = join(root, "hook-preload.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import { appendFileSync } from "node:fs"
        import * as records from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-session-record.ts"))}
        spyOn(records, "codexProcessId").mockReturnValue(${process.pid})
        spyOn(records, "sharedAppServer").mockReturnValue(true)
        const note = (event) =>
          appendFileSync(${JSON.stringify(acquisition)}, JSON.stringify({ ...event, at: performance.now() }) + "\\n")
        const timeout = AbortSignal.timeout.bind(AbortSignal)
        const made = new WeakMap()
        let count = 0
        spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
          const signal = timeout(ms)
          const id = ++count
          made.set(signal, id)
          note({ event: "made", id, ms })
          return signal
        })
        const write = records.writeSharedCodexRecord
        spyOn(records, "writeSharedCodexRecord").mockImplementation((path, value, signal) => {
          const id = made.get(signal) ?? null
          note({ event: "acquiring", id })
          signal?.addEventListener(
            "abort",
            () => note({ event: "aborted", id, reason: signal.reason?.name ?? String(signal.reason) }),
            { once: true },
          )
          return write(path, value, signal).catch((error) => {
            const deadline =
              error === signal?.reason ||
              (error?.name === "AbortError" && error.cause === signal?.reason)
            note({ event: "rejected", id, by: deadline ? "its deadline" : String(error) })
            throw error
          })
        })
        const writeStderr = process.stderr.write.bind(process.stderr)
        spyOn(process.stderr, "write").mockImplementation((chunk, ...rest) => {
          if (String(chunk).includes("shared-record gate")) note({ event: "reported" })
          return writeStderr(chunk, ...rest)
        })
        process.on("exit", () => note({ event: "exited" }))
      `,
    )
    const config = join(root, "envoy.json")
    writeFileSync(
      config,
      JSON.stringify({ envoy: { enabled: false }, dispatch: { enabled: false } }),
    )
    const hook = Bun.spawn([process.execPath, "--preload", preload, hookEntry, "session-start"], {
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: root,
        PLUGIN_DATA: state,
        ENVOY_CONFIG_FILE: config,
        ...NO_TRANSPILER_CACHE,
      },
      stdin: new TextEncoder().encode(
        JSON.stringify({ cwd: root, session_id: A, transcript_path: join(root, "rollout.jsonl") }),
      ),
      stdout: "ignore",
      stderr: "pipe",
    })
    const { code: exitCode, stderr } = await hookExit(hook, "the blocked SessionStart")
    expect(exitCode).toBe(0)
    expect(stderr).toContain("shared-record gate")
    expect(existsSync(file)).toBe(false)
    expect(readdirSync(gate)).toEqual(["1.json"])
    // The report follows the abort of the acquisition's own signal, made for the 3 s gate
    // deadline, and the write failed with that deadline: the hook did not give up before it.
    const events = readFileSync(acquisition, "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line) as Record<string, unknown>)
    const acquiring = events.filter((each) => each["event"] === "acquiring")
    expect(acquiring).toHaveLength(1)
    const id = acquiring[0]?.["id"]
    const notes = events.filter((each) => each["id"] === id || !("id" in each))
    const at = expect.any(Number)
    expect(notes).toEqual([
      { event: "made", id, ms: 3_000, at },
      { event: "acquiring", id, at },
      { event: "aborted", id, reason: "TimeoutError", at },
      { event: "rejected", id, by: "its deadline", at },
      { event: "reported", at },
      { event: "exited", at },
    ])
    // Nor did it wait on after it: a SessionStart that holds on past its gate deadline holds back
    // the start of the Codex session. On the hook's own clock, from the acquisition's signal to the
    // hook's exit, it ends within 8 s, the 3 s deadline with room for its report and its exit; the
    // time the hook's start takes is in none of the notes.
    const madeAt = Number(notes[0]?.["at"])
    const exitedAt = Number(notes.at(-1)?.["at"])
    expect(exitedAt - madeAt).toBeLessThan(8_000)
  })

  test("SessionStart preserves a record write error after its acquisition signal aborts", async () => {
    const root = makeDirectory()
    const state = join(root, "state")
    const started = processStarted(process.pid)
    if (started === undefined) throw new Error("the test process's start cannot be read")
    const file = sharedCodexRecordFile(state, process.pid, A)
    const gate = sharedCodexMutationDirectory(file, started)
    const preload = join(root, "hook-preload.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import { mkdirSync } from "node:fs"
        import * as fs from "node:fs/promises"
        import * as records from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-session-record.ts"))}
        spyOn(records, "codexProcessId").mockReturnValue(${process.pid})
        spyOn(records, "sharedAppServer").mockReturnValue(true)
        const acquisition = new AbortController()
        spyOn(AbortSignal, "timeout").mockReturnValue(acquisition.signal)
        const writeFile = fs.writeFile
        spyOn(fs, "writeFile").mockImplementation(async (path, data, options) => {
          if (String(path) === ${JSON.stringify(file)} + "." + process.pid + ".tmp") {
            mkdirSync(String(path))
            acquisition.abort(new DOMException("acquisition deadline", "TimeoutError"))
          }
          return writeFile(path, data, options)
        })
      `,
    )
    const config = join(root, "envoy.json")
    writeFileSync(
      config,
      JSON.stringify({ envoy: { enabled: false }, dispatch: { enabled: false } }),
    )
    const hook = Bun.spawn([process.execPath, "--preload", preload, hookEntry, "session-start"], {
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: root,
        PLUGIN_DATA: state,
        ENVOY_CONFIG_FILE: config,
        ...NO_TRANSPILER_CACHE,
      },
      stdin: new TextEncoder().encode(
        JSON.stringify({ cwd: root, session_id: A, transcript_path: join(root, "rollout.jsonl") }),
      ),
      stdout: "ignore",
      stderr: "pipe",
    })
    const { code: exitCode, stderr } = await hookExit(
      hook,
      "the SessionStart whose record write fails",
    )
    expect(exitCode).toBe(0)
    expect(stderr).toContain("could not record the session id")
    expect(stderr).toContain("EISDIR")
    expect(stderr).not.toContain("shared-record gate")
    expect(existsSync(file)).toBe(false)
    expect(readdirSync(gate)).toEqual([])
  })

  test("SessionStart does not report a recorded thread as unrecorded when ticket release fails", async () => {
    const root = makeDirectory()
    const state = join(root, "state")
    const started = processStarted(process.pid)
    if (started === undefined) throw new Error("the test process's start cannot be read")
    const file = sharedCodexRecordFile(state, process.pid, A)
    const gate = sharedCodexMutationDirectory(file, started)
    await registerServer(codexServersDirectory(state, process.pid), process.pid, started)
    const preload = join(root, "hook-preload.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import * as fs from "node:fs/promises"
        import * as records from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-session-record.ts"))}
        spyOn(records, "codexProcessId").mockReturnValue(${process.pid})
        spyOn(records, "sharedAppServer").mockReturnValue(true)
        const rm = fs.rm
        spyOn(fs, "rm").mockImplementation(async (path, options) => {
          if (String(path) === ${JSON.stringify(join(gate, "1.json"))})
            throw Object.assign(new Error("ticket unlink failed"), { code: "EIO" })
          return rm(path, options)
        })
      `,
    )
    const config = join(root, "envoy.json")
    writeFileSync(
      config,
      JSON.stringify({ envoy: { enabled: false }, dispatch: { enabled: false } }),
    )
    const hook = Bun.spawn([process.execPath, "--preload", preload, hookEntry, "session-start"], {
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: root,
        PLUGIN_DATA: state,
        ENVOY_CONFIG_FILE: config,
        ...NO_TRANSPILER_CACHE,
      },
      stdin: new TextEncoder().encode(
        JSON.stringify({ cwd: root, session_id: A, transcript_path: join(root, "rollout.jsonl") }),
      ),
      stdout: "ignore",
      stderr: "pipe",
    })
    const { code: exitCode, stderr } = await hookExit(
      hook,
      "the SessionStart whose ticket release fails",
    )
    expect(exitCode).toBe(0)
    expect(existsSync(file)).toBe(true)
    expect(JSON.parse(readFileSync(file, "utf8"))).toMatchObject({
      session_id: A,
      codex_started: started,
    })
    expect(stderr).toContain("could not release the shared Codex mutation ticket")
    expect(stderr).not.toContain("was not recorded")
    expect(stderr).not.toContain("could not record the session id")
  })
})

describe("shared-record reclamation after runtime shutdown", () => {
  test("distinct load/end/cleanup cycles return record, marker and registration counts to baseline", async () => {
    const run = await startSharedAppServer(1)
    await run.record(B, "retained")
    await run.until("the retained sibling registered", () => run.live(B))
    const threads = join(run.root, "state", "codex-sessions", String(run.app.pid))
    const baseline = readdirSync(threads).sort()
    for (let cycle = 0; cycle < 8; cycle++) {
      const thread = `churn-${cycle}`
      await run.record(thread, `work-${cycle}`)
      await run.until(`churn thread ${cycle} registered`, () => run.live(thread))
      await run.end(thread)
      await run.until(
        `churn thread ${cycle} fully reclaimed`,
        () => !readdirSync(threads).some((name) => name.startsWith(`${thread}.json`)),
      )
      expect(readdirSync(threads).sort()).toEqual(baseline)
    }
    expect(run.deregistrations.filter(({ session }) => session === B)).toEqual([])
  })

  test("an idle standby refreshes its final collection after awaited registration cleanup", async () => {
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const run = await startSharedAppServer(0, {
      standby: true,
      beforeDeregister: async () => {
        entered.resolve()
        await release.promise
      },
    })
    try {
      const instance = "6".repeat(32)
      await run.record(A, "ended-before-standby")
      await run.leaveRegistration(A, instance)
      await run.end(A)
      const threads = join(run.root, "state", "codex-sessions", String(run.app.pid))
      run.startStandby()
      await run.settled(
        "the idle standby to enter its awaited registration cleanup",
        entered.promise,
      )
      expect(run.serversInOrder()).toHaveLength(1)
      expect(readdirSync(threads)).toContain(`${A}.json`)
      expect(readdirSync(threads)).toContain(`${A}.json.${instance}.registration`)
      expect(readdirSync(threads).filter((name) => name.endsWith(".ended"))).toHaveLength(1)
      release.resolve()
      await run.until(
        "the idle standby to finish cleanup and remove its entry",
        () => run.serversInOrder().length === 0,
      )
      expect(run.deregistrations).toEqual([{ instance, session: A }])
      expect(readdirSync(threads)).toEqual([])
    } finally {
      release.resolve()
    }
  })

  test("a runtime held in its DELETE keeps its record and markers without blocking other loads", async () => {
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    let held = false
    const run = await startSharedAppServer(1, {
      beforeDeregister: async (thread) => {
        if (thread !== A || held) return
        held = true
        entered.resolve()
        await release.promise
      },
    })
    try {
      await run.record(A, "stopping")
      await run.until("thread A registered", () => run.live(A))
      await run.end(A)
      await run.settled("thread A's runtime to enter its held DELETE", entered.promise)
      const threads = join(run.root, "state", "codex-sessions", String(run.app.pid))
      expect(readdirSync(threads)).toContain(`${A}.json`)
      const started = processStarted(run.app.pid)
      if (started === undefined) throw new Error("the app server start cannot be read")
      const ended = await readSharedCodexState(join(run.root, "state"), run.app.pid, started)
      expect(ended.endedRecords.map(({ session_id }) => session_id)).toContain(A)
      await run.record(B, "while-stopping")
      await run.until("thread B registered while A's DELETE is held", () => run.live(B))
      expect(readdirSync(threads)).toContain(`${A}.json`)
      release.resolve()
      await run.until(
        "thread A reclaimed after its runtime and DELETE finished",
        () => !readdirSync(threads).some((name) => name.startsWith(`${A}.json`)),
      )
    } finally {
      release.resolve()
    }
  })
})
