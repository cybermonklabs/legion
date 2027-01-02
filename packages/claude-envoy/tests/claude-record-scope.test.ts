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
