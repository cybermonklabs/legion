import { expect, test } from "bun:test"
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
