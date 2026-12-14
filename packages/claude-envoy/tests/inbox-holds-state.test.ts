import { expect, test } from "bun:test"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"

const scratch = temporaryDirectories("inbox-holds-state")

test("the held deliveries a receipts connection waits on are saved in the turn state, survive its other writes and a restart, and clear", async () => {
  const file = userTurnStateFile(scratch(), "ses-own")
  const state = userTurnState(file, { handled: [], commands: [], rows: [] })
  await state.saveInboxHolds([["evt-agent", "uuid-agent"]])
  await state.handle("message#1")
  const restored = userTurnState(file, await readUserTurnState(file))
  expect(restored.inboxHolds()).toEqual([["evt-agent", "uuid-agent"]])
  expect(restored.handled("message#1")).toBe(true)
  await restored.saveInboxHolds([])
  expect(userTurnState(file, await readUserTurnState(file)).inboxHolds()).toEqual([])
})
