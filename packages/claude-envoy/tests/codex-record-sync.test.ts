import { expect, test } from "bun:test"
import { chmodSync } from "node:fs"
import { span } from "@legion/test-fixtures/wait"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { codexConversations, inputRows } from "./codex-record-fixture"
import { faultyDisk, SYNC_FAULTS } from "./sync-faults"

const open = codexConversations()

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const UNSYNCED_MS = 1_500

test.each(
  (["the rollout", "the record file"] as const).flatMap((file) =>
    SYNC_FAULTS.map((fault) => ({ file, fault })),
  ),
)(
  "a shown card stays open while the sync of $file $fault, and is answered once the sync works",
  async ({ file, fault }) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    const disk = faultyDisk(run.root)
    await run.start(journal, { preload: disk.preload() })
    const sent = run.send(run.mail("evt-sync", "the build is green"))
    const isDone = (): boolean => sent.answers().includes("done")
    const queued = await run.nextRun()
    queued.end()
    disk.breaks(
      file === "the rollout" ? journal.path : codexHostRecordsFile(run.state, THREAD),
      fault,
    )
    journal.append(...inputRows(queued.message, queued.clientId))
    await run.until("the sync, or an answer without it", () => disk.reached() || isDone())
    await span(UNSYNCED_MS, "an answer that must not come leaves no later fact to wait for")
    expect(sent.answers()).toEqual(["received"])

    disk.mends()
    await run.until("the card's answer once the sync works", isDone)
    expect(run.queuedRuns()).toBe(1)
    expect(run.completions()).toHaveLength(1)
  },
)

test("a shown card whose rollout cannot be opened is answered once it can, and one sent meanwhile then reaches Codex, each once", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const disk = faultyDisk(run.root)
  await run.start(journal, { preload: disk.preload() })
  const cards = {
    shown: run.mail("evt-shown", "the build is green"),
    meanwhile: run.mail("evt-meanwhile", "the tests are green"),
  }
  const waitsFor = (reason: string): boolean =>
    run.logs(`durable delivery waits for this session's records — ${reason}`)
  const isAbsent = (): boolean => waitsFor("the found row left the transcript")
  const shown = run.send(cards.shown)
  const first = await run.nextRun()
  first.end()
  disk.breaks(journal.path, "fails")
  journal.append(...inputRows(first.message, first.clientId))
  await run.until("the shown card's confirmation", disk.reached)
  chmodSync(journal.path, 0)
  await run.until("the confirmation to be refused", () => waitsFor("EACCES") || isAbsent())
  expect(isAbsent()).toBe(false)
  disk.mends()

  const meanwhile = run.send(cards.meanwhile)
  await run.until("the second card to arrive", () => meanwhile.answers().includes("received"))
  expect(shown.answers()).not.toContain("done")
  expect(run.queuedRuns()).toBe(1)

  chmodSync(journal.path, 0o600)
  await run.until("the shown card's answer", () => shown.answers().includes("done"))
  const second = await run.nextRun()
  second.end()
  journal.append(...inputRows(second.message, second.clientId))
  await run.until("the second card's answer", () => meanwhile.answers().includes("done"))
  expect(await run.fates(cards)).toEqual({ shown: "done", meanwhile: "done" })
  expect(run.queuedRuns()).toBe(2)
  expect(run.completions()).toHaveLength(2)
})
