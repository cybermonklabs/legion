import { expect, it } from "bun:test"
import { existsSync, readFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import type { EnvoyGapKey, SubscribeInput, SubscribeResult } from "@legion/envoy-client/transport"
import { claudeHostRecordsFile } from "../src/claude-session"
import { startChannelSession } from "../src/envoy-channel-server"
import { replayStateFile } from "../src/replay-state"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  heldNotifier,
  noInterest,
  optionsWithRecords,
  PATHS,
  recordingClient,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"

const scratchState = useScratchState()

const SESSION = "ses_claude"
const DIRECT = legacyAgentSubject(SESSION)
const STREAM = "stream-1"
const CONSUMER = consumerDelivery(SESSION, { streamID: STREAM })

function peerMessage(
  label: string,
  topic: string = DIRECT,
): { readonly raw: string; readonly id: string } {
  const id = `evt-${label}`
  return {
    id,
    raw: JSON.stringify({
      event_id: id,
      source: "agent",
      source_session: "ses_peer",
      topic,
      dedupe_key: `delivery-${label}`,
      issued_at: 1_760_000_000_000,
      payload_summary: `peer message ${label}`,
    }),
  }
}

function listener(answer: (input: SubscribeInput) => SubscribeResult) {
  const registrations: SubscribeInput[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input)
      return answer(input)
    },
  })
  return { client, registrations }
}

interface GapRecord {
  readonly kind: "gap"
  readonly sessionId: string
  readonly payload: {
    readonly gapId: string
    readonly detail: string
  }
}

function isGapRecord(value: unknown): value is GapRecord {
  if (value === null || typeof value !== "object") return false
  if (!("kind" in value) || value.kind !== "gap") return false
  if (!("sessionId" in value) || typeof value.sessionId !== "string") return false
  if (!("payload" in value) || value.payload === null || typeof value.payload !== "object")
    return false
  const p = value.payload
  return (
    "gapId" in p && typeof p.gapId === "string" && "detail" in p && typeof p.detail === "string"
  )
}

async function readAllRecords(directory: string): Promise<unknown[]> {
  const path = claudeHostRecordsFile(directory, SESSION)
  const text = await readFile(path, "utf8")
  return text
    .trim()
    .split("\n")
    .filter((line) => line.length > 0)
    .map((line) => JSON.parse(line) as unknown)
}

function confirmedRegistrations(regs: readonly SubscribeInput[]): SubscribeInput[] {
  return regs.filter((r) => r.delivery.confirmed_gap !== undefined)
}

function confirmedGap(reg: SubscribeInput | undefined): EnvoyGapKey {
  const cg = reg?.delivery.confirmed_gap
  if (cg === undefined) throw new Error("expected confirmed_gap on registration")
  return cg
}

it("records: gap status eventId flows through records delivery at tell time", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  let gap = true
  const { client } = listener(() => {
    const answer = { ...noInterest(), delivery: { ...CONSUMER, gap } }
    gap = false
    return answer
  })
  const session = await startChannelSession(
    optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written at tell time")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.status).toBe(true)
    expect(held.written[0]?.eventId).toMatch(new RegExp(`^retention-gap:${STREAM}:[0-9a-f-]{36}$`))
    held.pending[0]?.resolve()
    await settled()
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("records: unkeyed gap floor lifecycle — same floor suppressed, higher floor told", async () => {
  const directory = scratchState()

  {
    const nats = new FakeNats()
    const held = heldNotifier()
    const { client } = listener(() => ({
      ...noInterest(),
      delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
    }))
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      await waitFor(async () => held.written.length >= 1, "s1: gap told")
      expect(held.written[0]?.eventId).toBe(`retention-gap:${STREAM}:150`)
      held.pending[0]?.resolve()
      await settled()
      session.observe({ kind: "turn-start", turnId: "s1-turn" })
      await settled()
    } finally {
      for (const w of held.pending) w.resolve()
      await session.shutdown()
    }
  }

  {
    const nats = new FakeNats()
    const held = heldNotifier()
    const regs: SubscribeInput[] = []
    const { client } = listener((input) => {
      regs.push(input)
      return { ...noInterest(), delivery: { ...CONSUMER, gap: true, consumer_start: 151 } }
    })
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      await waitFor(async () => regs.length >= 1, "s2: subscribed")
      await waitFor(async () => held.written.length >= 1, "s2: gap retold")
      expect(held.written[0]?.eventId).toBe(`retention-gap:${STREAM}:150`)
      held.pending[0]?.resolve()
      await settled()
      session.observe({ kind: "turn-start", turnId: "s2-turn" })
      await settled()
    } finally {
      for (const w of held.pending) w.resolve()
      await session.shutdown()
    }
  }

  {
    const nats = new FakeNats()
    const held = heldNotifier()
    const regs: SubscribeInput[] = []
    const { client } = listener((input) => {
      regs.push(input)
      return { ...noInterest(), delivery: { ...CONSUMER, gap: true, consumer_start: 151 } }
    })
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      await waitFor(async () => regs.length >= 1, "s3: subscribed")
      await settled()
      expect(held.written).toHaveLength(0)
    } finally {
      for (const w of held.pending) w.resolve()
      await session.shutdown()
    }
  }

  {
    const nats = new FakeNats()
    const held = heldNotifier()
    const regs: SubscribeInput[] = []
    const { client } = listener((input) => {
      regs.push(input)
      return { ...noInterest(), delivery: { ...CONSUMER, gap: true, consumer_start: 201 } }
    })
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      await waitFor(async () => regs.length >= 1, "s4: subscribed")
      await waitFor(async () => held.written.length >= 1, "s4: higher-floor gap told")
      expect(held.written).toHaveLength(1)
      expect(held.written[0]?.eventId).toBe(`retention-gap:${STREAM}:200`)
      held.pending[0]?.resolve()
      await settled()
      session.observe({ kind: "turn-start", turnId: "s4-turn" })
      await settled()
      expect(held.written).toHaveLength(1)
    } finally {
      for (const w of held.pending) w.resolve()
      await session.shutdown()
    }
  }
})

it("records: durable gap with gap_key — stable identity, confirmed_gap, and stored record", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const GAP_KEY: EnvoyGapKey = { stream_id: STREAM, sequence: 150 }
  const expectedGapId = JSON.stringify([STREAM, 150])
  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151, gap_key: GAP_KEY },
  }))
  const session = await startChannelSession(
    optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "durable gap notification written")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.identity?.eventId).toBe(`gap:${expectedGapId}`)
    held.pending[0]?.resolve()
    await waitFor(
      async () => confirmedRegistrations(registrations).length >= 1,
      "confirmed_gap registration",
    )
    const cg = confirmedGap(confirmedRegistrations(registrations)[0])
    expect(cg.stream_id).toBe(STREAM)
    expect(cg.sequence).toBe(150)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }

  const records = await readAllRecords(directory)
  const gapRecords = records.filter(isGapRecord)
  expect(gapRecords).toHaveLength(1)
  expect(gapRecords[0]?.payload.gapId).toBe(expectedGapId)
  expect(gapRecords[0]?.payload.detail).toContain("72 hours")
  expect(gapRecords[0]?.sessionId).toBe(SESSION)
})

it("records: same gap_key suppressed via stored record; new key fires on separate restart", async () => {
  const directory = scratchState()
  const GAP_KEY_A: EnvoyGapKey = { stream_id: STREAM, sequence: 150 }
  const GAP_KEY_B: EnvoyGapKey = { stream_id: STREAM, sequence: 250 }
  const expectedGapIdA = JSON.stringify([STREAM, 150])
  const expectedGapIdB = JSON.stringify([STREAM, 250])

  {
    const nats = new FakeNats()
    const held = heldNotifier()
    const { client, registrations } = listener(() => ({
      ...noInterest(),
      delivery: { ...CONSUMER, gap: true, consumer_start: 151, gap_key: GAP_KEY_A },
    }))
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      await waitFor(async () => held.written.length >= 1, "s1: gap A notified")
      expect(held.written[0]?.identity?.eventId).toBe(`gap:${expectedGapIdA}`)
      held.pending[0]?.resolve()
      await waitFor(
        async () => confirmedRegistrations(registrations).length >= 1,
        "s1: confirmed_gap A registration",
      )
      const cg = confirmedGap(confirmedRegistrations(registrations)[0])
      expect(cg.stream_id).toBe(STREAM)
      expect(cg.sequence).toBe(150)
    } finally {
      for (const w of held.pending) w.resolve()
      await session.shutdown()
    }
  }

  const recordsAfterS1 = await readAllRecords(directory)
  const gapsAfterS1 = recordsAfterS1.filter(isGapRecord)
  expect(gapsAfterS1).toHaveLength(1)
  expect(gapsAfterS1[0]?.payload.gapId).toBe(expectedGapIdA)

  {
    const nats = new FakeNats()
    const held = heldNotifier()
    const regs: SubscribeInput[] = []
    const { client } = listener((input) => {
      regs.push(input)
      return {
        ...noInterest(),
        delivery: { ...CONSUMER, gap: true, consumer_start: 151, gap_key: GAP_KEY_A },
      }
    })
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      await waitFor(
        async () => confirmedRegistrations(regs).length >= 1,
        "s2: confirmed_gap A registration (suppressed path)",
      )
      const cg = confirmedGap(confirmedRegistrations(regs)[0])
      expect(cg.stream_id).toBe(STREAM)
      expect(cg.sequence).toBe(150)
      expect(held.written).toHaveLength(0)
    } finally {
      for (const w of held.pending) w.resolve()
      await session.shutdown()
    }
  }

  const recordsAfterS2 = await readAllRecords(directory)
  const gapsAfterS2 = recordsAfterS2.filter(isGapRecord)
  expect(gapsAfterS2).toHaveLength(1)
  expect(gapsAfterS2[0]?.payload.gapId).toBe(expectedGapIdA)

  {
    const nats = new FakeNats()
    const held = heldNotifier()
    const regs: SubscribeInput[] = []
    const { client } = listener((input) => {
      regs.push(input)
      return {
        ...noInterest(),
        delivery: { ...CONSUMER, gap: true, consumer_start: 251, gap_key: GAP_KEY_B },
      }
    })
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      await waitFor(async () => held.written.length >= 1, "s3: gap B notified")
      expect(held.written).toHaveLength(1)
      expect(held.written[0]?.identity?.eventId).toBe(`gap:${expectedGapIdB}`)
      held.pending[0]?.resolve()
      await waitFor(
        async () => confirmedRegistrations(regs).length >= 1,
        "s3: confirmed_gap B registration",
      )
      const cg = confirmedGap(confirmedRegistrations(regs)[0])
      expect(cg.stream_id).toBe(STREAM)
      expect(cg.sequence).toBe(250)
    } finally {
      for (const w of held.pending) w.resolve()
      await session.shutdown()
    }
  }

  const recordsAfterS3 = await readAllRecords(directory)
  const gapsAfterS3 = recordsAfterS3.filter(isGapRecord)
  expect(gapsAfterS3).toHaveLength(2)
  const gapIds = gapsAfterS3.map((r) => r.payload.gapId)
  expect(gapIds).toContain(expectedGapIdA)
  expect(gapIds).toContain(expectedGapIdB)
})

it("records: causal message after gap floor is delivered", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  let gap = true
  const { client } = listener(() => {
    const answer = { ...noInterest(), delivery: { ...CONSUMER, gap, consumer_start: 151 } }
    gap = false
    return answer
  })
  const session = await startChannelSession(
    optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written")
    held.pending[0]?.resolve()
    await settled()
    session.observe({ kind: "turn-start", turnId: "initial-turn" })
    await settled()
    const message = peerMessage("after-gap-floor")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 160,
      raw: message.raw,
      reply: "_INBOX.causal",
    })
    await waitFor(async () => {
      for (const write of held.pending) write.resolve()
      return nats.repliesOn("_INBOX.causal").includes("done")
    }, "causal message done")
    const messageWrites = held.written.filter((w) => w.eventId === message.id)
    expect(messageWrites).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

for (const [path, optionsOn] of PATHS) {
  it(`a frame's waiting gap is on disk at receipt (${path})`, async () => {
    const directory = scratchState()
    const file =
      path === "with records"
        ? claudeHostRecordsFile(directory, SESSION)
        : replayStateFile(directory, SESSION)
    const reply = "_INBOX.gap-at-receipt"
    const snapshots: string[] = []
    class InspectReceipt extends FakeNats {
      override publish(subject: string, data: Uint8Array) {
        if (subject === reply && new TextDecoder().decode(data) === "received") {
          snapshots.push(existsSync(file) ? readFileSync(file, "utf8") : "")
        }
        super.publish(subject, data)
      }
    }
    const nats = new InspectReceipt()
    const held = heldNotifier()
    const { client } = listener(() => ({
      ...noInterest(),
      delivery: { ...CONSUMER, consumer_start: 101 },
    }))
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: held.notifier,
        client,
      }),
    )
    try {
      nats.emitRelay(SESSION, {
        subject: DIRECT,
        seq: 107,
        raw: peerMessage("held").raw,
        reply,
        gap: true,
      })
      await waitFor(async () => snapshots.length > 0, "the gap receipt")
      expect(snapshots).toHaveLength(1)
      expect(snapshots[0]).toContain('"waiting_gap"')
      expect(snapshots[0]).toContain(`retention-gap:${STREAM}:106`)
    } finally {
      for (const write of held.pending) write.resolve()
      await session.shutdown()
    }
  })
}
