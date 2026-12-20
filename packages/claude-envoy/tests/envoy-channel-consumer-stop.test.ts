import { afterEach, expect, jest, test } from "bun:test"
import { EnvoyApiError, type SubscribeInput } from "@legion/envoy-client/transport"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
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
import { isolatePaneEnvironment, standInPodBroker } from "./pane-environment"

standInPodBroker()
isolatePaneEnvironment()

const scratchState = useScratchState()
afterEach(() => {
  jest.useRealTimers()
})

const SESSION = "ses_claude"

// R24 (INFRA-3589): a session is told it receives nothing only when that is so. A session that
// closes its own relay on purpose - its shutdown closes the relay before the registration chain
// is drained - has lost nothing, and a heartbeat that was waiting on that chain and runs after
// the close is no outage. This test holds that race open on purpose. Its control is the row
// after it.
test("a heartbeat that runs after the session's shutdown closed its relay tells the session nothing", async () => {
  // The heartbeats run on the fake clock, which the row moves; the file's afterEach puts the real
  // clock back.
  jest.useFakeTimers()
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  let hold: PromiseWithResolvers<void> | undefined
  const registrations: SubscribeInput[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input)
      const gate = hold
      if (gate !== undefined) await gate.promise
      return noInterest(input.sessionID)
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
    }),
  )
  // A notice this server writes for itself is the one write that names no Envoy event.
  const notices = () => notifier.written.filter((written) => written.eventId === undefined)
  try {
    // The session is registered and receiving: a later relay-less registration is no start race.
    await turnsUntil("two accepted registrations", () => registrations.length >= 2, {
      each: () => jest.advanceTimersByTime(1),
    })
    expect(notices()).toEqual([])

    // A follow's registration is held on the wire, so the next heartbeat waits behind it on
    // the registration chain.
    hold = Promise.withResolvers<void>()
    const asked = registrations.length
    const following = session.follow(["notifications.team.r24-shutdown"])
    await turnsUntil("the held registration", () => registrations.length > asked)
    // The heartbeat's own interval timer is what puts its write on the chain, and nothing marks a
    // write queued there, so the row moves the fake clock past several intervals.
    jest.advanceTimersByTime(60)

    const stopping = session.shutdown()
    hold.resolve()
    await following.catch(() => [])
    await stopping
    for (const write of notifier.pending) write.resolve()

    expect(notices().map((written) => written.content)).toEqual([])
  } finally {
    hold?.resolve()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

// The control of the row above: the same registered session, whose relay the connection closes
// for good with no shutdown begun while a follow's registration is held on the wire. A heartbeat
// after that finds no relay subject, and a registration was accepted already, so that is no start
// race: the session is told at once.
test("control: a heartbeat that runs after the connection closed the relay with no shutdown begun tells the session its inbound is unavailable", async () => {
  jest.useFakeTimers()
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  let hold: PromiseWithResolvers<void> | undefined
  const registrations: SubscribeInput[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input)
      const gate = hold
      if (gate !== undefined) await gate.promise
      return noInterest(input.sessionID)
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
    }),
  )
  // A notice this server writes for itself is the one write that names no Envoy event.
  const notices = () => notifier.written.filter((written) => written.eventId === undefined)
  try {
    await turnsUntil("two accepted registrations", () => registrations.length >= 2, {
      each: () => jest.advanceTimersByTime(1),
    })
    expect(notices()).toEqual([])

    // A follow's registration is held on the wire, and heartbeats queue behind it, as in the row
    // above: nothing marks a write queued on the chain, so the row moves the fake clock past
    // several intervals.
    hold = Promise.withResolvers<void>()
    const asked = registrations.length
    const following = session.follow(["notifications.team.r24-no-shutdown"])
    await turnsUntil("the held registration", () => registrations.length > asked)
    jest.advanceTimersByTime(60)

    await nats.closeForGood()
    hold.resolve()
    await following.catch(() => [])
    await turnsUntil("the outage notice", () => {
      for (const write of notifier.pending) write.resolve()
      return notices().length > 0
    })

    expect(notices().map((written) => written.content)).toEqual([
      expect.stringContaining("Envoy inbound unavailable"),
    ])
  } finally {
    hold?.resolve()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

// The outage report's own rule says that a stopping session is told nothing
// (`inboundUnavailable`'s `stopping`). `register` sends nothing once the stop began, but a
// registration already on the wire when it began is answered during it, and its refusal says
// nothing about what a session whose record is deleted next receives.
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
