import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { EnvoyApiError } from "@legion/envoy-client/transport"
import type { TurnAskGate } from "@legion/pi-shared/turn-ask"
import { startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  FakeNotifier,
  noInterest,
  recordingClient,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()
const SESSION = "ses_claude"
const DIRECT = legacyAgentSubject(SESSION)
const CONSUMER = consumerDelivery(SESSION, { streamID: "stream-1" })
const HELD = ["received", "refused:startup_deferral", "nak"]

function peerMessage(label: string): string {
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_session: "ses_peer",
    topic: DIRECT,
    dedupe_key: `delivery-${label}`,
    issued_at: 1_760_000_000_000,
    payload_summary: `peer message ${label}`,
  })
}

async function claudeSession(turnAsk: (() => TurnAskGate | undefined) | undefined) {
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const client = recordingClient([], {
    subscribe: async () => ({ ...noInterest(), delivery: CONSUMER }),
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      client,
      ...(turnAsk === undefined ? {} : { turnAsk }),
    }),
  )
  let inboxes = 0
  const deliver = async (seq: number, label: string, delivered: number): Promise<string[]> => {
    inboxes += 1
    const reply = `_INBOX.${label}.${inboxes}`
    nats.emitRelay(SESSION, { subject: DIRECT, seq, raw: peerMessage(label), reply, delivered })
    await waitFor(
      async () => nats.repliesOn(reply).some((answer) => answer === "done" || answer === "nak"),
      `the answer to delivery ${delivered} of ${label}`,
    )
    return nats.repliesOn(reply)
  }
  const shown = (label: string): number =>
    notifier.notifications.filter((written) => written.eventId === `evt-${label}`).length
  return { session, deliver, shown }
}

function daemon(answer: (count: number) => Promise<boolean>) {
  const asks: string[] = []
  const forgets: string[] = []
  const gate: TurnAskGate = {
    session: SESSION,
    askTurn: (ask) => {
      asks.push(ask)
      return answer(asks.length)
    },
    forgetTurn: async (ask) => {
      forgets.push(ask)
    },
  }
  return { asks, forgets, gate }
}

test("C1: a pane with no Legion claim and daemon client shows the frame at once and asks nothing", async () => {
  const { session, deliver, shown } = await claudeSession(() => undefined)
  try {
    expect(await deliver(1, "unclaimed", 1)).toEqual(["received", "done"])
    expect(shown("unclaimed")).toBe(1)
  } finally {
    await session.shutdown()
  }
})

for (const released of [true, false]) {
  test(`P3: a frame the daemon holds ${released ? "is shown once when released, and a later copy is not shown again" : "and never releases is never shown"}`, async () => {
    const model = daemon(async (count) => released && count > 2)
    const { session, deliver, shown } = await claudeSession(() => model.gate)
    try {
      const replies: string[][] = []
      for (const delivered of [1, 2, 3, 4]) replies.push(await deliver(1, "held", delivered))
      if (released) {
        expect(replies.slice(0, 2)).toEqual([HELD, HELD])
        expect(replies[2]).toEqual([
          "received",
          expect.stringMatching(/^refusal:taken:\d+:\d+:2:startup_deferral$/),
          "done",
        ])
        expect(replies[3]).toEqual(["received", "done"])
        expect(shown("held")).toBe(1)
      } else {
        expect(replies).toEqual([HELD, HELD, HELD, HELD])
        expect(shown("held")).toBe(0)
      }
    } finally {
      await session.shutdown()
    }
  })
}

test("C4: while the daemon is unreachable the frame is held and the ask forgotten, and it is shown once when the daemon answers", async () => {
  let reachable = false
  const model = daemon(async () => {
    if (!reachable) throw new Error("Unable to connect")
    return true
  })
  const { session, deliver, shown } = await claudeSession(() => model.gate)
  try {
    for (const delivered of [1, 2, 3]) expect(await deliver(1, "outage", delivered)).toEqual(HELD)
    reachable = true
    expect((await deliver(1, "outage", 4)).at(-1)).toBe("done")
    expect((await deliver(1, "outage", 5)).at(-1)).toBe("done")
    await waitFor(async () => model.forgets.length === 3, "the three forgets")
    expect(shown("outage")).toBe(1)
    expect(model.asks).toEqual(["evt-outage", "evt-outage", "evt-outage", "evt-outage"])
  } finally {
    await session.shutdown()
  }
})

test("an outage notice that would wake the session asks the daemon first: a held one is shown with no turn, and an allowed one wakes the session", async () => {
  let allow = false
  const model = daemon(async () => allow)
  let refusing = true
  const notifier = new FakeNotifier()
  const client = recordingClient([], {
    subscribe: async () => {
      if (!refusing) return { ...noInterest(), delivery: CONSUMER }
      throw new EnvoyApiError({
        method: "POST",
        url: "http://127.0.0.1:4000/v1/interests/subscribe",
        status: 503,
        responseBody: JSON.stringify({
          error: "the repositories of PRIV's issues could not be read",
          reason: "repositories_unknown",
        }),
      })
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: new FakeNats(),
      notifier,
      client,
      heartbeatMs: 10,
      turnAsk: () => model.gate,
    }),
  )
  const notices = () => notifier.notifications.filter((written) => written.eventId === undefined)
  try {
    await waitFor(async () => notices().length === 1, "the notice that GitHub topics are withheld")
    expect(notices()[0]?.content).toContain("Envoy GitHub topics withheld")
    expect(notices()[0]?.status).toBe(true)
    allow = true
    refusing = false
    await waitFor(async () => notices().length === 2, "the notice that they are followed again")
    expect(notices()[1]?.content).toContain("Envoy GitHub topics followed again")
    expect(notices()[1]?.status).toBeUndefined()
    expect(model.asks).toEqual([
      expect.stringMatching(/^outage:/),
      expect.stringMatching(/^outage:/),
    ])
    expect(new Set(model.asks).size).toBe(2)
    expect(model.forgets).toEqual([])
  } finally {
    await session.shutdown()
  }
})
