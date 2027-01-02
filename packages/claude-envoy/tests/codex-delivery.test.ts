import { afterAll, afterEach, describe, expect, mock, spyOn, test } from "bun:test"
import { createHash } from "node:crypto"
import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readdirSync,
  renameSync,
  rmSync,
  symlinkSync,
  writeFileSync,
  writeSync,
} from "node:fs"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { addCardMarks } from "@legion/envoy-client/host/card-correlation"
import {
  digestOfWords,
  type HandledIdentity,
  MAY_BE_A_REPEAT,
  type PersonIdentity,
} from "@legion/envoy-client/host/identity"
import type { StatusLine } from "@legion/envoy-client/host/records-outage"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled as settledBeforeDeadline, until } from "@legion/test-fixtures/wait"
import { CodexQueueUnansweredError } from "../src/codex/codex-cli"
import {
  type CodexDelivery,
  type CodexDeliveryOptions,
  isKeptHandoffOf,
} from "../src/codex/codex-delivery"
import { followRollout } from "../src/codex/codex-history"
import * as codexInbox from "../src/codex/codex-inbox"
import {
  asPossibleRepeat,
  type CodexInboxItem,
  codexInboxDirectory,
  discardStatusLines,
  discardWaiting,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  inboxDeliveries,
  inputDigest,
  putInbox,
  recordQueued,
  sentRuns,
  shownContent,
  takeInbox,
  takenBy,
  waitingItems,
} from "../src/codex/codex-inbox"
import { RUN_ID_MAX_MS } from "../src/codex/codex-run-claims"
import { codexCardNotifier } from "../src/codex/codex-server"
import { decideEntry, decideMove, type SessionStanding } from "../src/codex/codex-take-rule"
import { StartupDeferral } from "../src/startup-deferral"
import { settled } from "./channel-session-harness"
import {
  codexDelivery,
  managedHandoffs,
  takenIsShownIn,
  takesWithoutRows,
} from "./codex-delivery-options"

const { putInbox: realPutInbox, takeInbox: realTakeInbox, takenBy: realTakenBy } = codexInbox

const root = temporaryDirectory("codex-delivery")
let count = 0
function stateInbox(): { readonly state: string; readonly directory: string } {
  const state = join(root, String(count++))
  const directory = codexInboxDirectory(state, "session/1")
  mkdirSync(directory, { recursive: true })
  return { state, directory }
}
const inbox = (): string => stateInbox().directory

const stopping = new AbortController()
afterAll(() => stopping.abort())

const send = (
  attempt: number,
  eventId: string,
  changed: Partial<PersonIdentity> = {},
): HandledIdentity => ({
  sessionId: "session/1",
  source: "dispatch",
  eventId,
  person: {
    resource: "message",
    id: "owned",
    target: "session:session/1",
    mode: "steer",
    attempt,
    ...changed,
  },
})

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

  test("a hook takes a burst of 16 marked cards, so the agent's next step holds each of them", async () => {
    const directory = inbox()
    const sessionId = crypto.randomUUID()
    const sender = crypto.randomUUID()
    const subject = legacyAgentSubject(sessionId)
    const cards = Array.from({ length: 16 }, (_, index) => {
      const eventId = crypto.randomUUID()
      const payload = JSON.stringify({
        event_id: eventId,
        source: "agent",
        source_session: sender,
        topic: subject,
        issued_at: 1_760_000_000_000,
        payload_summary: `Card ${index} of a burst that comes while the agent works`,
      })
      return addCardMarks(
        renderInbound(payload, sessionId, subject).content,
        { sessionId, source: "agent", sender, wordsDigest: digestOfWords(`${index}`), eventId },
        "secret",
      )
    })
    for (const content of cards) await putInbox(directory, { content })
    const hook = await takeInbox(directory, "hook", HOOK_CONTEXT_MAX_BYTES)
    expect(hook.map(({ item }) => item.content)).toEqual(cards)
  })

  test("the next prompt receives a GitHub warning that was unreadable at startup", async () => {
    const directory = inbox()
    const name = await putInbox(directory, {
      content: "Check GitHub",
      status: true,
      githubWithheld: true,
    })
    const path = join(directory, "waiting", name)
    const backing = join(directory, "backing")
    renameSync(path, `${backing}.saved`)
    mkdirSync(backing)
    symlinkSync(backing, path)
    expect(await discardWaiting(directory)).toBe(0)
    renameSync(backing, `${backing}.unavailable`)
    renameSync(`${backing}.saved`, backing)
    const shown = await takeInbox(directory, "prompt hook")
    expect(shown.map(({ item }) => item.content)).toEqual(["Check GitHub"])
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

  test("a context that the hook of an earlier release handed Codex reads back as its items", () => {
    const directory = inbox()
    const items = [{ content: "two", eventId: "ev-2", mayBeRepeat: true as const }]
    const context = inboxContext(items).replace(
      MAY_BE_A_REPEAT,
      "This may be a repeat: the session ended before it could tell whether you had this message.",
    )
    mkdirSync(join(directory, "contexts"), { recursive: true })
    writeFileSync(
      join(directory, "contexts", `${inputDigest(context)}.json`),
      JSON.stringify({ items }),
    )
    expect(inboxDeliveries(directory).context(context)).toEqual(items)
  })

  // If this test fails because it is brittle, delete it.
  test("the hook's context names the attempt that brought a person's message, and reads back as its items", async () => {
    const directory = inbox()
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
    expect(inboxDeliveries(directory).context(context)).toEqual(items)
  })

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
    expect(deliveries.queued("yes", made(at + RUN_ID_MAX_MS))).toEqual({
      dispatchMessageId: "first",
    })
    expect(deliveries.queued("yes", made(at + 60_040))).toEqual({ dispatchMessageId: "second" })
    for (const clientId of [
      made(at - 1),
      made(at + RUN_ID_MAX_MS + 1),
      "8b73ada1-99dd-4315-9f41-a8da79cae2a5",
      undefined,
    ]) {
      expect(deliveries.queued("yes", clientId)).toBeUndefined()
    }
    expect(deliveries.queued("no", made(at))).toBeUndefined()
    recordQueued(directory, "cut start", { content: "the whole text", eventId: "ev" }, at)
    expect(deliveries.queued("cut start", made(at))).toEqual({ cut: true, eventId: "ev" })
  })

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

  test("the inbox names a run of this build with its whole message, and an earlier release's with its id", async () => {
    const directory = inbox()
    const at = 1_794_614_400_000
    const item = { content: "yes", eventId: "evt-1", dispatchMessageId: "owned" }
    const identity = send(1, "evt-1")
    const runId = recordQueued(directory, "yes", { ...item, identity }, at)
    expect(recordQueued(directory, "yes", item, at + 1)).toBeUndefined()
    const digest = createHash("sha256").update("yes").digest("hex")
    expect(await sentRuns(directory)).toEqual([
      { runId: expect.any(String), at, digest, identity, sessionId: "session/1" },
      { runId: `legacy:${digest}:1`, at: at + 1, digest, messageId: "owned" },
    ])
    expect((await sentRuns(directory))[0]?.runId).toBe(runId ?? "no run")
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
    const delivery = codexDelivery({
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
    const delivery = codexDelivery({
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

  const { person: _, ...ownEventAsNews } = send(1, "evt-1")
  test.each([
    ["the same attempt under its own event", send(1, "evt-1"), true, true],
    ["the same attempt under another event", send(1, "evt-2"), true, false],
    ["the same attempt in another mode", send(1, "evt-2", { mode: "aside" }), true, false],
    ["the event itself, with no attempt", ownEventAsNews, true, true],
    ["a Retry", send(2, "evt-2"), false, false],
    ["a corrected text", send(1, "evt-2", { edited_at: "2026-12-27T12:01:00Z" }), false, false],
  ] as const)("a card finds the handoff kept for its message: %s", (_, card, isKept, isOfEvent) => {
    const event = { content: "Ship it.", dispatchMessageId: "owned", eventId: "evt-1" }
    const attempt = { ...event, dispatchAttempt: 1 }
    expect({
      named: isKeptHandoffOf({ ...attempt, identity: send(1, "evt-1") }, card),
      unnamed: isKeptHandoffOf(attempt, card),
      withoutAttempt: isKeptHandoffOf(event, card),
    }).toEqual({ named: isKept, unnamed: isKept, withoutAttempt: isOfEvent })
  })

  test("a kept handoff that names neither its event nor its attempt takes no card for its own", () => {
    const kept = { content: "Ship it.", dispatchMessageId: "owned" }
    expect(isKeptHandoffOf(kept, send(1, "evt-1"))).toBe(false)
  })

  test("a card of the same attempt under another event waits on the kept handoff", async () => {
    const directory = inbox()
    const kept = { content: "Ship it.", eventId: "evt-1", identity: send(1, "evt-1") }
    await putInbox(directory, kept, "original.json")
    await takeInbox(directory, "hook")
    const queued: string[] = []
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      managed: managedHandoffs({
        resume: async (inbox, card) =>
          isKeptHandoffOf(kept, card)
            ? { inbox, entry: "original.json", item: kept, stage: true }
            : undefined,
        isTaken: async () => true,
      }),
      queue: async (item) => {
        queued.push(item.content)
      },
      warn: () => undefined,
    })
    const cards = codexCardNotifier((item, key) => delivery.deliver(item, key))
    try {
      for (const [attempt, content] of [
        [1, "the copy"],
        [2, "the Retry"],
      ] as const) {
        await cards.notification(
          {
            content,
            eventId: "evt-2",
            dispatchMessageId: "owned",
            identity: send(attempt, "evt-2"),
          },
          `relay-${attempt}`,
        )
      }
      expect(queued).toEqual(["the Retry"])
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
    }
    await putInbox(directory, owned, "original.json")
    await takeInbox(directory, "hook")
    const watching = Promise.withResolvers<void>()
    const consumed = Promise.withResolvers<void>()
    const queued: { content: string; key: string | undefined }[] = []
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      managed: managedHandoffs({
        resume: async (inbox, card) =>
          isKeptHandoffOf(owned, card)
            ? { inbox, entry: "original.json", item: owned, stage: true }
            : undefined,
        async isTaken(handoff) {
          expect(handoff.entry).toBe("original.json")
          watching.resolve()
          await consumed.promise
          return true
        },
      }),
      async queue(item, key) {
        queued.push({ content: item.content, key })
      },
      warn: () => undefined,
    })
    const cards = codexCardNotifier((item, key) => delivery.deliver(item, key))
    const show = async (content: string, identity: HandledIdentity, key: string): Promise<void> => {
      await cards.notification({ content, identity }, key)
    }
    try {
      const replay = show("fallback rendering", send(1, "evt-first"), "replay")
      await settledBeforeDeadline("the replay to wait on its original handoff", watching.promise)
      expect(queued).toEqual([])
      consumed.resolve()
      await settledBeforeDeadline("the replay to settle after the original consumption", replay)
      await show("another session's card", { ...send(1, "evt-first"), sessionId: "other" }, "other")
      await show("a Retry's card", send(2, "evt-retry"), "retry")
      expect(queued).toEqual([
        { content: "another session's card", key: "other" },
        { content: "a Retry's card", key: "retry" },
      ])
    } finally {
      consumed.resolve()
      await delivery.stop()
    }
  })

  test.each([
    ["got no answer comes back to its sender", new CodexQueueUnansweredError("no answer"), false],
    ["never left the plugin is made again", new Error("the queue is not there yet"), true],
  ] as const)(
    "a managed message whose add to Codex's queue %s",
    async (_name, failure, isMadeAgain) => {
      const directory = inbox()
      let prepared: readonly { readonly name: string; readonly item: CodexInboxItem }[] = []
      const queued: string[] = []
      let isTaken = false
      const delivery = codexDelivery({
        inboxDirectory: () => directory,
        sessionId: () => "session/1",
        pollMs: 10,
        managed: managedHandoffs({
          async prepare({ inbox, entry }, item) {
            prepared = [{ name: entry, item }]
            return { inbox, entry, item, stage: true }
          },
          recover: async () => (isMadeAgain && queued.length > 0 ? prepared : []),
          isTaken: async () => isTaken,
        }),
        async queue({ content }) {
          queued.push(content)
          if (queued.length === 1) throw failure
          isTaken = true
        },
        warn: () => undefined,
      })
      try {
        const delivered = delivery.deliver({
          content: "Ship it.",
          dispatchMessageId: "m1",
          take: { sessionId: "session/1", messageId: "m1" },
        })
        const end = settledBeforeDeadline("the message's end", delivered)
        if (isMadeAgain) await end
        else await expect(end).rejects.toBe(failure)
        expect(queued).toHaveLength(isMadeAgain ? 2 : 1)
      } finally {
        await delivery.stop()
      }
    },
  )

  test("polls during a check that lasts add no sweep behind it, and polling then goes on", async () => {
    const directory = inbox()
    const every = spyOn(globalThis, "setInterval")
    const first = Promise.withResolvers<boolean>()
    let checks = 0
    let landed = false
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 3_600_000,
      managed: managedHandoffs({
        prepare: async ({ inbox, entry }, item) => {
          await putInbox(inbox, item, entry)
          await takeInbox(inbox, "hook")
          return { inbox, entry, item, stage: true }
        },
        async isTaken() {
          checks += 1
          return checks === 1 ? first.promise : landed
        },
      }),
      entry: async () => "wait",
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
    const directory = inbox()
    const queued: string[] = []
    const turns: string[] = []
    const delivery = codexDelivery({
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

  test.each([
    ["the next message's own look", true],
    ["the transcript's follower", false],
  ])(
    "what waited in a turn goes to Codex before the next message where %s finds the turn's end",
    async (_, isLook) => {
      const directory = inbox()
      let isOver = false
      const { delivery, queued } = harness(directory, false, 3_600_000, async () => {
        if (isOver) {
          isOver = false
          void delivery.turnEnded()
        }
        return () => true
      })
      delivery.turnStarted()
      const waited = [
        delivery.deliver({ content: "first" }),
        delivery.deliver({ content: "second" }),
      ]
      await until("both to wait in the inbox", () => waitingLines(directory) === 2)
      if (isLook) isOver = true
      else await delivery.turnEnded()
      const next = [delivery.deliver({ content: "third" }), delivery.deliver({ content: "fourth" })]
      await Promise.all([...waited, ...next])
      await delivery.stop()
      expect(queued).toEqual(["first", "second", "third", "fourth"])
    },
  )

  test("a message that is prepared while the turn ends goes behind what waited in that turn", async () => {
    const directory = inbox()
    const preparing = Promise.withResolvers<void>()
    const prepared = Promise.withResolvers<undefined>()
    const queued: string[] = []
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 3_600_000,
      managed: managedHandoffs({
        prepare: () => {
          preparing.resolve()
          return prepared.promise
        },
      }),
      queue: async ({ content }) => {
        queued.push(content)
      },
      warn: () => undefined,
    })
    delivery.turnStarted()
    const waited = delivery.deliver({ content: "first" })
    await untilWaiting(directory)
    const next = delivery.deliver({
      content: "a person's message",
      dispatchMessageId: "m1",
      take: { sessionId: "session/1", messageId: "m1" },
    })
    await preparing.promise
    void delivery.turnEnded()
    prepared.resolve(undefined)
    await Promise.all([waited, next])
    await delivery.stop()
    expect(queued).toEqual(["first", "a person's message"])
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

  test("a line of an outage takes the place of the one before it that no hook has shown, and its end takes that one away", async () => {
    const directory = inbox()
    const { delivery } = harness(directory)
    const tell = async (content: string, of: StatusLine["of"], isOver = false): Promise<void> => {
      const line = { of, session: "session/1", outage: 1, isOver }
      await delivery.deliver({ content, status: true, line })
    }
    const contents = async (): Promise<readonly string[]> =>
      (await waitingItems(directory)).map(({ item }) => item.content)

    await tell("the listener does not answer", "listener")
    await tell("the file is damaged", "records")
    await tell("the file is gone", "records")
    expect(await contents()).toEqual(["the listener does not answer", "the file is gone"])
    await tell("the records answer", "records", true)
    expect(await contents()).toEqual(["the listener does not answer"])

    expect(await takeInbox(directory, "hook")).toHaveLength(1)
    await tell("the listener answers", "listener", true)
    expect(await contents()).toEqual(["the listener answers"])
    delivery.stop()
  })

  test("an unread GitHub warning survives leaving and restarting its thread without waking it", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    const cards = codexCardNotifier((item, key, session) => delivery.deliver(item, key, session))
    const content = "Check GitHub for events this session may have missed"
    await cards.notification({ content, session: "session/1", status: true, githubWithheld: true })
    await delivery.deliver({ content: "transient status", status: true })
    await discardStatusLines(directory)
    expect((await waitingItems(directory)).map(({ item }) => item.content)).toEqual([content])
    await discardWaiting(directory)
    expect(queued).toEqual([])
    expect(await takeInbox(directory, "server")).toEqual([])
    const shown = await takeInbox(directory, "prompt hook")
    expect(shown.map(({ item }) => item.content)).toEqual([content])
    expect(await takeInbox(directory, "prompt hook")).toEqual([])
    await delivery.stop()
  })

  function outagesOf(directory: string) {
    const { delivery } = harness(directory)
    const tell = (outage: number, isOver = false): Promise<void> => {
      const content = `outage ${outage} ${isOver ? "is over" : "began"}`
      const line = { of: "places", session: "session/1", outage, isOver } as const
      return delivery.deliver({ content, status: true, line })
    }
    const waiting = async (): Promise<readonly string[]> =>
      (await waitingItems(directory)).map(({ item }) => item.content)
    return { delivery, tell, waiting }
  }

  test("the end of an outage is told to a session that has read of it, although it has not read the newer line about it", async () => {
    const directory = inbox()
    const { delivery, tell, waiting } = outagesOf(directory)
    await tell(1)
    expect(await takeInbox(directory, "hook")).toHaveLength(1)
    await tell(1)
    expect(await waiting()).toEqual(["outage 1 began"])
    await tell(1, true)
    expect(await waiting()).toEqual(["outage 1 is over"])
    await delivery.stop()
  })

  test("the end of an outage is not told to a session that lost the line about it unread, although it has read of an earlier outage", async () => {
    const directory = inbox()
    const { delivery, tell, waiting } = outagesOf(directory)
    await tell(1)
    expect(await takeInbox(directory, "hook")).toHaveLength(1)
    await tell(1, true)
    expect(await takeInbox(directory, "hook")).toHaveLength(1)
    const next = Date.now()
    await tell(next)
    await discardStatusLines(directory)
    await tell(next, true)
    expect(await waiting()).toEqual([])
    await delivery.stop()
  })

  test("a line about one session waits in that session's inbox alone, and neither it nor its end takes away a line of another session", async () => {
    const inboxes = inbox()
    const inboxOf = (session: string): string => join(inboxes, session)
    const delivery = codexDelivery({
      inboxDirectory: inboxOf,
      sessionId: () => "left",
      queue: async () => undefined,
    })
    const tell = async (
      session: string,
      content: string,
      outage: number,
      isOver = false,
    ): Promise<void> => {
      const line = { of: "records", session, outage, isOver } as const
      await delivery.deliver({ content, status: true, line }, undefined, session)
    }
    const contents = async (session: string): Promise<readonly string[]> =>
      (await waitingItems(inboxOf(session))).map(({ item }) => item.content)
    const waiting = async () => ({ left: await contents("left"), back: await contents("back") })

    await tell("left", "the file of the left session is damaged", 1)
    await tell("back", "the file of the other session is damaged", 2)
    expect(await waiting()).toEqual({
      left: ["the file of the left session is damaged"],
      back: ["the file of the other session is damaged"],
    })
    await tell("back", "the records of the other session answer", 2, true)
    expect(await waiting()).toEqual({
      left: ["the file of the left session is damaged"],
      back: [],
    })

    expect(await takeInbox(inboxOf("left"), "hook")).toHaveLength(1)
    await tell("back", "the file of the other session is damaged again", 3)
    await tell("left", "the records of the left session answer", 1, true)
    expect(await waiting()).toEqual({
      left: ["the records of the left session answer"],
      back: ["the file of the other session is damaged again"],
    })
    await delivery.stop()
  })

  function conversations(
    role: SessionStanding["role"],
    options: Partial<CodexDeliveryOptions> = {},
  ) {
    const base = join(root, String(count++))
    const inboxOf = (session: string): string => codexInboxDirectory(base, session)
    const standing: SessionStanding = { isPod: false, role }
    const queued: string[] = []
    let running = "left"
    const delivery = codexDelivery({
      inboxDirectory: inboxOf,
      sessionId: () => running,
      entry: async (held, current) => {
        const lane = (await takenBy(held.inbox, held.entry)) === "hook" ? "taken" : "waiting"
        const thread = held.thread === current ? "current" : "older"
        return decideEntry(
          { kind: "in our inbox", lane, isSame: true, held },
          { thread, ...standing },
        )
      },
      move: () => decideMove(standing),
      queue: async (item) => {
        queued.push(`${running}: ${shownContent(item)}`)
      },
      pollMs: 60_000,
      ...options,
    })
    return {
      delivery,
      queued,
      inboxOf,
      goTo: async (session: string): Promise<void> => {
        running = session
        await delivery.rebind()
      },
      waitingIn: async (session: string): Promise<readonly string[]> =>
        (await waitingItems(inboxOf(session))).map(({ item }) => shownContent(item)),
    }
  }
  const NOTICE = { content: "a notice" } as const
  const endOf = (given: Promise<void>): Promise<string> =>
    given.then(
      () => "given",
      (error: unknown) => (error instanceof StartupDeferral ? "tried again" : "failed"),
    )

  interface PlacedNotice {
    readonly end: string
    readonly left: readonly string[]
    readonly queued: readonly string[]
  }
  const placedAfterAMove: readonly (readonly [string, SessionStanding["role"], PlacedNotice])[] = [
    [
      "waits in that session's inbox without a role",
      "none",
      { end: "given", left: ["a notice"], queued: [] },
    ],
    [
      "goes to the next session with a role",
      "held",
      { end: "given", left: [], queued: ["next: a notice"] },
    ],
    [
      "is tried again while the role is not known",
      "not known",
      { end: "tried again", left: [], queued: [] },
    ],
  ]
  test.each(placedAfterAMove)(
    "a notice about a session that a person has left before it is placed %s",
    async (_, role, expected) => {
      const { delivery, goTo, queued, waitingIn } = conversations(role)
      await goTo("next")
      const end = await endOf(delivery.deliver(NOTICE, undefined, "left"))
      expect({ end, left: await waitingIn("left"), queued: [...queued] }).toEqual({
        ...expected,
        queued: [...expected.queued],
      })
      await goTo("left")
      expect(queued).toEqual([
        ...expected.queued,
        ...expected.left.map((content) => `left: ${content}`),
      ])
      await delivery.stop()
    },
  )

  test.each([
    ["waits during a turn", false, "a notice"],
    ["a killed hook had taken during a turn", true, shownContent(asPossibleRepeat(NOTICE))],
  ] as const)(
    "a notice that %s stays with its session when the person leaves, and is given there after the return",
    async (_, isTaken, content) => {
      const { delivery, goTo, inboxOf, queued, waitingIn } = conversations("none")
      delivery.turnStarted()
      const given = endOf(delivery.deliver(NOTICE, undefined, "left"))
      await until("the notice to wait", () => waitingLines(inboxOf("left")) === 1)
      if (isTaken) expect(await takeInbox(inboxOf("left"), "hook")).toHaveLength(1)
      await goTo("next")
      expect({ end: await given, left: await waitingIn("left"), queued: [...queued] }).toEqual({
        end: "given",
        left: [content],
        queued: [],
      })
      await goTo("left")
      expect(queued).toEqual([`left: ${content}`])
      await delivery.stop()
    },
  )

  test.each([
    ["has ended", async (delivery: CodexDelivery) => delivery.sessionEnded(), {}],
    [
      "changes while its transcript is read",
      async () => undefined,
      { synchronize: async () => () => false },
    ],
  ] as const)(
    "a notice that is placed as its session %s is tried again, and a message fails",
    async (_, happens, options) => {
      const { delivery } = conversations("none", options)
      await happens(delivery)
      expect({
        notice: await endOf(delivery.deliver(NOTICE, undefined, "left")),
        message: await endOf(delivery.deliver({ content: "a message" })),
      }).toEqual({ notice: "tried again", message: "failed" })
      await delivery.stop()
    },
  )

  test("a line about the session that a person goes back to goes in although the one that they left has ended", async () => {
    const inboxes = inbox()
    const delivery = codexDelivery({
      inboxDirectory: (session) => join(inboxes, session),
      sessionId: () => "left",
      queue: async () => undefined,
    })
    const line = { content: "the file is damaged", status: true } as const
    delivery.sessionEnded()
    await delivery.deliver(line, undefined, "back")
    expect((await waitingItems(join(inboxes, "back"))).map(({ item }) => item)).toEqual([line])
    await expect(delivery.deliver(line, undefined, "left")).rejects.toThrow(
      "the Codex session ended",
    )
    await delivery.stop()
  })

  test("a status line goes in at once while a message before it is still being placed, and the message behind it does not wait until the hook takes it", async () => {
    const directory = inbox()
    const preparing = Promise.withResolvers<void>()
    const prepared = Promise.withResolvers<undefined>()
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 10,
      managed: managedHandoffs({
        prepare: () => {
          preparing.resolve()
          return prepared.promise
        },
      }),
      queue: async () => undefined,
      warn: () => undefined,
    })
    delivery.turnStarted()
    const first = delivery.deliver({
      content: "a person's message",
      dispatchMessageId: "m1",
      take: { sessionId: "session/1", messageId: "m1" },
    })
    await preparing.promise
    await settledBeforeDeadline(
      "the status line to go in before the message",
      delivery.deliver({ content: "status", status: true }),
    )
    const last = delivery.deliver({ content: "a teammate's message" })
    await settled()
    expect(waitingLines(directory)).toBe(1)

    prepared.resolve(undefined)
    await until("all three lines waiting", () => waitingLines(directory) === 3)
    expect((await takeInbox(directory, "hook")).map(({ item }) => item.content)).toEqual([
      "a person's message",
      "status",
      "a teammate's message",
    ])
    await Promise.all([first, last])
    await delivery.stop()
  })

  test("a status line reaches the hook while nothing answers whether an earlier message was shown", async () => {
    const directory = inbox()
    const asked = Promise.withResolvers<void>()
    const answered = Promise.withResolvers<"shown">()
    const delivery = codexDelivery({
      entry: () => {
        asked.resolve()
        return answered.promise
      },
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 10,
      queue: async () => undefined,
      warn: () => undefined,
    })
    delivery.turnStarted()
    const message = delivery.deliver({ content: "a teammate's message" })
    await untilWaiting(directory)
    expect(await takeInbox(directory, "hook")).toHaveLength(1)
    await asked.promise
    await settledBeforeDeadline(
      "the status line to go in",
      delivery.deliver({ content: "the records do not answer", status: true }),
    )
    expect((await takeInbox(directory, "hook")).map(({ item }) => item.content)).toEqual([
      "the records do not answer",
    ])
    answered.resolve("shown")
    await message
    await delivery.stop()
  })

  test("a message whose row cannot be looked up holds back no other message", async () => {
    const directory = inbox()
    const warnings: string[] = []
    const delivery = codexDelivery({
      entry: async ({ item }) => {
        if (item.content === "first") throw new Error("the rollout cannot be read")
        return "shown"
      },
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 10,
      queue: async () => undefined,
      warn: (text) => warnings.push(text),
    })
    delivery.turnStarted()
    const first = delivery.deliver({ content: "first" })
    first.catch(() => undefined)
    const second = delivery.deliver({ content: "second" })
    await until("both lines waiting", () => waitingLines(directory) === 2)
    expect(await takeInbox(directory, "hook")).toHaveLength(2)
    await settledBeforeDeadline("the second message to settle", second)
    await delivery.turnEnded()
    expect(warnings).toEqual(["the rollout cannot be read"])
    await delivery.stop()
  })

  test("a status line longer than one hook context is cut in its middle, and holds back neither the status line nor the message behind it", async () => {
    const notice = (error: string): string =>
      `envoy:\n  notice: Envoy inbound unavailable\n  error: ${error}\n  detail: The session registers again.`
    for (const error of [
      "x".repeat(120),
      "x".repeat(HOOK_CONTEXT_MAX_BYTES + 1_000),
      "é→😀".repeat(HOOK_CONTEXT_MAX_BYTES / 8),
    ]) {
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

  test("a later message is not written to the inbox before the earlier one that is still being placed", async () => {
    const directory = inbox()
    const prepared = Promise.withResolvers<undefined>()
    const written: string[] = []
    spyOn(codexInbox, "putInbox").mockImplementation((...args) => {
      written.push(args[1].content)
      return realPutInbox(...args)
    })
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs: 3_600_000,
      managed: managedHandoffs({ prepare: () => prepared.promise }),
      queue: async () => undefined,
      warn: () => undefined,
    })
    try {
      delivery.turnStarted()
      const earlier = delivery.deliver({
        content: "a person's message",
        dispatchMessageId: "m1",
        take: { sessionId: "session/1", messageId: "m1" },
      })
      const later = delivery.deliver({ content: "a teammate's message" })
      for (const write of [earlier, later]) write.catch(() => undefined)
      await settled()
      expect(written).toEqual([])

      prepared.resolve(undefined)
      await until("both lines waiting", () => waitingLines(directory) === 2)
      expect(written).toEqual(["a person's message", "a teammate's message"])
    } finally {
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

  test.each([
    ["in a pod", { isPod: true, role: "none" }],
    ["while the session holds a role", { isPod: false, role: "held" }],
  ] as const)(
    "after /new %s a line waiting for the old session is queued for the new one",
    async (_, standing) => {
      const base = join(root, String(count++))
      let session = "old"
      const queued: string[] = []
      const delivery = codexDelivery({
        entry: takenIsShownIn(() => standing),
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
    },
  )

  test.each(["for the end of a turn", "behind a run of codex queue"] as const)(
    "a message of the old session that waited %s is passed on, and holds back no message of the new one",
    async (waits) => {
      const base = join(root, String(count++))
      let session = "old"
      const running = Promise.withResolvers<void>()
      const passing = Promise.withResolvers<void>()
      const passed: string[] = []
      const queued: string[] = []
      const delivery = codexDelivery({
        entry: takenIsShownIn(() => ({ isPod: false, role: "held" })),
        inboxDirectory: (id) => codexInboxDirectory(base, id),
        passOn: ({ content, cardIdentity }) => {
          if (cardIdentity === undefined || cardIdentity.sessionId === session) return undefined
          passed.push(content)
          return passing.promise
        },
        pollMs: 10,
        queue: async ({ content }) => {
          queued.push(`${session}:${content}`)
          if (content === "running") await running.promise
        },
        sessionId: () => session,
        warn: () => undefined,
      })
      const older = { content: "older", cardIdentity: { sessionId: "old", source: "agent" } }
      const isInTurn = waits === "for the end of a turn"
      if (isInTurn) delivery.turnStarted()
      const first = isInTurn ? undefined : delivery.deliver({ content: "running" })
      if (!isInTurn) await until("the run of codex queue", () => queued.length === 1)
      const written = delivery.deliver(older)
      if (isInTurn) await untilWaiting(codexInboxDirectory(base, "old"))
      session = "new"
      running.resolve()
      await first
      await delivery.rebind()
      await delivery.deliver({ content: "next" })
      expect(queued).toEqual([...(isInTurn ? [] : ["old:running"]), "new:next"])
      expect(passed).toEqual(["older"])
      passing.reject(new Error("the new session's records are closed"))
      await expect(written).rejects.toThrow("the new session's records are closed")
      await delivery.stop()
    },
  )

  const cardOf = (sessionId: string, eventId: string) => ({
    content: eventId,
    cardIdentity: { sessionId, source: "github", eventId },
  })

  const olderCard = (eventId: string, from: string, message: string) => ({
    content: `envoy:\n  id: ${eventId}\n  from: ${from}\n  message: ${message}`,
    eventId,
  })

  test.each([
    ["this release", cardOf("back", "left")],
    ["the release before it", olderCard("left", "github", "left")],
  ] as const)(
    "a line that a stopped process of %s left gives way to the copy that comes again, after its session came back while another message was being placed",
    async (_, line) => {
      const base = join(root, String(count++))
      const back = codexInboxDirectory(base, "back")
      const older = await putInbox(back, line)
      await putInbox(back, { content: "a notice" })
      let session = "fork"
      const arrived = Promise.withResolvers<void>()
      const reading = Promise.withResolvers<void>()
      const queued: string[] = []
      const { settle } = takesWithoutRows(base, stopping.signal)
      const delivery = codexDelivery({
        settle,
        inboxDirectory: (id) => codexInboxDirectory(base, id),
        pollMs: 10,
        queue: async ({ content }) => {
          queued.push(content)
        },
        sessionId: () => session,
        synchronize: async () => {
          const read = session
          if (read === "fork") {
            arrived.resolve()
            await reading.promise
          }
          return () => session === read
        },
        warn: () => undefined,
      })
      const other = delivery.deliver(cardOf("fork", "other"))
      await arrived.promise
      session = "back"
      const swept = delivery.rebind()
      delivery.turnStarted()
      reading.resolve()
      await expect(other).rejects.toThrow("changed while its transcript was being read")
      await swept
      const lines = () => readdirSync(join(back, "waiting"))
      expect(lines()).toContain(older)

      const written = delivery.deliver(cardOf("back", "left"))
      await until("the copy in place of the older line", () => {
        const names = lines()
        return names.length === 2 && !names.includes(older)
      })
      const taken = await takeInbox(back, "hook")
      expect(taken.map(({ item }) => item.content)).toEqual(["a notice", "left"])
      await written
      await delivery.turnEnded()
      expect(queued).toEqual([])
      await delivery.stop()
    },
  )

  test("a left line that a sweep queues while its copy comes again is queued once", async () => {
    const directory = inbox()
    await putInbox(directory, cardOf("session/1", "left"))
    const arrived = Promise.withResolvers<void>()
    const resuming = Promise.withResolvers<void>()
    const started = Promise.withResolvers<void>()
    const running = Promise.withResolvers<void>()
    const queued: string[] = []
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      settle: async (_session, { content }, { inTurn }) =>
        await inTurn(async () =>
          queued.includes(content) ? { kind: "shown" } : { kind: "give", wasGiven: false },
        ),
      pollMs: 10,
      queue: async ({ content }) => {
        started.resolve()
        await running.promise
        queued.push(content)
      },
      managed: managedHandoffs({
        resume: async () => {
          arrived.resolve()
          await resuming.promise
          return undefined
        },
      }),
      sessionId: () => "session/1",
      warn: () => undefined,
    })
    delivery.turnStarted()
    const written = delivery.deliver(cardOf("session/1", "left"))
    await arrived.promise
    const swept = delivery.turnEnded()
    await started.promise
    resuming.resolve()
    await settled()
    expect(queued).toEqual([])
    running.resolve()
    await Promise.all([swept, written])
    expect(queued).toEqual(["left"])
    await delivery.stop()
  })

  test.each([
    ["leaves", "for the copy that comes again", false],
    ["queues", "where a managed role has accepted it", true],
  ] as const)(
    "a sweep %s a line that the release before this one left %s",
    async (_, _why, isManaged) => {
      const { state, directory } = stateInbox()
      const line = olderCard("left", "github", "The build is green.")
      const older = await putInbox(directory, line)
      await putInbox(directory, { content: "a notice" })
      const queued: string[] = []
      const delivery = codexDelivery({
        inboxDirectory: () => directory,
        managed: managedHandoffs({ isPending: async () => isManaged }),
        settle: takesWithoutRows(state, stopping.signal).settle,
        pollMs: 10,
        queue: async ({ content }) => {
          queued.push(content)
        },
        sessionId: () => "session/1",
        warn: () => undefined,
      })
      await delivery.turnEnded()
      expect(queued).toEqual([...(isManaged ? [line.content] : []), "a notice"])
      expect(readdirSync(join(directory, "waiting"))).toEqual(isManaged ? [] : [older])
      if (!isManaged) {
        await delivery.deliver(cardOf("session/1", "left"))
        expect(queued).toEqual(["a notice", "left"])
        expect(waitingLines(directory)).toBe(0)
      }
      await delivery.stop()
    },
  )

  test("a line of the release before this one gives way only to a copy with its event ID, source, sender and words", async () => {
    const { state, directory } = stateInbox()
    const words = "The build is green."
    const own = olderCard("evt-1", "ses_peer", words)
    const older = await putInbox(directory, own)
    const others: string[] = []
    for (const line of [
      olderCard("evt-2", "ses_peer", words),
      olderCard("evt-1", "github", words),
      olderCard("evt-1", "ses_other", words),
      olderCard("evt-1", "ses_peer", "The build is red."),
      { content: own.content },
    ]) {
      others.push(await putInbox(directory, line))
    }
    const delivery = codexDelivery({
      settle: takesWithoutRows(state, stopping.signal).settle,
      inboxDirectory: () => directory,
      pollMs: 10,
      queue: async () => undefined,
      sessionId: () => "session/1",
      warn: () => undefined,
    })
    delivery.turnStarted()
    const written = delivery.deliver({
      content: "the copy",
      cardIdentity: {
        sessionId: "session/1",
        source: "agent",
        sessionMail: true,
        eventId: "evt-1",
        sender: "ses_peer",
        wordsDigest: digestOfWords(JSON.stringify([null, words])),
      },
    })
    const lines = () => readdirSync(join(directory, "waiting")).sort()
    await until("the copy in the inbox", () =>
      lines().some((name) => ![older, ...others].includes(name)),
    )
    expect(lines()).toEqual([...others, expect.any(String)])
    await takeInbox(directory, "hook")
    await written
    await delivery.stop()
  })

  test.each(["this process put there", "a managed role has accepted"] as const)(
    "a waiting line that %s stays the only one when another copy of its message comes",
    async (whose) => {
      const { state, directory } = stateInbox()
      const isManaged = whose === "a managed role has accepted"
      const line = cardOf("session/1", "once")
      const delivery = codexDelivery({
        inboxDirectory: () => directory,
        managed: managedHandoffs({ isPending: async () => isManaged }),
        settle: takesWithoutRows(state, stopping.signal).settle,
        pollMs: 10,
        queue: async () => undefined,
        sessionId: () => "session/1",
        warn: () => undefined,
      })
      delivery.turnStarted()
      const first = isManaged ? putInbox(directory, line) : delivery.deliver(line)
      await untilWaiting(directory)
      const older = readdirSync(join(directory, "waiting"))
      const second = delivery.deliver(line)
      const behind = delivery.deliver(cardOf("session/1", "behind"))
      await until("the message behind the copy", () => waitingLines(directory) === 2)
      const taken = await takeInbox(directory, "hook")
      expect(taken.map(({ name }) => name)).toEqual([...older, expect.any(String)])
      await Promise.all([first, second, behind])
      await delivery.stop()
    },
  )

  test("after /new outside a pod a line waits until the session's role is known, and without a role it stays with its own session", async () => {
    const base = join(root, String(count++))
    let session = "old"
    let role: "not known" | "none" = "not known"
    const queued: string[] = []
    const delivery = codexDelivery({
      entry: takenIsShownIn(() => ({ isPod: false, role })),
      inboxDirectory: (id) => codexInboxDirectory(base, id),
      pollMs: 3_600_000,
      queue: async ({ content }) => {
        queued.push(`${session}:${content}`)
      },
      sessionId: () => session,
      warn: () => undefined,
    })
    delivery.turnStarted()
    const written = delivery.deliver({ content: "waiting" })
    written.catch(() => undefined)
    const older = codexInboxDirectory(base, "old")
    await untilWaiting(older)
    session = "new"
    await delivery.rebind()
    expect(waitingLines(older)).toBe(1)
    role = "none"
    await delivery.rebind()
    await expect(written).rejects.toThrow("the message stays with its own session")
    expect(waitingLines(older)).toBe(0)
    await delivery.deliver({ content: "next" })
    expect(queued).toEqual(["new:next"])
    await delivery.stop()
  })

  test("a line given again to its old session does not go to a new session whose role is not known", async () => {
    const base = join(root, String(count++))
    let session = "old"
    const queued: string[] = []
    const delivery = codexDelivery({
      entry: async ({ thread }, current) => (thread === current ? "again" : "wait"),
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
    written.catch(() => undefined)
    const older = codexInboxDirectory(base, "old")
    await untilWaiting(older)
    expect(await takeInbox(older, "hook")).toHaveLength(1)
    await until("the message given again", () => waitingLines(older) === 1)
    session = "new"
    await delivery.rebind()
    expect(queued).toEqual([])
    expect(waitingLines(older)).toBe(1)
    await delivery.stop()
    await expect(written).rejects.toThrow("delivery stopped before the message was taken")
  })

  test("a line taken for the new session as the role's move begins goes back to its inbox, and is passed on once the role is held", async () => {
    const base = join(root, String(count++))
    let session = "old"
    let role: "held" | "not known" = "held"
    let hasBegun = false
    const decided = takenIsShownIn(() => ({ isPod: false, role }))
    const passed: string[] = []
    const delivery = codexDelivery({
      entry: async (...asked) => {
        const answer = await decided(...asked)
        if (!hasBegun) role = "not known"
        hasBegun = true
        return answer
      },
      inboxDirectory: (id) => codexInboxDirectory(base, id),
      passOn: ({ content, cardIdentity }) => {
        if (cardIdentity === undefined || cardIdentity.sessionId === session) return undefined
        if (role !== "held") throw new StartupDeferral("the role is not known")
        passed.push(content)
        return Promise.resolve()
      },
      pollMs: 3_600_000,
      queue: async () => undefined,
      sessionId: () => session,
      warn: () => undefined,
    })
    delivery.turnStarted()
    const written = delivery.deliver(cardOf("old", "waiting"))
    written.catch(() => undefined)
    const older = codexInboxDirectory(base, "old")
    await untilWaiting(older)
    session = "new"
    await delivery.rebind()
    expect({ passed, waiting: waitingLines(older) }).toEqual({ passed: [], waiting: 1 })
    role = "held"
    await delivery.rebind()
    await written
    expect({ passed, waiting: waitingLines(older) }).toEqual({ passed: ["waiting"], waiting: 0 })
    await delivery.stop()
  })

  test("a sweep that fails is tried again, and the write still settles", async () => {
    const directory = inbox()
    const queued: string[] = []
    const warnings: string[] = []
    let failures = 1
    const delivery = codexDelivery({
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
})
