/**
 * dispatch-server: the Dispatch plugin's MCP server process.
 *
 * Discovers the Envoy plugin's host-abi server via discoverSocketPath()
 * from @legion/host-abi, which handles both Claude Code (same-dir or
 * sibling walk under CLAUDE_PLUGIN_DATA parent) and Codex (sibling walk
 * under PLUGIN_DATA parent). Falls back to ENVOY_HOST_ABI_SOCKET for
 * direct socket path in tests.
 *
 * Person-turn policy:
 *   The subscriber receives PersonTurnEvent data from the Envoy plugin's
 *   host-abi server. It runs the full acceptance policy from
 *   acceptUserTurn (pi-shared/accept-user-turn), which calls Dispatch's
 *   HTTP API (acceptMessageDelivery or acceptCommentDelivery), tracks
 *   first-handling proofs, and handles withdrawal (409 ACCEPT_WITHDRAWN).
 *
 *   UserTurnState (persisted to turns/<sessionId>.json) tracks handled
 *   attempts, so replayed events after reconnect are idempotent.
 *
 *   This is the "one host action across the boundary" — the Envoy plugin
 *   sends one PersonTurnEvent per person turn; this server runs the full
 *   acceptance and returns one disposition.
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
import {
  acceptUserTurn,
  isUserTurnCandidate,
  type UserTurnRefusal,
} from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "@legion/envoy-client/session-settings"
import {
  type PersonTurnEvent,
  type PersonTurnDisposition,
  type SubscriberPhase,
  type DispatchLiveView,
  HOST_ABI_METHODS,
  renderFromEvent,
} from "@legion/pi-shared/person-turn-event"
import { configuredValue } from "./claude-session"

const DISPATCH_INSTRUCTIONS =
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."

export const MCP_SERVER_INFO = { name: "dispatch", version: packageVersion } as const

const HOST = "claude" as const

const DISPATCH_USER_AGENT = `dispatch-server/${packageVersion}`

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

/**
 * Create a DispatchClient from the session's dispatch settings.
 * Returns undefined when Dispatch is off or unconfigured.
 */
async function createDispatchClient(
  session: string,
  timeoutMs: number,
): Promise<DispatchClient | undefined> {
  const configFile = sessionConfigFile(HOST, process.env)
  const { dispatch } = await sessionDispatchSettings(configFile, process.env, {
    cwd: process.cwd(),
    session,
  })
  const active = activeDispatchSettings(dispatch)
  if (active === null) return undefined
  return new DispatchClient(active.url, active.credential, fetch, {
    deadlineMs: timeoutMs,
    userAgent: DISPATCH_USER_AGENT,
  })
}

/**
 * Validate that event data is a well-formed PersonTurnEvent.
 * Returns a reason string on failure, undefined on success.
 */
function validateEvent(
  data: Readonly<Record<string, unknown>>,
  session: string,
): string | undefined {
  if (data.type !== "person-turn") return "not a person-turn"
  if (data.session !== session) return "wrong session"
  if (data.delivery === undefined) return "missing delivery"
  const delivery = data.delivery as DispatchDelivery
  if (delivery.id === undefined || delivery.id === "") return "missing delivery.id"
  if (delivery.mode !== "aside" && delivery.mode !== "steer") return "invalid delivery mode"
  return undefined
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
  // The subscriber receives PersonTurnEvent data from the Envoy plugin's
  // host-abi server. For each event it runs acceptUserTurn, which:
  //   1. Checks isUserTurnCandidate (envelope.source, delivery fields)
  //   2. Checks handled attempts via the in-memory set
  //   3. Calls Dispatch's HTTP API (acceptMessageDelivery/acceptCommentDelivery)
  //   4. Tracks first-handling proofs and timing
  //   5. Handles withdrawal (409 ACCEPT_WITHDRAWN)
  //
  // The subscriber returns a PersonTurnDisposition to the Envoy gate.
  // Envoy uses the disposition to decide whether the TurnDelivery runs
  // (accepted) or the event is nak'd for redelivery (refused/withdrawn).

  let subscriberPhase: SubscriberPhase = "not-started"
  const handled = new Set<string>()
  let acceptedCount = 0
  let lastAccepted: { messageId: string; mode: "aside" | "steer"; at: number } | undefined
  let lastRefused: { messageId: string; reason: string; at: number } | undefined
  let subscriberConn: HostAbiConnection | undefined

  /**
   * Person-turn event handler — runs the REAL acceptance policy.
   *
   * Returns { id, accepted } to the host-abi server. The envoy gate
   * uses this to decide: accepted -> run TurnDelivery, rejected -> nak.
   */
  async function handlePersonTurn(event: HostAbiEvent): Promise<{ id: string; accepted: boolean }> {
    // Validate the event structure.
    const validationError = validateEvent(event.data, session)
    if (validationError !== undefined) {
      lastRefused = {
        messageId: event.data.messageId ?? event.id,
        reason: validationError,
        at: Date.now(),
      }
      return { id: event.id, accepted: false }
    }

    // Reconstruct the RenderInboundResult from the event data for
    // isUserTurnCandidate and acceptUserTurn.
    const personEvent = event.data as unknown as PersonTurnEvent
    const rendered = renderFromEvent(personEvent) as RenderInboundResult

    // Run the full acceptance policy.
    const result = await acceptUserTurn({
      rendered,
      frame: personEvent.frame !== undefined
        ? {
            storedAt: personEvent.frame.storedAt,
            receivedAtMonotonicMs: personEvent.frame.receivedAtMonotonicMs,
            // claimFirstHandling cannot cross process boundaries (it's a
            // closure on the envoy side). The subscriber creates its own
            // proof key via crypto.randomUUID() inside acceptUserTurn when
            // no claim function is provided.
            claimFirstHandling: undefined,
          }
        : undefined,
      handled: (key) => handled.has(key),
      handle: (key) => { handled.add(key) },
      dispatch: (ms) => createDispatchClient(session, ms),
      actorId: session,
      checkRecipient: () => {
        // The dispatch server is the recipient. This is a no-op here
        // because session identity does not change inside the MCP server
        // process. In the full envoy channel-server, this checks that
        // the channel recipient has not moved to another conversation.
      },
      warn: (refusal: UserTurnRefusal) => {
        const { delivery, reason } = refusal
        process.stderr.write(
          `dispatch: person-turn refused for ${delivery.id}#${delivery.attempt}: ${reason}\n`,
        )
        lastRefused = {
          messageId: delivery.id,
          reason,
          at: Date.now(),
        }
      },
    })

    if (result === undefined) {
      // isUserTurnCandidate returned false, or the HTTP accept was
      // refused (handled, no-body, failed, landed). The warn callback
      // already recorded the refusal.
      return { id: event.id, accepted: false }
    }

    if (result === "withdrawn") {
      // Dispatch refused the take because a Stop of this session
      // withdrew the attempt first (409 ACCEPT_WITHDRAWN).
      lastRefused = {
        messageId: personEvent.delivery.id,
        reason: "withdrawn",
        at: Date.now(),
      }
      return { id: event.id, accepted: false }
    }

    // Accepted: Dispatch's HTTP API confirmed the take.
    acceptedCount++
    lastAccepted = {
      messageId: result.turn.messageId,
      mode: result.turn.mode,
      at: Date.now(),
    }
    return { id: event.id, accepted: true }
  }

  async function connectSubscriber(client: HostAbiClient): Promise<void> {
    subscriberPhase = "connecting"
    try {
      subscriberConn = await client.connect(session)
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
        const conversation = await hostAbi.call(HOST_ABI_METHODS.conversation, session)
        const view: DispatchLiveView = {
          session,
          conversation,
          subscriber: subscriberPhase,
          turns: {
            accepted: acceptedCount,
            last: lastAccepted,
          },
          lastRefused,
        }
        return {
          content: [
            {
              type: "text" as const,
              text: JSON.stringify(view),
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
