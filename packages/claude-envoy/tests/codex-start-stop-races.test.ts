import { expect, jest, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import {
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import { ANSWER, heldResponses, SESSION, useAnsweringSessions } from "./answering-session"
import { FakeNats, noInterest, recordingClient } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"

const {
  machineOf,
  machineThatOpens,
  machineWithHeldSave,
  pass,
  passStoreTime,
  passThrough,
  passUntil,
  start,
  storeCallsAreOver,
} = useAnsweringSessions()

const post = (body: string, mode: "steer" | "btw" = "steer"): string =>
  personPostFrame({
    session: SESSION,
    eventId: "evt-first",
    postId: DIRECT_POST,
    body,
    mode,
  })

const peerMail = (label: string): string =>
  JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_session: "ses_peer",
    topic: legacyAgentSubject(SESSION),
    dedupe_key: `delivery-${label}`,
    issued_at: Date.now(),
    payload_summary: `peer message ${label}`,
  })

class RelayedOnSubscribe extends FakeNats {
  private sent = false

  constructor(private readonly raw: string) {
    super()
  }

  override subscribe(subject: string) {
    const subscription = super.subscribe(subject)
    if (!this.sent && subject === deliverSubject(SESSION)) {
      this.sent = true
      this.emitRelay(SESSION, {
        subject: legacyAgentSubject(SESSION),
        seq: 1,
        raw: JSON.stringify({ ...JSON.parse(this.raw), issued_at: Date.now() }),
        reply: "_INBOX.first",
      })
    }
    return subscription
  }
}

class StoredMail extends FakeNats {
  private readonly stored: string[] = []
  private deliveries = 0

  publishPeer(label: string): void {
    this.stored.push(peerMail(label))
  }

  handOver(): void {
    this.deliveries += 1
    for (const [index, raw] of this.stored.entries()) {
      this.emitRelay(SESSION, {
        subject: legacyAgentSubject(SESSION),
        seq: index + 1,
        raw,
        reply: `_INBOX.${index + 1}.${this.deliveries}`,
        delivered: this.deliveries,
      })
    }
  }

  override subscribe(subject: string) {
    const subscription = super.subscribe(subject)
    if (subject === deliverSubject(SESSION)) this.handOver()
    return subscription
  }
}

async function relayedAtOnce(body: string) {
  const asked = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const machine = await machineThatOpens("Codex", async (open) => {
    asked.resolve()
    await release.promise
    return await open()
  })
  const standIn = directReplyStandIn(() => "stored", body)
  const nats = new RelayedOnSubscribe(post(body))
  const starting = start(machine, standIn, { nats })
  await asked.promise
  expect(nats.subscriptions.has(deliverSubject(SESSION))).toBe(false)
  release.resolve()
  return { machine, nats, session: await starting, standIn }
}

test("a message relayed the moment a starting Codex session takes its relay subject is the person's own turn", async () => {
  const { nats, session } = await relayedAtOnce("Ship it.")
  await passUntil("the turn", () => session.shown.length > 0)
  expect(session.shown).toEqual([{ as: "turn", text: "Ship it." }])
  expect(nats.repliesOn("_INBOX.first")).not.toContain("nak")
})

test("a slash command relayed the moment a starting Codex session takes its relay subject is refused on Dispatch and is no card", async () => {
  const { machine, nats, session, standIn } = await relayedAtOnce("/usage")
  await passUntil("the relay's done", () => nats.repliesOn("_INBOX.first").includes("done"))
  expect(standIn.tries).toEqual([
    expect.objectContaining({
      body: `/usage was not run: ${CODEX_COMMAND_REFUSAL}`,
      command_outcome: "refused",
    }),
  ])
  expect(session.shown).toEqual([])
  expect(await machine.completions()).toEqual(["answered-command"])
})

test("a Codex session whose follows cannot be read opens no relay, and shows each message of that time once after the first good read", async () => {
  let isAnswering = false
  let reads = 0
  const client = recordingClient([], {
    getInterest: async (sessionID) => {
      reads += 1
      if (!isAnswering) throw new Error("the listener did not answer")
      return noInterest(sessionID)
    },
  })
  const retries: (() => void)[] = []
  const scheduleRetry = (run: () => void) => {
    retries.push(run)
    return () => undefined
  }
  const nats = new StoredMail()
  const machine = await machineOf("Codex")
  const session = await start(
    machine,
    directReplyStandIn(() => "stored"),
    {
      listener: { client, handoffPid: 991, scheduleRetry },
      nats,
    },
  )
  nats.publishPeer("one")
  nats.publishPeer("two")
  await passUntil("the failed registration", () => reads > 1 && retries.length > 0)
  expect(nats.subscriptions.has(deliverSubject(SESSION))).toBe(false)
  expect(session.shown).toEqual([])

  isAnswering = true
  retries[0]?.()
  await passUntil("both messages", () => session.shown.length === 2)
  nats.handOver()
  await passUntil("the answers to the repeats", () =>
    ["_INBOX.1.2", "_INBOX.2.2"].every((reply) => nats.repliesOn(reply).includes("done")),
  )
  expect(session.shown).toEqual([
    { as: "turn", text: expect.stringContaining("peer message one") },
    { as: "turn", text: expect.stringContaining("peer message two") },
  ])
})

test("a stop of a Codex session waits for an answer whose save is not done, posts it and records it", async () => {
  const { machine, order, release } = await machineWithHeldSave("Codex", "owed")
  const standIn = directReplyStandIn(() => "stored", "/compact")
  const session = await start(machine, standIn)
  session.relay(post("/compact"))
  await passUntil("the save of the answer", () => order.length > 0)
  let isEnded = false
  const stopped = session.end().then(() => {
    isEnded = true
  })
  await pass(900)
  expect({ isEnded, tries: standIn.tries }).toEqual({ isEnded: false, tries: [] })

  release()
  await turnsUntil("the session's end", () => isEnded)
  await stopped
  expect(standIn.tries).toHaveLength(1)
  expect(await machine.completions()).toEqual(["answered-command"])
})

test("a stop of a Codex session posts an answer whose save does not come in time, and the next session sends the same one", async () => {
  const { machine, order, release } = await machineWithHeldSave("Codex", "owed", {
    thenSilent: true,
  })
  const standIn = directReplyStandIn(() => "stored", "/compact")
  const posts = heldResponses(standIn, REPLIES_PATH)
  posts.release()
  const session = await start(machine, posts.standIn)
  session.relay(post("/compact"))
  await passUntil("the save of the answer", () => order.length > 0)
  const began = Date.now()
  await passThrough("the session's end", session.end())
  expect(standIn.tries).toHaveLength(1)
  expect(Date.now() - began).toBeLessThanOrEqual(3_000)

  jest.useRealTimers()
  release()
  await turnsUntil("the late save", () => order.length > 1)
  expect(order[1]).toBe("committed")
  const next = await start(machine, posts.standIn)
  const answers = next.relay(post("/compact"), 1, 2)
  await passUntil("the relay's done", () => answers().includes("done"))
  expect(standIn.tries).toHaveLength(2)
  expect(standIn.tries[1]).toEqual(standIn.tries[0])
  expect(new Set(posts.keys).size).toBe(1)
  expect(await machine.completions()).toEqual(["answered-command"])
})

test("a stop of a Codex session waits for the record of a command that its router just refused", async () => {
  const { machine, order, release } = await machineWithHeldSave("Codex", "completion")
  const standIn = directReplyStandIn(() => "stored", "/compact")
  const nats = new FakeNats()
  const session = await start(machine, standIn, { nats })
  session.relay(post("/compact"))
  await passUntil("the save of the refused command", () => order.length > 0)
  expect(standIn.tries).toHaveLength(1)

  const stopped = session.end().then(() => order.push("stopped"))
  await turnsUntil("the relay to close", () => nats.unsubscribed.includes(deliverSubject(SESSION)))
  for (let turns = 20; turns > 0; turns -= 1) await turn()
  expect(order).toEqual(["the save began"])
  release()
  await turnsUntil("the save", () => order.length > 1)
  await passThrough("the session's end", stopped)

  expect(order).toEqual(["the save began", "committed", "stopped"])
  expect(await machine.completions()).toEqual(["answered-command"])
})

test("a stop of a Codex session waits for the record of a plain message that waits behind a slower save", async () => {
  const { machine, order, release } = await machineWithHeldSave("Codex", "completion")
  const session = await start(
    machine,
    directReplyStandIn(() => "stored"),
  )
  session.relay(peerMail("one"))
  await passUntil("the save of the message's record", () => order.length > 0)

  const stopped = session.end().then(() => order.push("stopped"))
  for (let turns = 20; turns > 0; turns -= 1) await turn()
  jest.advanceTimersByTime(2 * SHUTDOWN_SETTLE_MS)
  for (let turns = 20; turns > 0; turns -= 1) await turn()
  expect(order).toEqual(["the save began"])
  release()
  await turnsUntil("the save", () => order.length > 1)
  await passThrough("the session's end", stopped)

  expect(order).toEqual(["the save began", "committed", "stopped"])
  expect(await machine.completions()).toEqual(["conversation"])
})

const REPLIES_PATH = "/direct-replies"
const LATE_ROW_GUARD_MS = 20_000

async function lateAnswer(
  { completions }: Awaited<ReturnType<typeof machineOf>>,
  { tries }: DirectReplyStandIn,
  recorded: string,
  release: () => void,
): Promise<void> {
  let kinds: readonly string[] = []
  const state = (): string => Bun.inspect({ tries, kinds })
  await turnsUntil("each store call to end on the fake clock", storeCallsAreOver, {
    each: passStoreTime(0),
    state,
  })
  jest.useRealTimers()
  try {
    release()
    await turnsUntil("the late answer", () => tries.length === 1, { state })
    await turnsUntil(`the record of ${recorded}`, () => kinds.includes(recorded), {
      state,
      turn: async () => {
        kinds = await completions()
      },
    })
    await turnsUntil("each store call to end", storeCallsAreOver, { state })
  } finally {
    jest.useFakeTimers()
  }
}

for (const { answer, body, mode, recorded } of [
  {
    answer: "the refusal of a command",
    body: "/compact",
    mode: "steer",
    recorded: "answered-command",
  },
  {
    answer: "a side question's answer",
    body: "what blocks it?",
    mode: "btw",
    recorded: "answered-side-question",
  },
] as const) {
  const raw = post(body, mode)

  test(`a stop of a Codex session waits for ${answer} that is being posted, and for its record`, async () => {
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn)
    session.relay(raw)
    await passUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    let isEnded = false
    const stopped = session.end().then(() => {
      isEnded = true
    })
    await pass(2_000)
    expect(isEnded, "the stop ended before Dispatch had confirmed the answer").toBe(false)
    expect(await machine.completions()).toEqual([])

    held.release()
    await turnsUntil("the session's end", () => isEnded)
    await stopped
    expect(await machine.completions()).toEqual([recorded])
    expect(standIn.tries).toHaveLength(1)
  })

  test(`a stop of a Codex session ends after 3 s though Dispatch does not confirm ${answer}, and the next session sends the same one`, async () => {
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn)
    session.relay(raw)
    await passUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    const began = Date.now()
    await passThrough("the session's end", session.end())
    expect(Date.now() - began).toBe(3_000)
    expect(await machine.completions()).toEqual([])

    const second = heldResponses(standIn, REPLIES_PATH)
    second.release()
    jest.useRealTimers()
    const next = await start(machine, second.standIn)
    const answers = next.relay(raw, 1, 2)
    await passUntil("the relay's done", () => answers().includes("done"))
    expect(held.keys).toEqual([expect.any(String)])
    expect(second.keys).toEqual(held.keys)
    expect(standIn.tries[1]).toEqual(standIn.tries[0])
    expect(next.asked()).toBe(0)
    expect(next.shown).toEqual([])
    expect(await machine.completions()).toEqual([recorded])
  })
}

test.each([
  ["before", "stays hidden", ["answered-side-question"], []],
  [
    "after",
    "shows once as a possible repeat",
    ["conversation", "answered-side-question"],
    [{ as: "turn", text: expect.stringContaining(MAY_BE_A_REPEAT) }],
  ],
] as const)(
  "a stop of a Codex session does not wait for a side question that still runs, and its late answer, %s the session opens again, is posted once and recorded, and the question %s",
  async (order, _, recorded, shown) => {
    useRowGuard(LATE_ROW_GUARD_MS)
    const raw = post("what blocks it?", "btw")
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored")
    const asking = Promise.withResolvers<string>()
    const session = await start(machine, standIn, { ask: () => asking.promise })
    session.relay(raw)
    await passUntil("the question to be asked", () => session.asked() === 1)
    const began = Date.now()
    await passThrough("the session's end", session.end({ processLives: true }))
    expect(Date.now() - began).toBeLessThanOrEqual(1_000)
    expect(standIn.tries).toEqual([])

    const answered = () =>
      lateAnswer(machine, standIn, "answered-side-question", () => asking.resolve(ANSWER))
    if (order === "before") await answered()
    jest.useRealTimers()
    const next = await start(machine, standIn)
    const answers = next.relay(raw, 1, 2)
    await passUntil("the relay's done", () => answers().includes("done"))
    if (order === "after") await answered()
    expect(standIn.tries).toEqual([expect.objectContaining({ body: ANSWER })])
    expect(next.asked()).toBe(0)
    expect(next.shown).toEqual([...shown])
    expect(await machine.completions()).toEqual([...recorded])
  },
)

test.each([
  [
    "the stopped session",
    "The message was not sent: this session closed before the command ran.",
    "not_sent",
    "refused",
  ],
  [
    "the next one where the process ended first",
    `/compact was not run: ${CODEX_COMMAND_REFUSAL}`,
    "refused",
    "answered-command",
  ],
] as const)(
  "a command that Dispatch accepts after a Codex session's stop is refused once, by %s, and never shown when the session opens again",
  async (by, body, outcome, recorded) => {
    useRowGuard(LATE_ROW_GUARD_MS)
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored", "/compact")
    const held = heldResponses(standIn, "/state")
    const session = await start(machine, held.standIn)
    session.relay(post("/compact"))
    await passUntil("the accept to reach Dispatch", () => held.keys.length === 1)
    const began = Date.now()
    await passThrough(
      "the session's end",
      session.end({ processLives: by === "the stopped session" }),
    )
    expect(Date.now() - began).toBeLessThanOrEqual(1_000)
    expect(standIn.tries).toEqual([])
    if (by === "the stopped session") {
      await lateAnswer(machine, standIn, "refused", held.release)
    }

    jest.useRealTimers()
    const next = await start(machine, standIn)
    const answers = next.relay(post("/compact"), 1, 2)
    await passUntil("the relay's done", () => answers().includes("done"))
    expect(standIn.tries).toEqual([expect.objectContaining({ body, command_outcome: outcome })])
    expect(next.shown).toEqual([])
    expect(await machine.completions()).toEqual([recorded])
  },
)
