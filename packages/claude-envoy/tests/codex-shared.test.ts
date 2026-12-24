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
import {
  commandLine,
  killProcess,
  type Owned,
  processesWhere,
  procStat,
  runs,
} from "@legion/test-fixtures/process-end"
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
import { afterKill, runStops, type Stop, throwFirst } from "./cleanup-sequence"
import { FakeNatsServer } from "./fake-nats-server"
import { recordedTakes } from "./recorded-takes"
import { type Collected, collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const hookEntry = resolve(import.meta.dir, "..", "hooks", "codex-hook.ts")

const CLEANUP_GUARD_MS = 60_000
const stops: Stop[] = []
afterEach(async () => {
  useRowGuard(CLEANUP_GUARD_MS)
  await runStops(stops)
}, CLEANUP_GUARD_MS)

const makeDirectory = temporaryDirectories("codex-shared")
const makePreloadDirectory = temporaryDirectories("codex-read-preload", { root: bunModuleRoot() })

const A = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
const B = "019b7e21-6c2f-7e3b-8d5a-1c2e3f4a5b6c"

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

function groupOf(group: number): Owned[] {
  return processesWhere((pid) => {
    const stat = procStat(pid)
    return stat?.group === group && stat.state !== "Z"
  })
}

function isSeparateStandby(pid: number): boolean {
  return commandLine(pid).includes("--codex-standby")
}

function standbysOf(pid: number, started: string): Owned[] {
  return processesWhere((each) => {
    const args = commandLine(each)
    const at = args.indexOf("--codex-standby")
    return at >= 0 && args[at + 1] === String(pid) && args[at + 2] === started
  })
}

async function startSharedAppServer(
  servers: number,
  options: {
    readonly standby?: boolean
    readonly legacy?: boolean
    readonly beforeDeregister?: (session: string) => Promise<void>
    readonly preload?: string
  } = {},
) {
  const root = makeDirectory()
  const state = join(root, "state")
  mkdirSync(state, { recursive: true })
  const hub = new FakeNatsServer()
  const registrations: Registration[] = []
  const deregistrations: Deregistration[] = []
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
      detached: true,
    },
  )
  const appStderr = read(app.stderr)
  const started = processStarted(app.pid)
  if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
  const threads = join(state, "codex-sessions", String(app.pid))
  const serversDirectory = join(state, "codex-servers", String(app.pid))
  const toolCalls = new AbortController()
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
    const members = groupOf(app.pid)
    killGroup(app.pid)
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
    failed = true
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
    const standbyStderr = read(standby.stderr)
    stops.push(async () => {
      killGroup(standby.pid)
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
  // If this test fails because it is brittle, delete it.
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
    expect(registered(A)?.instance).toBeDefined()
    expect(registered(A)?.instance).not.toBe(registered(B)?.instance)
    expect([...new Set(run.registrations.map((each) => each.session))].sort()).toEqual([A, B])
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
  })

  // If this test fails because it is brittle, delete it.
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
    expect(run.deregistrations.filter((each) => each.session === B)).toEqual([])
  })

  // If this test fails because it is brittle, delete it.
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
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    const before = run.registrations.length
    process.kill(owner ?? 0, "SIGTERM")
    const takenOver = () =>
      run.registrations.slice(before).find((each) => each.session === B && each.instance !== first)
    await run.until("thread B registered again by the next server", () => takenOver() !== undefined)
    expect(takenOver()?.title).toBe("beta 019b7e21")
    expect(run.deregistrations.filter((each) => each.session === B)).toEqual([])
    expect(new Set(run.deregistrations.map((each) => each.session))).toEqual(new Set([A]))
    expect(run.registrations.slice(before).filter((each) => each.session === A)).toEqual([])
    await run.until(
      "the stopped owner's entry removed",
      () => !run.serversInOrder().includes(owner ?? 0),
    )
    const [successor, ...behind] = run.serversInOrder()
    expect(successor).toBe(next ?? 0)
    for (const pid of behind) expect(isSeparateStandby(pid)).toBe(true)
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
    await run.until("a separate standby's live entry", () =>
      run.serversInOrder().some(isSeparateStandby),
    )
    expect(run.serversInOrder().slice(0, 2)).toEqual(servers)
    for (const pid of servers) expect(process.kill(pid, 0)).toBe(true)
  })

  test("beside a live sibling server, the owner deregisters a recorded thread when no separate standby can start at its stop", async () => {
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
    await registerServer(run.serversDirectory, run.app.pid, processStarted(run.app.pid) ?? null)
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    await run.until("the owner's failed standby start", () =>
      run.stderr().includes("could not start the Codex Envoy standby"),
    )
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    run.app.stdin.end()
    await run.until("the app server's exit", () => run.app.exitCode !== null)
    expect(run.deregistrations).toEqual([{ instance: instanceOfA ?? null, session: A }])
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
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    process.kill(owner, "SIGKILL")
    await run.until("the app server's exit", () => run.app.exitCode !== null)
    expect(run.deregistrations).toEqual([])
    const standby = run.spawnStandby()
    await run.until("the standby's exit", () => standby.exitCode !== null)
    expect(standby.exitCode).toBe(0)
    expect(run.deregistrations).toEqual([{ instance: instanceOfA ?? null, session: A }])
  })

  test("a standby that cannot read at its start whether its app server exited sends no DELETE, keeps the registrations and warns", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    if (instanceOfA === undefined) throw new Error("thread A's registration names no instance")
    const started = processStarted(run.app.pid)
    if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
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
      await run.settled("the idle standby to enter registration cleanup", clearing.promise)
      await run.record(B, "beta")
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
      expect(run.deregistrations).toEqual([{ instance: previousInstance, session: A }])
    } finally {
      release.resolve()
    }
  })
})

interface HookExit {
  readonly code: number
  readonly stderr: string
}

async function hookExit(
  hook: Subprocess & { readonly stderr: ReadableStream<Uint8Array> },
  what: string,
): Promise<HookExit> {
  const stderr = collected(hook.stderr)
  const exited = Promise.all([hook.exited, stderr.ended])
  stops.push(async () => {
    killGroup(hook.pid)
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
        detached: true,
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
    expect(resumed.live.has(B)).toBe(false)
    expect(recorded).toMatchObject({
      cwd: work,
      session_id: A,
      source: "resume",
      transcript_path: transcript,
    })
    expect(readdirSync(join(state, "codex-sessions"))).toEqual([pid])
  })

  // If this test fails because it is brittle, delete it.
  test("a blocked SessionStart reports its gate deadline, exits normally, and never records the timed-out thread", async () => {
    const root = makeDirectory()
    const state = join(root, "state")
    const started = processStarted(process.pid)
    if (started === undefined) throw new Error("the test process's start cannot be read")
    const file = sharedCodexRecordFile(state, process.pid, A)
    const gate = sharedCodexMutationDirectory(file, started)
    const holder = await registerServer(gate, process.pid, started)
    stops.push(() => unregisterServer(gate, holder))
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
      detached: true,
    })
    const { code: exitCode, stderr } = await hookExit(hook, "the blocked SessionStart")
    expect(exitCode).toBe(0)
    expect(stderr).toContain("shared-record gate")
    expect(existsSync(file)).toBe(false)
    expect(readdirSync(gate)).toEqual(["1.json"])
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
      detached: true,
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
      detached: true,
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

  // If this test fails because it is brittle, delete it.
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
