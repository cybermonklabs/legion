// A save of `written` that two callers of one row sync wait for (`../src/user-turn-state`). The row
// below makes the first save of the turn file fail and the next one succeed, so it replaces the
// turn file's writer (`../src/session-state`) for the module under test. In a file of its own for
// that.

import { expect, mock, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { inboxAttemptUUID } from "../src/inbox-uuid"
import * as sessionState from "../src/session-state"

const native = { ...sessionState }
/** How many saves of a turn file fail before saves succeed again. */
let failing = 0
mock.module("../src/session-state", () => ({
  ...native,
  writeAtomicStateFile: async (file: string, contents: string) => {
    if (failing > 0) {
      failing -= 1
      throw new Error("the disk is full")
    }
    await native.writeAtomicStateFile(file, contents)
  },
}))
// Loaded once the mock is in place, so the turn state saves through it.
const { readUserTurnState, userTurnState, userTurnStateFile } = await import(
  "../src/user-turn-state"
)

const directories = temporaryDirectories("claude-envoy-written-save")
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const KEY = `${MESSAGE}#1`
const OWN = inboxAttemptUUID({ messageId: MESSAGE, attempt: 1 })

// A Send whose record rests on its own row, and two callers of one sync of that row, as a frame's
// settle and a supersede are. Once the sync finds the row durable, the first moves the record to
// written and saves it, and that save fails, so the record goes back; the second, which came while
// that save ran, fails with it, rather than saving the record put back and posting the receipt.
// The next settle saves written and posts the receipt once. Control: a second caller that saves on
// its own (`written-save-unshared`).
test("a receipt posts only once written is saved, when two callers share one row sync and the first save fails", async () => {
  const file = userTurnStateFile(directories(), "written")
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [KEY],
      commands: [],
      rows: [],
      attempts: [{ key: KEY, state: "row-by-identity", row: OWN, named: "attempt" }],
    }),
  )
  const synced = Promise.withResolvers<"synced">()
  const state = userTurnState(file, await readUserTurnState(file), undefined, undefined, {
    sync: () => synced.promise,
    held: async () => false,
    holds: async () => false,
    close: async () => undefined,
  })
  const receipts: string[] = []
  const receipt = async (): Promise<void> => {
    receipts.push(KEY)
  }
  const callers = Promise.allSettled([
    state.recordNativeWrite(KEY),
    state.settleNativeWrite(KEY, receipt),
  ])
  failing = 1
  synced.resolve("synced")
  expect((await callers).map(({ status }) => status)).toEqual(["rejected", "rejected"])
  expect(receipts).toEqual([])
  expect(state.record(KEY)?.state).toBe("row-by-identity")
  await state.settleNativeWrite(KEY, receipt)
  expect(receipts).toEqual([KEY])
  const saved = await readUserTurnState(file)
  expect(saved.attempts?.find((attempt) => attempt.key === KEY)?.state).toBe("confirmed")
})
