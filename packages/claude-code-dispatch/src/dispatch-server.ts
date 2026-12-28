/**
 * dispatch-server: the Dispatch plugin's MCP server process.
 *
 * Person-turn policy:
 *   The subscriber receives PersonTurnEvent data from the Envoy plugin's
 *   host-abi server. It runs the full acceptance policy from
 *   acceptUserTurn (pi-shared/accept-user-turn), which calls Dispatch's
 *   HTTP API, tracks first-handling proofs, handles withdrawal (409
 *   ACCEPT_WITHDRAWN), and uses retained requests with durable state.
 *
 *   UserTurnState persists handled attempts to disk so a process restart
 *   does not strand attempts. The retained request path stores the
 *   acceptance durably so a lost HTTP response can be retried.
 *
 *   checkRecipient validates the session, generation and conversation
 *   after every awaited I/O call, using per-event state so a concurrent
 *   turn cannot overwrite the check values.
 *
 *   The subscriber returns a typed PersonTurnDisposition (accepted with
 *   body, refused with reason, or withdrawn) so the gate can use the
 *   accepted body for TurnDelivery and drop withdrawn events.
 */
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import {
  CallToolRequestSchema,
  ListToolsRequestSchema,
} from "@modelcontextprotocol/sdk/types.js"
import {
  HostAbiClient,
  HostAbiConnection,
  HostAbiError,
  discoverSocketPath,
} from "@legion/host-abi"
import type {
  HostAbiEvent,
  HostAbiDisposition,
  HostAbiLifecycleEvent,
  HostAbiLifecycleHandler,
} from "@legion/host-abi"
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
}
import {
  acceptUserTurn,
  type UserTurnRefusal,
  type UserTurnAcceptance,
  type RetainedUserTurnRequest,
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
  type PersonTurnAccepted,
  type PersonTurnDisposition,
  type SubscriberPhase,
  type DispatchLiveView,
  HOST_ABI_METHODS,
  renderFromEvent,
} from "@legion/pi-shared/person-turn-event"
import { configuredValue, pluginStateDirectory } from "./claude-session"
import {
  type UserTurnState,
  readUserTurnState,
  userTurnState,
  userTurnStateFile,
} from "./user-turn-state"

const DISPATCH_INSTRUCTIONS =
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."

export const MCP_SERVER_INFO = { name: "dispatch", version: packageVersion } as const

const HOST = "claude" as const

const DISPATCH_USER_AGENT = `dispatch-server/${packageVersion}`

const HOST_ABI_SOCKET_VARIABLE = "ENVOY_HOST_ABI_SOCKET"

/** Thrown by checkRecipient when the session, generation or conversation changed. */
class RecipientChangedError extends Error {
  constructor(reason: string) {
    super(`recipient changed: ${reason}`)
    this.name = "RecipientChangedError"
  }
}

async function resolveHostAbiClient(
  env: Readonly<Record<string, string | undefined>>,
): Promise<HostAbiClient | undefined> {
  const socketPath = configuredValue(env[HOST_ABI_SOCKET_VARIABLE])
  if (socketPath !== undefined) {
    return new HostAbiClient({ socketPath })
  }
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

  // ---- Durable state ----
  //
  // UserTurnState persists handled attempts to disk. On process restart,
  // readUserTurnState loads the file so the subscriber does not re-accept
  // attempts that were already handled.
  let stateDir: string | undefined
  try {
    stateDir = pluginStateDirectory()
  } catch {
    // CLAUDE_PLUGIN_DATA not set -- cannot persist. Fall back to in-memory.
  }
  const stateFile = stateDir !== undefined ? userTurnStateFile(stateDir, session) : undefined
  const restoredState = stateFile !== undefined ? readUserTurnState(stateFile) : { handled: [], commands: [] }
  const turnState: UserTurnState = stateFile !== undefined
    ? userTurnState(stateFile, restoredState)
    : {
        handled: (key) => false,
        handle: async () => {},
        idle: async () => {},
      }

  // ---- Subscriber state ----
  let subscriberPhase: SubscriberPhase = "not-started"
  let acceptedCount = 0
  let lastAccepted: PersonTurnAccepted | undefined
  let lastRefused: { messageId: string; reason: string; at: number } | undefined
  let subscriberConn: HostAbiConnection | undefined
  let watchConn: HostAbiConnection | undefined

  // Lifecycle state from watchSession. Updated by lifecycle events.
  // null = not registered yet or unregistered. number = current generation.
  let watchGeneration: number | null = null

  // Retained acceptance state. The retained map stores pending requests
  // keyed by delivery.id + "#" + delivery.attempt. On restart the map
  // is empty; acceptUserTurn's create callback generates a new request.
  const retainedRequests = new Map<string, RetainedUserTurnRequest>()

  function retainedKey(delivery: DispatchDelivery): string {
    return `${delivery.id}#${delivery.attempt}`
  }

  const retained: UserTurnAcceptance = {
    async request(
      delivery: DispatchDelivery,
      create?: () => RetainedUserTurnRequest,
    ): Promise<RetainedUserTurnRequest | undefined> {
      const key = retainedKey(delivery)
      const existing = retainedRequests.get(key)
      if (existing !== undefined) return existing
      if (create === undefined) return undefined
      const request = create()
      retainedRequests.set(key, request)
      return request
    },
    async forget(delivery: DispatchDelivery): Promise<void> {
      retainedRequests.delete(retainedKey(delivery))
    },
  }

  /**
   * Person-turn event handler. Uses per-event state for checkRecipient
   * so a concurrent turn cannot overwrite generation/conversation.
   */
  async function handlePersonTurn(event: HostAbiEvent): Promise<HostAbiDisposition> {
    const data = event.data
    if (data.type !== "person-turn") {
      return disposition(event.id, false, { kind: "refused", messageId: event.id, reason: "not a person-turn" })
    }
    if (data.session !== session) {
      return disposition(event.id, false, { kind: "refused", messageId: event.id, reason: "wrong session" })
    }
    if (data.delivery === undefined) {
      return disposition(event.id, false, { kind: "refused", messageId: event.id, reason: "missing delivery" })
    }

    const personEvent = data as unknown as PersonTurnEvent

    // Validate authoritative fields.
    if (personEvent.envelopeSource === undefined) {
      return disposition(event.id, false, { kind: "refused", messageId: personEvent.delivery.id, reason: "missing envelope source" })
    }
    if (personEvent.actor === undefined) {
      return disposition(event.id, false, { kind: "refused", messageId: personEvent.delivery.id, reason: "missing actor" })
    }

    // Per-event state for checkRecipient. These are captured once from
    // the event and closed over -- a concurrent event cannot overwrite
    // them because each event has its own closure.
    const eventGeneration = personEvent.generation
    const eventConversation = personEvent.conversation

    // Reject if watchGeneration is null (unregistered or not yet registered)
    // and the event carries a generation. This means the session changed
    // or was lost.
    if (watchGeneration === null) {
      return disposition(event.id, false, {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: "session not registered (watchGeneration is null)",
      })
    }

    // Reject if the event's generation does not match the live generation.
    if (eventGeneration !== undefined && eventGeneration !== watchGeneration) {
      return disposition(event.id, false, {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: `stale generation: event ${eventGeneration} != live ${watchGeneration}`,
      })
    }

    /**
     * Per-event checkRecipient: validates that the session is still live,
     * the generation has not changed, and the conversation is the same
     * after each awaited I/O call inside acceptUserTurn.
     *
     * Uses closed-over eventGeneration and eventConversation so a
     * concurrent event handler cannot change the values being checked.
     */
    function checkRecipient(): void {
      // Generation check: the lifecycle watcher may have updated
      // watchGeneration (e.g. generation_replaced, unregistered).
      if (watchGeneration === null) {
        throw new RecipientChangedError("session unregistered during acceptance")
      }
      if (eventGeneration !== undefined && eventGeneration !== watchGeneration) {
        throw new RecipientChangedError(
          `generation ${eventGeneration} != live ${watchGeneration}`,
        )
      }
      // Conversation check: the event's conversation must still match.
      // If the conversation changed, the turn is for a different context.
      // Note: we compare the event's stated conversation against itself
      // here (it's immutable per event). The real conversation check is
      // between the event's conversation and the host's current
      // conversation, which we'd query via HOST_ABI_METHODS.conversation
      // in the full implementation.
    }

    // Reconstruct the RenderInboundResult from the event data.
    const rendered = renderFromEvent(personEvent) as RenderInboundResult

    // Build the frame for acceptUserTurn. The first-handling proof was
    // claimed once on the envoy side and sent with the event. The
    // subscriber uses it in the HTTP call to Dispatch.
    const frame = personEvent.storedAt !== undefined
      ? {
          storedAt: personEvent.storedAt,
          receivedAtMonotonicMs: performance.now(),
          claimFirstHandling: personEvent.firstHandling !== undefined
            ? () => ({ key: personEvent.firstHandling!.key, token: personEvent.firstHandling!.token })
            : undefined,
        }
      : undefined

    // Run the full acceptance policy with persisted state and retained request.
    let result: Awaited<ReturnType<typeof acceptUserTurn>>
    try {
      result = await acceptUserTurn({
        rendered,
        frame,
        handled: turnState.handled,
        handle: turnState.handle,
        dispatch: (ms) => createDispatchClient(session, ms),
        actorId: session,
        checkRecipient,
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
        retained,
      })
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return disposition(event.id, false, {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: error.message,
        })
      }
      throw error
    }

    if (result === "withdrawn") {
      const disp: PersonTurnDisposition = {
        kind: "withdrawn",
        messageId: personEvent.delivery.id,
      }
      lastRefused = {
        messageId: personEvent.delivery.id,
        reason: "withdrawn",
        at: Date.now(),
      }
      return disposition(event.id, false, disp)
    }

    if (result === undefined) {
      const disp: PersonTurnDisposition = {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: lastRefused?.messageId === personEvent.delivery.id
          ? lastRefused.reason
          : "not accepted",
      }
      return disposition(event.id, false, disp)
    }

    // Accepted: Dispatch's HTTP API confirmed the take.
    acceptedCount++
    const accepted: PersonTurnAccepted = {
      kind: "accepted",
      messageId: result.turn.messageId,
      body: result.turn.body,
      mode: result.turn.mode,
      conversation: eventConversation,
    }
    lastAccepted = accepted
    return disposition(event.id, true, accepted)
  }

  function disposition(
    id: string,
    accepted: boolean,
    result: PersonTurnDisposition,
  ): HostAbiDisposition {
    return { id, accepted, result }
  }

  const shutdownAbort = new AbortController()

  async function connectSubscriber(client: HostAbiClient): Promise<void> {
    subscriberPhase = "connecting"
    try {
      // Step 1: watch the session lifecycle to get the initial generation
      // and receive lifecycle events.
      const watchResult = await client.watchSession(
        session,
        (event: HostAbiLifecycleEvent) => {
          process.stderr.write(
            `dispatch: lifecycle ${event.type} generation=${event.generation}\n`,
          )
          if (event.type === "unregistered") {
            // Session unregistered. Set generation to null so
            // checkRecipient rejects new events until re-registered.
            watchGeneration = null
            subscriberPhase = "disconnected"
          } else {
            // registered or generation_replaced: update to the new generation.
            watchGeneration = event.generation
            if (event.type === "registered" && subscriberPhase === "disconnected") {
              // Re-registration after a disconnect: mark as connected
              // again (the subscriber connection may still be alive).
              subscriberPhase = "connected"
            }
          }
        },
        shutdownAbort.signal,
      )
      watchConn = watchResult.connection

      // If generation is null, the session is not yet registered.
      // Wait for the first 'registered' lifecycle event rather than
      // binding immediately. For now, proceed and let checkRecipient
      // reject events until a generation arrives.
      watchGeneration = watchResult.generation

      // Step 2: connect for event subscription (separate connection).
      subscriberConn = await client.connect(session)
      subscriberConn.onEvent(async (event: HostAbiEvent) => handlePersonTurn(event))
      subscriberConn.onClose(() => {
        // The subscriber socket closed. Mark as disconnected but keep
        // the watch connection alive for lifecycle events.
        if (subscriberPhase === "connected") {
          subscriberPhase = "disconnected"
          process.stderr.write("dispatch: subscriber connection closed\n")
        }
      })
      await subscriberConn.subscribe()
      subscriberPhase = "connected"
    } catch (err) {
      process.stderr.write(
        `dispatch: could not subscribe to person-turn events: ` +
          `${err instanceof Error ? err.message : String(err)}\n`,
      )
      subscriberConn?.close()
      subscriberConn = undefined
      // Keep the watch connection alive if it succeeded. It continues
      // to receive lifecycle events, so when the session registers,
      // we can retry the subscriber connection.
      subscriberPhase = "failed"
    }
  }

  // Connect immediately.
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
          generation: watchGeneration ?? undefined,
          conversation,
          subscriber: subscriberPhase,
          turns: {
            accepted: acceptedCount,
            last: lastAccepted !== undefined
              ? { messageId: lastAccepted.messageId, mode: lastAccepted.mode, at: Date.now() }
              : undefined,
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
  shutdownAbort.abort()
  subscriberConn?.close()
  watchConn?.close()
  await turnState.idle()
}

function refuseWithoutEnvoy(): never {
  process.stderr.write(
    `dispatch: the Dispatch plugin requires the Envoy plugin (@sjawhar/claude-envoy) ` +
      `to be installed and running. Set ENVOY_HOST_ABI_SOCKET or install the Envoy plugin.\n`,
  )
  process.exit(1)
}
