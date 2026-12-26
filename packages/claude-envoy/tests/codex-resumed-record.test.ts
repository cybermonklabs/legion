import { expect, spyOn, test } from "bun:test"
import { existsSync, mkdirSync, readlinkSync, rmSync, writeFileSync } from "node:fs"
import * as fs from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import {
  CODEX_RESUMED_THREAD_FILE,
  codexThreadAdmitted,
  setCodexThreadAdmission,
} from "@legion/envoy-client/codex-dispatch"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import * as records from "../src/codex/codex-session-record"

const scratch = temporaryDirectories("codex-resumed-record")
const thread = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"

function fixture(admission: "admitted" | "checking" | "refused", evidence = true) {
  const root = scratch()
  const directory = join(root, "launch")
  const state = join(root, "plugin-data")
  const cwd = join(root, "workspace")
  const transcript = join(root, `${thread}.jsonl`)
  const started = "the app server's current process start"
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
