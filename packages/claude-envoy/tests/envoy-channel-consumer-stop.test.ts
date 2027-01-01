import { afterEach, expect, jest, spyOn, test } from "bun:test"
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
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()
afterEach(() => {
  jest.useRealTimers()
}, 150_000)

const SESSION = "ses_claude"

test("a heartbeat that runs after the session's shutdown closed its relay tells the session nothing", async () => {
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
  const notices = () => notifier.written.filter((written) => written.eventId === undefined)
  try {
    await turnsUntil("two accepted registrations", () => registrations.length >= 2, {
      each: () => jest.advanceTimersByTime(1),
    })
    expect(notices()).toEqual([])

    hold = Promise.withResolvers<void>()
    const asked = registrations.length
    const following = session.follow(["notifications.team.r24-shutdown"])
    await turnsUntil("the held registration", () => registrations.length > asked)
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

test("control: a heartbeat that runs after the connection closed the relay with no shutdown begun logs the outage on stderr but tells the session nothing", async () => {
  jest.useFakeTimers()
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const stderr: string[] = []
  const written = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderr.push(String(chunk))
    return true
  })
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
  const notices = () => notifier.written.filter((written) => written.eventId === undefined)
  try {
    await turnsUntil("two accepted registrations", () => registrations.length >= 2, {
      each: () => jest.advanceTimersByTime(1),
    })
    expect(notices()).toEqual([])

    hold = Promise.withResolvers<void>()
    const asked = registrations.length
    const following = session.follow(["notifications.team.r24-no-shutdown"])
    await turnsUntil("the held registration", () => registrations.length > asked)
    jest.advanceTimersByTime(60)

    await nats.closeForGood()
    hold.resolve()
    await following.catch(() => [])
    await turnsUntil("the outage logged on stderr", () => {
      for (const write of notifier.pending) write.resolve()
      return stderr.some((line) => line.includes("this session receives nothing"))
    })

    expect(notices()).toEqual([])
  } finally {
    written.mockRestore()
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
