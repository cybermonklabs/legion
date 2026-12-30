import { afterEach, expect, test } from "bun:test"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { processStarted } from "../src/codex/codex-process-reads"
import { type CodexSessionRecord, codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { readSessionHandoff, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { type Rollout, writeRollout } from "./codex-record-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("zz-prompt-hook")
const LEFT = "01a2c32f-9b42-7360-9595-3af3bd55be90"
const BACK = "01a2c32f-41ea-7930-af61-c1b043981a73"
const TURN = "01a2c32f-ec7b-76b2-8b18-45ce0dd51301"
const opened: Rollout[] = []
afterEach(() => {
  for (const rollout of opened.splice(0)) rollout.close()
})

test("G4 the next prompt finishes a move whose hook ended between its two files", async () => {
  const root = scratch()
  const home = join(root, "codex-home")
  const data = join(root, "plugin-data")
  const back = writeRollout(home, { made: 1, thread: BACK })
  opened.push(back)
  const started = processStarted(process.pid)
  if (started === undefined) throw new Error("no start")
  const record: CodexSessionRecord = {
    codex_executable: "/opt/codex",
    codex_home: home,
    codex_started: started,
    cwd: "/back",
    session_id: BACK,
    source: "resume",
    transcript_path: back.path,
  }
  await writeCodexSessionRecord(codexSessionRecordFile(data, process.pid), record)
  const handoff = sessionHandoffFile(data, process.pid)
  await writeSessionHandoff(handoff, LEFT)
  back.append({
    type: "event_msg",
    payload: { type: "task_started", turn_id: TURN, turn_attribution: { turn_id: TURN, turn_trigger: "user" } },
  })
  const child = Bun.spawn([process.execPath, join(import.meta.dir, "../hooks/codex-prompt-hook.ts")], {
    env: { PATH: process.env["PATH"] ?? "", PLUGIN_DATA: data, ...NO_TRANSPILER_CACHE },
    stdin: new TextEncoder().encode(
      JSON.stringify({ session_id: BACK, turn_id: TURN, cwd: "/back", transcript_path: back.path, prompt: "Go on." }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  const stderr = await new Response(child.stderr).text()
  console.log("G4", await child.exited, JSON.stringify(stderr), (await readSessionHandoff(handoff)) === BACK ? "BACK" : "LEFT")
  expect(await readSessionHandoff(handoff)).toBe(BACK)
}, 60_000)
