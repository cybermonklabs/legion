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
import type { HostAbiEvent } from "@legion/host-abi"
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

  // ---- Person-turn policy ----
  //
  // The subscriber receives person-turn events from the Envoy plugin's
  // host-abi server. Each accepted event authorizes Envoy's single
  // TurnDelivery executor to run. Rejections cause Envoy to nak so NATS
  // redelivers when the subscriber reconnects.
  //
  // Subscriber lifecycle:
  //   "not-started"   — connectSubscriber has not been called yet.
  //   "connecting"    — bind/subscribe in progress.
  //   "connected"     — subscriber is live, events flow.
  //   "disconnected"  — subscriber was connected and then lost. The host
  //                     evidence (subscriber was here) distinguishes this
  //                     from never having connected. Envoy's gate must nak
  //                     on NO_SUBSCRIBER after a disconnect, not fall through
  //                     to standalone.
  //   "failed"        — initial setup failed (bind or subscribe rejected).
  //                     The session may be unknown or the envoy plugin not
  //                     ready. No host evidence exists.
  //
  // State tracked for the live projection (dispatch_status tool):
  //   - subscriber lifecycle phase
  //   - last processed turn (accepted: messageId, conversation, identity, time)
  //   - last refused turn (rejected: messageId, reason, time)
  //   - set of processed messageIds for idempotent re-acceptance
  type SubscriberPhase = "not-started" | "connecting" | "connected" | "disconnected" | "failed"
  interface ProcessedTurn {
    readonly messageId: string
    readonly conversation: string
    readonly identity: string
    readonly at: number
  }
  interface RefusedTurn {
    readonly messageId: string
    readonly reason: string
    readonly at: number
  }

  let subscriberPhase: SubscriberPhase = "not-started"
  let lastProcessed: ProcessedTurn | undefined
  let lastRefused: RefusedTurn | undefined
  const processed = new Set<string>()
  let subscriberConn: HostAbiConnection | undefined

  function refuse(event: HostAbiEvent, reason: string): { id: string; accepted: boolean } {
    lastRefused = {
      messageId: event.data.messageId ?? event.id,
      reason,
      at: Date.now(),
    }
    return { id: event.id, accepted: false }
  }

  // Person-turn event handler — the shared policy.
  //
  // Accept when:
  //   - type is "person-turn"
  //   - session matches this server's session (the event was intended for us)
  //   - identity (dedupe key) is present and non-empty
  //   - content is present
  //   - messageId is new, or already processed (idempotent re-accept)
  //
  // Reject with reason otherwise. Envoy naks rejected events so NATS
  // redelivers when the subscriber reconnects or standalone kicks in.
  function handlePersonTurn(event: HostAbiEvent): { id: string; accepted: boolean } {
    if (event.data.type !== "person-turn") {
      return refuse(event, "not a person-turn")
    }
    if (event.data.session !== session) {
      return refuse(event, "wrong session")
    }

    const identity = event.data.identity
    if (identity === undefined || identity === "") {
      return refuse(event, "missing identity")
    }
    if (event.data.content === undefined) {
      return refuse(event, "missing content")
    }

    const messageId = event.data.messageId ?? event.id
    const conversation = event.data.conversation ?? session

    // Idempotent re-acceptance: on reconnect the envoy plugin may
    // redeliver a message the handler already processed.
    if (processed.has(messageId)) {
      return { id: event.id, accepted: true }
    }

    processed.add(messageId)
    lastProcessed = { messageId, conversation, identity, at: Date.now() }
    return { id: event.id, accepted: true }
  }

  async function connectSubscriber(client: HostAbiClient): Promise<void> {
    subscriberPhase = "connecting"
    try {
      subscriberConn = await client.connect(session)

      // Track socket close — a connected subscriber that drops moves to
      // "disconnected" (not "failed"), preserving host evidence.
      subscriberConn.onClose(() => {
        if (subscriberPhase === "connected") {
          subscriberPhase = "disconnected"
        }
      })

      subscriberConn.onEvent(async (event: HostAbiEvent) => handlePersonTurn(event))
      await subscriberConn.subscribe()
      subscriberPhase = "connected"
    } catch (err) {
      process.stderr.write(
        `dispatch: could not subscribe to person-turn events: ` +
          `${err instanceof Error ? err.message : String(err)}\n`,
      )
      subscriberConn?.close()
      subscriberConn = undefined
      subscriberPhase = "failed"
    }
  }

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

  await connectSubscriber(hostAbi!)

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
            {
              type: "text" as const,
              text: JSON.stringify({
                session,
                conversation,
                subscriber: subscriberPhase,
                lastProcessed,
                lastRefused,
              }),
            },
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
