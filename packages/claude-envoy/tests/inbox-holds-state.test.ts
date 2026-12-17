import { expect, test } from "bun:test"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"

const scratch = temporaryDirectories("inbox-holds-state")

test("the held deliveries a receipts connection waits on are saved in the turn state, survive its other writes and a restart, and clear", async () => {
  const file = userTurnStateFile(scratch(), "ses-own")
  const state = userTurnState(file, { handled: [], commands: [], rows: [] })
  await state.saveInboxHolds([["evt-agent", "uuid-agent"]], undefined)
  await state.handle("message#1")
  const restored = userTurnState(file, await readUserTurnState(file))
  expect(restored.inboxHolds()).toEqual([["evt-agent", "uuid-agent"]])
  expect(restored.handled("message#1")).toBe(true)
  await restored.saveInboxHolds([], undefined)
  expect(userTurnState(file, await readUserTurnState(file)).inboxHolds()).toEqual([])
})

// The lines the bridge holds unanswered, and since when one has been, go to the file with the
// holds, so a restarted plugin's late accept of a frame that waited that whole span still says so.
// They clear with the holds, and a file with no holds keeps no such time.
test("the lines the bridge holds unanswered are saved with since when, survive a restart, and clear with the holds", async () => {
  const file = userTurnStateFile(scratch(), "ses-own")
  const state = userTurnState(file, { handled: [], commands: [], rows: [] })
  const held = { since: 1_800_000_000_000, lines: [["evt-agent", "uuid-agent"]] as const }
  await state.saveInboxHolds(
    [
      ["evt-agent", "uuid-agent"],
      ["evt-send", "uuid-send"],
    ],
    held,
  )
  await state.handle("message#1")
  const restored = userTurnState(file, await readUserTurnState(file))
  expect(restored.inboxHeld()).toEqual({
    since: 1_800_000_000_000,
    lines: [["evt-agent", "uuid-agent"]],
  })
  await restored.saveInboxHolds([], held)
  const cleared = await readUserTurnState(file)
  expect(cleared.inbox_held).toBeUndefined()
  expect(userTurnState(file, cleared).inboxHeld()).toBeUndefined()
})
