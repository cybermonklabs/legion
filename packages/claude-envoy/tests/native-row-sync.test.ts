import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir, open, readFile, rename, stat, writeFile } from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import {
  claudeTranscriptRowSync,
  type NativeRowSync,
  type RowSyncFile,
  type RowSyncFiles,
  type TranscriptClock,
} from "../src/claude-transcript"
import { inboxAttemptUUID } from "../src/inbox-uuid"
import {
  NativeRowUnsyncedError,
  readUserTurnState,
  type UserTurnStateFile,
  userTurnState,
} from "../src/user-turn-state"

const scratch = temporaryDirectories("native-row-sync")

const opened: NativeRowSync[] = []
afterEach(async () => {
  await Promise.all(opened.splice(0).map((sync) => sync.close()))
})

function rowSync(...args: Parameters<typeof claudeTranscriptRowSync>): NativeRowSync {
  const sync = claudeTranscriptRowSync(...args)
  opened.push(sync)
  return sync
}

const MESSAGE = "33333333-3333-4333-8333-333333333333"
const OTHER = "44444444-4444-4444-8444-444444444444"
const THIRD = "55555555-5555-4555-8555-555555555555"
const keyOf = (messageId: string) => `${messageId}#1`
const rowOf = (messageId: string) => inboxAttemptUUID({ messageId, attempt: 1 })

function userRow(messageId: string): string {
  return `${JSON.stringify({ type: "user", uuid: rowOf(messageId), message: { role: "user" } })}\n`
}

function foldRow(messageId: string): string {
  return `${JSON.stringify({
    type: "attachment",
    uuid: "66666666-6666-4666-8666-666666666666",
    attachment: { type: "queued_command", source_uuid: rowOf(messageId) },
  })}\n`
}

function reserved(...messageIds: string[]): UserTurnStateFile {
  return {
    handled: messageIds.map(keyOf),
    commands: [],
    rows: [],
    receipt_states: messageIds.map((messageId): [string, "reserved"] => [
      keyOf(messageId),
      "reserved",
    ]),
    attempts: messageIds.map((messageId) => ({
      key: keyOf(messageId),
      state: "reserved" as const,
    })),
  }
}

async function savedWritten(file: string, key: string): Promise<boolean> {
  const saved = await readUserTurnState(file)
  return (saved.receipt_states ?? []).some(([each, status]) => each === key && status === "written")
}

function recordingFiles(
  events: string[],
  options: {
    syncing?: (path: string) => Promise<void>
    fail?: string | undefined
    failDirectory?: string | undefined
  } = {},
): RowSyncFiles {
  return {
    stat: (path) => stat(path),
    async open(path) {
      const handle = await open(path, "r")
      const directory = (await handle.stat()).isDirectory()
      const name = directory ? `${basename(path)}/` : basename(path)
      events.push(`open ${name}`)
      const file: RowSyncFile = {
        stat: () => handle.stat(),
        async read(buffer, offset, length, position) {
          events.push(`read ${name}@${position}`)
          return await handle.read(buffer, offset, length, position)
        },
        async sync() {
          await options.syncing?.(path)
          events.push(`fsync ${name}`)
          const code = directory ? options.failDirectory : options.fail
          if (code !== undefined) {
            throw Object.assign(new Error(`${code}: the disk failed`), { code })
          }
          await handle.sync()
        },
        async close() {
          events.push(`close ${name}`)
          await handle.close()
        },
      }
      return file
    },
  }
}

async function transcriptOf(...messageIds: string[]): Promise<string> {
  const path = join(scratch(), "projects", "project", "session.jsonl")
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, messageIds.map(userRow).join(""))
  return path
}

test("a written receipt is posted only after the fsync of the handle that read the Send's row, and the write is saved only after it", async () => {
  const transcript = await transcriptOf(MESSAGE)
  const file = join(scratch(), "turns.json")
  const events: string[] = []
  const sync = rowSync(
    async () => transcript,
    recordingFiles(events, {
      syncing: async () => {
        events.push(`saved before fsync: ${await savedWritten(file, keyOf(MESSAGE))}`)
      },
    }),
  )
  const state = userTurnState(file, reserved(MESSAGE), undefined, undefined, sync)
  await state.settleNativeWrite(keyOf(MESSAGE), async () => {
    events.push(`post, saved: ${await savedWritten(file, keyOf(MESSAGE))}`)
  })
  expect(events).toEqual([
    "open session.jsonl",
    "read session.jsonl@0",
    "saved before fsync: false",
    "fsync session.jsonl",
    "open project/",
    "saved before fsync: false",
    "fsync project/",
    "close project/",
    "post, saved: true",
  ])
  expect(state.receiptConfirmed(keyOf(MESSAGE))).toBe(true)
})

test("the sync keeps one handle to the transcript open from its first sync until it is closed, after which a sync rejects", async () => {
  const transcript = await transcriptOf(MESSAGE)
  const events: string[] = []
  const sync = claudeTranscriptRowSync(async () => transcript, recordingFiles(events))
  const state = userTurnState(
    join(scratch(), "turns.json"),
    reserved(MESSAGE, OTHER, THIRD),
    undefined,
    undefined,
    sync,
  )
  await state.settleNativeWrite(keyOf(MESSAGE), async () => undefined)
  await appendFile(transcript, userRow(OTHER))
  await state.settleNativeWrite(keyOf(OTHER), async () => undefined)
  await sync.close()
  await expect(state.settleNativeWrite(keyOf(THIRD), async () => undefined)).rejects.toThrow(
    "the session ended",
  )
  expect(events.filter((event) => event.startsWith("open") || event.startsWith("close"))).toEqual([
    "open session.jsonl",
    "open project/",
    "close project/",
    "close session.jsonl",
  ])
  expect(events.filter((event) => event.startsWith("fsync"))).toEqual([
    "fsync session.jsonl",
    "fsync project/",
    "fsync session.jsonl",
  ])
})

for (const code of ["EIO", "ENOSPC"] as const) {
  test(`an fsync that fails with ${code} holds the receipt, posts nothing, and is never tried again`, async () => {
    const transcript = await transcriptOf(MESSAGE)
    const file = join(scratch(), "turns.json")
    const events: string[] = []
    const sync = rowSync(async () => transcript, recordingFiles(events, { fail: code }))
    const state = userTurnState(file, reserved(MESSAGE), undefined, undefined, sync)
    const posts: string[] = []
    const post = async () => {
      posts.push(keyOf(MESSAGE))
    }
    await expect(state.settleNativeWrite(keyOf(MESSAGE), post)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    await expect(state.settleNativeWrite(keyOf(MESSAGE), post)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    await expect(state.recordNativeWrite(keyOf(MESSAGE))).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    expect(posts).toEqual([])
    expect(events.filter((event) => event.startsWith("fsync"))).toEqual(["fsync session.jsonl"])
    expect(state.nativeWritten(keyOf(MESSAGE))).toBe(false)
    expect(state.writeUnknown(keyOf(MESSAGE))).toBe(true)
    const saved = await readUserTurnState(file)
    expect(saved.sync_failed).toEqual([keyOf(MESSAGE)])
    expect(saved.receipt_states).toEqual([[keyOf(MESSAGE), "reserved"]])
    const restored = userTurnState(file, saved, undefined, new Set([rowOf(MESSAGE)]), sync)
    expect(restored.nativeWritten(keyOf(MESSAGE))).toBe(false)
    expect(restored.writeUnknown(keyOf(MESSAGE))).toBe(true)
  })
}

const messageOf = (n: number) => `0000000${n}-0000-4000-8000-00000000000${n}`

test("after a failed fsync, a Send written later gets its written receipt, and each Send whose row the file held at a failure never does", async () => {
  const first = messageOf(1)
  const unasked = messageOf(2)
  const later = messageOf(3)
  const between = messageOf(4)
  const failing = messageOf(5)
  const last = messageOf(6)
  const transcript = await transcriptOf(first, unasked)
  const file = join(scratch(), "turns.json")
  const events: string[] = []
  const disk: { fail: string | undefined } = { fail: "EIO" }
  const sync = rowSync(async () => transcript, recordingFiles(events, disk))
  const all = [first, unasked, later, between, failing, last]
  const state = userTurnState(file, reserved(...all), undefined, undefined, sync)
  const posts: string[] = []
  const settle = (messageId: string) =>
    state.settleNativeWrite(keyOf(messageId), async () => {
      posts.push(messageId)
    })
  await expect(settle(first)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  disk.fail = undefined
  await appendFile(transcript, userRow(later))
  await expect(settle(unasked)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  await settle(later)
  await appendFile(transcript, `${userRow(between)}${userRow(failing)}`)
  disk.fail = "EIO"
  await expect(settle(failing)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  disk.fail = undefined
  await appendFile(transcript, userRow(last))
  await expect(settle(between)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  await settle(last)
  await expect(settle(first)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  expect(posts).toEqual([later, last])
  expect(events.filter((event) => event.startsWith("fsync"))).toEqual([
    "fsync session.jsonl",
    "fsync session.jsonl",
    "fsync project/",
    "fsync session.jsonl",
    "fsync session.jsonl",
  ])
  expect(all.filter((messageId) => state.writeUnknown(keyOf(messageId)))).toEqual([
    first,
    unasked,
    between,
    failing,
  ])
  expect((await readUserTurnState(file)).sync_failed).toEqual(
    [first, unasked, failing, between].map(keyOf),
  )
})

test("after a failed fsync and a restart, a Send whose row the file held at the failure, never asked before, stays held, and a Send written after it gets its written receipt", async () => {
  const first = messageOf(1)
  const unasked = messageOf(2)
  const later = messageOf(3)
  const transcript = await transcriptOf(first, unasked)
  const file = join(scratch(), "turns.json")
  const failing = rowSync(async () => transcript, recordingFiles([], { fail: "EIO" }))
  const state = userTurnState(file, reserved(first, unasked, later), undefined, undefined, failing)
  await expect(state.settleNativeWrite(keyOf(first), async () => undefined)).rejects.toBeInstanceOf(
    NativeRowUnsyncedError,
  )
  const { size } = await stat(transcript)
  const events: string[] = []
  const restarted = userTurnState(
    file,
    await readUserTurnState(file),
    undefined,
    undefined,
    rowSync(async () => transcript, recordingFiles(events)),
  )
  await appendFile(transcript, userRow(later))
  const posts: string[] = []
  const settle = (messageId: string) =>
    restarted.settleNativeWrite(keyOf(messageId), async () => {
      posts.push(messageId)
    })
  await expect(settle(unasked)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  await expect(settle(first)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  await settle(later)
  expect(posts).toEqual([later])
  expect(events.filter((event) => event.startsWith("fsync"))).toEqual([
    "fsync session.jsonl",
    "fsync project/",
  ])
  expect([first, unasked].map((messageId) => restarted.rowUnsynced(keyOf(messageId)))).toEqual([
    true,
    true,
  ])
  const saved = await readUserTurnState(file)
  expect(saved.row_sync_failures?.map(({ size, directory }) => ({ size, directory }))).toEqual([
    { size, directory: false },
  ])
})

test("after a failed fsync and a restart beside a bridge that takes receipts, a Send whose row the file held at the failure stays held with no fsync, and each restored reservation waits for the bridge's take", async () => {
  const first = messageOf(1)
  const unasked = messageOf(2)
  const later = messageOf(3)
  const transcript = await transcriptOf(first, unasked)
  const file = join(scratch(), "turns.json")
  const failing = rowSync(async () => transcript, recordingFiles([], { fail: "EIO" }))
  const state = userTurnState(file, reserved(first, unasked, later), undefined, undefined, failing)
  await expect(state.settleNativeWrite(keyOf(first), async () => undefined)).rejects.toBeInstanceOf(
    NativeRowUnsyncedError,
  )
  const events: string[] = []
  const restarted = userTurnState(
    file,
    await readUserTurnState(file),
    undefined,
    undefined,
    rowSync(async () => transcript, recordingFiles(events)),
    { receiptBridge: true },
  )
  restarted.leaveRowSyncToBridge()
  await appendFile(transcript, userRow(later))
  const posts: string[] = []
  const settle = (messageId: string) =>
    restarted.settleNativeWrite(keyOf(messageId), async () => {
      posts.push(messageId)
    })
  await expect(settle(unasked)).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  await settle(later)
  expect(posts).toEqual([])
  expect(restarted.rowUnsynced(keyOf(unasked))).toBe(true)
  expect(restarted.nativeWritten(keyOf(later))).toBe(true)
  expect(restarted.takePending(keyOf(later))).toBe(true)
  expect(events.filter((event) => event.startsWith("fsync"))).toEqual([])
  expect(await savedWritten(file, keyOf(later))).toBe(true)
  expect((await readUserTurnState(file)).take_pending).toContain(keyOf(later))
})

test("after a failed directory fsync and a restart, a Send written later to the same transcript stays held, with no fsync", async () => {
  const first = messageOf(1)
  const later = messageOf(2)
  const transcript = await transcriptOf(first)
  const file = join(scratch(), "turns.json")
  const failing = rowSync(async () => transcript, recordingFiles([], { failDirectory: "EIO" }))
  const state = userTurnState(file, reserved(first, later), undefined, undefined, failing)
  await expect(state.settleNativeWrite(keyOf(first), async () => undefined)).rejects.toBeInstanceOf(
    NativeRowUnsyncedError,
  )
  const events: string[] = []
  const restarted = userTurnState(
    file,
    await readUserTurnState(file),
    undefined,
    undefined,
    rowSync(async () => transcript, recordingFiles(events)),
  )
  await appendFile(transcript, userRow(later))
  const posts: string[] = []
  await expect(
    restarted.settleNativeWrite(keyOf(later), async () => {
      posts.push(later)
    }),
  ).rejects.toBeInstanceOf(NativeRowUnsyncedError)
  expect(posts).toEqual([])
  expect(events.filter((event) => event.startsWith("fsync"))).toEqual([])
  expect(restarted.rowUnsynced(keyOf(later))).toBe(true)
  expect(
    (await readUserTurnState(file)).row_sync_failures?.map(({ size, directory }) => ({
      size,
      directory,
    })),
  ).toEqual([{ size: 0, directory: true }])
})

test("the transcript's directory is fsynced the first time its file's inode is seen, and only then", async () => {
  const transcript = await transcriptOf(MESSAGE, OTHER)
  const events: string[] = []
  const sync = rowSync(async () => transcript, recordingFiles(events))
  const state = userTurnState(
    join(scratch(), "turns.json"),
    reserved(MESSAGE, OTHER, THIRD),
    undefined,
    undefined,
    sync,
  )
  const post = async () => undefined
  await state.settleNativeWrite(keyOf(MESSAGE), post)
  await state.settleNativeWrite(keyOf(OTHER), post)
  const replacement = `${transcript}.new`
  await writeFile(replacement, `${userRow(MESSAGE)}${userRow(OTHER)}${userRow(THIRD)}`)
  await rename(replacement, transcript)
  await state.settleNativeWrite(keyOf(THIRD), post)
  expect(events.filter((event) => event.startsWith("fsync"))).toEqual([
    "fsync session.jsonl",
    "fsync project/",
    "fsync session.jsonl",
    "fsync session.jsonl",
    "fsync project/",
  ])
})

function heldClock(events: string[]): TranscriptClock & { wake?: () => void } {
  const clock: TranscriptClock & { wake?: () => void } = {
    now: () => 0,
    sleep: (ms) => {
      events.push(`wait ${ms}`)
      const { promise, resolve } = Promise.withResolvers<void>()
      clock.wake = resolve
      return promise
    },
  }
  return clock
}

test("a Send's row written after the sync began is read on for, from where the last read ended, and fsynced once it comes", async () => {
  const transcript = await transcriptOf(OTHER)
  const events: string[] = []
  const clock = heldClock(events)
  const sync = rowSync(async () => transcript, recordingFiles(events), clock)
  const state = userTurnState(
    join(scratch(), "turns.json"),
    reserved(MESSAGE, OTHER),
    undefined,
    undefined,
    sync,
  )
  await state.settleNativeWrite(keyOf(OTHER), async () => undefined)
  const { size } = await stat(transcript)
  const before = events.length
  const settling = state.settleNativeWrite(keyOf(MESSAGE), async () => {
    events.push("post")
  })
  const wake = await until("the sync's wait for the Send's row", () => clock.wake)
  await appendFile(transcript, userRow(MESSAGE))
  wake()
  await settling
  expect(events.slice(before)).toEqual([
    "wait 20",
    `read session.jsonl@${size}`,
    "fsync session.jsonl",
    "post",
  ])
})

test("a row that spans several of the sync's reads is read once, and the Send's row after it is fsynced", async () => {
  const transcript = await transcriptOf()
  await appendFile(
    transcript,
    `${JSON.stringify({ type: "assistant", text: "x".repeat(700 * 1024) })}\n${userRow(MESSAGE)}`,
  )
  const events: string[] = []
  const state = userTurnState(
    join(scratch(), "turns.json"),
    reserved(MESSAGE),
    undefined,
    undefined,
    rowSync(async () => transcript, recordingFiles(events)),
  )
  await state.settleNativeWrite(keyOf(MESSAGE), async () => {
    events.push("post")
  })
  expect(events.filter((event) => event.startsWith("read") || event === "post")).toEqual([
    "read session.jsonl@0",
    "read session.jsonl@262144",
    "read session.jsonl@524288",
    "post",
  ])
})

test("a Send taken into the running turn, which only a fold attachment names, is fsynced and its receipt posted", async () => {
  const transcript = await transcriptOf(OTHER)
  await appendFile(transcript, foldRow(MESSAGE))
  const events: string[] = []
  let time = 0
  const clock: TranscriptClock = {
    now: () => (time += 5_000),
    sleep: async () => undefined,
  }
  const sync = rowSync(async () => transcript, recordingFiles(events), clock)
  const state = userTurnState(
    join(scratch(), "turns.json"),
    reserved(MESSAGE),
    undefined,
    undefined,
    sync,
  )
  await state.settleNativeWrite(keyOf(MESSAGE), async () => {
    events.push("post")
  })
  expect(events.filter((event) => event.startsWith("fsync") || event === "post")).toEqual([
    "fsync session.jsonl",
    "fsync project/",
    "post",
  ])
})

test("a Send's row that has not come within the sync's wait leaves the receipt unposted, and the next save reads on again", async () => {
  const transcript = await transcriptOf(OTHER)
  const file = join(scratch(), "turns.json")
  const events: string[] = []
  let time = 0
  const clock: TranscriptClock = {
    now: () => (time += 5_000),
    sleep: async () => undefined,
  }
  const sync = rowSync(async () => transcript, recordingFiles(events), clock)
  const state = userTurnState(file, reserved(MESSAGE, OTHER), undefined, undefined, sync)
  const posts: string[] = []
  const post = async () => {
    posts.push(keyOf(MESSAGE))
  }
  await expect(state.settleNativeWrite(keyOf(MESSAGE), post)).rejects.toThrow(
    "the Send's row has not reached Claude Code's transcript",
  )
  await state.handle(keyOf(THIRD))
  expect((await readUserTurnState(file)).receipt_states).toEqual([
    [keyOf(MESSAGE), "reserved"],
    [keyOf(OTHER), "reserved"],
    [keyOf(THIRD), "reserved"],
  ])
  expect(posts).toEqual([])
  expect(events.filter((event) => event.startsWith("fsync"))).toEqual([])
  await appendFile(transcript, userRow(MESSAGE))
  await state.settleNativeWrite(keyOf(MESSAGE), post)
  expect(posts).toEqual([keyOf(MESSAGE)])
  expect(state.receiptConfirmed(keyOf(MESSAGE))).toBe(true)
})

test("a turn state with no row sync saves the write and posts the receipt with no transcript read", async () => {
  const file = join(scratch(), "turns.json")
  const state = userTurnState(file, reserved(MESSAGE))
  const posts: boolean[] = []
  await state.settleNativeWrite(keyOf(MESSAGE), async () => {
    posts.push(await savedWritten(file, keyOf(MESSAGE)))
  })
  expect(posts).toEqual([true])
  expect((await readFile(file, "utf8")).includes("sync_failed")).toBe(false)
})
