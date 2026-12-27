import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { takeOverClaudeRecords, claudeRecordReplay } from "../src/claude-record-takeover"
import { replayStateFile } from "../src/replay-state"
import { userTurnStateFile } from "../src/user-turn-state"

const temp = temporaryDirectories("claude-takeover-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const message = "44444444-4444-4444-8444-444444444444"
async function setup() {
  const configDir = temp()
  const stateDirectory = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  await mkdir(join(stateDirectory, "turns"), { recursive: true })
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  return { configDir, stateDirectory, transcriptPath, records, binding }
}

test("accepted attempt imports without completion or a second acceptance", async () => {
  const f = await setup()
  await writeFile(userTurnStateFile(f.stateDirectory, sessionId), JSON.stringify({ handled: [`${message}#1`], commands: [], rows: [] }))
  const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(result.value.attempts.size).toBeGreaterThan(0)
  expect(result.value.completions).toEqual([])
})

test("unreadable initialized legacy state never becomes an empty takeover", async () => {
  const f = await setup()
  await writeFile(replayStateFile(f.stateDirectory, sessionId), "not json")
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("unavailable")
  expect((await f.records.read(binding)).kind).toBe("absent")
})

test("marked legacy replay changes retain record follows and unmarked rollback replaces them", async () => {
  const f = await setup()
  await writeFile(replayStateFile(f.stateDirectory, sessionId), JSON.stringify({ ledger: [], state: { topics: ["notifications.team.old"] } }))
  let result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  await f.records.append(binding, [{ format: 1, required: true, ...binding, id: "current", recordedAt: 101, kind: "follow-change", payload: { operation: "replace", topics: ["notifications.team.current"] } }])
  await writeFile(replayStateFile(f.stateDirectory, sessionId), JSON.stringify({ host_records: true, ledger: [], state: { topics: ["notifications.team.stale"] } }))
  result = await takeOverClaudeRecords({ ...f, now: () => 102 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(claudeRecordReplay(result.value).state?.topics).toEqual(["notifications.team.current"])
  await writeFile(replayStateFile(f.stateDirectory, sessionId), JSON.stringify({ ledger: [], state: { topics: ["notifications.team.rollback"] } }))
  result = await takeOverClaudeRecords({ ...f, now: () => 103 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(claudeRecordReplay(result.value).state?.topics).toEqual(["notifications.team.rollback"])
  expect(result.value.initialization?.firstUpgradedAt).toBe(103)
})
