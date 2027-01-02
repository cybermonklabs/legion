import { expect, spyOn, test } from "bun:test"
import { mkdir, mkdtemp, readdir, rm, utimes, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { STATE_FILE_MAX_AGE_MS } from "../src/session-state"
import {
  pruneStaleSessionTurns,
  readUserTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"

const commandState = temporaryDirectories("claude-envoy-command-state")

// If this test fails because it is brittle, delete it.
test("the record is kept per session id, and a session id that is not a path segment is encoded", () => {
  expect(userTurnStateFile("/data", "ses_a")).toBe("/data/turns/ses_a.json")
  expect(userTurnStateFile("/data", "..")).toBe("/data/turns/...json")
})

test("a damaged record is read as an empty one, and an old one without commands keeps its rows", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const rows = [{ row: "row-1", message_id: "m1" }]
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, '{"handled":')
  expect(await readUserTurnState(file)).toEqual({ handled: [], commands: [], rows: [] })
  await writeFile(file, JSON.stringify({ handled: ["m1#1"], rows }))
  expect(await readUserTurnState(file)).toEqual({ handled: ["m1#1"], commands: [], rows })
})

test("a row that cannot be read hides no other row of the record, and the log names the file once", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  await mkdir(dirname(file), { recursive: true })
  const post = { attempt: "m5#1", message_id: "m5", body: "ship it", mode: "steer" } as const
  await writeFile(
    file,
    JSON.stringify({
      handled: ["m1#1", "m2", 7],
      commands: [
        ["m3#1", "answered"],
        ["m4", "queued"],
        ["m4#1", "lost"],
      ],
      rows: [{ row: "row-1", message_id: "m1" }, { row: "row-2" }],
      host_records: ["m3#1", "m6"],
      waiting: [post, { ...post, attempt: "m5" }],
    }),
  )
  const said = spyOn(process.stderr, "write").mockReturnValue(true)
  try {
    expect(await readUserTurnState(file)).toEqual({
      handled: ["m1#1"],
      commands: [["m3#1", "answered"]],
      rows: [{ row: "row-1", message_id: "m1" }],
      host_records: ["m3#1"],
      waiting: [post],
    })
    await readUserTurnState(file)
    const named = said.mock.calls.filter(([line]) => String(line).includes(file))
    expect(named).toHaveLength(1)
  } finally {
    said.mockRestore()
  }
})

test("a record nothing has touched for a month is swept, and a current one is kept", async () => {
  const directory = await mkdtemp(join(tmpdir(), "claude-envoy-turn-state-"))
  try {
    const old = userTurnStateFile(directory, "ses_old")
    const live = userTurnStateFile(directory, "ses_live")
    await mkdir(dirname(old), { recursive: true })
    for (const file of [old, live]) await writeFile(file, JSON.stringify({ handled: ["m1#1"] }))
    const longAgo = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(old, longAgo, longAgo)

    await pruneStaleSessionTurns(directory)

    expect(await readdir(join(directory, "turns"))).toEqual(["ses_live.json"])
  } finally {
    await rm(directory, { recursive: true, force: true })
  }
})
