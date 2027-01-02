import { expect, test } from "bun:test"
import { mkdirSync, rmdirSync } from "node:fs"
import { join } from "node:path"
import { span } from "@legion/test-fixtures/wait"
import {
  codexInboxDirectory,
  discardWaiting,
  hookTakes,
  noteHookTake,
  putInbox,
  retryHookTake,
  takeInbox,
  waitingItems,
} from "../src/codex/codex-inbox"
import { processIdentity } from "../src/codex/codex-process-reads"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  toolCallRow,
  toolResultRow,
  turnEnded,
  turnStarted,
} from "./codex-record-fixture"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const FIRST = { stream_id: "stream-1", sequence: 101 }
const SECOND = { stream_id: "stream-1", sequence: 150 }

for (const route of ["queue", "hook"] as const) {
  test(`a Codex gap through the ${route} is confirmed to the listener only after its row is written`, async () => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    if (route === "hook") journal.append(turnStarted)
    run.reportGap(FIRST)
    await run.start(journal)
    const context = route === "hook" ? await run.postToolUse() : undefined
    const queued = route === "queue" ? await run.nextRun() : undefined
    queued?.end()
    const beforeRow = run.registrations.length
    await run.until(
      "three registrations while the gap's row is missing",
      () => run.registrations.length >= beforeRow + 3,
    )
    expect(run.confirmedGaps).toEqual([])
    if (context !== undefined) journal.append(hookContextRow(context))
    else {
      if (queued === undefined) throw new Error("the gap was not queued")
      journal.append(...inputRows(queued.message, queued.clientId))
    }
    await run.until("the confirmed gap", () => run.confirmedGaps.length > 0)
    expect(run.confirmedGaps).toEqual([FIRST])
    expect(run.firstRegistration()?.delivery.confirms_gap).toBe(true)
    expect(run.queuedRuns()).toBe(route === "queue" ? 1 : 0)
  })
}

test("Codex confirms a gap after a kill between its row and record without a second notice, then tells a second loss", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  run.reportGap(FIRST)
  await run.start(journal)
  const first = await run.nextRun()
  expect(first.message).toContain("messages may be missing")
  await run.kill()
  journal.append(...inputRows(first.message, first.clientId))
  await run.start(journal)
  await run.until(
    "the first gap confirmed or shown twice",
    () => run.confirmedGaps.length > 0 || run.queuedRuns() > 1,
  )
  expect({ notices: run.queuedRuns(), confirmed: run.confirmedGaps }).toEqual({
    notices: 1,
    confirmed: [FIRST],
  })

  run.reportGap(SECOND)
  const second = await run.nextRun()
  second.end()
  journal.append(...inputRows(second.message, second.clientId))
  await run.until("the second gap confirmed", () => run.confirmedGaps.length > 1)
  expect(run.confirmedGaps).toEqual([FIRST, SECOND])
  expect(run.queuedRuns()).toBe(2)
})

test("a repeated Codex gap is confirmed again after restart without a notice, and the same sequence in another stream is told", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  run.reportGap(FIRST)
  await run.start(journal)
  const first = await run.nextRun()
  first.end()
  journal.append(...inputRows(first.message, first.clientId))
  await run.until("the first confirmation", () => run.confirmedGaps.length > 0)
  expect(run.confirmedGaps).toEqual([FIRST])

  await run.kill()
  run.reportGap({ sequence: 101, stream_id: "stream-1" })
  await run.start(journal)
  await run.until(
    "the repeated gap confirmed or shown twice",
    () => run.confirmedGaps.length > 1 || run.queuedRuns() > 1,
  )
  expect({ notices: run.queuedRuns(), confirmed: run.confirmedGaps }).toEqual({
    notices: 1,
    confirmed: [FIRST, FIRST],
  })

  const different = { stream_id: "another-stream", sequence: 101 }
  run.reportGap(different)
  const next = await run.nextRun()
  next.end()
  journal.append(...inputRows(next.message, next.clientId))
  await run.until("the other stream's gap confirmed", () => run.confirmedGaps.length > 2)
  expect(run.confirmedGaps).toEqual([FIRST, FIRST, different])
  expect(run.queuedRuns()).toBe(2)
})

test("a shown Codex gap stays unconfirmed through an append outage and is confirmed when its record can be written", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  run.reportGap(FIRST)
  const notice = await run.nextRun()
  const outage = run.recordOutage()
  outage.begin()
  notice.end()
  journal.append(...inputRows(notice.message, notice.clientId))
  await run.until("the record to be refused", run.waitsForRecords)
  await span(1_500, "a confirmation that must not come leaves no later fact to wait for")
  expect(run.confirmedGaps).toEqual([])
  expect(run.queuedRuns()).toBe(1)
  outage.end()
  await run.until("the recorded gap confirmed after repair", () => run.confirmedGaps.length > 0)
  expect(run.confirmedGaps).toEqual([FIRST])
  expect(run.queuedRuns()).toBe(1)
})

test("an unkeyed loss waits for its hook across restarts, and the next loss has its own notice", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const directory = codexInboxDirectory(run.state, THREAD)
  const waiting = async () =>
    (await waitingItems(directory))
      .filter(({ item }) => item.content.includes("messages may be missing"))
      .map(({ item }) => item.eventId)
  const restart = async () => {
    await run.kill()
    const before = run.registrations.length
    await run.start(journal)
    await run.until("two more registrations", () => run.registrations.length >= before + 2)
  }
  const read = async () => {
    journal.append(turnStarted, toolCallRow())
    const text = await run.postToolUse()
    expect(text).toContain("messages may be missing")
    journal.append(hookContextRow(text), toolResultRow("done"), turnEnded)
  }
  run.reportGapWithoutKey()
  await run.start(journal)
  await run.until("one waiting gap", () => run.waiting() === 1)
  const first = await waiting()
  expect(first).toEqual([expect.stringMatching(/^retention-gap:/)])
  await restart()
  expect(await waiting()).toEqual(first)
  await read()
  await restart()
  expect(await waiting()).toEqual([])
  run.reportGapWithoutKey()
  await run.until("a new gap", () => run.waiting() === 1)
  const second = await waiting()
  expect(second).toHaveLength(1)
  expect(second).not.toEqual(first)
  await restart()
  expect(await waiting()).toEqual(second)
  await read()
  await restart()
  expect(await waiting()).toEqual([])
  expect(run.queuedRuns()).toBe(0)
  expect(run.confirmedGaps).toEqual([])
})

test("a stopped hook returns its gap to the same thread until another hook writes it", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const directory = codexInboxDirectory(run.state, THREAD)
  run.reportGapWithoutKey()
  await run.start(journal)
  await run.until("a gap waiting for a hook", () => run.waiting() === 1)
  const hook = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore" })
  try {
    const take = {
      id: crypto.randomUUID(),
      hook: processIdentity(hook.pid),
      codex: processIdentity(process.pid),
      turnId: null,
      toolUseId: null,
    }
    const held = await takeInbox(directory, "hook", undefined, (name) =>
      noteHookTake(directory, name, take),
    )
    expect(held).toHaveLength(1)
    await discardWaiting(directory)
    expect(await takeInbox(directory, "prompt hook")).toEqual([])
    const name = held[0]?.name
    if (name === undefined) throw new Error("the hook took no gap")
    expect(await hookTakes(directory, name)).toHaveLength(1)
    const destination = join(directory, "waiting", name)
    mkdirSync(destination)
    try {
      expect(() => retryHookTake(directory, name)).toThrow()
    } finally {
      rmdirSync(destination)
    }
    expect(await hookTakes(directory, name)).toEqual([take])
  } finally {
    hook.stdin.end()
    await hook.exited
  }
  expect(await takeInbox(directory, "server")).toEqual([])
  await putInbox(directory, { status: true, content: "Next status" })
  journal.append(turnStarted, toolCallRow())
  const context = await run.postToolUse()
  expect(context).toContain("Next status")
  expect(context.match(/messages may be missing/g)).toHaveLength(1)
  journal.append(hookContextRow(context), toolResultRow("done"), turnEnded)
  expect(await takeInbox(directory, "prompt hook")).toEqual([])
  expect(run.queuedRuns()).toBe(0)
})
