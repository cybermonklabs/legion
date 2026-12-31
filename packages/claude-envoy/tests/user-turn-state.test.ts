import { expect, setSystemTime, spyOn, test } from "bun:test"
import { mkdir, mkdtemp, readdir, rm, utimes, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import { DELIVERY_DEDUPE_KEY_LIMIT } from "@legion/envoy-client/delivery"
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

test("the session lets go of a handled attempt and a finished command once the duplicate window has passed since it handled them, across a restart too, and keeps a queued command", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const at = Date.UTC(2026, 11, 30, 12)
  const clock = spyOn(performance, "now").mockReturnValue(0)
  setSystemTime(new Date(at))
  try {
    const state = userTurnState(file, await readUserTurnState(file))
    await state.handle("m1#1")
    await state.queueCommand("m2#1")
    expect(await state.settleCommand("m2#1", async () => true)).toBe(true)
    await state.queueCommand("m3#1")

    setSystemTime(new Date(at + DELIVERY_DUPLICATE_WINDOW_MS - 1))
    const restored = userTurnState(file, await readUserTurnState(file))
    expect(restored.handled("m1#1")).toBe(true)
    expect(restored.command("m2#1")).toBe("answered")

    setSystemTime(new Date(at + DELIVERY_DUPLICATE_WINDOW_MS))
    const expired = userTurnState(file, await readUserTurnState(file))
    expect(expired.handled("m1#1")).toBe(false)
    expect(expired.command("m2#1")).toBeUndefined()
    expect(expired.command("m3#1")).toBe("queued")
    await expired.handle("m4#1")
    const kept = await readUserTurnState(file)
    expect(kept.handled).toEqual(["m4#1"])
    expect(kept.commands).toEqual([["m3#1", "queued"]])
  } finally {
    clock.mockRestore()
    setSystemTime()
  }
})

test("a queued command starts its receipt window on completion, independently of its handled attempt", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const at = Date.UTC(2026, 11, 30, 12)
  setSystemTime(new Date(at))
  try {
    const state = userTurnState(file, await readUserTurnState(file))
    await state.handle("m1#1")
    await state.queueCommand("m1#1")

    setSystemTime(new Date(at + DELIVERY_DUPLICATE_WINDOW_MS + 1))
    const queued = userTurnState(file, await readUserTurnState(file))
    expect(queued.handled("m1#1")).toBe(false)
    expect(queued.command("m1#1")).toBe("queued")
    expect(await queued.settleCommand("m1#1", async () => true)).toBe(true)

    const answered = userTurnState(file, await readUserTurnState(file))
    expect(answered.command("m1#1")).toBe("answered")
    expect(answered.handled("m1#1")).toBe(false)
  } finally {
    setSystemTime()
  }
})

test("an undated legacy entry does not hide an expired dated entry after restore", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const now = Date.UTC(2026, 11, 30, 12)
  setSystemTime(new Date(now))
  try {
    await Bun.write(
      file,
      JSON.stringify({
        handled: ["legacy#1", "expired#1"],
        commands: [
          ["legacy#1", "answered"],
          ["expired#1", "started"],
        ],
        handled_at: { "expired#1": now - DELIVERY_DUPLICATE_WINDOW_MS - 1 },
      }),
    )
    const restored = userTurnState(file, await readUserTurnState(file))
    expect(restored.handled("expired#1")).toBe(false)
    expect(restored.command("expired#1")).toBeUndefined()
    expect(restored.handled("legacy#1")).toBe(true)
    expect(restored.command("legacy#1")).toBe("answered")
  } finally {
    setSystemTime()
  }
})

test("an expired receipt cannot suppress a command reply through settlement alone", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const now = Date.UTC(2026, 11, 30, 12)
  setSystemTime(new Date(now))
  try {
    await Bun.write(
      file,
      JSON.stringify({
        commands: [["m1#1", "answered"]],
        handled_at: { "m1#1": now - DELIVERY_DUPLICATE_WINDOW_MS - 1 },
      }),
    )
    const restored = userTurnState(file, await readUserTurnState(file))
    expect(await restored.settleCommand("m1#1", async () => false)).toBe(false)
    expect(restored.command("m1#1")).toBe("queued")
  } finally {
    setSystemTime()
  }
})

test("a long-queued command has a durable started receipt before it runs", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const now = Date.UTC(2026, 11, 30, 12)
  setSystemTime(new Date(now))
  try {
    await Bun.write(
      file,
      JSON.stringify({
        commands: [["m1#1", "queued"]],
        handled_at: { "m1#1": now - DELIVERY_DUPLICATE_WINDOW_MS - 1 },
      }),
    )
    const state = userTurnState(file, await readUserTurnState(file))
    let written: Promise<unknown> | undefined
    await state.startCommand(
      "m1#1",
      () => undefined,
      () => {
        written = readUserTurnState(file)
      },
      async (start) => start(),
    )
    expect(await written).toMatchObject({ commands: [["m1#1", "started"]] })
  } finally {
    setSystemTime()
  }
})

test("the finished receipt backstop cannot evict a queued command on restore", () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const state = userTurnState(file, {
    handled: [],
    commands: [
      ["waiting", "queued"],
      ...Array.from({ length: DELIVERY_DEDUPE_KEY_LIMIT }, (_, index): [string, "answered"] => [
        `answered-${index}`,
        "answered",
      ]),
    ],
    rows: [],
  })
  expect(state.command("waiting")).toBe("queued")
})

test("a running session ages receipts by elapsed time across wall-clock changes", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const now = Date.UTC(2026, 11, 30, 12)
  let elapsed = 0
  const clock = spyOn(performance, "now").mockImplementation(() => elapsed)
  setSystemTime(new Date(now))
  try {
    const state = userTurnState(file, await readUserTurnState(file))
    await state.handle("m1#1")
    expect(await state.settleCommand("m2#1", async () => true)).toBe(true)

    setSystemTime(new Date(now + 2 * DELIVERY_DUPLICATE_WINDOW_MS))
    elapsed = DELIVERY_DUPLICATE_WINDOW_MS - 1
    expect(state.handled("m1#1")).toBe(true)
    expect(state.command("m2#1")).toBe("answered")

    setSystemTime(new Date(now - DELIVERY_DUPLICATE_WINDOW_MS))
    elapsed += 1
    expect(state.handled("m1#1")).toBe(false)
    expect(state.command("m2#1")).toBeUndefined()
  } finally {
    clock.mockRestore()
    setSystemTime()
  }
})

test("a start that the record path writes is let go 72 hours after it, across a restart", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const at = Date.UTC(2026, 11, 30, 12)
  setSystemTime(new Date(at))
  try {
    await markCommandStarted(file, "m1#1")
    setSystemTime(new Date(at + DELIVERY_DUPLICATE_WINDOW_MS - 1))
    expect(userTurnState(file, await readUserTurnState(file)).command("m1#1")).toBe("started")
    setSystemTime(new Date(at + DELIVERY_DUPLICATE_WINDOW_MS + 1))
    expect(userTurnState(file, await readUserTurnState(file)).command("m1#1")).toBeUndefined()
  } finally {
    setSystemTime()
  }
})

test("a start that the record path writes keeps the age of each command it already held", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const now = Date.UTC(2026, 11, 30, 12)
  setSystemTime(new Date(now))
  try {
    await Bun.write(
      file,
      JSON.stringify({
        handled: ["old#1"],
        commands: [["old#1", "answered"]],
        handled_at: { "old#1": now - DELIVERY_DUPLICATE_WINDOW_MS + 60_000 },
      }),
    )
    await markCommandStarted(file, "m1#1")
    setSystemTime(new Date(now + 60_000))
    const restored = userTurnState(file, await readUserTurnState(file))
    expect(restored.command("old#1")).toBeUndefined()
    expect(restored.command("m1#1")).toBe("started")
  } finally {
    setSystemTime()
  }
})

test("a start that the record path writes at the finished receipt backstop keeps a queued command", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  await mkdir(dirname(file), { recursive: true })
  await Bun.write(
    file,
    JSON.stringify({
      commands: [
        ["waiting#1", "queued"],
        ...Array.from({ length: DELIVERY_DEDUPE_KEY_LIMIT }, (_, index) => [
          `answered-${index}#1`,
          "answered",
        ]),
      ],
    }),
  )
  await markCommandStarted(file, "m1#1")
  const state = userTurnState(file, await readUserTurnState(file))
  expect(state.command("waiting#1")).toBe("queued")
  expect(state.command("m1#1")).toBe("started")
  expect(state.command("answered-0#1")).toBeUndefined()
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
