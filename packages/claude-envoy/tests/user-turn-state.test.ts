import { expect, spyOn, test } from "bun:test"
import { mkdir, mkdtemp, readdir, rm, utimes, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { promiseFileStore } from "@legion/pi-shared/write-receipts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { STATE_FILE_MAX_AGE_MS } from "../src/session-state"
import {
  markCommandStarted,
  pruneStaleSessionTurns,
  readUserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import { blockedPaths } from "./blocked-paths"

const commandState = temporaryDirectories("claude-envoy-command-state")

// If this test fails because it is brittle, delete it.
test("the record is kept per session id, and a session id that is not a path segment is encoded", () => {
  expect(userTurnStateFile("/data", "ses_a")).toBe("/data/turns/ses_a.json")
  expect(userTurnStateFile("/data", "..")).toBe("/data/turns/...json")
})

test("a handled attempt is on disk before the write resolves, and a new reader finds it", async () => {
  const directory = await mkdtemp(join(tmpdir(), "claude-envoy-turn-state-"))
  try {
    const file = userTurnStateFile(directory, "ses_a")
    const state = userTurnState(file, await readUserTurnState(file))
    expect(state.handled("m1#1")).toBe(false)

    await state.handle("m1#1")
    await state.delivered("row-7", "m1")

    const reread = userTurnState(file, await readUserTurnState(file))
    expect(reread.handled("m1#1")).toBe(true)
    expect(reread.handled("m1#2")).toBe(false)
    expect(reread.messageOf("row-7")).toBe("m1")
  } finally {
    await rm(directory, { recursive: true, force: true })
  }
})

test("a command's start is saved over a damaged record, and is refused while the record cannot be read", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, '{"handled":')
  expect(await readUserTurnState(file)).toEqual({ handled: [], commands: [], rows: [] })
  await markCommandStarted(file, "m1#1")

  const disk = blockedPaths()
  disk.block(file)
  await expect(markCommandStarted(file, "m2#1")).rejects.toThrow()
  disk.release()
  expect((await readUserTurnState(file)).commands).toEqual([["m1#1", "started"]])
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

test("both callers see the failure to persist the same delivered row", async () => {
  const directory = commandState()
  const blocker = join(directory, "turns")
  const file = userTurnStateFile(directory, "ses_a")
  await writeFile(blocker, "")
  const state = userTurnState(file, { handled: [], commands: [], rows: [] })
  const results = await Promise.allSettled([
    state.delivered("row-7", "m1"),
    state.delivered("row-7", "m1"),
  ])
  expect(results.map(({ status }) => status)).toEqual(["rejected", "rejected"])
  await rm(blocker)
  await state.handle("m2#1")
  expect((await readUserTurnState(file)).rows).toEqual([{ row: "row-7", message_id: "m1" }])
})

test.each([
  ["tagged", [true], true],
  ["matched by its text", [false], false],
  ["tagged, then matched by its text", [true, false], true],
  ["matched by its text, then tagged", [false, true], true],
])("a row that was %s is known as tagged by a new reader: %p", async (_how, marks, isTagged) => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const state = userTurnState(file, await readUserTurnState(file))
  for (const tagged of marks) await state.delivered("row-7", "m1", tagged)

  const reread = userTurnState(file, await readUserTurnState(file))
  expect(reread.rowsOf("m1")).toEqual(["row-7"])
  expect(reread.taggedRowsOf("m1")).toEqual(isTagged ? ["row-7"] : [])
  expect(reread.taggedRowsOf("m2")).toEqual([])
})

test("a row that an older plugin saved is known, and not as tagged", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const rows = [{ row: "row-7", message_id: "m1" }]
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify({ handled: [], commands: [], rows }))
  const state = userTurnState(file, await readUserTurnState(file))
  expect(state.messageOf("row-7")).toBe("m1")
  expect(state.taggedRowsOf("m1")).toEqual([])
})

test("a returned slash command retries a queued refusal but not an answered one after restore", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const key = "m1#1"
  const rows = [{ row: "row-1", message_id: "m1" }]
  await Bun.write(file, JSON.stringify({ handled: [key], rows }))
  const restored = await readUserTurnState(file)
  expect(restored).toEqual({ handled: [key], commands: [], rows })
  const state = userTurnState(file, restored)
  expect(state.command(key)).toBeUndefined()
  await state.queueCommand(key)
  expect(
    await state.settleCommand(key, async () => {
      expect((await readUserTurnState(file)).commands).toEqual([[key, "queued"]])
      return false
    }),
  ).toBe(false)

  const queued = userTurnState(file, await readUserTurnState(file))
  expect(queued.command(key)).toBe("queued")
  expect(await queued.settleCommand(key, async () => true)).toBe(true)
  expect((await readUserTurnState(file)).commands).toEqual([[key, "answered"]])

  const answered = userTurnState(file, await readUserTurnState(file))
  expect(answered.command(key)).toBe("answered")
  expect(answered.command("m1#2")).toBeUndefined()
  expect(
    await answered.settleCommand(key, async () => {
      throw new Error("a restore tried to post an answered refusal again")
    }),
  ).toBe(true)
})

test("a relay that closes before a slash command can start refuses it without handoff", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const key = "m1#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.queueCommand(key)
  const starting = state.startCommand(
    key,
    () => {
      throw new Error("the relay closed")
    },
    () => {
      throw new Error("the command reached the closed relay")
    },
    async (start) => start(),
  )
  const closing = state.settleCommand(key, async () => {
    expect((await readUserTurnState(file)).commands).toEqual([[key, "queued"]])
    return true
  })
  await expect(starting).rejects.toThrow("the relay closed")
  expect(await closing).toBe(true)
  expect((await readUserTurnState(file)).commands).toEqual([[key, "answered"]])
})

test("a record nothing has touched for a month is swept, and a current one is kept", async () => {
  const directory = await mkdtemp(join(tmpdir(), "claude-envoy-turn-state-"))
  try {
    const old = userTurnStateFile(directory, "ses_old")
    const live = userTurnStateFile(directory, "ses_live")
    await userTurnState(old, { handled: [], commands: [], rows: [] }).handle("m1#1")
    await userTurnState(live, { handled: [], commands: [], rows: [] }).handle("m2#1")
    const longAgo = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(old, longAgo, longAgo)

    await pruneStaleSessionTurns(directory)

    expect(await readdir(join(directory, "turns"))).toEqual(["ses_live.json"])
  } finally {
    await rm(directory, { recursive: true, force: true })
  }
})

test("a session that owes a write receipt keeps its kept promise through the sweep until the session itself is a month old", async () => {
  const directory = commandState()
  const live = userTurnStateFile(directory, "ses_live")
  await userTurnState(live, { handled: [], commands: [], rows: [] }).handle("m1#1")
  const store = promiseFileStore(join(directory, "turns"), () => undefined)
  const promise = { sessionId: "ses_live", commentId: "m1", attempt: 1 }
  await store.keep(promise)
  const promised = join(directory, "turns", "ses_live.promised")
  const longAgo = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
  await utimes(promised, longAgo, longAgo)

  await pruneStaleSessionTurns(directory)
  expect(await store.load("ses_live")).toEqual([promise])

  await utimes(live, longAgo, longAgo)
  for (const name of await readdir(promised)) await utimes(join(promised, name), longAgo, longAgo)
  await pruneStaleSessionTurns(directory)
  expect(await readdir(join(directory, "turns"))).toEqual([])
})
