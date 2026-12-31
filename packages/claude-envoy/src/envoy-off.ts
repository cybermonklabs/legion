import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import type { ChannelSession } from "./envoy-channel-server"
import { roleStateFile, type SessionIdentity, writePersistedRole } from "./session-identity"

export function inboundOffChannelSession(options: {
  readonly identity: SessionIdentity
  readonly stateDirectory: string
  readonly why: string
  /** Envoy's program beside the agent receives, and it claims the session's role. */
  readonly chosen?: boolean | undefined
  readonly stopping: () => boolean
}): ChannelSession {
  const { identity, stateDirectory, why } = options
  let shutDown = false
  const stopping = (): boolean => shutDown || options.stopping()
  return {
    ...(options.chosen === true ? { claimsNoRole: why } : {}),
    delivery: { enqueue: async () => false, inbox: () => [] },
    topics: () => [],
    role: () => "not known",
    async follow() {
      throw new Error(`inbound messages are off for this session: ${why}`)
    },
    unfollow: async () => ({ removed: [] }),
    onRoleRegained: () => undefined,
    capabilitiesChanged: () => undefined,
    observe: () => undefined,
    messageOf: () => undefined,
    async rememberRole(role) {
      if (stopping()) return
      await writePersistedRole(roleStateFile(stateDirectory, identity.id), {
        session_id: identity.id,
        role,
      })
    },
    stopping,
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
