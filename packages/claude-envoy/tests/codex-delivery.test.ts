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
import { settled as settledBeforeDeadline } from "@legion/test-fixtures/wait"
import { type CodexDelivery, createCodexDelivery } from "../src/codex/codex-delivery"
import { followRollout } from "../src/codex/codex-history"
import * as codexInbox from "../src/codex/codex-inbox"
import { codexInboxDirectory, putInbox, takeInbox, takenBy } from "../src/codex/codex-inbox"
import { settled } from "./channel-session-harness"

/** The inbox module's own functions, taken before any test spies on them, so a spy calls these
 *  and never another spy left in place. */
const { putInbox: realPutInbox, takeInbox: realTakeInbox, takenBy: realTakenBy } = codexInbox

const root = temporaryDirectory("codex-delivery")
let count = 0
/** The session every inbox here belongs to. */
const SESSION = "session/1"
/** A plugin state directory of a test's own. */
function pluginState(): string {
  return join(root, String(count++))
}
/** The inbox of `SESSION` under the plugin state directory `state`. */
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

  // A line that no write waits on, such as the rest of a SessionStart context, has no frame that
  // brings it again. The lines after it wait with it: queued now, they would reach the session
  // before it.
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

  /** A delivery of the inbox `directory` that holds two lines no write waits on, the rest of a
   *  SessionStart context, whose first queue fails and then puts a file where the waiting lines'
   *  directory was, so neither line can go back to wait. */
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

  // No frame brings such a line again, so a put-back that fails keeps it, and the lines after it
  // wait behind it.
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
