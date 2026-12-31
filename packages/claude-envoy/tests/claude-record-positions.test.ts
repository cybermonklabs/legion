import { afterEach, expect, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { LedgerState } from "@legion/envoy-client/delivery-ledger"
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
afterEach(async () => {
  await runtime?.close()
  runtime = undefined
})

const ISSUE_TOPICS = [
  "notifications.dispatch.issue.CORE-2",
  "notifications.dispatch.issue.CORE-2.>",
]
const OF_A = "notifications.team.of-a"
const OF_B = "notifications.team.of-b"
const REMOVAL = { eventId: "dispatch-7", topics: ISSUE_TOPICS, state: "taken-out" } as const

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
  const writer = claudeRecordStateWriter(active, { ledger: [] })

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

test("the end of a role topic is still known after a restart, also when the follows were saved later, until a position without it", async () => {
  const configDir = temporary()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const open = () =>
    createClaudeRecordRuntime({
      binding,
      records: createClaudeHostRecords({ binding, configDir, transcriptPath }),
    })
  const position = {
    resume: { stream_id: "stream-1", seq: 7 },
    follows: { "notifications.legion.ACME.controller": 10, "notifications.team.deploys": 20 },
    ended: { "notifications.legion.ACME.controller": 30 },
    drain: {
      passed: 9,
      owed: [
        {
          seq: 8,
          subject: "notifications.legion.ACME.controller",
          stored_at: "2026-12-27T00:00:00Z",
        },
      ],
    },
  }
  const first = open()
  runtime = first
  const writer = claudeRecordStateWriter(first, { ledger: [] })
  await writer.consumer(position)
  await writer.ledger({ ledger: [], state: { topics: ["notifications.team.deploys"] } })
  await first.close()

  const restarted = open()
  runtime = restarted
  expect(claudeRecordReplay(await restarted.read()).consumer).toEqual(position)

  const drained = {
    resume: { stream_id: "stream-1", seq: 9 },
    follows: { "notifications.team.deploys": 20 },
  }
  await claudeRecordStateWriter(restarted, { ledger: [] }).consumer(drained)
  expect(claudeRecordReplay(await restarted.read()).consumer).toEqual(drained)
})

test("a follow that another process of the session saved survives the next save, and has only the time that a position gave it", async () => {
  const configDir = temporary()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const processAt = (now: number) => {
    const active = createClaudeRecordRuntime({
      binding,
      records: createClaudeHostRecords({ binding, configDir, transcriptPath }),
      now: () => now,
    })
    const writer = claudeRecordStateWriter(active, { ledger: [] })
    return { active, writer, follow: (state: LedgerState) => writer.ledger({ ledger: [], state }) }
  }
  const server = processAt(10)
  const hook = processAt(20)
  const saved = async () => claudeRecordReplay(await hook.active.read())
  const X = "notifications.team.x"
  const Y = "notifications.team.y"
  try {
    await server.follow({ topics: [X] })
    await hook.follow({ topics: [Y] })
    expect((await saved()).state).toEqual({ topics: [X, Y] })
    expect((await saved()).consumer?.follows).toEqual({})
    await server.writer.consumer({ follows: { [X]: 15 } })
    await hook.writer.consumer({ follows: { [Y]: 25 } })
    expect((await saved()).consumer?.follows).toEqual({ [X]: 15, [Y]: 25 })

    await server.follow({ topics: [], unfollowed: [X], unreleasedShortKeys: ["short"] })
    expect((await saved()).state).toEqual({
      topics: [Y],
      unfollowed: [X],
      unreleasedShortKeys: ["short"],
    })
    await hook.follow({ topics: [X, Y] })
    await server.follow({ topics: [] })
    expect((await saved()).state).toEqual({ topics: [Y, X] })
  } finally {
    await Promise.all([server.active.close(), hook.active.close()])
  }
})

async function terminals(followed: readonly string[]) {
  const configDir = temporary()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const opened: ClaudeRecordRuntime[] = []
  const terminal = async () => {
    const active = createClaudeRecordRuntime({
      binding,
      records: createClaudeHostRecords({ binding, configDir, transcriptPath }),
    })
    opened.push(active)
    const writer = claudeRecordStateWriter(active, claudeRecordReplay(await active.read()))
    return {
      follow: (topics: readonly string[], unfollowed: readonly string[] = []) =>
        writer.ledger({
          ledger: [],
          state: {
            topics: [...topics],
            ...(unfollowed.length === 0 ? {} : { unfollowed: [...unfollowed] }),
          },
        }),
      claim: () => writer.claimRemoval(REMOVAL),
      followed: async () => claudeRecordReplay(await active.read()).state?.topics,
    }
  }
  const first = await terminal()
  await first.follow(followed)
  return {
    first,
    terminal,
    close: async () => {
      await Promise.all(opened.map((active) => active.close()))
    },
  }
}

test("the list of a terminal that another one was ahead of with an unsubscribe brings no topic back and ends no follow of the other", async () => {
  const { first, terminal, close } = await terminals(ISSUE_TOPICS)
  try {
    const second = await terminal()
    await first.follow([...ISSUE_TOPICS, OF_A])
    expect(await first.claim()).toBeUndefined()

    const claimed = second.claim()
    await second.follow([...ISSUE_TOPICS, OF_B])
    expect(await claimed).toBeDefined()
    expect(await first.followed()).toEqual([OF_A, OF_B])
  } finally {
    await close()
  }
})

test("a follow that a terminal made again after an unsubscribe outlives the next list of the other one", async () => {
  const { first, terminal, close } = await terminals(ISSUE_TOPICS)
  try {
    const second = await terminal()
    expect(await first.claim()).toBeUndefined()
    expect(await second.claim()).toBeDefined()
    await first.follow([...ISSUE_TOPICS, OF_A])
    await second.follow([OF_B], ISSUE_TOPICS)
    expect(await first.followed()).toEqual([...ISSUE_TOPICS, OF_A, OF_B])
  } finally {
    await close()
  }
})

test("an unfollow is saved also where a person's unsubscribe was the first save of its process", async () => {
  const { terminal, close } = await terminals([...ISSUE_TOPICS, OF_A])
  try {
    const next = await terminal()
    expect(await next.claim()).toBeUndefined()
    await next.follow([], [...ISSUE_TOPICS, OF_A])
    expect(await next.followed()).toEqual([])
  } finally {
    await close()
  }
})
