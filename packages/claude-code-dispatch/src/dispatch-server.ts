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
import { writeFileSync } from "node:fs"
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
  // Instrumented checkpoints — counts only, no values, stderr or credentials.
  // Written to DISPATCH_CHECKPOINT_FILE when set, else discarded.
  const checkpointFile = configuredValue(process.env["DISPATCH_CHECKPOINT_FILE"])
  const checkpoints: Record<string, number> = {}
  function checkpoint(name: string): void {
    checkpoints[name] = (checkpoints[name] ?? 0) + 1
  }
  function flushCheckpoints(): void {
    if (checkpointFile === undefined) return
    try {
      writeFileSync(checkpointFile, JSON.stringify(checkpoints) + "\n")
    } catch { /* best-effort */ }
  }

  checkpoint("process_entered")

  const session = sessionId(process.env)
  checkpoint(session !== "unknown" ? "session_supplied" : "session_missing")

  // ---- One-variable candidate: early MCP handshake ----
  // When DISPATCH_EARLY_MCP=1, connect the MCP transport before host-abi
  // discovery. The handshake completes immediately so Claude Code can
  // list tools while discovery retries. If discovery ultimately fails,
  // the process still exits via refuseWithoutEnvoy after the transport
  // is live.
  //
  // Default (no env var): existing behavior — discovery blocks first.
  const earlyMcp = configuredValue(process.env["DISPATCH_EARLY_MCP"]) === "1"

  const server = new Server(MCP_SERVER_INFO, {
    capabilities: { tools: {} },
    instructions: DISPATCH_INSTRUCTIONS,
  })

  // ---- Person-turn policy state ----
  // The subscriber receives person-turn events from the Envoy plugin's
  // host-abi server. Each accepted event authorizes Envoy's single
  // TurnDelivery executor to run. Rejections cause Envoy to nak so NATS
  // redelivers when the subscriber reconnects.
  //
  // State tracked for the live projection (dispatch_status tool):
  //   - subscriber connection state
  //   - last accepted turn (messageId, conversation, identity, time)
  //   - last rejected turn (messageId, reason, time)
  //   - set of accepted messageIds for idempotent re-acceptance
  interface AcceptedTurn {
    readonly messageId: string
    readonly conversation: string
    readonly identity: string
    readonly acceptedAt: number
  }
  let lastAccepted: AcceptedTurn | undefined
  let lastRejection: { messageId: string; reason: string; at: number } | undefined
  const accepted = new Set<string>()
  let subscriberState: "not-started" | "connected" | "disconnected" = "not-started"
  let subscriberConn: HostAbiConnection | undefined

  // Person-turn event handler — shared between both paths.
  function handlePersonTurn(event: HostAbiEvent): { id: string; accepted: boolean } {
    if (event.data.type !== "person-turn") {
      return { id: event.id, accepted: false }
    }
    if (event.data.session !== session) {
      lastRejection = {
        messageId: event.data.messageId ?? event.id,
        reason: "wrong session",
        at: Date.now(),
      }
      return { id: event.id, accepted: false }
    }

    const identity = event.data.identity
    if (identity === undefined || identity === "") {
      lastRejection = {
        messageId: event.data.messageId ?? event.id,
        reason: "missing identity",
        at: Date.now(),
      }
      return { id: event.id, accepted: false }
    }
    if (event.data.content === undefined) {
      lastRejection = {
        messageId: event.data.messageId ?? event.id,
        reason: "missing content",
        at: Date.now(),
      }
      return { id: event.id, accepted: false }
    }

    const messageId = event.data.messageId ?? event.id
    const conversation = event.data.conversation ?? session

    // Idempotent re-acceptance on reconnect.
    if (accepted.has(messageId)) {
      return { id: event.id, accepted: true }
    }

    accepted.add(messageId)
    lastAccepted = { messageId, conversation, identity, acceptedAt: Date.now() }
    return { id: event.id, accepted: true }
  }

  async function connectSubscriber(client: HostAbiClient): Promise<void> {
    try {
      subscriberConn = await client.connect(session)
      checkpoint("bind_ok")
      subscriberConn.onEvent(async (event: HostAbiEvent) => handlePersonTurn(event))
      await subscriberConn.subscribe()
      subscriberState = "connected"
      checkpoint("subscribed")
    } catch (err) {
      process.stderr.write(
        `dispatch: could not subscribe to person-turn events: ` +
          `${err instanceof Error ? err.message : String(err)}\n`,
      )
      subscriberConn?.close()
      subscriberConn = undefined
      subscriberState = "disconnected"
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

  server.setRequestHandler(ListToolsRequestSchema, async () => {
    checkpoint("tools_list")
    return { tools }
  })

  server.setRequestHandler(CallToolRequestSchema, async (request) => {
    const { name } = request.params
    try {
      if (name === "dispatch_status") {
        checkpoint("dispatch_status_invocation")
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
                subscriber: subscriberState,
                lastAccepted,
                lastRejection,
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

  // ---- Candidate path: early MCP handshake ----
  let hostAbi: HostAbiClient | undefined
  if (earlyMcp) {
    // Connect MCP transport first so Claude Code can complete initialize +
    // tools/list while discovery runs. If discovery fails, the process
    // still exits via refuseWithoutEnvoy.
    const transport = new StdioServerTransport()
    await server.connect(transport)
    checkpoint("mcp_initialize")

    hostAbi = await resolveHostAbiClient(process.env)
    if (hostAbi === undefined) {
      flushCheckpoints()
      refuseWithoutEnvoy()
    }
    checkpoint("pointer_found")

    const alive = await hostAbi!.ping(session).catch(() => false)
    checkpoint(alive ? "ping_ok" : "ping_fail")

    await connectSubscriber(hostAbi!)

    const stopped = Promise.withResolvers<void>()
    transport.onclose = () => stopped.resolve()
    process.on("SIGTERM", () => stopped.resolve())
    process.on("SIGINT", () => stopped.resolve())
    flushCheckpoints()
    await stopped.promise
    subscriberConn?.close()
    return
  }

  // ---- Existing path: discovery blocks first ----
  hostAbi = await resolveHostAbiClient(process.env)
  if (hostAbi === undefined) {
    flushCheckpoints()
    refuseWithoutEnvoy()
  }
  checkpoint("pointer_found")

  // Verify the envoy plugin's host-abi is reachable.
  if (hostAbi !== undefined) {
    const alive = await hostAbi.ping(session).catch(() => false)
    checkpoint(alive ? "ping_ok" : "ping_fail")
  }

  await connectSubscriber(hostAbi!)

  const transport = new StdioServerTransport()
  await server.connect(transport)
  checkpoint("mcp_initialize")
  flushCheckpoints()

  const stopped = Promise.withResolvers<void>()
  transport.onclose = () => stopped.resolve()
  process.on("SIGTERM", () => stopped.resolve())
  process.on("SIGINT", () => stopped.resolve())
  await stopped.promise
  subscriberConn?.close()
  flushCheckpoints()
}

function refuseWithoutEnvoy(): never {
  process.stderr.write(
    `dispatch: the Dispatch plugin requires the Envoy plugin (@sjawhar/claude-envoy) ` +
      `to be installed and running. Set ENVOY_HOST_ABI_SOCKET or install the Envoy plugin.\n`,
  )
  process.exit(1)
}
