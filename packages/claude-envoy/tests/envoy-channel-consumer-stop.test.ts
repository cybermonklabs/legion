import { expect, spyOn, test } from "bun:test"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { manualClock } from "@legion/envoy-client/test/manual-clock"
import { EnvoyApiError, type SubscribeInput } from "@legion/envoy-client/transport"
import { settled } from "@legion/test-fixtures/wait"
import { startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  heldNotifier,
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
const RELAY = deliverSubject(SESSION)

test("a heartbeat that runs after the session's shutdown closed its relay tells the session nothing", async () => {
  const clock = manualClock({ start: 0 })
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const reconciled = Promise.withResolvers<void>()
  let hold: PromiseWithResolvers<void> | undefined
  const registrations: SubscribeInput[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input)
      const gate = hold
      if (gate !== undefined) await gate.promise
      return noInterest(input.sessionID)
    },
    getInterest: async (sessionID) => {
      if (registrations.length >= 2) reconciled.resolve()
      return noInterest(sessionID)
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
      heartbeatClock: clock,
    }),
  )
  const notices = () => notifier.written.filter((written) => written.eventId === undefined)
  try {
    await clock.advance(10)
    await settled("the first heartbeat to reconcile its accepted registration", reconciled.promise)
    expect(notices()).toEqual([])

    hold = Promise.withResolvers<void>()
    const asked = registrations.length
    const following = session.follow(["notifications.team.r24-shutdown"])
    await waitFor(async () => registrations.length > asked, "the held registration")
    await clock.advance(clock.now() + 60)
    expect(nats.liveSubscriptions(RELAY)).toBe(1)

    const stopping = session.shutdown()
    const subscriptionsAtStop = nats.liveSubscriptions(RELAY)
    hold.resolve()
    await following.catch(() => [])
    await stopping
    for (const write of notifier.pending) write.resolve()

    expect(subscriptionsAtStop).toBe(0)
    expect(notices().map((written) => written.content)).toEqual([])
  } finally {
    hold?.resolve()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("control: a heartbeat that runs after the connection closed the relay with no shutdown begun tells the session its inbound is unavailable", async () => {
  const clock = manualClock({ start: 0 })
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const reconciled = Promise.withResolvers<void>()
  let hold: PromiseWithResolvers<void> | undefined
  const registrations: SubscribeInput[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input)
      const gate = hold
      if (gate !== undefined) await gate.promise
      return noInterest(input.sessionID)
    },
    getInterest: async (sessionID) => {
      if (registrations.length >= 2) reconciled.resolve()
      return noInterest(sessionID)
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
      heartbeatClock: clock,
    }),
  )
  const notices = () => notifier.written.filter((written) => written.eventId === undefined)
  const stderr = spyOn(process.stderr, "write")
  try {
    await clock.advance(10)
    await settled("the first heartbeat to reconcile its accepted registration", reconciled.promise)
    expect(notices()).toEqual([])

    hold = Promise.withResolvers<void>()
    const asked = registrations.length
    const following = session.follow(["notifications.team.r24-no-shutdown"])
    await waitFor(async () => registrations.length > asked, "the held registration")
    await clock.advance(clock.now() + 60)
    expect(nats.liveSubscriptions(RELAY)).toBe(1)

    await nats.closeForGood()
    expect(nats.liveSubscriptions(RELAY)).toBe(0)
    hold.resolve()
    await following.catch(() => [])
    await waitFor(
      async () => {
        for (const write of notifier.pending) write.resolve()
        return (
          notices().length > 0 &&
          stderr.mock.calls.some(([chunk]) =>
            String(chunk).includes("registry heartbeat failed (this session holds no relay subject"),
          )
        )
      },
      "the heartbeat's failed registration and the outage notice",
    )

    expect(notices().map((written) => written.content)).toEqual([
      expect.stringContaining("Envoy inbound unavailable"),
    ])
  } finally {
    stderr.mockRestore()
    hold?.resolve()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("a registration on the wire when the session's shutdown began and refused during it tells the session nothing", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  let hold: PromiseWithResolvers<void> | undefined
  const registrations: SubscribeInput[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input)
      const gate = hold
      if (gate === undefined) return noInterest(input.sessionID)
      await gate.promise
      throw new EnvoyApiError({
        method: "POST",
        url: "http://127.0.0.1:4000/v1/interests/subscribe",
        status: 409,
        responseBody: JSON.stringify({
          error: "the listener could not give this session a consumer",
          reason: "not_requested",
        }),
      })
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
    }),
  )
  try {
    hold = Promise.withResolvers<void>()
    const asked = registrations.length
    const following = session.follow(["notifications.team.r24-refused"])
    await waitFor(async () => registrations.length > asked, "the held registration")

    const stopping = session.shutdown()
    hold.resolve()
    await following.catch(() => [])
    await stopping
    for (const write of notifier.pending) write.resolve()

    const notices = notifier.written.filter((written) => written.eventId === undefined)
    expect(notices.map((written) => written.content)).toEqual([])
  } finally {
    hold?.resolve()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})
