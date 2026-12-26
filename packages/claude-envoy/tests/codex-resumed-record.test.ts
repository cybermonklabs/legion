import { expect, test } from "bun:test"
import { mkdirSync, readlinkSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import {
  CODEX_RESUMED_THREAD_FILE,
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
