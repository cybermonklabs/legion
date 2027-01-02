import { expect, test } from "bun:test"
import { sessionHostRecords } from "../src/envoy-channel-server"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const TRANSCRIPT = "33333333-3333-4333-8333-333333333333"
const OVERRIDE = "qa-session"

test("a session served under another id than its transcript's has no host records", () => {
  expect(
    sessionHostRecords({
      served: OVERRIDE,
      transcript: TRANSCRIPT,
      configDir: "/config",
      requiresKeeper: false,
    }),
  ).toBeUndefined()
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
