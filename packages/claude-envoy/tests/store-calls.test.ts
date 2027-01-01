import { expect, spyOn, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { createServer, Socket } from "node:net"
import { join } from "node:path"
import { hostRecord } from "@legion/envoy-client/host/records"
import { clockDelay } from "@legion/envoy-client/native/clock"
import { manualClock } from "@legion/envoy-client/test/manual-clock"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeKeeper } from "../src/claude-keeper"
import { claudeHostRecordsFile } from "../src/claude-session"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import { observeEnding } from "./answering-session"
import { storeCalls, storeContext } from "./channel-session-harness"

const scratch = temporaryDirectories("store-calls")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }

for (const mode of ["wrapped", "outside", "started before tracking"] as const) {
  test(`the record lock sees the store context when called ${mode}`, async () => {
    const dir = scratch()
    const store = storeCalls()
    const held = Promise.withResolvers<void>()
    const open = Promise.withResolvers<void>()
    let holding = false
    const contexts: (number | undefined)[] = []
    const steps = hostFileSteps()
    const raw = createClaudeHostRecords({
      binding,
      configDir: dir,
      steps: {
        ...steps,
        check() {
          if (holding) store.noteLockTry()
          contexts.push(storeContext.getStore()?.id)
          steps.check()
        },
      },
    })
    const holder = withHostFileLock(claudeHostRecordsFile(dir, sessionId), async () => {
      holding = true
      held.resolve()
      await open.promise
      holding = false
    })
    void holder.catch(held.reject)
    await settled("the competing writer to hold the lock", held.promise)
    const batch = [
      hostRecord(binding, "relay-position", { consumer: "keeper-control", sequence: 1 }, 1),
    ]
    const append =
      mode === "wrapped" ? store.of(raw).append(binding, batch) : raw.append(binding, batch)
    const work = mode === "started before tracking" ? store.during("append", () => append) : append
    const id = store.active().find(({ name }) => name === "append")?.id
    try {
      await until(
        "three lock checks while the competing writer still holds the lock",
        () => contexts.length >= 3,
      )
      if (mode === "wrapped") {
        expect(id).toBeDefined()
        expect(store.lockTries(id as number)).toBeGreaterThanOrEqual(3)
      }
      expect(storeContext.getStore()).toBeUndefined()
    } finally {
      open.resolve()
      await holder
      expect((await work).kind).toBe("committed")
    }
    expect(new Set(contexts)).toEqual(new Set([mode === "wrapped" ? id : undefined]))
    expect(storeContext.getStore()).toBeUndefined()
  })
}

test("the keeper socket deadline sees the scope of the real store call", async () => {
  const directory = scratch()
  const socketName = `stop-${crypto.randomUUID().slice(0, 8)}.sock`
  const socketPath = join(
    socketRoot("store context keeper", (root) => socketPathRefusal(join(root, socketName))),
    socketName,
  )
  const recordsFile = claudeHostRecordsFile(directory, sessionId)
  const transcriptFile = join(directory, "transcript.jsonl")
  await writeFile(transcriptFile, "")
  const listened = Promise.withResolvers<void>()
  const requests: string[] = []
  const server = createServer((socket) => {
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      if (!buffered.endsWith("\n")) return
      const { requestId, operation } = JSON.parse(buffered)
      requests.push(operation)
      socket.end(
        `${JSON.stringify({ requestId, kind: "ready", sessionId, generation: "1", owner: "the test", incarnation: "the transcript", recordsFile, transcriptFile })}\n`,
      )
    })
  })
  server.once("error", listened.reject)
  server.listen(socketPath, listened.resolve)
  await settled("the keeper's Unix socket to listen", listened.promise)
  const contexts: (string | undefined)[] = []
  const setTimeout = Socket.prototype.setTimeout
  const timer = spyOn(Socket.prototype, "setTimeout").mockImplementation(function (
    this: Socket,
    ms,
    callback,
  ) {
    if (new Error().stack?.includes("claude-keeper.ts:"))
      contexts.push(storeContext.getStore()?.name)
    return setTimeout.call(this, ms, callback)
  })
  const open = () =>
    createClaudeHostRecords({
      binding,
      configDir: directory,
      keeper: createClaudeKeeper({ sessionId, socketPath }),
    })
  try {
    expect((await open().listCards(new Map())).kind).toBe("found")
    expect(requests.length).toBeGreaterThan(0)
    expect(contexts).toEqual(Array(requests.length).fill(undefined))
    expect(storeContext.getStore()).toBeUndefined()
    contexts.length = 0
    requests.length = 0
    const wrapped = storeCalls().of(open())
    expect((await wrapped.listCards(new Map())).kind).toBe("found")
    expect(requests.length).toBeGreaterThan(0)
    expect(new Set(requests)).toEqual(new Set(["capability"]))
    expect(contexts).toEqual(Array(requests.length).fill("listCards"))
    expect(storeContext.getStore()).toBeUndefined()
  } finally {
    timer.mockRestore()
    const closed = Promise.withResolvers<void>()
    server.close(() => closed.resolve())
    await settled("the keeper's socket to close", closed.promise)
  }
})

test("the guard records a manual timer armed by a thunk even when the caller catches it", async () => {
  const store = storeCalls()
  const clock = manualClock({
    start: 0,
    storeCalls: store.open,
    storeCall: () => storeContext.getStore()?.name,
  })
  await store.during("append", () => clockDelay(clock, 5, { name: "retry" })).catch(() => undefined)
  expect(clock.violations()).toEqual(["append armed retry (5 ms)"])
  await expect(clock.advance(1)).rejects.toThrow("append armed retry (5 ms)")
})

test.each([true, false])(
  "an Ending owns onEnd failure after a real turn with shutdown rejection: %s",
  async (reject) => {
    const shutdownFailure = new Error("shutdown failed")
    const onEndFailure = new Error("onEnd failed")
    const unhandled: unknown[] = []
    const collect = (reason: unknown): void => {
      unhandled.push(reason)
    }
    const shutdown = Promise.withResolvers<void>()
    const finished = Promise.withResolvers<void>()
    process.on("unhandledRejection", collect)
    try {
      const ending = observeEnding(
        "s1",
        manualClock({ start: 10 }),
        () => shutdown.promise,
        () => {
          finished.resolve()
          throw onEndFailure
        },
      )
      expect(ending.isEnded()).toBe(false)
      setTimeout(() => {
        if (reject) shutdown.reject(shutdownFailure)
        else shutdown.resolve()
      }, 0)
      await settled("onEnd to run", finished.promise)
      await new Promise<void>((resolve) => setImmediate(resolve))
      expect(unhandled).toEqual([])
      if (reject) {
        await expect(ending.joined()).rejects.toMatchObject({
          errors: [shutdownFailure, onEndFailure],
        })
      } else {
        await expect(ending.joined()).rejects.toBe(onEndFailure)
      }
      expect(ending.endedAt()).toBe(10)
    } finally {
      process.off("unhandledRejection", collect)
    }
  },
)
