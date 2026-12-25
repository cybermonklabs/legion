import { expect, test } from "bun:test"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  type ReceiptTurnState,
  readUserTurnState,
  type UserTurnStateFile,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"

const scratch = temporaryDirectories("inbox-holds-state")

const receiptState = (file: string, restored: UserTurnStateFile): ReceiptTurnState =>
  userTurnState(file, restored, undefined, undefined, undefined, { receiptBridge: true })

test("the held deliveries a receipts connection waits on are saved in the turn state, survive its other writes and a restart, and clear", async () => {
  const file = userTurnStateFile(scratch(), "ses-own")
  const state = receiptState(file, { handled: [], commands: [], rows: [] })
  await state.saveInboxHolds([["evt-agent", "uuid-agent"]], undefined)
  await state.handle("message#1")
  const restored = receiptState(file, await readUserTurnState(file))
  expect(restored.inboxHolds()).toEqual([["evt-agent", "uuid-agent"]])
  expect(restored.handled("message#1")).toBe(true)
  await restored.saveInboxHolds([], undefined)
  expect(receiptState(file, await readUserTurnState(file)).inboxHolds()).toEqual([])
})

test("the lines the bridge holds unanswered are saved with since when, survive a restart, and clear with the holds", async () => {
  const file = userTurnStateFile(scratch(), "ses-own")
  const state = receiptState(file, { handled: [], commands: [], rows: [] })
  const held = { since: 1_800_000_000_000, lines: [["evt-agent", "uuid-agent"]] as const }
  await state.saveInboxHolds(
    [
      ["evt-agent", "uuid-agent"],
      ["evt-send", "uuid-send"],
    ],
    held,
  )
  await state.handle("message#1")
  const restored = receiptState(file, await readUserTurnState(file))
  expect(restored.inboxHeld()).toEqual({
    since: 1_800_000_000_000,
    lines: [["evt-agent", "uuid-agent"]],
  })
  await restored.saveInboxHolds([], held)
  const cleared = await readUserTurnState(file)
  expect(cleared.inbox_held).toBeUndefined()
  expect(receiptState(file, cleared).inboxHeld()).toBeUndefined()
})
