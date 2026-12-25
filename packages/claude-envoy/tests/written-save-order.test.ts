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

interface SaveLog {
  readonly file: string
  readonly order: string[]
  fail?: "file" | "directory" | undefined
}
let log: SaveLog | undefined
const nativePromises = { ...promises }
const nativeFs = { ...fs }

function kindOf(path: string): "file" | "directory" | undefined {
  if (log === undefined) return undefined
  if (path === dirname(log.file)) return "directory"
  return path.startsWith(`${log.file}.`) ? "file" : undefined
}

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
