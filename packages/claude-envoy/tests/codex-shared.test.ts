import { describe, expect, test } from "bun:test"
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs"
import { join, resolve } from "node:path"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { groupLeader, killGroupOf } from "@legion/test-fixtures/process-end"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { codexInboxDirectory, inboxContext, takeInbox, takenBy } from "../src/codex/codex-inbox"
import { codexServersDirectory, registerServer, unregisterServer } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import {
  readSharedCodexState,
  sharedCodexMutationDirectory,
  sharedCodexRecordFile,
} from "../src/codex/codex-session-record"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { A, B, sharedCodexFixture } from "./codex-shared-fixture"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const hookEntry = resolve(import.meta.dir, "..", "hooks", "codex-hook.ts")

const { makeDirectory, stops, startSharedAppServer } = sharedCodexFixture()
const makePreloadDirectory = temporaryDirectories("codex-read-preload", { root: bunModuleRoot() })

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

interface HookExit {
  readonly code: number
  readonly stderr: string
}

async function hookExit(
  hook: Subprocess & { readonly stderr: ReadableStream<Uint8Array> },
  what: string,
): Promise<HookExit> {
  const group = groupLeader(hook.pid)
  const stderr = collected(hook.stderr)
  const exited = Promise.all([hook.exited, stderr.ended])
  stops.push(async () => {
    killGroupOf(group)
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
