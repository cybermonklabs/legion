import { expect, test } from "bun:test"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { FakeNotifier, openDelivery, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment, standInPodBroker } from "./pane-environment"

standInPodBroker()
isolatePaneEnvironment()
useScratchState()

const SESSION = "ses_claude"
const AGENT = `notifications.agent.${SESSION}`

test("delivers an oversized layout as text and logs the event ID", async () => {
  const nested = `${'{"a":'.repeat(9_999)}1${"}".repeat(9_999)}`
  const written: string[] = []
  const notifier = new FakeNotifier()
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, "/tmp"),
    notifier,
    reply: async () => {
      throw new Error("a peer's message takes no Dispatch reply")
    },
    stderr: (line) => {
      written.push(line)
    },
  })
  const raw = JSON.stringify({
    event_id: "evt-deep",
    source: "agent",
    topic: AGENT,
    payload: nested,
  })

  expect(await delivery.enqueue({ subject: AGENT, raw }, openDelivery)).toBe(true)
  expect(notifier.notifications.map(({ eventId }) => eventId)).toEqual(["evt-deep"])
  expect(notifier.notifications[0]?.content).toContain(`\n  message: ${JSON.stringify(nested)}`)
  const warnings = written.filter((line) => line.includes("shown as its text"))
  expect(warnings).toHaveLength(1)
  expect(warnings[0]).toContain("evt-deep")
  expect(warnings[0]).toContain("layout")
})

test("redelivery does not repeat the fallback warning", async () => {
  const nested = `${'{"a":'.repeat(9_999)}1${"}".repeat(9_999)}`
  const written: string[] = []
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, "/tmp"),
    notifier: new FakeNotifier(),
    reply: async () => {
      throw new Error("a peer's message takes no Dispatch reply")
    },
    stderr: (line) => {
      written.push(line)
    },
  })
  const raw = JSON.stringify({
    event_id: "evt-again",
    source: "agent",
    topic: AGENT,
    payload: nested,
  })

  expect(await delivery.enqueue({ subject: AGENT, raw }, openDelivery)).toBe(true)
  expect(written.filter((line) => line.includes("shown as its text"))).toHaveLength(1)
  expect(await delivery.enqueue({ subject: AGENT, raw }, openDelivery)).toBe(true)
  expect(written.filter((line) => line.includes("shown as its text"))).toHaveLength(1)
})
