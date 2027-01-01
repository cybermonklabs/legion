import { expect, test } from "bun:test"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import {
  type ChannelSession,
  type ChannelToolRuntime,
  executeEnvoyTool,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"

const session: ChannelSession = {
  delivery: { enqueue: async () => true, inbox: () => [] },
  topics: () => [],
  role: () => "none",
  follow: async () => ({ added: [], warnings: [] }),
  unfollow: async () => ({ removed: [] }),
  rememberRole: async () => undefined,
  ensureRegistered: async () => undefined,
  whileClaiming: (_role, claim) => claim(),
  stopping: () => false,
  onRoleRegained: () => undefined,
  capabilitiesChanged: () => undefined,
  observe: () => undefined,
  messageOf: () => undefined,
  recordsClosed: async () => undefined,
  answersInFlight: () => 0,
  shutdown: async () => undefined,
}

test("reports the Claude project directory rather than the package launch directory", async () => {
  const runtime: ChannelToolRuntime = {
    identity: new SessionIdentity("ses_claude", "/work/project"),
    client: {} as EnvoyClient,
    session,
    clientInstanceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90",
  }

  const result = await executeEnvoyTool(runtime, "envoy_whoami", {})

  expect(result).toMatchObject({ session_id: "ses_claude", dir: "/work/project" })
})
