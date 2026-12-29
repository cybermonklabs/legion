import { expect, jest, test } from "bun:test"
import { IDEMPOTENCY_KEY_HEADER, legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import {
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import type { OpenHostRecords } from "../src/envoy-channel-server"
import { ANSWER, SESSION, useAnsweringSessions } from "./answering-session"
import { FakeNats, noInterest, recordingClient } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"

const { machineOf, pass, passThrough, passUntil, start } = useAnsweringSessions()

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

/** Keeps each message of the session, and hands over the unanswered ones whenever its relay opens. */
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

type Opening = ReturnType<OpenHostRecords>

async function codexThatOpens(around: (open: () => Opening) => Opening) {
  const machine = await machineOf("Codex")
  const { hostRecords } = machine
  if (hostRecords === undefined || !("open" in hostRecords)) {
    throw new Error("a Codex session opens its own records")
  }
  const { file, open } = hostRecords
  const watched: OpenHostRecords = (request) => around(() => open(request))
  return { ...machine, hostRecords: { file, open: watched } }
}

async function relayedAtOnce(body: string) {
  const asked = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const machine = await codexThatOpens(async (open) => {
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

async function codexWithHeldSave(held: "completion" | "owed", { thenSilent = false } = {}) {
  const order: string[] = []
  const release = Promise.withResolvers<void>()
  const machine = await codexThatOpens(async (open) => {
    const opened = await open()
    if (opened.kind !== "found" || order.length > 0) return opened
    const { records, view } = opened.value
    const append: DeliveryRecords["append"] = async (address, batch) => {
      if (!batch.some(({ kind }) => kind === held)) {
        if (thenSilent && order.length > 0) return await new Promise<never>(() => undefined)
        return await records.append(address, batch)
      }
      order.push("the save began")
      await release.promise
      const saved = await records.append(address, batch)
      order.push(saved.kind)
      return saved
    }
    return { kind: "found", value: { records: { ...records, append }, view } }
  })
  return { machine, order, release: release.resolve }
}

test("a stop of a Codex session waits for an answer whose save is not done, posts it and records it", async () => {
  const { machine, order, release } = await codexWithHeldSave("owed")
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
  const { machine, order, release } = await codexWithHeldSave("owed", { thenSilent: true })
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

  release()
  await turnsUntil("the late save", () => order.length > 1, throughTheLock)
  expect(order[1]).toBe("committed")
  jest.useRealTimers()
  const next = await start(machine, posts.standIn)
  const answers = next.relay(post("/compact"), 1, 2)
  await passUntil("the relay's done", () => answers().includes("done"))
  expect(standIn.tries).toHaveLength(2)
  expect(standIn.tries[1]).toEqual(standIn.tries[0])
  expect(new Set(posts.keys).size).toBe(1)
  expect(await machine.completions()).toEqual(["answered-command"])
})

test("a stop of a Codex session waits for the record of a command that its router just refused", async () => {
  const { machine, order, release } = await codexWithHeldSave("completion")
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

/** Dispatch does what each request to a path that ends in `path` asks, and its response stays on the way until `release`. */
function heldResponses(standIn: DirectReplyStandIn, path: string) {
  const release = Promise.withResolvers<void>()
  const keys: (string | null)[] = []
  const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
    const response = await standIn.fetchImpl(input, init)
    if (new URL(input instanceof Request ? input.url : input).pathname.endsWith(path)) {
      keys.push(new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER))
      await release.promise
    }
    return response
  }) as typeof fetch
  return { keys, release: release.resolve, standIn: { ...standIn, fetchImpl } }
}

const REPLIES_PATH = "/direct-replies"
/** A store that finds its file locked by another session of the process tries again after 5 ms. */
const throughTheLock = { each: () => jest.advanceTimersByTime(5) }

async function recordOf(
  machine: Awaited<ReturnType<typeof machineOf>>,
  kind: string,
): Promise<void> {
  let isRecorded = false
  const reading = (async () => {
    while (!(await machine.completions()).includes(kind)) await turn()
    isRecorded = true
  })()
  await turnsUntil(`the record of ${kind}`, () => isRecorded, throughTheLock)
  await reading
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
  ["before", ["answered-side-question"]],
  ["after", ["passed-over", "answered-side-question"]],
] as const)(
  "a stop of a Codex session does not wait for a side question that still runs, and its late answer, %s the session opens again, is posted once and recorded",
  async (order, recorded) => {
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

    const answered = async () => {
      asking.resolve(ANSWER)
      await turnsUntil("the late answer", () => standIn.tries.length === 1, throughTheLock)
      await recordOf(machine, "answered-side-question")
    }
    if (order === "before") await answered()
    jest.useRealTimers()
    const next = await start(machine, standIn)
    const answers = next.relay(raw, 1, 2)
    await passUntil("the relay's done", () => answers().includes("done"))
    if (order === "after") await answered()
    expect(standIn.tries).toEqual([expect.objectContaining({ body: ANSWER })])
    expect(next.asked()).toBe(0)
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
      held.release()
      await turnsUntil("the late refusal", () => standIn.tries.length === 1, throughTheLock)
      await recordOf(machine, "refused")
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
