import { expect, test } from "bun:test"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import {
  type ChannelSession,
  type ChannelToolRuntime,
  executeEnvoyTool,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"

const session: ChannelSession = {
  delivery: { inbox: () => [] },
  topics: () => [],
  role: () => "none",
  follow: async () => ({ added: [], already: [], refused: [], warnings: [] }),
  unfollow: async () => ({ removed: [], kept: [] }),
  rememberRole: async () => undefined,
  ensureRegistered: async () => undefined,
  whileClaiming: (_role, claim) => claim(),
  stopping: () => false,
  onRoleRegained: () => undefined,
  capabilitiesChanged: () => undefined,
  observe: () => undefined,
  messageOf: () => undefined,
  registry: () => {
    throw new Error("these tools ask the session's registry for nothing")
  },
  shutdown: async () => undefined,
}

test("reports the Claude project directory rather than the package launch directory", async () => {
  const runtime: ChannelToolRuntime = {
    identity: new SessionIdentity("ses_claude", "/work/project"),
    client: {} as EnvoyClient,
    session,
  }

  const result = await executeEnvoyTool(runtime, "envoy_whoami", {})

  expect(result).toMatchObject({ session_id: "ses_claude", dir: "/work/project" })
})
