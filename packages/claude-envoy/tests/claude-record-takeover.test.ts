import { expect, test } from "bun:test"
import { mkdir, readFile, rm, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { decideDelivery } from "@legion/envoy-client/host/identity"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  claudeRecordReplay,
  personIdentity,
  takeOverClaudeRecords,
} from "../src/claude-record-takeover"
import { replayStateFile } from "../src/replay-state"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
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
  const recordsFile = join(configDir, `envoy-host-records-${sessionId}.jsonl`)
  return { recordsFile, stateDirectory, records, binding }
}

test("accepted attempt imports without completion or a second acceptance", async () => {
  const f = await setup()
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [`${message}#1`], commands: [], rows: [] }),
  )
  const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(result.value.attempts.size).toBeGreaterThan(0)
  expect(result.value.completions).toEqual([])
})

test("a Retry of a message that an earlier release showed is a repeat for 72 hours from then, and not from the upgrade", async () => {
  const f = await setup()
  const hour = 3_600_000
  const shownAt = Date.parse("2026-12-24T00:00:00Z")
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [`${message}#1`], commands: [], rows: [] }),
  )
  await recordTakenMessage(f.stateDirectory, { sessionId, messageId: message })
  const marker = join(takenMessagesDirectory(f.stateDirectory, sessionId), takenMarkerName(message))
  await utimes(marker, new Date(shownAt), new Date(shownAt))
  const result = await takeOverClaudeRecords({ ...f, now: () => shownAt + 48 * hour })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  const { value } = result
  const at = (attempt: number, hours: number) =>
    decideDelivery(
      value,
      personIdentity(binding, message, attempt, "steer"),
      undefined,
      shownAt + hours * hour,
    ).kind
  expect({ retry71h: at(2, 71), retry73h: at(2, 73), same73h: at(1, 73) }).toEqual({
    retry71h: "handled",
    retry73h: "unseen",
    same73h: "handled",
  })
})

test("a command an earlier release left queued imports as result not known", async () => {
  const f = await setup()
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [], commands: [[`${message}#1`, "queued"]], rows: [] }),
  )
  const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  const states = [...result.value.commands.values()].map(({ state }) => state)
  expect(new Set(states)).toEqual(new Set(["result-not-known"]))
  expect(result.value.completions).toEqual([])
})

test("unreadable initialized legacy state never becomes an empty takeover", async () => {
  const f = await setup()
  await writeFile(replayStateFile(f.stateDirectory, sessionId), "not json")
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("unavailable")
  expect((await f.records.read(binding)).kind).toBe("absent")
})

test("a damaged record file stops the takeover, and only a missing one is rebuilt", async () => {
  const f = await setup()
  const topics = ["notifications.team.deploys"]
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics } }),
  )
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("found")

  await writeFile(f.recordsFile, "damaged\n")
  expect((await takeOverClaudeRecords({ ...f, now: () => 101 })).kind).toBe("unavailable")
  expect(await readFile(f.recordsFile, "utf8")).toBe("damaged\n")

  await rm(f.recordsFile)
  const rebuilt = await takeOverClaudeRecords({ ...f, now: () => 102 })
  if (rebuilt.kind !== "found") throw new Error(JSON.stringify(rebuilt))
  expect(claudeRecordReplay(rebuilt.value).state?.topics).toEqual(topics)
})

test("marked legacy replay changes retain record follows and unmarked rollback replaces them", async () => {
  const f = await setup()
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics: ["notifications.team.old"] } }),
  )
  let result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  await f.records.append(binding, [
    {
      format: 1,
      required: true,
      ...binding,
      id: "current",
      recordedAt: 101,
      kind: "follow-change",
      payload: { operation: "replace", topics: ["notifications.team.current"] },
    },
  ])
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({
      host_records: true,
      ledger: [],
      state: { topics: ["notifications.team.stale"] },
    }),
  )
  result = await takeOverClaudeRecords({ ...f, now: () => 102 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(claudeRecordReplay(result.value).state?.topics).toEqual(["notifications.team.current"])
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics: ["notifications.team.rollback"] } }),
  )
  result = await takeOverClaudeRecords({ ...f, now: () => 103 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(claudeRecordReplay(result.value).state?.topics).toEqual(["notifications.team.rollback"])
  expect(result.value.initialization?.firstUpgradedAt).toBe(103)
})

test("a position saved in the replay file keeps its follow times, ends and owed frames", async () => {
  const f = await setup()
  const topic = "notifications.legion.ACME.controller"
  const consumer = {
    resume: { stream_id: "stream-1", seq: 7 },
    follows: { [topic]: 10 },
    ended: { [topic]: 30 },
    drain: { passed: 9, owed: [{ seq: 8, subject: topic, stored_at: "2026-12-27T00:00:00Z" }] },
  }
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics: [topic] }, consumer }),
  )
  const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(claudeRecordReplay(result.value).consumer).toEqual(consumer)
})
