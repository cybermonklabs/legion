import { afterEach, expect, test } from "bun:test"
import { span, until } from "@legion/test-fixtures/wait"
import { claudeHostRecordsFile } from "../src/claude-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { claudeProcess, Machine, personMail, SESSION } from "./stopped-session"
import { faultyDisk, SYNC_FAULTS } from "./sync-faults"

isolatePaneEnvironment()

const UNSYNCED_MS = 1_500

let undo: (() => void) | undefined
afterEach(() => {
  undo?.()
  undo = undefined
})

test.each(
  (["the transcript", "the record file"] as const).flatMap((file) =>
    SYNC_FAULTS.map((fault) => ({ file, fault })),
  ),
)(
  "in a terminal a person's message stays open while the sync of $file $fault, and is answered once the sync works",
  async ({ file, fault }) => {
    const machine = await new Machine().create()
    const disk = faultyDisk(machine.stateDirectory)
    undo = await disk.obeyHere()
    const claude = await claudeProcess(machine)
    const raw = personMail()
    machine.dispatch.stores(raw)
    disk.breaks(
      file === "the transcript"
        ? machine.transcript(SESSION)
        : claudeHostRecordsFile(machine.configDir, SESSION),
      fault,
    )
    const reply = claude.give(raw)
    await until(
      "the sync, or an answer without it",
      () => disk.reached() || claude.answerTo(reply) !== undefined,
    )
    await span(UNSYNCED_MS, "an answer that must not come leaves no later fact to wait for")
    expect(claude.answerTo(reply)).toBeUndefined()

    disk.mends()
    expect(await claude.settled(reply)).toBe("handled")
    expect(await machine.shown()).toBe(1)
    expect(await machine.completions()).toHaveLength(1)
  },
)
