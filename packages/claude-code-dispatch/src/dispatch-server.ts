/**
 * dispatch-server: the Dispatch plugin's MCP server process.
 *
 * Discovers the Envoy plugin's host-abi server via discoverSocketPath()
 * from @legion/host-abi, which handles both Claude Code (same-dir or
 * sibling walk under CLAUDE_PLUGIN_DATA parent) and Codex (sibling walk
 * under PLUGIN_DATA parent). Falls back to ENVOY_HOST_ABI_SOCKET for
 * direct socket path in tests.
 *
 * This server handles Dispatch-specific operations only: status queries,
 * the dispatch CLI instructions, and session identity. Turn delivery,
 * stop and conversation watching belong to the Envoy plugin.
 */
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import {
  CallToolRequestSchema,
  ListToolsRequestSchema,
} from "@modelcontextprotocol/sdk/types.js"
import { HostAbiClient, HostAbiConnection, HostAbiError, discoverSocketPath } from "@legion/host-abi"
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
}
import { configuredValue } from "./claude-session"

const DISPATCH_INSTRUCTIONS =
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."

export const MCP_SERVER_INFO = { name: "dispatch", version: packageVersion } as const

/**
 * Discover the host-abi client. Uses the shared discoverSocketPath() from
 * host-abi which handles both Claude Code (same-dir or sibling walk under
 * CLAUDE_PLUGIN_DATA parent) and Codex (sibling walk under PLUGIN_DATA parent).
 *
 * Also accepts ENVOY_HOST_ABI_SOCKET for direct socket path in tests.
 */
const HOST_ABI_SOCKET_VARIABLE = "ENVOY_HOST_ABI_SOCKET"

async function resolveHostAbiClient(
  env: Readonly<Record<string, string | undefined>>,
): Promise<HostAbiClient | undefined> {
  const socketPath = configuredValue(env[HOST_ABI_SOCKET_VARIABLE])
  if (socketPath !== undefined) {
    return new HostAbiClient({ socketPath })
  }
  // The sibling envoy plugin writes its pointer file during startup.
  // When both plugins start concurrently the file may not exist yet;
  // retry for a bounded window so the dispatch plugin does not refuse
  // before the envoy plugin finishes its initialization.
  const DISCOVERY_ATTEMPTS = 10
  const DISCOVERY_INTERVAL_MS = 500
  for (let attempt = 0; attempt < DISCOVERY_ATTEMPTS; attempt++) {
    const discovered = await discoverSocketPath()
    if (discovered !== undefined) {
      return new HostAbiClient({ socketPath: discovered })
    }
    if (attempt + 1 < DISCOVERY_ATTEMPTS) {
      const { promise, resolve } = Promise.withResolvers<void>()
      setTimeout(resolve, DISCOVERY_INTERVAL_MS)
      await promise
    }
  }
  return undefined
}

function sessionId(env: Readonly<Record<string, string | undefined>>): string {
  return (
    configuredValue(env["ENVOY_SESSION_ID"]) ??
    configuredValue(env["CLAUDE_CODE_SESSION_ID"]) ??
    "unknown"
  )
}

export async function runDispatchServer(): Promise<void> {
  const hostAbi = await resolveHostAbiClient(process.env)
  if (hostAbi === undefined) {
    refuseWithoutEnvoy()
  }

  const session = sessionId(process.env)

  const server = new Server(MCP_SERVER_INFO, {
    capabilities: { tools: {} },
    instructions: DISPATCH_INSTRUCTIONS,
  })

  // Verify the envoy plugin's host-abi is reachable.
  if (hostAbi !== undefined) {
    const alive = await hostAbi.ping(session).catch(() => false)
    if (!alive) {
      process.stderr.write(
        `dispatch: the Envoy plugin's host-abi did not respond to a ping ` +
          `for session ${session}; it may not be running yet. Continuing.\n`,
      )
    }
  }

  // Subscribe to person-turn events from the Envoy plugin.
  // The connection stays open for the lifetime of the server.
  // When the connection drops, Envoy falls back to standalone delivery.
  let subscriberConn: HostAbiConnection | undefined
  if (hostAbi !== undefined) {
    try {
      subscriberConn = await hostAbi.connect(session)
      subscriberConn.onEvent((id: string, data: unknown) => {
        const event = data as { type?: string; messageId?: string; session?: string }
        if (event.type !== "person-turn") {
          // Not a person-turn event — reject so envoy uses standalone path.
          return { id, accepted: false }
        }
        if (event.session !== session) {
          // Wrong session — reject.
          return { id, accepted: false }
        }
        // Accept the person turn. The envoy plugin's single TurnDelivery
        // executor will request the turn from the launcher on our behalf.
        // No independent turn call is made — the decision steers the
        // existing host action.
        return { id, accepted: true }
      })
      await subscriberConn.subscribe()
    } catch (err) {
      process.stderr.write(
        `dispatch: could not subscribe to person-turn events: ` +
          `${err instanceof Error ? err.message : String(err)}\n`,
      )
      subscriberConn?.close()
      subscriberConn = undefined
    }
  }

  const tools = [
    {
      name: "dispatch_status",
      description:
        "Show the current Dispatch session status: conversation state from the Envoy plugin.",
      inputSchema: { type: "object" as const, properties: {} },
    },
  ]

  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools }))

  server.setRequestHandler(CallToolRequestSchema, async (request) => {
    const { name } = request.params
    try {
      if (name === "dispatch_status") {
        if (hostAbi === undefined) {
          return {
            content: [
              {
                type: "text" as const,
                text: JSON.stringify({
                  error: "no Envoy plugin; the dispatch plugin requires @sjawhar/claude-envoy",
                }),
              },
            ],
          }
        }
        const conversation = await hostAbi.call("conversation", session)
        return {
          content: [
            { type: "text" as const, text: JSON.stringify({ session, conversation }) },
          ],
        }
      }

      throw new Error(`Unknown tool: ${name}`)
    } catch (error) {
      const message = error instanceof HostAbiError
        ? `${error.code}: ${error.message}`
        : error instanceof Error
          ? error.message
          : "unknown error"
      return {
        content: [
          { type: "text" as const, text: JSON.stringify({ error: message }) },
        ],
      }
    }
  })

  const transport = new StdioServerTransport()
  await server.connect(transport)

  const stopped = Promise.withResolvers<void>()
  transport.onclose = () => stopped.resolve()
  process.on("SIGTERM", () => stopped.resolve())
  process.on("SIGINT", () => stopped.resolve())
  await stopped.promise
  subscriberConn?.close()
}

function refuseWithoutEnvoy(): never {
  process.stderr.write(
    `dispatch: the Dispatch plugin requires the Envoy plugin (@sjawhar/claude-envoy) ` +
      `to be installed and running. Set ENVOY_HOST_ABI_SOCKET or install the Envoy plugin.\n`,
  )
  process.exit(1)
}
