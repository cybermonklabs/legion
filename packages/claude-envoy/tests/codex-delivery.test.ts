import { afterEach, describe, expect, mock, spyOn, test } from "bun:test"
import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readdirSync,
  rmSync,
  writeFileSync,
  writeSync,
} from "node:fs"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled as settledBeforeDeadline, until } from "@legion/test-fixtures/wait"
import { type CodexDelivery, createCodexDelivery } from "../src/codex/codex-delivery"
import { followRollout } from "../src/codex/codex-history"
import * as codexInbox from "../src/codex/codex-inbox"
import {
  codexInboxDirectory,
  discardWaiting,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  inboxDeliveries,
  putInbox,
  QUEUE_RUN_MAX_MS,
  recordLegacyQueued,
  takeInbox,
  takenBy,
} from "../src/codex/codex-inbox"
import { settled } from "./channel-session-harness"

const { putInbox: realPutInbox, takeInbox: realTakeInbox, takenBy: realTakenBy } = codexInbox

const root = temporaryDirectory("codex-delivery")
let count = 0
const SESSION = "session/1"
function pluginState(): string {
  return join(root, String(count++))
}
function inbox(state: string = pluginState()): string {
  const directory = codexInboxDirectory(state, SESSION)
  mkdirSync(directory, { recursive: true })
  return directory
}

function waitingLines(directory: string): number {
  try {
    return readdirSync(join(directory, "waiting")).length
  } catch {
    return 0
  }
}

async function untilWaiting(directory: string): Promise<void> {
  await until(`a line waiting in ${directory}`, () => waitingLines(directory) > 0)
}

describe("the Codex inbox", () => {
  test("a message is taken once, by whichever taker renames it first, oldest first", async () => {
    const directory = inbox()
    const first = await putInbox(directory, { content: "one" })
    const second = await putInbox(directory, { content: "two", eventId: "ev-2" })
    expect(await takenBy(directory, first)).toBeUndefined()
    const hook = await takeInbox(directory, "hook")
    expect(hook.map(({ item }) => item)).toEqual([
      { content: "one" },
      { content: "two", eventId: "ev-2" },
    ])
    expect(await takeInbox(directory, "server")).toEqual([])
    expect(await takenBy(directory, first)).toBe("hook")
    expect(await takenBy(directory, second)).toBe("hook")
  })

  test("a hook takes only what fits under Codex's cap, and leaves the rest waiting in order", async () => {
    const directory = inbox()
    await putInbox(directory, { content: "short one" })
    const long = await putInbox(directory, { content: "x".repeat(HOOK_CONTEXT_MAX_BYTES) })
    const after = await putInbox(directory, { content: "short two" })
    const hook = await takeInbox(directory, "hook", HOOK_CONTEXT_MAX_BYTES)
    expect(hook.map(({ item }) => item.content)).toEqual(["short one"])
    expect(Buffer.byteLength(inboxContext(hook.map(({ item }) => item)))).toBeLessThanOrEqual(
      HOOK_CONTEXT_MAX_BYTES,
    )
    expect(await takenBy(directory, long)).toBeUndefined()
    expect(await takenBy(directory, after)).toBeUndefined()
    const server = await takeInbox(directory, "server")
    expect(server.map(({ item }) => item.content)).toEqual([
      "x".repeat(HOOK_CONTEXT_MAX_BYTES),
      "short two",
    ])
  })

  test("a server that binds drops the lines an earlier one left, except those it waits on", async () => {
    const directory = inbox()
    const left = await putInbox(directory, { content: "left behind" })
    const mine = await putInbox(directory, { content: "this process's" })
    expect(await discardWaiting(directory, (name) => name === mine)).toBe(1)
    expect((await takeInbox(directory, "hook")).map(({ name }) => name)).toEqual([mine])
    expect(await takenBy(directory, left)).toBeUndefined()
    expect(await discardWaiting(join(root, "missing"))).toBe(0)
  })

  // If this test fails because it is brittle, delete it.
  test("the session id is one path segment, whatever it holds", () => {
    expect(codexInboxDirectory("/state", "a/../b")).toBe("/state/codex-inbox/a%2F..%2Fb")
  })

  test("an empty or missing inbox yields nothing", async () => {
    expect(await takeInbox(join(root, "missing"), "hook")).toEqual([])
  })

  // If this test fails because it is brittle, delete it.
  test("the hook's context quotes every message whole, in order", () => {
    expect(inboxContext([{ content: "one" }, { content: "two\nlines" }])).toBe(
      "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):\n\none\n\ntwo\nlines",
    )
  })

  test("the hook's take keeps the messages of the context it hands Codex, and the server's take keeps none", async () => {
    const state = pluginState()
    const directory = inbox(state)
    await putInbox(directory, { content: "one", dispatchMessageId: "m1" })
    await putInbox(directory, { content: "envoy:\n  message: two", eventId: "ev-2" })
    const taken = (await takeInbox(directory, "hook")).map(({ item }) => item)
    const context = inboxContext(taken)
    const deliveries = inboxDeliveries(state, SESSION)
    expect(deliveries.context(context, 0)).toEqual([
      { content: "one", dispatchMessageId: "m1" },
      { content: "envoy:\n  message: two", eventId: "ev-2" },
    ])
    expect(deliveries.context(`${context} `, 0)).toBeUndefined()
    await putInbox(directory, { content: "three" })
    const swept = (await takeInbox(directory, "server")).map(({ item }) => item)
    expect(deliveries.context(inboxContext(swept), 0)).toBeUndefined()
    expect(inboxDeliveries(pluginState(), SESSION).context(context, 0)).toBeUndefined()
  })

  // If this test fails because it is brittle, delete it.
  test("the hook's context names the attempt that brought a person's message, and reads back as its items", async () => {
    const state = pluginState()
    const directory = inbox(state)
    const items = [1, 2].map((dispatchAttempt) => ({
      content: "ship it",
      dispatchMessageId: "m1",
      dispatchAttempt,
    }))
    for (const item of items) await putInbox(directory, item)
    const taken = (await takeInbox(directory, "hook")).map(({ item }) => item)
    const context = inboxContext(taken)

    expect(context.split("\n").filter((line) => line.startsWith("A person wrote"))).toEqual([
      "A person wrote to you from Dispatch (message m1, attempt 1):",
      "A person wrote to you from Dispatch (message m1, attempt 2):",
    ])
    expect(inboxDeliveries(state, SESSION).context(context, 0)).toEqual(items)
  })

  test("what codex queue was handed names only the message of that text whose version-7 client id falls inside its run", () => {
    const state = pluginState()
    const directory = inbox(state)
    const at = 1_794_614_400_000
    const made = (ms: number): string => {
      const time = ms.toString(16).padStart(12, "0")
      return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    }
    const dispatch = (messageId: string) => ({
      content: "yes",
      dispatchMessageId: messageId,
      take: { sessionId: SESSION, messageId },
    })
    recordLegacyQueued(directory, "yes", dispatch("first"), at)
    recordLegacyQueued(directory, "yes", dispatch("second"), at + 60_000)
    const deliveries = inboxDeliveries(state, SESSION)
    expect(deliveries.queued("yes", made(at), 0)).toMatchObject({
      dispatchMessageId: "first",
      take: dispatch("first").take,
    })
    expect(deliveries.queued("yes", made(at + QUEUE_RUN_MAX_MS), 100)).toMatchObject({
      dispatchMessageId: "first",
    })
    expect(deliveries.queued("yes", made(at + 60_040), 200)).toMatchObject({
      dispatchMessageId: "second",
    })
    for (const clientId of [
      made(at - 1),
      made(at + QUEUE_RUN_MAX_MS + 1),
      "8b73ada1-99dd-4315-9f41-a8da79cae2a5",
      undefined,
    ]) {
      expect(deliveries.queued("yes", clientId, 300)).toBeUndefined()
    }
    expect(deliveries.queued("no", made(at), 0)).toBeUndefined()
    recordLegacyQueued(directory, "cut start", { content: "the whole text", eventId: "ev" }, at)
    expect(deliveries.queued("cut start", made(at + 1), 400)).toEqual({ cut: true, eventId: "ev" })
  })

  test("two messages of the same text queued within one run's window each name their own message", () => {
    const state = pluginState()
    const directory = inbox(state)
    const at = 1_794_614_400_000
    const made = (ms: number): string => {
      const time = ms.toString(16).padStart(12, "0")
      return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    }
    recordLegacyQueued(
      directory,
      "yes",
      { content: "yes", dispatchMessageId: "first", eventId: "event-first" },
      at,
    )
    recordLegacyQueued(
      directory,
      "yes",
      { content: "yes", dispatchMessageId: "second", eventId: "event-second" },
      at + 2_000,
    )
    const deliveries = inboxDeliveries(state, SESSION)
    expect(deliveries.queued("yes", made(at + 10), 0)).toEqual({
      dispatchMessageId: "first",
      eventId: "event-first",
    })
    expect(deliveries.queued("yes", made(at + 2_010), 100)).toEqual({
      dispatchMessageId: "second",
      eventId: "event-second",
    })
  })
})

describe("createCodexDelivery", () => {
  function harness(
    directory: string,
    failQueue = false,
    pollMs = 10,
    synchronize?: () => Promise<() => boolean>,
  ) {
    const queued: string[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs,
      ...(synchronize === undefined ? {} : { synchronize }),
      queue: async ({ content }) => {
        if (failQueue) throw new Error("codex queue exited 1")
        queued.push(content)
      },
      warn: () => undefined,
    })
    return { delivery, queued }
  }

  afterEach(() => mock.restore())

  function duringPut(landed: boolean, between: () => unknown): Promise<void> {
    const ran = Promise.withResolvers<void>()
    spyOn(codexInbox, "putInbox").mockImplementation(async (...args) => {
      if (!landed) await between()
      const name = await realPutInbox(...args)
      if (landed) await between()
      ran.resolve()
      return name
    })
    return ran.promise
  }

  function twoFrames(delivery: CodexDelivery, outcomes: string[]): Promise<void> {
    const record = (name: string, write: Promise<void>) =>
      write.then(
        () => void outcomes.push(`${name} resolved`),
        (error: unknown) => void outcomes.push(`${name} refused: ${String(error)}`),
      )
    return record("first", delivery.deliver({ content: "first" })).then(() =>
      record("next", delivery.deliver({ content: "next" })),
    )
  }

  test("an idle session takes a line through codex queue at once", async () => {
    const { delivery, queued } = harness(inbox())
    await delivery.deliver({ content: "hello" })
    expect(queued).toEqual(["hello"])
    delivery.stop()
  })

  test("managed native delivery preserves its relay key and obeys the ended-session guard", async () => {
    const directory = inbox()
    const queued: Array<string | undefined> = []
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      queue: async (_item, key) => {
        queued.push(key)
      },
      warn: () => undefined,
    })
    try {
      await delivery.deliver({ content: "forwarded update" }, "fixture-update-delivery")
      expect(queued).toEqual(["fixture-update-delivery"])
      delivery.sessionEnded()
      await expect(
        delivery.deliver({ content: "next message" }, "fixture-next-delivery"),
      ).rejects.toThrow("the Codex session ended")
      expect(queued).toEqual(["fixture-update-delivery"])
    } finally {
      await delivery.stop()
    }
  })

  test("a Dispatch card rendered as text waits on its owned handoff", async () => {
    const directory = inbox()
    const owned = {
      content: "original accepted message",
      dispatchMessageId: "owned",
      eventId: "evt-first",
      take: { sessionId: "session/1", messageId: "owned" },
    }
    const watching = Promise.withResolvers<void>()
    const consumed = Promise.withResolvers<void>()
    const queued: { content: string; key: string | undefined }[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      resumeManagedHandoff: async (inbox, messageId, eventId) =>
        messageId === owned.dispatchMessageId && eventId === owned.eventId
          ? { inbox, entry: "original.json", item: owned, stage: false }
          : undefined,
      async managedHandoffTaken(handoff) {
        expect(handoff.entry).toBe("original.json")
        watching.resolve()
        await consumed.promise
        return true
      },
      async queue(item, key) {
        queued.push({ content: item.content, key })
      },
      warn: () => undefined,
    })
    try {
      const replay = delivery.deliver(
        { content: "fallback rendering", eventId: owned.eventId, take: owned.take },
        "replay",
      )
      await settledBeforeDeadline("the replay to wait on its original handoff", watching.promise)
      expect(queued).toEqual([])
      consumed.resolve()
      await settledBeforeDeadline("the replay to settle after the original consumption", replay)
      await delivery.deliver(
        {
          content: "unowned card",
          cardDispatchMessageId: "unowned",
          take: { sessionId: "session/1", messageId: "unowned" },
        },
        "genuine",
      )
      await delivery.deliver(
        {
          content: "a Retry's card",
          cardDispatchMessageId: "owned",
          eventId: "evt-retry",
          take: owned.take,
        },
        "retry",
      )
      expect(queued).toEqual([
        { content: "unowned card", key: "genuine" },
        { content: "a Retry's card", key: "retry" },
      ])
    } finally {
      consumed.resolve()
      await delivery.stop()
    }
  })

  test("polls during a check that lasts add no sweep behind it, and polling then goes on", async () => {
    const directory = inbox()
    const every = spyOn(globalThis, "setInterval")
    const first = Promise.withResolvers<boolean>()
    let checks = 0
    let landed = false
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 3_600_000,
      prepareManagedHandoff: async (handoff, item) => ({ ...handoff, item, stage: false }),
      async managedHandoffTaken() {
        checks += 1
        return checks === 1 ? first.promise : landed
      },
      queue: async () => undefined,
      warn: () => undefined,
    })
    const poll = every.mock.calls[0]?.[0]
    if (typeof poll !== "function") throw new Error("the delivery set no poll")
    try {
      delivery.turnStarted()
      const taken = delivery.deliver({
        content: "A person's message",
        dispatchMessageId: "managed",
        take: { sessionId: "session/1", messageId: "managed" },
      })
      await until("the first check", () => {
        if (checks === 0) poll()
        return checks > 0
      })
      for (let i = 0; i < 20; i++) poll()
      first.resolve(false)
      await delivery.turnEnded()
      expect(checks).toBe(2)
      landed = true
      poll()
      await settledBeforeDeadline("the next poll to find the take", taken)
      expect(checks).toBe(3)
    } finally {
      first.resolve(false)
      await delivery.stop()
    }
  })

  test("an idle session whose rollout was put back at its path handles no turn twice and takes a line as a new turn", async () => {
    const transcript = join(root, `transcript-${count++}.jsonl`)
    const row = (type: string, turn: string): string =>
      `${JSON.stringify({ payload: { turn_id: turn, type }, timestamp: "2026-12-19T00:00:00.000Z", type: "event_msg" })}\n`
    writeFileSync(transcript, row("task_started", "t1"))
    const writer = openSync(transcript, "a")
    const state = pluginState()
    const directory = inbox(state)
    const queued: string[] = []
    const turns: string[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 10,
      synchronize: async () => {
        await follower.read()
        return () => true
      },
      queue: async ({ content }) => {
        queued.push(content)
        appendFileSync(transcript, row("task_started", "t2"))
      },
      warn: () => undefined,
    })
    const follower = followRollout({
      onEvent: (event) => {
        if (event.kind === "turn-started") {
          turns.push(`started ${event.turnId}`)
          delivery.turnStarted()
        } else if (event.kind === "turn-ended") {
          turns.push(`ended ${event.turnId}`)
          void delivery.turnEnded()
        }
      },
      path: transcript,
      pollMs: 20,
      sessionId: SESSION,
      stateDirectory: state,
      stream: undefined,
      warn: () => undefined,
    })
    try {
      await follower.read()
      rmSync(transcript)
      writeSync(writer, row("task_complete", "t1"))
      await follower.read()
      writeSync(writer, '{"timestamp":')
      await follower.read()
      writeFileSync(transcript, row("task_started", "t1") + row("task_complete", "t1"))
      const written = delivery.deliver({ content: "after the copy" })
      written.catch(() => undefined)
      await settledBeforeDeadline("the write after the copy came back", written)
      await follower.read()
      expect(queued).toEqual(["after the copy"])
      expect(turns).toEqual(["started t1", "ended t1", "started t2"])
    } finally {
      follower.stop()
      closeSync(writer)
      await delivery.stop()
    }
  })

  test("during a turn the line waits until the hook takes it, and is never queued as well", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    let done = false
    const written = delivery.deliver({ content: "mid-turn", dispatchMessageId: "m1" }).then(() => {
      done = true
    })
    await untilWaiting(directory)
    expect(done).toBe(false)
    expect((await takeInbox(directory, "hook")).map(({ item }) => item)).toEqual([
      { content: "mid-turn", dispatchMessageId: "m1" },
    ])
    await written
    await delivery.turnEnded()
    expect(queued).toEqual([])
    delivery.stop()
  })

  test("a status line is never queued as a turn: it waits for the hook, idle or not", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    await delivery.deliver({ content: "idle status", status: true })
    expect(waitingLines(directory)).toBe(1)
    expect(queued).toEqual([])

    delivery.turnStarted()
    await delivery.deliver({ content: "turn status", status: true })
    await delivery.turnEnded()
    expect(queued).toEqual([])
    expect(await takeInbox(directory, "server")).toEqual([])

    expect((await takeInbox(directory, "hook")).map(({ item }) => item)).toEqual([
      { content: "idle status", status: true },
      { content: "turn status", status: true },
    ])
    delivery.stop()
  })

  test("a status line longer than one hook context is cut in its middle, and holds back neither the status line nor the message behind it", async () => {
    const notice = (error: string): string =>
      `envoy:\n  notice: Envoy inbound unavailable\n  error: ${error}\n  detail: The session registers again.`
    for (const error of ["x".repeat(120), "x".repeat(9_000), "é→😀".repeat(1_000)]) {
      const directory = inbox()
      const { delivery, queued } = harness(directory, false, 3_600_000)
      delivery.turnStarted()
      await delivery.deliver({ content: notice(error), status: true })
      await delivery.deliver({ content: "envoy:\n  notice: Envoy inbound restored", status: true })
      const message = delivery.deliver({ content: "a teammate's message" })
      await until("three lines waiting", () => waitingLines(directory) === 3)

      const read: string[] = []
      for (let call = 0; call < 3; call += 1) {
        const items = (await takeInbox(directory, "hook", HOOK_CONTEXT_MAX_BYTES)).map(
          ({ item }) => item,
        )
        expect(Buffer.byteLength(inboxContext(items))).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
        read.push(...items.map(({ content }) => content))
      }
      expect(read).toHaveLength(3)
      const [long = "", ...behind] = read
      expect(behind).toEqual(["envoy:\n  notice: Envoy inbound restored", "a teammate's message"])
      const whole = Buffer.byteLength(notice(error))
      if (error.length === 120) {
        expect(long).toBe(notice(error))
      } else {
        expect(long.startsWith("envoy:\n  notice: Envoy inbound unavailable\n  error: ")).toBe(true)
        expect(long).toContain(` [... cut here; ${whole} bytes in all ...] `)
        expect(long.endsWith("\n  detail: The session registers again.")).toBe(true)
        expect(long).not.toContain("\ufffd")
      }
      await delivery.turnEnded()
      await message
      expect(queued).toEqual([])
      await delivery.stop()
    }
  })

  test("a line no tool call took goes to codex queue when the turn ends", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    const written = delivery.deliver({ content: "late" })
    await untilWaiting(directory)
    expect(queued).toEqual([])
    await delivery.turnEnded()
    await written
    expect(queued).toEqual(["late"])
    delivery.stop()
  })

  test("a replayed turn end leaves a newer running turn's card for the hook", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory, false, 3_600_000)
    const landed = Promise.withResolvers<void>()
    const put = duringPut(true, landed.resolve)
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (args[1] === "server") await landed.promise
      return realTakeInbox(...args)
    })
    const ended = delivery.turnEnded()
    delivery.turnStarted()
    const written = delivery.deliver({ content: "new turn's card", dispatchMessageId: "new" })
    written.catch(() => undefined)
    try {
      await put
      await ended
      expect(queued).toEqual([])
      expect((await realTakeInbox(directory, "hook")).map(({ item }) => item.content)).toEqual([
        "new turn's card",
      ])
      await delivery.turnEnded()
      await written
      expect(queued).toEqual([])
    } finally {
      await delivery.stop()
    }
  })

  test("a delivery waits behind an older sweep already taking the inbox before writing its card", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory, false, 3_600_000)
    const landed = Promise.withResolvers<void>()
    let landing: Promise<string> | undefined
    spyOn(codexInbox, "putInbox").mockImplementation((...args) => {
      landing = realPutInbox(...args).then((name) => {
        landed.resolve()
        return name
      })
      return landing
    })
    let written: Promise<void> | undefined
    let interleaved = false
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (args[1] === "server" && !interleaved) {
        interleaved = true
        delivery.turnStarted()
        written = delivery.deliver({ content: "after the old sweep" })
        written.catch(() => undefined)
        await landing
      }
      return realTakeInbox(...args)
    })
    try {
      await delivery.turnEnded()
      await landed.promise
      expect(queued).toEqual([])
      expect((await realTakeInbox(directory, "hook")).map(({ item }) => item.content)).toEqual([
        "after the old sweep",
      ])
      await delivery.turnEnded()
      await written
      expect(queued).toEqual([])
    } finally {
      await delivery.stop()
    }
  })

  test("a codex queue failure rejects the write, so the frame is sent again", async () => {
    const idle = harness(inbox(), true)
    await expect(idle.delivery.deliver({ content: "x" })).rejects.toThrow("codex queue exited 1")
    await idle.delivery.stop()
    const directory = inbox()
    const busy = harness(directory, true)
    busy.delivery.turnStarted()
    const written = busy.delivery.deliver({ content: "y" })
    const outcome = written.then(
      () => new Error("the write resolved"),
      (error: unknown) => error,
    )
    await untilWaiting(directory)
    await busy.delivery.turnEnded()
    expect(String(await outcome)).toContain("codex queue exited 1")
    await busy.delivery.stop()
  })

  test("after /new a line waiting for the old session is queued for the new one", async () => {
    const base = join(root, String(count++))
    let session = "old"
    const queued: string[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: (id) => codexInboxDirectory(base, id),
      pollMs: 10,
      queue: async ({ content }) => {
        queued.push(`${session}:${content}`)
      },
      sessionId: () => session,
      warn: () => undefined,
    })
    delivery.turnStarted()
    const written = delivery.deliver({ content: "waiting" })
    await untilWaiting(codexInboxDirectory(base, "old"))
    session = "new"
    await delivery.rebind()
    await written
    expect(queued).toEqual(["new:waiting"])
    delivery.stop()
  })

  test("a sweep that fails is tried again, and the write still settles", async () => {
    const directory = inbox()
    const queued: string[] = []
    const warnings: string[] = []
    let failures = 1
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      pollMs: 10,
      queue: async ({ content }) => {
        queued.push(content)
      },
      sessionId: () => "session/1",
      warn: (text) => warnings.push(text),
    })
    delivery.turnStarted()
    const written = delivery.deliver({ content: "late" })
    await untilWaiting(directory)
    const blocker = join(directory, "queued")
    await Bun.write(blocker, "not a directory")
    await delivery.turnEnded()
    expect(warnings.some((text) => text.includes("could not be swept"))).toBe(true)
    expect(queued).toEqual([])
    failures -= 1
    await Bun.file(blocker).delete()
    await written
    expect(queued).toEqual(["late"])
    expect(failures).toBe(0)
    delivery.stop()
  })

  test("a waiting line no write waits on whose queue fails waits again for the next sweep, with every line after it", async () => {
    const directory = inbox()
    const names = [
      await putInbox(directory, { content: "the rest", start: true }, "0-rest.start.json"),
      await putInbox(
        directory,
        { content: "the rest, continued", start: true },
        "1-rest.start.json",
      ),
    ]
    const queued: string[] = []
    let failures = 1
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      pollMs: 3_600_000,
      queue: async ({ content }) => {
        if (failures-- > 0) throw new Error("codex queue exited 1")
        queued.push(content)
      },
      sessionId: () => SESSION,
      warn: () => undefined,
    })
    try {
      await delivery.turnEnded()
      expect(queued).toEqual([])
      for (const name of names) expect(await takenBy(directory, name)).toBeUndefined()
      await delivery.turnEnded()
      expect(queued).toEqual(["the rest", "the rest, continued"])
    } finally {
      await delivery.stop()
    }
  })

  async function strandedLines(directory: string) {
    await putInbox(directory, { content: "the rest", start: true }, "0-rest.start.json")
    await putInbox(directory, { content: "the rest, continued", start: true }, "1-rest.start.json")
    const waiting = join(directory, "waiting")
    const queued: string[] = []
    const warnings: string[] = []
    let failures = 1
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      pollMs: 3_600_000,
      queue: async ({ content }) => {
        if (failures-- > 0) {
          rmSync(waiting, { recursive: true })
          writeFileSync(waiting, "not a directory")
          throw new Error("codex queue exited 1")
        }
        queued.push(content)
      },
      sessionId: () => SESSION,
      warn: (text) => warnings.push(text),
    })
    await delivery.turnEnded()
    return { delivery, queued, unblock: () => rmSync(waiting), warnings }
  }

  test("a waiting line no write waits on whose queue and put-back both fail is kept, and the next sweep queues it before every line after it", async () => {
    const directory = inbox()
    const { delivery, queued, unblock, warnings } = await strandedLines(directory)
    try {
      expect(queued).toEqual([])
      expect(warnings.filter((text) => text.includes("kept to wait again"))).toHaveLength(2)
      await delivery.turnEnded()
      expect(queued).toEqual([])
      unblock()
      await delivery.turnEnded()
      expect(queued).toEqual(["the rest", "the rest, continued"])
    } finally {
      await delivery.stop()
    }
  })

  test("a stop puts a kept line back to wait for the session's next server, and says it is lost where it cannot", async () => {
    const back = inbox()
    const kept = await strandedLines(back)
    kept.unblock()
    await kept.delivery.stop()
    expect(waitingLines(back)).toBe(2)
    expect(kept.warnings.some((text) => text.includes("are lost"))).toBe(false)

    const lost = await strandedLines(inbox())
    await lost.delivery.stop()
    expect(lost.warnings.filter((text) => text.includes("are lost"))).toEqual([
      expect.stringContaining("2 waiting message(s)"),
    ])
  })

  test("closed sessions refuse delivery before reading an unavailable transcript", async () => {
    const unavailable = async (): Promise<never> => {
      throw new Error("the transcript is unavailable")
    }
    const stopped = harness(inbox(), false, 10, unavailable)
    await stopped.delivery.stop()
    await expect(stopped.delivery.deliver({ content: "after stop" })).rejects.toThrow(
      "delivery has stopped",
    )
    expect(stopped.queued).toEqual([])

    const ended = harness(inbox(), false, 10, unavailable)
    try {
      ended.delivery.sessionEnded()
      await expect(ended.delivery.deliver({ content: "after SessionEnd" })).rejects.toThrow(
        "session ended",
      )
      expect(ended.queued).toEqual([])
    } finally {
      await ended.delivery.stop()
    }
  })

  test("after SessionEnd every write is refused until the next session binds", async () => {
    const { delivery, queued } = harness(inbox())
    delivery.sessionEnded()
    await expect(delivery.deliver({ content: "to nobody" })).rejects.toThrow("session ended")
    expect(queued).toEqual([])
    await delivery.rebind()
    await delivery.deliver({ content: "to the next session" })
    expect(queued).toEqual(["to the next session"])
    await delivery.rebind(true)
    await expect(delivery.deliver({ content: "into an ended session" })).rejects.toThrow("ended")
    await delivery.sessionResumed()
    await delivery.deliver({ content: "after /resume" })
    expect(queued).toEqual(["to the next session", "after /resume"])
    await delivery.stop()
  })

  test("stopping rejects a line still waiting and removes it, so Envoy's resend is its one copy", async () => {
    const directory = inbox()
    const { delivery } = harness(directory)
    delivery.turnStarted()
    const written = delivery.deliver({ content: "never" })
    await untilWaiting(directory)
    expect(readdirSync(join(directory, "waiting"))).toHaveLength(1)
    delivery.stop()
    await expect(written).rejects.toThrow("stopped before the message was taken")
    expect(readdirSync(join(directory, "waiting"))).toEqual([])
    expect(await takeInbox(directory, "hook")).toEqual([])
  })

  test("a turn that ends while a line lands settles its write, so the next frame goes out", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    const ran = duringPut(true, () => delivery.turnEnded())
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await settledBeforeDeadline("the inbox write placing its line and running its step", ran)
    await settled()
    expect(outcomes[0]).toBe("first resolved")
    await frames
    expect(outcomes).toEqual(["first resolved", "next resolved"])
    expect(queued).toEqual(["first", "next"])
    await delivery.stop()
  })

  test("a turn that ends while a line lands refuses its write when codex queue fails, and no error goes unhandled", async () => {
    const directory = inbox()
    const { delivery } = harness(directory, true)
    delivery.turnStarted()
    const ran = duringPut(true, async () => {
      await delivery.turnEnded()
      await settled()
    })
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await settledBeforeDeadline("the inbox write placing its line and running its step", ran)
    await settled()
    expect(outcomes[0]).toBe("first refused: Error: codex queue exited 1")
    await frames
    expect(outcomes).toEqual([
      "first refused: Error: codex queue exited 1",
      "next refused: Error: codex queue exited 1",
    ])
    await delivery.stop()
  })

  for (const landed of [true, false]) {
    test(`a stop ${landed ? "while a line lands" : "before a line lands"} withdraws it and refuses its write, so the next one is not held`, async () => {
      const directory = inbox()
      const { delivery } = harness(directory)
      delivery.turnStarted()
      let stopping: Promise<void> | undefined
      const ran = duringPut(landed, () => {
        stopping = delivery.stop()
      })
      const outcomes: string[] = []
      const frames = twoFrames(delivery, outcomes)
      await settledBeforeDeadline("the inbox write placing its line and running its step", ran)
      await stopping
      await settled()
      expect(outcomes).toEqual([
        "first refused: Error: the Codex session's delivery stopped before the message was taken",
        "next refused: Error: the Codex session's delivery has stopped",
      ])
      expect(waitingLines(directory)).toBe(0)
      await frames
    })
  }

  test("a stop while a sweep queues a line leaves its write to the sweep, which refuses it when codex queue fails", async () => {
    const directory = inbox()
    const { delivery } = harness(directory, true)
    delivery.turnStarted()
    let stopping: Promise<void> | undefined
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      const taken = await realTakeInbox(...args)
      if (args[1] === "server" && taken.length > 0) stopping ??= delivery.stop()
      return taken
    })
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await untilWaiting(directory)
    await delivery.turnEnded()
    await stopping
    await settled()
    expect(outcomes).toEqual([
      "first refused: Error: codex queue exited 1",
      "next refused: Error: the Codex session's delivery has stopped",
    ])
    await frames
  })

  test("a line that lands once the turn ended and stop() ran is withdrawn, and no sweep takes it", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory, false, 3_600_000)
    delivery.turnStarted()
    let stopping: Promise<void> | undefined
    const sweptAfterStop: string[] = []
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (stopping !== undefined && args[1] === "server") sweptAfterStop.push(args[0])
      return realTakeInbox(...args)
    })
    const ran = duringPut(false, async () => {
      await delivery.turnEnded()
      stopping = delivery.stop()
    })
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await settledBeforeDeadline("the inbox write placing its line and running its step", ran)
    await stopping
    await settled()
    expect(sweptAfterStop).toEqual([])
    expect(outcomes).toEqual([
      "first refused: Error: the Codex session's delivery stopped before the message was taken",
      "next refused: Error: the Codex session's delivery has stopped",
    ])
    expect(queued).toEqual([])
    expect(waitingLines(directory)).toBe(0)
    await frames
  })

  test("a stop while a write's line cannot be written leaves the write its own failure, and stop() ends", async () => {
    const directory = inbox()
    const { delivery } = harness(directory)
    delivery.turnStarted()
    await Bun.write(join(directory, "waiting"), "not a directory")
    let stopping: Promise<void> | undefined
    duringPut(false, () => {
      stopping = delivery.stop()
    })
    const failure = await delivery.deliver({ content: "lost" }).then(
      () => undefined,
      (error: unknown) => error,
    )
    expect((failure as NodeJS.ErrnoException).code).toBe("EEXIST")
    await stopping
  })

  test("a session that ends while a line lands keeps the line until the session runs again", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    const swept: string[] = []
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (args[1] === "server") swept.push(args[0])
      return realTakeInbox(...args)
    })
    const ran = duringPut(true, () => delivery.sessionEnded())
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await settledBeforeDeadline("the inbox write placing its line and running its step", ran)
    await settled()
    expect(swept).toEqual([])
    expect(outcomes).toEqual([])
    await delivery.sessionResumed()
    await frames
    expect(outcomes).toEqual(["first resolved", "next resolved"])
    expect(queued).toEqual(["first", "next"])
    await delivery.stop()
  })

  test("a write whose line cannot be written rejects with that failure, and leaves no waiter", async () => {
    const directory = inbox()
    const { delivery } = harness(directory)
    delivery.turnStarted()
    const blocker = join(directory, "waiting")
    await Bun.write(blocker, "not a directory")
    const failure = await delivery.deliver({ content: "lost" }).then(
      () => undefined,
      (error: unknown) => error,
    )
    expect((failure as NodeJS.ErrnoException).code).toBe("EEXIST")
    await Bun.file(blocker).delete()
    const looked: string[] = []
    spyOn(codexInbox, "takenBy").mockImplementation(async (...args) => {
      if (args[0] === directory) looked.push(args[1])
      return realTakenBy(...args)
    })
    const written = delivery.deliver({ content: "kept" })
    await untilWaiting(directory)
    const [line] = await realTakeInbox(directory, "hook")
    if (line === undefined) throw new Error("the hook found no line to take")
    await written
    expect(line.item).toEqual({ content: "kept" })
    expect(new Set(looked)).toEqual(new Set([line.name]))
    await delivery.stop()
  })

  test.each([
    ["refusal", "never", "Start Codex with `dispatch codex` to use Dispatch."],
    ["refusal", "before settlement", "taken"],
    ["refusal", "during retention", "taken"],
    ["stop", "during retention", "taken"],
  ])(
    "settles a reserved managed hook on %s with durable confirmation %s",
    async (closing, confirmation, expected) => {
      const directory = inbox()
      const sessionId = "session/1"
      const messageId = "managed-dispatch-message"
      let admission: "admitted" | "refused" = "admitted"
      let confirmed = false
      const queue = mock(async () => undefined)
      const delivery = createCodexDelivery({
        admission: () => admission,
        sessionId: () => sessionId,
        inboxDirectory: () => directory,
        prepareManagedHandoff: async (handoff, item) => ({ ...handoff, item, stage: true }),
        managedHandoffTaken: async () => confirmed,
        keepManagedHandoff: async () => {
          if (confirmation === "during retention") confirmed = true
          return true
        },
        queue,
        warn: () => undefined,
      })
      try {
        delivery.turnStarted()
        const outcome = delivery.deliver({
          content: "message reserved by the hook",
          dispatchMessageId: messageId,
          take: { sessionId, messageId },
        }).then(
          () => "taken",
          (error: Error) => error.message,
        )
        await untilWaiting(directory)
        const [reserved] = await takeInbox(directory, "hook")
        if (reserved === undefined) throw new Error("the managed hook did not reserve the item")
        expect(await takenBy(directory, reserved.name)).toBe("hook")
        confirmed = confirmation === "before settlement"
        if (closing === "stop") {
          await delivery.stop()
        } else {
          admission = "refused"
          await delivery.turnEnded()
        }
        expect(await settledBeforeDeadline("the managed worker to settle the delivery", outcome))
          .toBe(expected)
        expect(queue).not.toHaveBeenCalled()
      } finally {
        await delivery.stop()
      }
    },
  )
})
