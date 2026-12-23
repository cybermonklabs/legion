// Saves of the turn file (`../src/user-turn-state`). The first row makes the first save of the
// turn file fail and the next one succeed, so it replaces the turn file's writer
// (`../src/session-state`) for the module under test. The rows after it record the order of each
// save's fsyncs and rename against the host's write, and fail one fsync, so they replace
// `node:fs/promises` and `node:fs`, whose calls pass through untouched outside those rows. In a
// file of its own for both.

import { expect, mock, test } from "bun:test"
import * as fs from "node:fs"
import * as promises from "node:fs/promises"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname } from "node:path"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { inboxAttemptUUID } from "../src/inbox-uuid"
import * as sessionState from "../src/session-state"
import type { UserTurnState } from "../src/user-turn-state"
import { withHandoffRoutes } from "./dispatch-handoffs"

const native = { ...sessionState }
/** How many saves of a turn file fail before saves succeed again. */
let failing = 0
mock.module("../src/session-state", () => ({
  ...native,
  writeDurableStateFile: async (file: string, contents: string) => {
    if (failing > 0) {
      failing -= 1
      throw new Error("the disk is full")
    }
    await native.writeDurableStateFile(file, contents)
  },
}))

/** What a row records of the saves of one turn file, in order: each fsync of the file or its
 *  directory once it returned, each rename over the file, and the host's write. */
interface SaveLog {
  readonly file: string
  readonly order: string[]
  /** The next fsync of this kind fails with EIO instead of syncing. */
  fail?: "file" | "directory" | undefined
}
let log: SaveLog | undefined
const nativePromises = { ...promises }
const nativeFs = { ...fs }

/** What `path` is of the logged turn file: the directory, a temporary file of a save, or
 *  neither. */
function kindOf(path: string): "file" | "directory" | undefined {
  if (log === undefined) return undefined
  if (path === dirname(log.file)) return "directory"
  return path.startsWith(`${log.file}.`) ? "file" : undefined
}

/** Throws EIO where the row fails the next fsync of `path`'s kind, in place of that fsync. */
function failIfFailing(path: string): void {
  if (log?.fail === undefined || log.fail !== kindOf(path)) return
  log.fail = undefined
  throw Object.assign(new Error(`EIO: i/o error, fsync '${path}'`), { code: "EIO" })
}

function fsyncReturned(path: string): void {
  const kind = kindOf(path)
  if (kind !== undefined) log?.order.push(`fsync ${kind}`)
}

function renamed(from: string): void {
  if (kindOf(from) === "file") log?.order.push("rename")
}

mock.module("node:fs/promises", () => ({
  ...nativePromises,
  open: async (...args: Parameters<typeof nativePromises.open>) => {
    const handle = await nativePromises.open(...args)
    const path = String(args[0])
    if (kindOf(path) !== undefined) {
      const sync = handle.sync.bind(handle)
      handle.sync = async () => {
        failIfFailing(path)
        await sync()
        fsyncReturned(path)
      }
    }
    return handle
  },
  rename: async (...args: Parameters<typeof nativePromises.rename>) => {
    await nativePromises.rename(...args)
    renamed(String(args[0]))
  },
}))

/** The path each descriptor of the logged turn file's saves was opened on. */
const descriptors = new Map<number, string>()
mock.module("node:fs", () => ({
  ...nativeFs,
  openSync: (...args: Parameters<typeof nativeFs.openSync>) => {
    const descriptor = nativeFs.openSync(...args)
    const path = String(args[0])
    if (kindOf(path) !== undefined) descriptors.set(descriptor, path)
    return descriptor
  },
  fsyncSync: (descriptor: number) => {
    const path = descriptors.get(descriptor)
    if (path === undefined) return nativeFs.fsyncSync(descriptor)
    failIfFailing(path)
    nativeFs.fsyncSync(descriptor)
    fsyncReturned(path)
  },
  closeSync: (descriptor: number) => {
    descriptors.delete(descriptor)
    return nativeFs.closeSync(descriptor)
  },
  renameSync: (...args: Parameters<typeof nativeFs.renameSync>) => {
    nativeFs.renameSync(...args)
    renamed(String(args[0]))
  },
}))

// Loaded once the mocks are in place, so the turn state saves through them.
const { readUserTurnState, userTurnState, userTurnStateFile } = await import(
  "../src/user-turn-state"
)
const { createUserTurnRouter } = await import("../src/user-turn-router")
const { modSession } = await import("../src/mod-session")

const directories = temporaryDirectories("claude-envoy-written-save")
const SESSION = "ses_claude"
const DIRECT = `notifications.agent.${SESSION}`
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const KEY = `${MESSAGE}#1`
const OTHER_KEY = "44444444-4444-4444-8444-444444444444#1"
const OWN = inboxAttemptUUID({ messageId: MESSAGE, attempt: 1 })
const BODY = "ship it"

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

/** A terminal session on `file` whose mod answers each write "prompt", and whose Dispatch accepts
 *  each Send with its write receipt pending, so the session keeps the Send's record: `hostWrites`
 *  holds the state of that record in the turn file as the mod was asked to write the Send. */
async function terminalSession(file: string) {
  const state = userTurnState(file, await readUserTurnState(file))
  const hostWrites: (string | undefined)[] = []
  const router = createUserTurnRouter({
    sessionId: () => SESSION,
    taken: async () => undefined,
    state,
    session: modSession({
      link: {
        connected: () => true,
        request: async <N extends ModCallName>(call: N): Promise<ModCallResults[N]> => {
          if (call !== "session.message") throw new Error(`no answer for ${call}`)
          log?.order.push("host write")
          const saved = await readUserTurnState(file)
          hostWrites.push(saved.attempts?.find((attempt) => attempt.key === KEY)?.state)
          return { as: "prompt" } as ModCallResults[N]
        },
      },
      warn: () => undefined,
    }),
    dispatch: async () =>
      withHandoffRoutes({
        acceptMessageDelivery: async (id: string) => ({
          message_id: id,
          body: BODY,
          delivery: "steer",
          write_receipt: "pending",
        }),
      } as unknown as DispatchClient),
    reply: async () => undefined,
    refreshSettings: () => undefined,
    effortPicked: () => undefined,
    warn: () => undefined,
  })
  /** Accepts the person's Send of MESSAGE as the session's own turn, its record saved reserved,
   *  and returns its hand-over to the mod. */
  const accept = async (): Promise<() => Promise<unknown>> => {
    const rendered = renderInbound(
      JSON.stringify({
        event_id: "evt-send",
        source: "dispatch",
        source_event_id: "src-send",
        topic: DIRECT,
        dedupe_key: `agent.${SESSION}.${MESSAGE}:steer`,
        issued_at: 1_760_000_000_000,
        payload_summary: BODY,
        payload: JSON.stringify({
          event: {
            actor: { id: "alice", kind: "user" },
            issue_key: null,
            payload: {
              author: { id: "alice", kind: "user" },
              body: BODY,
              created_at: "2026-09-30T00:00:00Z",
              deliveries: [],
              id: MESSAGE,
              in_reply_to: null,
              issue_key: null,
              target: `session:${SESSION}`,
            },
            type: "message.created",
          },
          delivery: { attempt: 1, mode: "steer" },
        }),
        trace_id: "trace-send",
      }),
      SESSION,
      DIRECT,
    )
    const write = await router.prepare(
      rendered,
      () => undefined,
      () => undefined,
    )
    if (write === undefined) throw new Error("the session did not accept the Send")
    await state.idle()
    expect(state.record(KEY)?.state).toBe("reserved")
    return async () => write.handoff()
  }
  return { state, router, hostWrites, accept }
}

// The handed save is durable before the host is asked: the file holds the handed record, its
// contents and the rename both fsynced, before the mod's write starts. Control: the save with no
// fsync (`P1-no-fsync`).
test("the handed save fsyncs the turn file and its directory before the mod is asked to write the Send", async () => {
  const file = userTurnStateFile(directories(), SESSION)
  const session = await terminalSession(file)
  try {
    const handOver = await session.accept()
    log = { file, order: [] }
    await handOver()
    expect(log.order.slice(0, 4)).toEqual(["fsync file", "rename", "fsync directory", "host write"])
    expect(session.hostWrites).toEqual(["handed"])
  } finally {
    log = undefined
    await session.router.idle()
  }
})

// A failed fsync fails the handed save, so the frame rejects with the record put back to reserved
// and nothing handed over: the listener sends the frame again. Where the file's fsync fails, the
// rename never runs and the file keeps the reserved record. Where the directory's fails, the
// rename has run: the file holds the handed record of a Send never written, as a death between the
// handed save and the write leaves it, until the next save, here another Send's accept, writes the
// reserved record back. Control: a save that swallows the fsync's error (`P1-swallowed-fsync`).
for (const failed of ["file", "directory"] as const) {
  test(`a failed fsync of the turn ${failed} fails the handed save: the record stays reserved and the mod is never asked to write the Send`, async () => {
    const file = userTurnStateFile(directories(), SESSION)
    const session = await terminalSession(file)
    try {
      const handOver = await session.accept()
      log = { file, order: [], fail: failed }
      await expect(handOver()).rejects.toThrow("EIO")
      expect(log.fail).toBeUndefined()
      expect(log.order).not.toContain("host write")
      expect(session.hostWrites).toEqual([])
      expect(session.state.record(KEY)?.state).toBe("reserved")
      const savedState = async (): Promise<string | undefined> =>
        (await readUserTurnState(file)).attempts?.find((attempt) => attempt.key === KEY)?.state
      if (failed === "file") {
        expect(await savedState()).toBe("reserved")
      } else {
        expect(await savedState()).toBe("handed")
        await session.state.handle(OTHER_KEY)
        expect(await savedState()).toBe("reserved")
      }
    } finally {
      log = undefined
      await session.router.idle()
    }
  })
}

/** The turn state's saves besides the hand-over: `before` sets up what the save needs, unlogged,
 *  and `save` makes it, with the host's write where the save allows one. */
const PLAIN_SAVES: readonly {
  readonly name: string
  readonly before?: (state: UserTurnState) => Promise<void>
  readonly save: (state: UserTurnState) => Promise<void>
  readonly hostWrite?: true
}[] = [
  { name: "the save of an accepted Send", save: (state) => state.handle(KEY) },
  { name: "a withdrawal's save", save: (state) => state.withdraw(KEY, "") },
  {
    name: "the save of a withdrawal no Stop answer names",
    before: (state) => state.withdraw(KEY, ""),
    save: async (state) => {
      state.withdrawalUnnamed(KEY)
      await state.idle()
    },
  },
  {
    name: "a command's start",
    before: (state) => state.queueCommand(KEY),
    save: (state) =>
      state.startCommand(
        KEY,
        () => true,
        () => log?.order.push("host write"),
      ),
    hostWrite: true,
  },
]

// Every save renames over the one turn file, so each one fsyncs too: a later save that did not
// could leave an empty or older file after a power cut, the handed record lost with it. Control:
// the save with no fsync (`P1-no-fsync`).
for (const receiptBridge of [false, true]) {
  for (const plain of PLAIN_SAVES) {
    test(`${plain.name} fsyncs the turn file and its directory, ${receiptBridge ? "beside a bridge that takes receipts" : "where records are kept"}`, async () => {
      const file = userTurnStateFile(directories(), SESSION)
      const state = userTurnState(
        file,
        await readUserTurnState(file),
        undefined,
        undefined,
        undefined,
        { receiptBridge },
      )
      await state.handle(KEY)
      await plain.before?.(state)
      log = { file, order: [] }
      try {
        await plain.save(state)
        expect(log.order).toEqual([
          "fsync file",
          "rename",
          "fsync directory",
          ...(plain.hostWrite ? ["host write"] : []),
        ])
      } finally {
        log = undefined
      }
    })
  }
}
