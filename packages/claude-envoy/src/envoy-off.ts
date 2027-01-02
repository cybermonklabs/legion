import { legacyAgentSubject } from "@legion/contracts"
import {
  type FollowTool,
  followRefusal,
  unsubscribeAnswer,
} from "@legion/envoy-client/host/follow-answers"
import { type EnvoyClient, expandSubscriptionTopics } from "@legion/envoy-client/transport"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import type { ChannelSession } from "./envoy-channel-server"
import { roleStateFile, type SessionIdentity, writePersistedRole } from "./session-identity"

export function inboundOffChannelSession(options: {
  readonly identity: SessionIdentity
  readonly stateDirectory: string
  readonly why: string
  readonly client: Pick<EnvoyClient, "getInterest" | "getRole">
  readonly stopping: () => boolean
}): ChannelSession {
  const { identity, stateDirectory, why, client } = options
  let shutDown = false
  let held: { readonly role: string; readonly sessionID: string } | undefined
  const stopping = (): boolean => shutDown || options.stopping()
  const refusal = (tool: FollowTool): string | undefined =>
    followRefusal(tool, { stopping: stopping(), off: why })
  const refuseRoles = async (): Promise<never> => {
    throw new Error(`this session holds no role at Envoy: ${why}`)
  }
  return {
    delivery: { inbox: () => [] },
    ensureRegistered: async () => undefined,
    topics: () => [],
    role: () => "not known",
    async follow() {
      throw new Error(refusal("envoy_subscribe"))
    },
    async unfollow(topics) {
      const refused = refusal("envoy_unsubscribe")
      if (refused !== undefined) throw new Error(refused)
      return unsubscribeAnswer({
        named: topics === undefined ? undefined : expandSubscriptionTopics(topics),
        removed: [],
        inbox: legacyAgentSubject(identity.id),
        role: held?.sessionID === identity.id ? held.role : undefined,
      })
    },
    onRoleRegained: () => undefined,
    capabilitiesChanged: () => undefined,
    observe: () => undefined,
    messageOf: () => undefined,
    async rememberRole(role) {
      if (stopping()) return
      held = { role, sessionID: identity.id }
      await writePersistedRole(roleStateFile(stateDirectory, identity.id), {
        session_id: identity.id,
        role,
      })
    },
    whileClaiming: (_role, claim) => claim(),
    stopping,
    registry: () => ({
      getRole: (role) => client.getRole(role),
      getInterest: (sessionID) => client.getInterest(sessionID),
      setRole: refuseRoles,
      unsubscribe: refuseRoles,
    }),
    shutdown: async () => {
      shutDown = true
    },
  }
}

export async function serveEnvoyOff(
  serverInfo: { readonly name: string; readonly version: string },
  refusal: string,
): Promise<void> {
  const server = new Server(serverInfo, { capabilities: { tools: {} } })
  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools: [] }))
  server.setRequestHandler(CallToolRequestSchema, async () => {
    throw new Error(refusal)
  })
  const stopped = Promise.withResolvers<void>()
  process.stdin.once("end", stopped.resolve)
  for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"] as const) {
    process.once(signal, () => stopped.resolve())
  }
  await server.connect(new StdioServerTransport())
  try {
    await stopped.promise
  } finally {
    await server.close().catch(() => undefined)
  }
}
