import { expect, test } from "bun:test"
import { readdir } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { sessionHostRecords, startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  FakeNotifier,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratch = useScratchState()
const TRANSCRIPT = "33333333-3333-4333-8333-333333333333"
const OVERRIDE = "qa-session"

test("a session served under another id than its transcript's delivers without host records", async () => {
  const configDir = scratch()
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const hostRecords = sessionHostRecords({
    served: OVERRIDE,
    transcript: TRANSCRIPT,
    configDir,
    requiresKeeper: false,
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(OVERRIDE, "/tmp"), scratch(), {
      connection: nats,
      notifier,
      ...(hostRecords === undefined ? {} : { hostRecords }),
    }),
  )
  try {
    const subject = legacyAgentSubject(OVERRIDE)
    nats.emitRelay(OVERRIDE, {
      subject,
      seq: 1,
      raw: JSON.stringify({
        event_id: "evt-override",
        source: "agent",
        source_session: "ses_peer",
        topic: subject,
        issued_at: 1,
        payload_summary: "message for the override",
      }),
      reply: "_INBOX.override",
    })
    await waitFor(
      async () => nats.repliesOn("_INBOX.override").includes("done"),
      "the message to be answered with no transcript to confirm it",
    )
    expect(notifier.notifications).toHaveLength(1)
    expect(await readdir(configDir)).toEqual([])
  } finally {
    await session.shutdown()
  }
})

test("a session served under its transcript's id keeps host records", () => {
  expect(
    sessionHostRecords({
      served: TRANSCRIPT,
      transcript: TRANSCRIPT,
      configDir: "/config",
      requiresKeeper: true,
    }),
  ).toEqual({ configDir: "/config", requiresKeeper: true })
})
