import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { DIRECT_POST, directReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import type { OpenHostRecords } from "../src/envoy-channel-server"
import { SESSION, useAnsweringSessions } from "./answering-session"
import { FakeNats, noInterest, recordingClient } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"

const { machineOf, passThrough, passUntil, start } = useAnsweringSessions()

const post = (body: string): string =>
  personPostFrame({
    session: SESSION,
    eventId: "evt-first",
    postId: DIRECT_POST,
    body,
    mode: "steer",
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

test("a stop of a Codex session waits for the record of a command that its router just refused", async () => {
  const order: string[] = []
  const release = Promise.withResolvers<void>()
  const machine = await codexThatOpens(async (open) => {
    const opened = await open()
    if (opened.kind !== "found") return opened
    const { records, view } = opened.value
    const append: DeliveryRecords["append"] = async (address, batch) => {
      if (!batch.some(({ kind }) => kind === "completion")) {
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
  release.resolve()
  await turnsUntil("the save", () => order.length > 1)
  await passThrough("the session's end", stopped)

  expect(order).toEqual(["the save began", "committed", "stopped"])
  expect(await machine.completions()).toEqual(["answered-command"])
})
