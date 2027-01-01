import { expect, spyOn, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { hostRecord } from "@legion/envoy-client/host/records"
import {
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { span, until } from "@legion/test-fixtures/wait"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import { ANSWER, SESSION, useAnsweringSessions } from "./answering-session"
import { FakeNats, noInterest, recordingClient } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"

const {
  clock,
  gate,
  heldResponses,
  machineOf,
  machineThatOpens,
  machineWithHeldSave,
  machineWithLockHolder,
  start,
  stored,
  waitThrough,
  waitUntil,
} = useAnsweringSessions()

const post = (body: string, mode: "steer" | "btw" = "steer"): string =>
  personPostFrame({
    session: SESSION,
    eventId: "evt-first",
    postId: DIRECT_POST,
    body,
    mode,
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
    this.stored.push(
      JSON.stringify({
        event_id: `evt-${label}`,
        source: "agent",
        source_session: "ses_peer",
        topic: legacyAgentSubject(SESSION),
        dedupe_key: `delivery-${label}`,
        issued_at: Date.now(),
        payload_summary: `peer message ${label}`,
      }),
    )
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
  const release = gate()
  const machine = await machineThatOpens("Codex", async (open) => {
    asked.resolve()
    await release.promise
    return await open()
  })
  const standIn = directReplyStandIn(() => "stored", body)
  const nats = new RelayedOnSubscribe(post(body))
  const starting = start(machine, standIn, { nats })
  await waitThrough("the session to open its records", asked.promise)
  expect(nats.subscriptions.has(deliverSubject(SESSION))).toBe(false)
  release.resolve()
  return { machine, nats, session: await starting, standIn }
}

test("a message relayed the moment a starting Codex session takes its relay subject is the person's own turn", async () => {
  const { nats, session } = await relayedAtOnce("Ship it.")
  await waitUntil("the turn", () => session.shown.length > 0)
  expect(session.shown).toEqual([{ as: "turn", text: "Ship it." }])
  expect(nats.repliesOn("_INBOX.first")).not.toContain("nak")
})

test("a slash command relayed the moment a starting Codex session takes its relay subject is refused on Dispatch and is no card", async () => {
  const { machine, nats, session, standIn } = await relayedAtOnce("/usage")
  await waitUntil("the relay's done", () => nats.repliesOn("_INBOX.first").includes("done"))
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
  await waitUntil("the failed registration", () => reads > 1 && retries.length > 0)
  expect(nats.subscriptions.has(deliverSubject(SESSION))).toBe(false)
  expect(session.shown).toEqual([])

  isAnswering = true
  retries[0]?.()
  await waitUntil("both messages", () => session.shown.length === 2)
  nats.handOver()
  await waitUntil("the answers to the repeats", () =>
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
  await waitUntil("the save of the answer", () => order.length > 0)
  const ending = session.stop()
  await clock().armed("save at stop", {
    owner: `${session.scope}/answer:${DIRECT_POST}`,
    due: ending.startedAt + 1_000,
  })
  await ending.advanceTo(ending.startedAt + 900)
  expect({ isEnded: ending.isEnded(), tries: standIn.tries }).toEqual({ isEnded: false, tries: [] })

  release()
  await ending.finish()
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
  await waitUntil("the save of the answer", () => order.length > 0)
  const ending = session.stop()
  await ending.advanceTo(ending.startedAt + 1_000)
  await waitUntil("the post after the save bound", () => standIn.tries.length === 1)
  await ending.advanceTo(ending.startedAt + 3_000)
  const elapsed = (await ending.joined()) - ending.startedAt
  expect(standIn.tries).toHaveLength(1)
  expect(elapsed).toBeLessThanOrEqual(3_000)
  release()
  await waitUntil("the late save", () => order.length > 1)
  expect(order[1]).toBe("committed")
  const next = await start(machine, posts.standIn)
  const answers = next.relay(post("/compact"), 1, 2)
  await waitUntil("the relay's done", () => answers().includes("done"))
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
  await waitUntil("the save of the refused command", () => order.length > 0)
  expect(standIn.tries).toHaveLength(1)

  const ending = session.stop({ onEnd: () => order.push("stopped") })
  await waitUntil("the relay to close", () => nats.unsubscribed.includes(deliverSubject(SESSION)))
  await ending.advanceTo(ending.startedAt + 2_000)
  expect(order).toEqual(["the save began"])
  release()
  await waitUntil("the save", () => order.length > 1)
  await ending.finish()

  expect(order).toEqual(["the save began", "committed", "stopped"])
  expect(await machine.completions()).toEqual(["answered-command"])
})

const REPLIES_PATH = "/direct-replies"

async function lateAnswer(
  { completions }: Awaited<ReturnType<typeof machineOf>>,
  { tries }: DirectReplyStandIn,
  recorded: string,
  release: () => void,
): Promise<void> {
  release()
  await waitUntil("the late answer", () => tries.length === 1)
  await waitUntil(`the record of ${recorded}`, async () => (await completions()).includes(recorded))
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
    await waitUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    const ending = session.stop()
    await ending.advanceTo(ending.startedAt + 2_000)
    expect(ending.isEnded(), "the stop ended before Dispatch had confirmed the answer").toBe(false)
    expect(await machine.completions()).toEqual([])

    held.release()
    await ending.finish()
    expect(await machine.completions()).toEqual([recorded])
    expect(standIn.tries).toHaveLength(1)
  })

  test(`a stop of a Codex session ends after 3 s though Dispatch does not confirm ${answer}, and the next session sends the same one`, async () => {
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored", body)
    const held = heldResponses(standIn, REPLIES_PATH)
    const session = await start(machine, held.standIn)
    session.relay(raw)
    await waitUntil("the answer to reach Dispatch", () => held.keys.length === 1)
    const ending = session.stop()
    await ending.advanceTo(ending.startedAt + 2_999)
    expect(ending.isEnded(), "the stop ended before its 3 s").toBe(false)
    await ending.advanceTo(ending.startedAt + 3_000)
    expect((await ending.joined()) - ending.startedAt).toBe(3_000)
    expect(await machine.completions()).toEqual([])

    const second = heldResponses(standIn, REPLIES_PATH)
    second.release()
    const next = await start(machine, second.standIn)
    const answers = next.relay(raw, 1, 2)
    await waitUntil("the relay's done", () => answers().includes("done"))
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
    const raw = post("what blocks it?", "btw")
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored")
    const asking = gate("")
    const session = await start(machine, standIn, { ask: () => asking.promise })
    session.relay(raw)
    await waitUntil("the question to be asked", () => session.asked() === 1)
    const ending = session.stop({ processLives: true })
    await ending.advanceTo(ending.startedAt + 1_000)
    expect((await ending.joined()) - ending.startedAt).toBeLessThanOrEqual(1_000)
    expect(standIn.tries).toEqual([])

    const answered = () =>
      lateAnswer(machine, standIn, "answered-side-question", () => asking.resolve(ANSWER))
    if (order === "before") await answered()
    const next = await start(machine, standIn)
    const answers = next.relay(raw, 1, 2)
    await waitUntil("the relay's done", () => answers().includes("done"))
    if (order === "after") await answered()
    expect(standIn.tries).toEqual([expect.objectContaining({ body: ANSWER })])
    expect(next.asked()).toBe(0)
    expect(next.shown).toEqual([...shown])
    expect(await machine.completions()).toEqual([...recorded])
  },
)

test("a Codex session that opens again ends after the save of the relay position of its replayed late side question waited for the records lock", async () => {
  const raw = post("what blocks it?", "btw")
  const { machine, holdLockBefore, lockWaits } = await machineWithLockHolder("Codex")
  const standIn = directReplyStandIn(() => "stored")
  const asking = gate("")
  const session = await start(machine, standIn, { ask: () => asking.promise })
  session.relay(raw)
  await waitUntil("the question to be asked", () => session.asked() === 1)
  await session.end({ processLives: true })
  await lateAnswer(machine, standIn, "answered-side-question", () => asking.resolve(ANSWER))
  const next = await start(machine, standIn)
  const positions = (await machine.kinds()).filter((kind) => kind === "relay-position").length
  const lock = holdLockBefore("relay-position")
  const answers = next.relay(raw, 1, 2)
  await waitUntil("the relay's done", () => answers().includes("done"))
  await waitThrough("the records lock to be held", lock.held)
  await waitUntil(
    "the save of the relay position to wait for the records lock",
    () => lockWaits() > 0,
  )
  await waitThrough("the records lock to be free", lock.release())
  await until(
    "the save of the relay position",
    async () =>
      (await machine.kinds()).filter((kind) => kind === "relay-position").length > positions,
  )
  await next.end()
  expect(next.asked()).toBe(0)
  expect(next.shown).toEqual([])
  expect(standIn.tries).toEqual([expect.objectContaining({ body: ANSWER })])
  expect(await machine.completions()).toEqual(["answered-side-question"])
})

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
    const machine = await machineOf("Codex")
    const standIn = directReplyStandIn(() => "stored", "/compact")
    const held = heldResponses(standIn, "/state")
    const session = await start(machine, held.standIn)
    session.relay(post("/compact"))
    await waitUntil("the accept to reach Dispatch", () => held.keys.length === 1)
    const ending = session.stop({ processLives: by === "the stopped session" })
    await ending.advanceTo(ending.startedAt + 1_000)
    expect((await ending.joined()) - ending.startedAt).toBeLessThanOrEqual(1_000)
    expect(standIn.tries).toEqual([])

    if (by === "the stopped session") {
      await lateAnswer(machine, standIn, "refused", held.release)
    }
    const next = await start(machine, standIn)
    const answers = next.relay(post("/compact"), 1, 2)
    await waitUntil("the relay's done", () => answers().includes("done"))
    expect(standIn.tries).toEqual([expect.objectContaining({ body, command_outcome: outcome })])
    expect(next.shown).toEqual([])
    expect(await machine.completions()).toEqual([recorded])
  },
)

const SIDE_QUESTION = "what blocks it?"
const BINDING = { sessionId: SESSION, journalId: SESSION }

test("a Codex stop's three-second deadline excludes real time waiting for a locked record read", async () => {
  const { machine, holdLockNow, openedRecords } = await machineWithLockHolder("Codex")
  const held = heldResponses(
    directReplyStandIn(() => "stored", SIDE_QUESTION),
    REPLIES_PATH,
  )
  const session = await start(machine, held.standIn)
  session.relay(post(SIDE_QUESTION, "btw"))
  await waitUntil("the answer to reach Dispatch", () => held.keys.length === 1)

  const lock = await holdLockNow()
  const ending = session.stop()
  const mark = stored().mark()
  const reading = openedRecords().read(BINDING)
  void reading.catch(() => undefined)
  const read = stored()
    .active()
    .find(({ began, name }) => began > mark && name === "read")
  const moving = ending.advanceTo(ending.startedAt + 2_999)
  void moving.catch(() => undefined)
  try {
    if (read === undefined) throw new Error("the locked read was not tracked")
    await waitUntil(
      "the clock to wait for the locked record read",
      () =>
        clock().waiting().startsWith("store calls:") &&
        clock().waiting().includes("read") &&
        stored().lockTries(read.id) > 0,
    )
    await span(3_100, "hold the record lock longer than the manual stop deadline")
  } finally {
    await lock.release()
    await waitThrough("the locked record read to finish", reading)
    await waitThrough("the clock to reach one millisecond before the deadline", moving)
  }
  expect(ending.isEnded(), "the locked read must not spend the stop's manual deadline").toBe(false)
  expect(clock().now() - ending.startedAt, "real lock time must not advance the clock").toBe(2_999)
  expect((await reading).kind).toBe("found")
  await ending.advanceTo(ending.startedAt + 3_000)
  expect((await ending.joined()) - ending.startedAt).toBe(3_000)
})

test("a Codex stop's clock stays still while a real record append retries the lock", async () => {
  const { machine, holdLockNow, openedRecords } = await machineWithLockHolder("Codex")
  const held = heldResponses(
    directReplyStandIn(() => "stored", SIDE_QUESTION),
    REPLIES_PATH,
  )
  const session = await start(machine, held.standIn)
  session.relay(post(SIDE_QUESTION, "btw"))
  await waitUntil("the answer to reach Dispatch", () => held.keys.length === 1)

  const record = hostRecord(
    BINDING,
    "relay-position",
    { consumer: "locked-append", sequence: 1 },
    1,
  )
  const lock = await holdLockNow()
  const records = openedRecords()
  const mark = stored().mark()
  const appending = records.append(BINDING, [record])
  void appending.catch(() => undefined)
  const append = stored()
    .active()
    .find(({ began, name }) => began > mark && name === "append")
  if (append === undefined) throw new Error("the locked append was not tracked")
  await waitUntil(
    "the append's first lock acquisition attempt",
    () => stored().lockTries(append.id) >= 1,
  )
  const firstTries = stored().lockTries(append.id)
  const ending = session.stop()
  const moving = ending.advanceTo(ending.startedAt + 2_999)
  let moveSettled = false
  const markMoveSettled = () => {
    moveSettled = true
  }
  void moving.then(markMoveSettled, markMoveSettled)
  try {
    await waitUntil(
      "another append lock try while the clock waits, or the drive to settle",
      () =>
        moveSettled ||
        (clock().waiting().startsWith("store calls:") &&
          clock().waiting().includes("append") &&
          stored().lockTries(append.id) > firstTries),
    )
    if (moveSettled) await moving
    expect(moveSettled, "the clock drive settled while the append waited for the record lock").toBe(
      false,
    )
    expect(clock().now(), "manual time moved while the append waited for the record lock").toBe(
      ending.startedAt,
    )
    expect(
      stored().lockTries(append.id),
      "the real append retried while the clock waited",
    ).toBeGreaterThan(firstTries)
  } finally {
    await lock.release()
    await waitThrough("the clock drive after the append unlocks", moving)
  }
  expect((await waitThrough("the locked append to commit", appending)).kind).toBe("committed")
  const readBack = await waitThrough("the locked append to be readable", records.read(BINDING))
  expect(readBack.kind === "found" && readBack.value.relayPositions.get("locked-append")).toBe(1)
  expect(ending.isEnded(), "the stop ended before its 3 s").toBe(false)
  await ending.advanceTo(ending.startedAt + 3_000)
  expect((await ending.joined()) - ending.startedAt).toBe(3_000)
})

async function stopWithSideQuestion(session: {
  readonly scope: string
  asked(): number
  relay(raw: string): unknown
  end(options: { readonly processLives: true }): Promise<void>
}) {
  session.relay(post(SIDE_QUESTION, "btw"))
  await waitUntil("the question to be asked", () => session.asked() === 1)
  await session.end({ processLives: true })
  return await clock().armed("late answers", { owner: `${session.scope}/late close` })
}

test("a Codex session joins its deferred records close when the unanswered side question expires", async () => {
  const machine = await machineOf("Codex")
  const standIn = directReplyStandIn(() => "stored")
  const asking = Promise.withResolvers<string>()
  try {
    const session = await start(machine, standIn, { ask: () => asking.promise })
    const timer = await stopWithSideQuestion(session)
    let closeSettled = false
    const markClosed = () => {
      closeSettled = true
    }
    void session.recordsClosed().then(markClosed, markClosed)

    await clock().advance(timer.due - 1)
    expect(closeSettled, "records closed before the late answer expired").toBe(false)
    await session.joinClose()
    expect(closeSettled, "the owned records close settled at expiry").toBe(true)
    expect(clock().now(), "the close joined at its late-answer deadline").toBe(timer.due)
    expect(standIn.tries).toEqual([])
  } finally {
    asking.resolve(ANSWER)
  }
})

test("a Codex session joins its deferred records close after the answer cancels the expiry timer", async () => {
  const machine = await machineOf("Codex")
  const standIn = directReplyStandIn(() => "stored")
  const asking = gate("")
  const session = await start(machine, standIn, { ask: () => asking.promise })
  const timer = await stopWithSideQuestion(session)

  await lateAnswer(machine, standIn, "answered-side-question", () => asking.resolve(ANSWER))
  await waitThrough("the records to close after the answer arrives", session.recordsClosed())
  expect(clock().pending()).not.toContain(timer)
  const beforeJoin = clock().now()
  await session.joinClose()
  expect(clock().now(), "joining an already closed session must leave time still").toBe(beforeJoin)
})

test("a Codex session propagates and logs a deferred records close failure once", async () => {
  const machine = await machineOf("Codex")
  const standIn = directReplyStandIn(() => "stored")
  const failure = new Error("the deferred records close failed")
  const asking = Promise.withResolvers<string>()
  const stderr = spyOn(process.stderr, "write")
  try {
    const session = await start(machine, standIn, {
      ask: () => asking.promise,
      closeRuntime: async (close) => {
        await close()
        throw failure
      },
    })
    const timer = await stopWithSideQuestion(session)

    await expect(session.joinClose()).rejects.toBe(failure)
    expect(clock().now(), "the failed close joined at its late-answer deadline").toBe(timer.due)
    const message = `envoy-channel: the session's records did not close — ${failure.message}\n`
    expect(stderr.mock.calls.filter(([line]) => String(line).includes(failure.message))).toEqual([
      [message],
    ])
  } finally {
    asking.resolve(ANSWER)
    stderr.mockRestore()
  }
})

test("two Codex sessions on one clock each join their own deferred records close", async () => {
  const standIn = directReplyStandIn(() => "stored")
  const firstMachine = await machineOf("Codex")
  const firstAsk = gate("")
  const secondAsk = Promise.withResolvers<string>()
  const closeStarted = Promise.withResolvers<void>()
  const releaseClose = gate()
  try {
    const first = await start(firstMachine, standIn, {
      ask: () => firstAsk.promise,
      closeRuntime: async (close) => {
        await close()
        closeStarted.resolve()
        await releaseClose.promise
      },
    })
    const firstTimer = await stopWithSideQuestion(first)
    await clock().advance(clock().now() + 1)
    const second = await start(await machineOf("Codex"), standIn, {
      ask: () => secondAsk.promise,
    })
    const secondTimer = await stopWithSideQuestion(second)
    expect(secondTimer.due).toBeGreaterThan(firstTimer.due)

    await lateAnswer(firstMachine, standIn, "answered-side-question", () =>
      firstAsk.resolve(ANSWER),
    )
    await waitThrough("the first records close to wait for release", closeStarted.promise)
    expect(clock().pending()).not.toContain(firstTimer)
    const beforeJoin = clock().now()
    const mark = clock().mark()
    const joined = first.joinClose()
    void joined.catch(() => undefined)
    try {
      await waitUntil(
        "the first close to wait in real time or the second timer to fire",
        () =>
          clock().waiting() === `owner ${first.scope}/late close: a real step` ||
          clock().since(mark).fired.includes(secondTimer),
      )
      expect(clock().pending(), "joining the first close fired the second close's timer").toContain(
        secondTimer,
      )
      expect(clock().now(), "joining the first close moved time before its real work ended").toBe(
        beforeJoin,
      )
    } finally {
      releaseClose.resolve()
      await waitThrough("the first session to join its close", joined)
    }

    await second.joinClose()
    expect(clock().now(), "the second close joined at its own late-answer deadline").toBe(
      secondTimer.due,
    )
    expect(
      clock()
        .since(mark)
        .fired.filter(({ name }) => name === "late answers"),
    ).toEqual([secondTimer])
    expect(standIn.tries).toEqual([expect.objectContaining({ body: ANSWER })])
  } finally {
    secondAsk.resolve(ANSWER)
  }
})
