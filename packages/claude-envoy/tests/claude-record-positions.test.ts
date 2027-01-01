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

const ISSUE = "notifications.dispatch.issue.CORE-2"
const ISSUE_WIDE = `${ISSUE}.>`
const ISSUE_TOPICS = [ISSUE, ISSUE_WIDE]
const OTHER_ISSUE = "notifications.dispatch.issue.CORE.CORE-2"
const OTHER_WIDE = `${OTHER_ISSUE}.>`
const OF_A = "notifications.team.of-a"
const OF_B = "notifications.team.of-b"
const REMOVAL = {
  eventId: "dispatch-7",
  topics: [ISSUE, OTHER_ISSUE, ISSUE_WIDE, OTHER_WIDE],
  state: "taken-out",
} as const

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

test("the time of another process's follow that no position has yet is in no position of this process, and not in the state that a move back to the session reads", async () => {
  const configDir = temporary()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const open = () => {
    const active = createClaudeRecordRuntime({
      binding,
      records: createClaudeHostRecords({ binding, configDir, transcriptPath }),
      now: () => 50,
    })
    return { active, writer: claudeRecordStateWriter(active, { ledger: [] }) }
  }
  const [here, other] = [open(), open()]
  const own = { [OF_A]: 10 }
  const times = async () => ({
    saved: (await here.active.read().then(claudeRecordReplay)).consumer?.follows,
    kept: here.writer.state().consumer?.follows,
  })
  try {
    await here.writer.ledger({ ledger: [], state: { topics: [OF_A] } })
    await other.writer.ledger({ ledger: [], state: { topics: [OF_B] } })
    let guessed: number | undefined
    await here.writer.takeChanges?.(({ since }) => {
      guessed = since.get(OF_B)
      return { topics: [] }
    })
    await here.writer.consumer({ follows: { ...own, [OF_B]: 50 } })
    const before = await times()
    await other.writer.consumer({ follows: { [OF_B]: 20 } })
    await here.writer.takeChanges?.(() => ({ topics: [] }))
    await here.writer.consumer({ follows: { ...own, [OF_B]: 20 } })
    expect({ guessed, before, after: await times() }).toEqual({
      guessed: 50,
      before: { saved: { ...own, [OF_B]: 50 }, kept: own },
      after: { saved: { ...own, [OF_B]: 20 }, kept: { ...own, [OF_B]: 20 } },
    })
  } finally {
    await here.active.close()
    await other.active.close()
  }
})

test("a follow that another process of the session saved survives the next save, and has the time of its own line until a position gives it one", async () => {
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
    expect((await saved()).consumer?.follows).toEqual({ [X]: 10, [Y]: 20 })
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

async function terminals(followed: readonly string[], names: readonly string[] = []) {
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
      follow: (
        topics: readonly string[],
        unfollowed: readonly string[] = [],
        asked: readonly string[] = [],
      ) =>
        writer.ledger({
          ledger: [],
          state: {
            topics: [...topics],
            ...(unfollowed.length === 0 ? {} : { unfollowed: [...unfollowed] }),
            ...(asked.length === 0 ? {} : { asked: [...asked] }),
          },
        }),
      claim: (topics: readonly string[] = ISSUE_TOPICS) =>
        writer.claimRemoval({ eventId: REMOVAL.eventId, topics }),
      followed: async () => claudeRecordReplay(await active.read()).state?.topics,
      claims: async () =>
        (await active.read()).records.filter(({ record }) => record?.kind === "removal").length,
    }
  }
  const first = await terminal()
  await first.follow(followed, [], names)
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
    expect(await first.claim()).toEqual(REMOVAL)

    const claimed = second.claim()
    await second.follow([...ISSUE_TOPICS, OF_B])
    expect(await claimed).toEqual(REMOVAL)
    expect(await first.followed()).toEqual([OF_A, OF_B])
    expect(await first.claims()).toBe(1)
  } finally {
    await close()
  }
})

test.each([
  ["noted stays, though the claiming one lacks the name", [], [ISSUE], [ISSUE_WIDE, OTHER_WIDE]],
  [
    "dropped goes, though the claiming one still has the name",
    [ISSUE],
    [],
    [...ISSUE_TOPICS, OTHER_ISSUE, OTHER_WIDE],
  ],
] as const)("a topic whose own name another terminal %s", async (_, names, namesSince, topics) => {
  const { first, terminal, close } = await terminals(ISSUE_TOPICS, names)
  try {
    const claiming = await terminal()
    await first.follow(ISSUE_TOPICS, [], namesSince)
    expect(await claiming.claim([ISSUE_WIDE])).toEqual({ ...REMOVAL, topics })
    const removed = new Set<string>(topics)
    expect(await first.followed()).toEqual(ISSUE_TOPICS.filter((each) => !removed.has(each)))
  } finally {
    await close()
  }
})

test("a follow that a terminal made again after an unsubscribe outlives the next list of the other one", async () => {
  const { first, terminal, close } = await terminals(ISSUE_TOPICS)
  try {
    const second = await terminal()
    expect(await first.claim()).toEqual(REMOVAL)
    expect(await second.claim()).toEqual(REMOVAL)
    expect(await first.claims()).toBe(1)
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
    expect(await next.claim()).toEqual(REMOVAL)
    await next.follow([], [...ISSUE_TOPICS, OF_A])
    expect(await next.followed()).toEqual([])
  } finally {
    await close()
  }
})
