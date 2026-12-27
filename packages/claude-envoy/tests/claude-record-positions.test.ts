import { afterEach, expect, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { HostRecord } from "@legion/envoy-client/host/records"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { type ClaudeRecordRuntime, createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { claudeRecordReplay, claudeRecordStateWriter } from "../src/claude-record-takeover"

const temporary = temporaryDirectories("claude-record-positions-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
let runtime: ClaudeRecordRuntime | undefined
afterEach(() => {
  runtime?.close()
  runtime = undefined
})

const at = (seq: number) => ({ resume: { stream_id: "stream-1", seq }, follows: {} })

test("relay positions that wait behind a save share the next one, which holds the newest", async () => {
  const configDir = temporary()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const store = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const release = Promise.withResolvers<void>()
  const saves: number[] = []
  const active = createClaudeRecordRuntime({
    binding,
    records: {
      ...store,
      async append(address, batch: readonly HostRecord[]) {
        for (const record of batch) {
          if (record.kind === "relay-position") saves.push(record.payload.sequence)
        }
        if (saves.length === 1) await release.promise
        return await store.append(address, batch)
      },
    },
  })
  runtime = active
  const writer = claudeRecordStateWriter(active, { ledger: [] }, () => undefined)

  const first = writer.consumer(at(1))
  await until("the first position to be in its save", () => saves.length === 1)
  const waiting = [2, 3, 4].map((seq) => writer.consumer(at(seq)))
  release.resolve()
  await Promise.all([first, ...waiting])

  expect(saves).toEqual([1, 4])
  expect(claudeRecordReplay(await active.read()).consumer?.resume).toEqual({
    stream_id: "stream-1",
    seq: 4,
  })
})
