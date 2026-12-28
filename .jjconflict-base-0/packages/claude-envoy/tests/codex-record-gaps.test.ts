import { expect, test } from "bun:test"
import { join } from "node:path"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  recordFaults,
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
    const afterRow = run.registrations.length
    await run.until(
      "the confirmed gap, or six registrations after its row",
      () => run.confirmedGaps.length > 0 || run.registrations.length >= afterRow + 6,
    )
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
  const restarted = run.registrations.length
  await run.until(
    "the first gap confirmed or shown twice",
    () =>
      run.confirmedGaps.length > 0 ||
      run.queuedRuns() > 1 ||
      run.registrations.length >= restarted + 6,
  )
  expect({ notices: run.queuedRuns(), confirmed: run.confirmedGaps }).toEqual({
    notices: 1,
    confirmed: [FIRST],
  })

  run.reportGap(SECOND)
  const second = await run.nextRun()
  second.end()
  journal.append(...inputRows(second.message, second.clientId))
  const afterSecond = run.registrations.length
  await run.until(
    "the second gap confirmed or six registrations after its row",
    () => run.confirmedGaps.length > 1 || run.registrations.length >= afterSecond + 6,
  )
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
  const initial = run.registrations.length
  await run.until(
    "the first confirmation or six registrations",
    () => run.confirmedGaps.length > 0 || run.registrations.length >= initial + 6,
  )
  expect(run.confirmedGaps).toEqual([FIRST])

  await run.kill()
  run.reportGap({ sequence: 101, stream_id: "stream-1" })
  await run.start(journal)
  const repeat = run.registrations.length
  await run.until(
    "the repeated gap confirmed without a new notice",
    () =>
      run.confirmedGaps.length > 1 ||
      run.queuedRuns() > 1 ||
      run.registrations.length >= repeat + 6,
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
  const last = run.registrations.length
  await run.until(
    "the other stream's gap confirmed or six registrations",
    () => run.confirmedGaps.length > 2 || run.registrations.length >= last + 6,
  )
  expect(run.confirmedGaps).toEqual([FIRST, FIRST, different])
  expect(run.queuedRuns()).toBe(2)
})

test("a shown Codex gap stays unconfirmed through an append outage and is confirmed when its record can be written", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const faults = recordFaults(join(run.root, "faults"))
  await run.start(journal, { env: faults.env })
  run.reportGap(FIRST)
  const notice = await run.nextRun()
  faults.refuseAppends()
  const attempts = faults.appendTries()
  const registrations = run.registrations.length
  notice.end()
  journal.append(...inputRows(notice.message, notice.clientId))
  await run.until(
    "four failed append attempts or six registrations",
    () => faults.appendTries() - attempts >= 4 || run.registrations.length >= registrations + 6,
  )
  expect(run.confirmedGaps).toEqual([])
  expect(run.queuedRuns()).toBe(1)
  faults.restore()
  const healed = run.registrations.length
  await run.until(
    "the recorded gap confirmed or six registrations after repair",
    () => run.confirmedGaps.length > 0 || run.registrations.length >= healed + 6,
  )
  expect(run.confirmedGaps).toEqual([FIRST])
  expect(run.queuedRuns()).toBe(1)
})
