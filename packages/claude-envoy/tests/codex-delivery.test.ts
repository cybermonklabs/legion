import { afterEach, describe, expect, mock, spyOn, test } from "bun:test"
import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readdirSync,
  rmSync,
  utimesSync,
  writeFileSync,
  writeSync,
} from "node:fs"
import * as fsPromises from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled as settledBeforeDeadline } from "@legion/test-fixtures/wait"
import shippedHooks from "../codex/hooks/hooks.json" with { type: "json" }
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
  recordQueued,
  takeInbox,
  takenBy,
} from "../src/codex/codex-inbox"
import { settled } from "./channel-session-harness"

/** The inbox module's own functions, taken before any test spies on them, so a spy calls these
 *  and never another spy left in place. */
const { putInbox: realPutInbox, takeInbox: realTakeInbox, takenBy: realTakenBy } = codexInbox
const realReadFile = fsPromises.readFile

const root = temporaryDirectory("codex-delivery")
let count = 0
function inbox(): string {
  const directory = codexInboxDirectory(join(root, String(count++)), "session/1")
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

/**
 * Waits until a line waits in `directory`'s inbox, the point a write made during a turn reaches
 * once its file is in place. A fixed sleep stood here, and under load the file was not in place by
 * its end. Polled on the real clock: the file is the write's own filesystem work, which no fake
 * clock advances. Fails after 10 s, well inside the test's own timeout, naming what it waited for.
 */
async function untilWaiting(directory: string): Promise<void> {
  const deadline = performance.now() + 10_000
  while (waitingLines(directory) === 0) {
    if (performance.now() > deadline) throw new Error(`no line waited in ${directory} within 10 s`)
    await Bun.sleep(5)
  }
}

/** How long Codex lets the shipped `PostToolUse` hook run before it kills it. */
const TOOL_HOOK_TIMEOUT_MS = (shippedHooks.hooks.PostToolUse[0]?.hooks[0]?.timeout ?? 0) * 1_000

/** Runs a hook process that moves the oldest marked line into `checking/`, as the shipped hook does
 *  before it decides the line's admission, and is killed there, as Codex kills a hook at its
 *  timeout. */
async function hookKilledMidTake(directory: string): Promise<string> {
  const script = join(root, `killed-hook-${count++}.ts`)
  writeFileSync(
    script,
    `import { takeInbox } from ${JSON.stringify(join(import.meta.dir, "../src/codex/codex-inbox.ts"))}
await takeInbox(${JSON.stringify(directory)}, "hook", undefined, () => {
  process.kill(process.pid, "SIGKILL")
  return "take"
})
`,
  )
  const child = Bun.spawn([process.execPath, script], { stdout: "ignore", stderr: "ignore" })
  await child.exited
  expect(child.signalCode).toBe("SIGKILL")
  const [name] = readdirSync(join(directory, "checking"))
  if (name === undefined) throw new Error("the killed hook left no line in checking/")
  return name
}

/** Dates the line `name` in `directory`'s `checking/` as moved there `ago` ms before now. */
function movedToCheckingAgo(directory: string, name: string, ago: number): void {
  const then = new Date(Date.now() - ago)
  utimesSync(join(directory, "checking", name), then, then)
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

  test("the session id is one path segment, whatever it holds", () => {
    expect(codexInboxDirectory("/state", "a/../b")).toBe("/state/codex-inbox/a%2F..%2Fb")
  })

  test("an empty or missing inbox yields nothing", async () => {
    expect(await takeInbox(join(root, "missing"), "hook")).toEqual([])
  })

  test("the hook's context quotes every message whole, in order", () => {
    expect(inboxContext([{ content: "one" }, { content: "two\nlines" }])).toBe(
      "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):\n\none\n\ntwo\nlines",
    )
  })

  // The transcript reader names the rows of a hook context from what the hook's take kept, by the
  // context's very text, and nothing else is kept as one.
  test("the hook's take keeps the messages of the context it hands Codex, and the server's take keeps none", async () => {
    const directory = inbox()
    await putInbox(directory, { content: "one", dispatchMessageId: "m1" })
    await putInbox(directory, { content: "envoy:\n  message: two", eventId: "ev-2" })
    const taken = (await takeInbox(directory, "hook")).map(({ item }) => item)
    const context = inboxContext(taken)
    const deliveries = inboxDeliveries(directory)
    expect(deliveries.context(context)).toEqual([
      { content: "one", dispatchMessageId: "m1" },
      { content: "envoy:\n  message: two", eventId: "ev-2" },
    ])
    expect(deliveries.context(`${context} `)).toBeUndefined()
    await putInbox(directory, { content: "three" })
    const swept = (await takeInbox(directory, "server")).map(({ item }) => item)
    expect(deliveries.context(inboxContext(swept))).toBeUndefined()
    expect(inboxDeliveries(inbox()).context(context)).toBeUndefined()
  })

  // `codex queue` makes each message's client id, a version-7 UUID whose first 48 bits are when
  // it made it, while it runs, and the server keeps its record before the run starts.
  test("what codex queue was handed names only the message of that text whose version-7 client id falls inside its run", () => {
    const directory = inbox()
    const at = 1_794_614_400_000
    const made = (ms: number): string => {
      const time = ms.toString(16).padStart(12, "0")
      return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    }
    recordQueued(directory, "yes", { content: "yes", dispatchMessageId: "first" }, at)
    recordQueued(directory, "yes", { content: "yes", dispatchMessageId: "second" }, at + 60_000)
    const deliveries = inboxDeliveries(directory)
    expect(deliveries.queued("yes", made(at))).toEqual({ dispatchMessageId: "first" })
    expect(deliveries.queued("yes", made(at + QUEUE_RUN_MAX_MS))).toEqual({
      dispatchMessageId: "first",
    })
    expect(deliveries.queued("yes", made(at + 60_040))).toEqual({ dispatchMessageId: "second" })
    for (const clientId of [
      made(at - 1),
      made(at + QUEUE_RUN_MAX_MS + 1),
      "8b73ada1-99dd-4315-9f41-a8da79cae2a5",
      undefined,
    ]) {
      expect(deliveries.queued("yes", clientId)).toBeUndefined()
    }
    expect(deliveries.queued("no", made(at))).toBeUndefined()
    recordQueued(directory, "cut start", { content: "the whole text", eventId: "ev" }, at)
    expect(deliveries.queued("cut start", made(at))).toEqual({ cut: true, eventId: "ev" })
  })

  // Two Sends of the same words queued seconds apart each name their own message: the runs of a
  // session never overlap, so the later run's record is the one whose id came after it.
  test("two messages of the same text queued within one run's window each name their own message", () => {
    const directory = inbox()
    const at = 1_794_614_400_000
    const made = (ms: number): string => {
      const time = ms.toString(16).padStart(12, "0")
      return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    }
    recordQueued(directory, "yes", { content: "yes", dispatchMessageId: "first" }, at)
    recordQueued(directory, "yes", { content: "yes", dispatchMessageId: "second" }, at + 2_000)
    const deliveries = inboxDeliveries(directory)
    expect(deliveries.queued("yes", made(at + 10))).toEqual({ dispatchMessageId: "first" })
    expect(deliveries.queued("yes", made(at + 2_010))).toEqual({ dispatchMessageId: "second" })
  })
})

describe("createCodexDelivery", () => {
  function harness(
    directory: string,
    failQueue = false,
    pollMs = 10,
    synchronize?: () => Promise<() => boolean>,
    nativeRow: (sessionId: string, messageId: string) => Promise<boolean> = async () => false,
  ) {
    const queued: string[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs,
      nativeRow,
      // No claim names a line these tests take: the claim store's rows are codex-admission.test.ts's.
      hookTake: () => undefined,
      ...(synchronize === undefined ? {} : { synchronize }),
      queue: async ({ content }) => {
        if (failQueue) throw new Error("codex queue exited 1")
        queued.push(content)
      },
      warn: () => undefined,
    })
    return { delivery, queued }
  }

  // Every spy on the inbox module ends with its test, one that timed out included: a `finally`
  // does not run after a timeout, and a spy left in place would wrap the next test's writes.
  afterEach(() => mock.restore())

  /**
   * Runs `between` once inside the next inbox write a delivery makes, before that write returns:
   * once its line is in place (`landed`), the moment a sweep or stop() can first see the line, or
   * before the line is written at all. A write puts its line with the inbox module's `putInbox`, so
   * the spy wraps that. Answers once the line is in place and `between` has run.
   */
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

  /**
   * Writes two frames the way the session's listener does, the second once the first settled, and
   * records how each settled in `outcomes` as it settles: a handler is on each write from the
   * start, so a refusal is never an unhandled error. Answers once both settled.
   */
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

  // A copy of the rollout put back at its path, made before Codex wrote the start of its next
  // line, holds the turn that already ended. The turn state comes from the rollout as the server
  // follows it (`followRollout`), and the message's turn is what Codex then writes at the path.
  test("an idle session whose rollout was put back at its path handles no turn twice and takes a line as a new turn", async () => {
    const transcript = join(root, `transcript-${count++}.jsonl`)
    const row = (type: string, turn: string): string =>
      `${JSON.stringify({ payload: { turn_id: turn, type }, timestamp: "2026-12-19T00:00:00.000Z", type: "event_msg" })}\n`
    writeFileSync(transcript, row("task_started", "t1"))
    const writer = openSync(transcript, "a")
    const directory = inbox()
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
      nativeRow: async () => false,
      hookTake: () => undefined,
      warn: () => undefined,
    })
    const follower = followRollout({
      inboxDirectory: directory,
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

  test("a Send a hook was killed with before it decided is taken by the next hook once the hook's timeout passed, and delivered once", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    let done = false
    const written = delivery.deliver({ content: "send", dispatchMessageId: "m1" }).then(() => {
      done = true
    })
    await untilWaiting(directory)
    const name = await hookKilledMidTake(directory)
    // Until Codex's timeout for the hook has passed, a hook may still be deciding it. A session that
    // has not ended answers `sessionResumed` with one sweep, and its turn keeps running.
    movedToCheckingAgo(directory, name, TOOL_HOOK_TIMEOUT_MS - 1_000)
    await delivery.sessionResumed()
    expect(readdirSync(join(directory, "checking"))).toEqual([name])
    expect(done).toBe(false)
    movedToCheckingAgo(directory, name, 60 * 60_000)
    await untilWaiting(directory)
    const hook = await takeInbox(directory, "hook", undefined, () => "take")
    expect(hook.map(({ item }) => item.content)).toEqual(["send"])
    await written
    expect(done).toBe(true)
    await delivery.turnEnded()
    expect(queued).toEqual([])
    delivery.stop()
  })

  test("a Send a hook was killed with before it decided goes to codex queue once, after its turn ended", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    const written = delivery.deliver({ content: "send", dispatchMessageId: "m1" })
    await untilWaiting(directory)
    const name = await hookKilledMidTake(directory)
    await delivery.turnEnded()
    movedToCheckingAgo(directory, name, 60 * 60_000)
    await written
    expect(queued).toEqual(["[[dispatch-message:m1]]\nsend"])
    expect(await takeInbox(directory, "hook")).toEqual([])
    delivery.stop()
  })

  test("a Send a hook was killed with before it decided, and whose native row is written, settles as the hook's, with no queue", async () => {
    const directory = inbox()
    const rows: string[] = []
    const { delivery, queued } = harness(directory, false, 10, undefined, async (...row) => {
      rows.push(row.join(" "))
      return true
    })
    delivery.turnStarted()
    const written = delivery.deliver({ content: "send", dispatchMessageId: "m1" })
    await untilWaiting(directory)
    const name = await hookKilledMidTake(directory)
    movedToCheckingAgo(directory, name, 60 * 60_000)
    await written
    expect(rows).toEqual(["session/1 m1"])
    await delivery.turnEnded()
    expect(queued).toEqual([])
    expect(await takeInbox(directory, "hook")).toEqual([])
    delivery.stop()
  })

  test("an ordinary notice taken by the hook remains delivered when the server stops during its read", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory, false, 3_600_000)
    delivery.turnStarted()
    const outcomes: string[] = []
    const written = delivery.deliver({ content: "ordinary notice" }).then(
      () => outcomes.push("delivered"),
      () => outcomes.push("refused"),
    )
    await untilWaiting(directory)
    let checked = false
    spyOn(fsPromises, "readFile").mockImplementation(
      new Proxy(realReadFile, {
        async apply(read, receiver, args) {
          const value = await Reflect.apply(read, receiver, args)
          const path = String(args[0])
          if (!checked && path.startsWith(`${directory}/`) && !path.includes("/waiting/")) {
            checked = true
            await delivery.stop()
          }
          return value
        },
      }),
    )
    const admit = mock(() => "take" as const)
    try {
      const hook = await realTakeInbox(directory, "hook", HOOK_CONTEXT_MAX_BYTES, admit)
      await written
      expect(checked).toBe(true)
      expect(hook.map(({ item }) => item)).toEqual([{ content: "ordinary notice" }])
      expect(outcomes).toEqual(["delivered"])
      expect(queued).toEqual([])
      expect(admit).not.toHaveBeenCalled()
    } finally {
      await delivery.stop()
    }
  })

  for (const ending of ["turn end", "server stop"] as const) {
    test(`an undecided hook stays unsettled at ${ending}`, async () => {
      const directory = inbox()
      const { delivery, queued } = harness(directory, false, 3_600_000)
      delivery.turnStarted()
      const outcomes: string[] = []
      const written = delivery.deliver({ content: "kept", dispatchMessageId: "m1" }).then(
        () => outcomes.push("delivered"),
        () => outcomes.push("refused"),
      )
      await untilWaiting(directory)
      let checked = false
      let observed: string[] | undefined
      // A transparent proxy preserves readFile's overloads and holds its real completion.
      spyOn(fsPromises, "readFile").mockImplementation(
        new Proxy(realReadFile, {
          async apply(read, receiver, args) {
            const value = await Reflect.apply(read, receiver, args)
            const path = String(args[0])
            if (!checked && path.startsWith(`${directory}/`) && !path.includes("/waiting/")) {
              checked = true
              await (ending === "server stop" ? delivery.stop() : delivery.turnEnded())
              await settled()
              observed = [...outcomes]
            }
            return value
          },
        }),
      )
      try {
        expect(await realTakeInbox(directory, "hook", undefined, () => "retry")).toEqual([])
        expect(checked).toBe(true)
        expect(observed).toEqual(ending === "server stop" ? ["refused"] : [])
        if (ending === "turn end") {
          await delivery.sessionResumed()
          await written
          expect(outcomes).toEqual(["delivered"])
          expect(queued).toEqual(["[[dispatch-message:m1]]\nkept"])
        } else {
          await written
          expect(queued).toEqual([])
        }
      } finally {
        await delivery.stop()
      }
    })
  }

  test("a replayed turn end leaves a newer running turn's card for the hook", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory, false, 3_600_000)
    const landed = Promise.withResolvers<void>()
    const put = duringPut(true, landed.resolve)
    // If the old end tries to sweep, make it look only once the newer turn's card is in place.
    // A correct sweep skips that newer running turn instead of taking its card.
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
        // This sweep passed its idle check already. Start the new turn and request its card
        // inside the take, before it lists the waiting files. If the write starts inside this
        // old sweep, finish that filesystem write first so the wrong take is deterministic.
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
    // A handler is on the write from the start: its rejection lands while turnEnded's sweep runs,
    // and one with no handler by then is an unhandled error under Bun. (`expect(written).rejects`
    // here would not do: Bun runs it at once and spins until the promise settles.)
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
      nativeRow: async () => false,
      hookTake: () => undefined,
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
      nativeRow: async () => false,
      hookTake: () => undefined,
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
    for (let i = 0; i < 50 && readdirSync(join(directory, "waiting")).length > 0; i++) {
      await Bun.sleep(10)
    }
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
    await ran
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
    // The turn's sweep refuses the write before the write has returned, and the return is held past
    // one turn of the event loop. The write then has not yet waited on its own outcome when the
    // refusal comes, and the handler it put on that outcome first is what keeps Bun from failing
    // the run with the refusal as an unhandled error.
    const ran = duringPut(true, async () => {
      await delivery.turnEnded()
      await settled()
    })
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await ran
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
      await ran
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
    // No poll: the only sweeps are the turn's end, done before stop(), and the write's own once its
    // line lands. A poll's sweep asked for before stop() may still run after it, and rightly
    // settles any line it takes, so with one this test could not tell that sweep from a new one.
    const { delivery, queued } = harness(directory, false, 3_600_000)
    delivery.turnStarted()
    let stopping: Promise<void> | undefined
    // A sweep that starts after stop() is one stop() cannot see: it would queue a line stop() then
    // finds taken, and answer its write by a codex queue stop() never waited for.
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
    await ran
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
    await ran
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
    // A waiter left behind would be looked up by every check, the one that settles the next
    // write included.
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
})
