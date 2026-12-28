import { expect, test } from "bun:test"
import { startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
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

// If this test fails because it is brittle, delete it.
test("the shutdown deregistration waits for a stalled registration, then goes out anyway", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const wedged = Promise.withResolvers<void>()
  let registrations = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: new FakeNats(),
      registrationSettleMs: 50,
      heartbeatMs: 25,
      client: recordingClient(calls, {
        subscribe: async (input) => {
          calls.push(`subscribe ${input.sessionID}`)
          registrations += 1
          if (registrations > 1) await wedged.promise
          return noInterest()
        },
      }),
    }),
  )

  try {
    await waitFor(async () => registrations > 1, "a registration the listener never answers")

    await session.shutdown()

    expect(calls).toContain("unregister ses_claude")
  } finally {
    wedged.resolve()
  }
})

// If this test fails because it is brittle, delete it.
test("the shutdown deregistration spends a quarter second settling, not the whole of both waits", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const wedged = Promise.withResolvers<void>()
  let registrations = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: new FakeNats(),
      heartbeatMs: 25,
      client: recordingClient(calls, {
        subscribe: async (input) => {
          calls.push(`subscribe ${input.sessionID}`)
          registrations += 1
          if (registrations > 1) await wedged.promise
          return noInterest()
        },
      }),
    }),
  )

  try {
    await waitFor(async () => registrations > 1, "a registration the listener never answers")

    const startedAt = Date.now()
    await session.shutdown()
    const elapsed = Date.now() - startedAt

    expect(calls).toContain("unregister ses_claude")
    expect(elapsed).toBeLessThan(2_000)
  } finally {
    wedged.resolve()
  }
})
