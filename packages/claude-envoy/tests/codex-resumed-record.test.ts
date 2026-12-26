import { expect, spyOn, test } from "bun:test"
import { existsSync, mkdirSync, readlinkSync, rmSync, writeFileSync } from "node:fs"
import * as fs from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import * as codexLaunch from "@legion/envoy-client/codex-dispatch"
import {
  CODEX_CATALOG,
  CODEX_MESSAGE_FEATURE,
  CODEX_QUESTION,
  CODEX_RESUMED_THREAD_FILE,
  CODEX_SQLITE_HOME,
  type CodexLaunch,
  codexThreadAdmitted,
  setCodexThreadAdmission,
} from "@legion/envoy-client/codex-dispatch"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { codexServersDirectory, registerServer } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import * as records from "../src/codex/codex-session-record"

const scratch = temporaryDirectories("codex-resumed-record")
const thread = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"

function fixture(
  admission: "admitted" | "checking" | "refused",
  evidence = true,
  started = "the app server's current process start",
) {
  const root = scratch()
  const directory = join(root, "launch")
  const state = join(root, "plugin-data")
  const cwd = join(root, "workspace")
  const transcript = join(root, `${thread}.jsonl`)
  const home = join(root, "codex-home")
  const launch = {
    pid: process.pid,
    start: "1",
    device: "1",
    inode: "1",
    marker: crypto.randomUUID(),
    directory,
  }
  mkdirSync(directory)
  if (admission === "checking") writeFileSync(join(directory, thread), admission)
  else setCodexThreadAdmission(directory, thread, admission === "admitted")
  if (evidence)
    writeFileSync(
      join(directory, CODEX_RESUMED_THREAD_FILE),
      JSON.stringify({ thread, cwd, transcript }),
    )
  const context = {
    stateDirectory: state,
    launch,
    started,
    home,
    signal: new AbortController().signal,
  }
  const seed = () => records.seedSharedCodexResume(context)
  const read = () => records.readSharedCodexState(state, launch.pid, started)
  const file = records.sharedCodexRecordFile(state, launch.pid, thread)
  return { ...context, cwd, transcript, seed, read, file }
}

test("an idle admitted resume puts the SessionStart identity in the live set consumed by the shared receiver owner", async () => {
  const run = fixture("admitted")
  await run.seed()
  const seeded = (await run.read()).live.get(thread)
  expect(seeded).toEqual({
    session_id: thread,
    transcript_path: run.transcript,
    cwd: run.cwd,
    codex_home: run.home,
    codex_executable: readlinkSync(`/proc/${run.launch.pid}/exe`),
    codex_started: run.started,
    source: "resume",
    generation: expect.any(String),
  })
  if (seeded === undefined) throw new Error("missing resumed receiver identity")
  await records.writeSharedCodexRecord(
    run.file,
    { ...seeded, generation: crypto.randomUUID() },
    undefined,
    run.launch.marker,
  )
  expect((await run.read()).live.get(thread)).toEqual(seeded)
})

test.each(["refused", "checking"] as const)(
  "a %s resume leaves no receiver record even with a native transcript",
  async (admission) => {
    const run = fixture(admission)
    await run.seed()
    expect((await run.read()).live.size).toBe(0)
  },
)

test("an admitted thread without a launcher resume record has no receiver to start", async () => {
  const run = fixture("admitted", false)
  await run.seed()
  expect((await run.read()).live.size).toBe(0)
})

test("a resume record is consumed once and cannot revive an ended generation", async () => {
  const run = fixture("admitted")
  await run.seed()
  const active = (await run.read()).live.get(thread)
  expect(active).toBeDefined()
  if (!active) throw new Error("missing resumed receiver identity")
  await records.markSharedCodexThreadEnded(run.file, active.generation)
  await run.seed()
  expect((await run.read()).live.size).toBe(0)
})

test("SessionEnd before the first receiver record prevents an in-flight resume from seeding", async () => {
  const run = fixture("admitted")
  const hook = resolve(import.meta.dir, "../hooks/codex-hook.ts")
  const preload = join(run.stateDirectory, "launch.ts")
  mkdirSync(run.stateDirectory)
  writeFileSync(
    preload,
    `
      import { spyOn } from "bun:test"
      import * as dispatch from ${JSON.stringify(resolve(import.meta.dir, "../../envoy-client/src/codex-dispatch.ts"))}
      spyOn(dispatch, "nearestCodexLaunch").mockReturnValue(${JSON.stringify({ launch: run.launch })})
    `,
  )
  const reading = Promise.withResolvers<void>()
  const closed = Promise.withResolvers<void>()
  const readFile = fs.readFile
  const readAfterClose = async (...args: Parameters<typeof readFile>) => {
    if (args[0] === run.file) {
      reading.resolve()
      await closed.promise
    }
    return readFile(...args)
  }
  const pause = spyOn(fs, "readFile").mockImplementation(readAfterClose as typeof readFile)
  const seeded = run.seed()
  const handoff = join(run.launch.directory, CODEX_RESUMED_THREAD_FILE)
  try {
    await Promise.race([
      reading.promise,
      seeded.then(() => {
        throw new Error("the seeder did not reach the receiver record read")
      }),
    ])
    expect(existsSync(run.file)).toBe(false)
    const end = Bun.spawn([process.execPath, "--preload", preload, hook, "session-end"], {
      env: { ...process.env, PLUGIN_DATA: run.stateDirectory },
      stdin: new TextEncoder().encode(JSON.stringify({ session_id: thread })),
      stdout: "ignore",
      stderr: "pipe",
    })
    const [status, stderr] = await Promise.all([end.exited, new Response(end.stderr).text()])
    expect(status).toBe(0)
    expect(stderr).toBe("")
    rmSync(handoff)
    expect(codexThreadAdmitted(run.launch, thread)).toBe(true)
  } finally {
    closed.resolve()
    pause.mockRestore()
    await seeded
  }
  expect(existsSync(run.file)).toBe(false)
  expect((await run.read()).live.size).toBe(0)
})

test("record cleanup preserves the end of a launch that can still seed a receiver", async () => {
  const run = fixture("admitted")
  mkdirSync(dirname(run.file), { recursive: true })
  await records.markSharedCodexThreadEnded(run.file, run.launch.marker)
  const collect = async () =>
    records.reclaimEndedSharedCodexRecords(
      run.stateDirectory,
      run.launch.pid,
      run.started,
      await run.read(),
      { owns: async () => true, hasRuntime: () => false, launch: run.launch },
    )
  writeFileSync(join(run.launch.directory, thread), "checking")
  await collect()
  setCodexThreadAdmission(run.launch.directory, thread, true)
  await run.seed()
  expect(existsSync(run.file)).toBe(false)
  await collect()
  expect(await records.sharedCodexThreadEnded(run.file, run.launch.marker)).toBe(false)
})

async function nativeRelay({
  launch,
  cwd,
  transcript,
}: {
  launch: CodexLaunch
  cwd: string
  transcript: string
}) {
  const backend = join(launch.directory, "backend.sock")
  const catalog = join(launch.directory, "models.json")
  const config = {
    [CODEX_CATALOG]: catalog,
    [CODEX_MESSAGE_FEATURE]: false,
    [CODEX_QUESTION]: false,
    [CODEX_SQLITE_HOME]: join(launch.directory, "sqlite"),
  }
  const name = { type: "sessionFlags" }
  const replies: Record<string, unknown> = {
    "config/read": {
      config,
      origins: Object.fromEntries(Object.keys(config).map((key) => [key, { name }])),
      layers: [{ name, config }],
    },
    "configRequirements/read": { requirements: null },
    "thread/resume": {
      thread: { id: thread, cwd, path: transcript, status: { type: "idle" }, ephemeral: false },
    },
  }
  const app = Bun.serve({
    unix: backend,
    fetch: (request, server) =>
      server.upgrade(request) ? undefined : new Response(null, { status: 400 }),
    websocket: {
      message(ws, raw) {
        const packet = JSON.parse(String(raw))
        if (packet.method === "fixture/close")
          ws.send(JSON.stringify({ method: "thread/closed", params: { threadId: thread } }))
        ws.send(JSON.stringify({ id: packet.id, result: replies[packet.method] ?? {} }))
      },
    },
  })
  const options = {
    backend,
    catalog,
    cwd,
    directory: launch.directory,
    marker: launch.marker,
    resumeThread: thread,
  }
  const relayEntry = resolve(
    import.meta.dir,
    "../../envoy-client/src/dispatch-commands/codex-relay.ts",
  )
  const ready = Promise.withResolvers<void>()
  const relay = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
        import { codexRelay } from ${JSON.stringify(relayEntry)}
        const relay = await codexRelay(${JSON.stringify(options)})
        process.send?.("ready")
        await Bun.stdin.text()
        relay.close()
      `,
    ],
    {
      stdin: "pipe",
      stderr: "inherit",
      ipc: (message) => {
        if (message === "ready") ready.resolve()
      },
    },
  )
  await Promise.race([
    ready.promise,
    relay.exited.then((status) => {
      throw new Error(`the relay exited before opening its socket with code ${status}`)
    }),
  ])
  const terminal = new WebSocket(`ws+unix://${join(launch.directory, "relay.sock")}:/`)
  const opened = Promise.withResolvers<void>()
  terminal.onopen = () => opened.resolve()
  terminal.onerror = () => opened.reject(new Error("could not connect to the relay"))
  await opened.promise
  let next = 0
  return {
    async call(method: string, params?: Record<string, unknown>) {
      const id = ++next
      const reply = Promise.withResolvers<void>()
      terminal.onmessage = ({ data }) => {
        const packet = JSON.parse(String(data))
        if (packet.id !== id) return
        if (packet.error) reply.reject(new Error(JSON.stringify(packet.error)))
        else reply.resolve()
      }
      terminal.send(JSON.stringify({ id, method, params }))
      await reply.promise
    },
    async stop() {
      terminal.close()
      relay.stdin.end()
      await relay.exited
      app.stop(true)
    },
  }
}

test("a native thread close during the first record read prevents an in-flight resume from seeding", async () => {
  const run = fixture("admitted", false)
  const relay = await nativeRelay(run)
  const handoff = join(run.launch.directory, CODEX_RESUMED_THREAD_FILE)
  try {
    await relay.call("thread/resume", { threadId: thread, cwd: run.cwd })
    expect(existsSync(handoff)).toBe(true)
    const reading = Promise.withResolvers<void>()
    const closed = Promise.withResolvers<void>()
    const readFile = fs.readFile
    const readAfterClose = async (...args: Parameters<typeof readFile>) => {
      if (args[0] === run.file) {
        reading.resolve()
        await closed.promise
      }
      return readFile(...args)
    }
    const pause = spyOn(fs, "readFile").mockImplementation(readAfterClose as typeof readFile)
    const seeded = run.seed()
    try {
      await Promise.race([
        reading.promise,
        seeded.then(() => {
          throw new Error("the seeder did not reach the receiver record read")
        }),
      ])
      await relay.call("fixture/close", { threadId: thread })
      expect(existsSync(handoff)).toBe(false)
      expect(codexThreadAdmitted(run.launch, thread)).toBe(true)
    } finally {
      closed.resolve()
      pause.mockRestore()
      await seeded
    }
    expect(existsSync(run.file)).toBe(false)
    expect((await run.read()).live.size).toBe(0)
    await relay.call("thread/resume", { threadId: thread, cwd: run.cwd })
    expect(existsSync(handoff)).toBe(false)
  } finally {
    await relay.stop()
  }
})

test("a native close retires the seeded generation and a later SessionStart can register", async () => {
  const started = processStarted(process.pid)
  if (started === undefined) throw new Error("could not read the fixture process start")
  const run = fixture("admitted", false, started)
  const relay = await nativeRelay(run)
  const identity = spyOn(codexLaunch, "codexLaunchForPid").mockReturnValue(run.launch)
  try {
    await relay.call("thread/resume", { threadId: thread, cwd: run.cwd })
    await run.seed()
    const seeded = (await run.read()).live.get(thread)
    if (seeded === undefined) throw new Error("missing seeded receiver")
    expect(seeded.generation).toBe(run.launch.marker)
    await relay.call("fixture/close", { threadId: thread })
    expect(await records.sharedCodexRecordActive(run.file, seeded.generation)).toBe(false)
    expect((await run.read()).endedRecords).toEqual([seeded])
    expect(
      await records.publishSharedCodexRegistration(
        run.file,
        seeded.generation,
        run.started,
        "1".repeat(32),
        run.signal,
      ),
    ).toBe(false)

    await relay.call("thread/resume", { threadId: thread, cwd: run.cwd })
    await registerServer(
      codexServersDirectory(run.stateDirectory, run.launch.pid),
      process.pid,
      started,
    )
    const preload = join(run.stateDirectory, "start-preload.ts")
    const dispatch = resolve(import.meta.dir, "../../envoy-client/src/codex-dispatch.ts")
    const recordModule = resolve(import.meta.dir, "../src/codex/codex-session-record.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import * as dispatch from ${JSON.stringify(dispatch)}
        import * as records from ${JSON.stringify(recordModule)}
        spyOn(dispatch, "nearestCodexLaunch").mockReturnValue(${JSON.stringify({ launch: run.launch })})
        spyOn(dispatch, "codexLaunchForPid").mockReturnValue(${JSON.stringify(run.launch)})
        spyOn(records, "codexProcessId").mockReturnValue(${process.pid})
        spyOn(records, "sharedAppServer").mockReturnValue(true)
      `,
    )
    const config = join(run.stateDirectory, "envoy.json")
    writeFileSync(
      config,
      JSON.stringify({ envoy: { enabled: false }, dispatch: { enabled: false } }),
    )
    const hook = Bun.spawn(
      [
        process.execPath,
        "--preload",
        preload,
        resolve(import.meta.dir, "../hooks/codex-hook.ts"),
        "session-start",
      ],
      {
        env: {
          ...process.env,
          CODEX_HOME: run.home,
          PLUGIN_DATA: run.stateDirectory,
          ENVOY_CONFIG_FILE: config,
        },
        stdin: new TextEncoder().encode(
          JSON.stringify({
            session_id: thread,
            cwd: run.cwd,
            transcript_path: run.transcript,
            source: "resume",
          }),
        ),
        stdout: "ignore",
        stderr: "pipe",
      },
    )
    const [status, stderr] = await Promise.all([hook.exited, new Response(hook.stderr).text()])
    expect(status).toBe(0)
    expect(stderr).toBe("")
    const next = (await run.read()).live.get(thread)
    if (next === undefined) throw new Error("SessionStart did not publish a live receiver")
    expect(next.generation).not.toBe(seeded.generation)
    expect(
      await records.publishSharedCodexRegistration(
        run.file,
        next.generation,
        run.started,
        "2".repeat(32),
        run.signal,
      ),
    ).toBe(true)
  } finally {
    identity.mockRestore()
    await relay.stop()
  }
})

test("a later launcher can seed the same thread after the earlier launcher closed it", async () => {
  const first = fixture("admitted", false)
  const second = fixture("admitted", false)
  const oldRelay = await nativeRelay(first)
  const newRelay = await nativeRelay(second)
  try {
    await oldRelay.call("thread/resume", { threadId: thread, cwd: first.cwd })
    await first.seed()
    expect((await first.read()).live.get(thread)?.generation).toBe(first.launch.marker)
    await oldRelay.call("fixture/close", { threadId: thread })
    await newRelay.call("thread/resume", { threadId: thread, cwd: second.cwd })
    const started = "the next app server's process start"
    await records.seedSharedCodexResume({
      ...second,
      stateDirectory: first.stateDirectory,
      started,
    })
    const state = await records.readSharedCodexState(
      first.stateDirectory,
      second.launch.pid,
      started,
    )
    expect(state.live.get(thread)?.generation).toBe(second.launch.marker)
    expect(second.launch.marker).not.toBe(first.launch.marker)
  } finally {
    await Promise.all([newRelay.stop(), oldRelay.stop()])
  }
})
