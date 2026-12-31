import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { sessionHostRecords, startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  FakeNotifier,
  optionsWithoutRecords,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratch = useScratchState()
const TRANSCRIPT = "33333333-3333-4333-8333-333333333333"
const OVERRIDE = "qa-session"

test("a session served under another id than its transcript's delivers without host records", async () => {
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  expect(
    sessionHostRecords({
      served: OVERRIDE,
      transcript: TRANSCRIPT,
      configDir: "/config",
      requiresKeeper: false,
    }),
  ).toBeUndefined()
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(OVERRIDE, "/tmp"), scratch(), {
      connection: nats,
      notifier,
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
  } finally {
    await session.shutdown()
  }
})

test.each([
  ["works without records", { inputUuid: false, correlatedAnswers: false }, false, undefined],
  ["works without records", { inputUuid: true, correlatedAnswers: false }, false, undefined],
  ["keeps its records", { inputUuid: true, correlatedAnswers: true }, false, "/config"],
  ["keeps its records required", { inputUuid: false, correlatedAnswers: false }, true, "/config"],
  ["keeps its records", undefined, false, "/config"],
])(
  "a pane %s where the bridge offers %j and the launcher saves the session: %p",
  (_, offered, requiresKeeper, configDir) => {
    const bridge = { capabilities: async () => offered ?? Promise.reject(new Error("no answer")) }
    const session = { served: TRANSCRIPT, transcript: TRANSCRIPT, configDir: "/config" }
    expect(sessionHostRecords({ ...session, requiresKeeper, bridge, offered })?.configDir).toBe(
      configDir,
    )
  },
)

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
