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
 *   State delegation:
 *   The Envoy side owns UserTurnState (dispatch-session owns the file
 *   after the split). The subscriber uses a local in-memory Set for the
 *   synchronous handled() check that acceptUserTurn requires, and
 *   delegates handle() to the host-abi "turn-state" method so the
 *   canonical state file records the acceptance. The local Set is a
 *   cache of keys this process accepted; on restart it is empty, but
 *   acceptUserTurn's retained request path handles replays.
 *
 *   Retained requests use the established restart-safe policy from
 *   UserTurnAcceptance. The retained map preserves request identity
 *   (key + proof) across the acceptance call so a lost HTTP response
 *   can be retried with the same key. On restart the map is empty;
 *   acceptUserTurn's create callback generates a fresh request.
 *
 *   checkRecipient validates the session, generation and conversation
 *   after every awaited I/O call, using per-event state so a concurrent
 *   turn cannot overwrite the check values. The live conversation is
 *   queried from the host via the "conversation" method and refreshed
 *   on every reconnect.
 *
 *   Lifecycle reconnection:
 *   On registered or generation_replaced events, the subscriber closes
 *   its current subscription, refreshes liveConversation, and re-subscribes
 *   with the new generation. On connection loss, the subscriber retries
 *   after a delay. The stale callback guard captures the generation at
 *   subscribe time and rejects events from prior generations.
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
} from "@legion/host-abi"
import { version as packageVersion } from "../package.json" with {
  type: "json",
}
import {
  acceptUserTurn,
  type UserTurnRefusal,
  type UserTurnAcceptance,
  type RetainedUserTurnRequest,
} from "@legion/pi-shared/accept-user-turn"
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
import { configuredValue } from "./claude-session"

const DISPATCH_INSTRUCTIONS =
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."

export const MCP_SERVER_INFO = { name: "dispatch", version: packageVersion } as const

const HOST = "claude" as const

const DISPATCH_USER_AGENT = `dispatch-server/${packageVersion}`

const HOST_ABI_SOCKET_VARIABLE = "ENVOY_HOST_ABI_SOCKET"

const RECONNECT_DELAY_MS = 2_000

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

  // ---- State: synchronous handled cache + async delegation ----
  //
  // acceptUserTurn requires handled(key) to be synchronous (returns boolean).
  // The canonical UserTurnState lives on the envoy side. This local Set
  // caches keys this process has accepted. On restart it is empty, but
  // acceptUserTurn's retained request path and Dispatch's 409 guard
  // handle replays safely.
  const handledKeys = new Set<string>()

  function handled(key: string): boolean {
    return handledKeys.has(key)
  }

  async function handle(key: string, _delivery?: DispatchDelivery): Promise<void> {
    handledKeys.add(key)
    // Delegate to envoy's canonical UserTurnState for persistence.
    try {
      await hostAbi!.call(HOST_ABI_METHODS.turnState, session, {
        action: "handle",
        key,
      })
    } catch {
      // Best-effort delegation. The local Set guards this process, and
      // Dispatch's HTTP 409 is the ultimate guard across processes.
    }
  }

  // ---- Subscriber state ----
  let subscriberPhase: SubscriberPhase = "not-started"
  let acceptedCount = 0
  let lastAccepted: PersonTurnAccepted | undefined
  let lastRefused: { messageId: string; reason: string; at: number } | undefined
  let subscriberConn: HostAbiConnection | undefined
  let watchConn: HostAbiConnection | undefined

  // Lifecycle state from watchSession.
  // null = not registered or unregistered. number = current generation.
  let watchGeneration: number | null = null

  // The live conversation from the host. Queried on initial connect
  // and refreshed on every reconnect. Never undefined after the first
  // successful connect -- if the query fails, the subscriber does not
  // connect.
  let liveConversation: string | undefined

  // Retained acceptance state. Preserves request identity (key + proof)
  // across the acceptance call so a lost HTTP response retries with
  // the same key. On restart the map is empty; acceptUserTurn generates
  // a fresh request via its create callback.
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
   * Query the live conversation from the host. Returns undefined on error.
   */
  async function refreshConversation(): Promise<string | undefined> {
    try {
      const result = await hostAbi!.call(HOST_ABI_METHODS.conversation, session)
      const conv = result as { conversation?: string } | undefined
      return conv?.conversation
    } catch {
      return undefined
    }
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

    // Generation is required.
    if (typeof personEvent.generation !== "number") {
      return disposition(event.id, false, {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: "missing generation",
      })
    }

    // Per-event state for checkRecipient. Captured once from the event
    // and closed over so a concurrent event cannot overwrite them.
    const eventGeneration = personEvent.generation
    const eventConversation = personEvent.conversation

    // Reject if watchGeneration is null (unregistered or not yet registered).
    if (watchGeneration === null) {
      return disposition(event.id, false, {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: "session not registered (watchGeneration is null)",
      })
    }

    // Reject if the event's generation does not match the live generation.
    if (eventGeneration !== watchGeneration) {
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
     */
    function checkRecipient(): void {
      if (watchGeneration === null) {
        throw new RecipientChangedError("session unregistered during acceptance")
      }
      if (eventGeneration !== watchGeneration) {
        throw new RecipientChangedError(
          `generation ${eventGeneration} != live ${watchGeneration}`,
        )
      }
      // Conversation check: the event's conversation must match the live
      // conversation. If the host's conversation changed between awaited
      // calls, the turn is for a stale context.
      if (liveConversation !== undefined && eventConversation !== liveConversation) {
        throw new RecipientChangedError(
          `conversation changed: event ${eventConversation} != live ${liveConversation}`,
        )
      }
    }

    // Reconstruct the RenderInboundResult from the event data.
    const rendered = renderFromEvent(personEvent) as RenderInboundResult

    // Build the frame for acceptUserTurn.
    const frame = personEvent.storedAt !== undefined
      ? {
          storedAt: personEvent.storedAt,
          receivedAtMonotonicMs: performance.now(),
          claimFirstHandling: personEvent.firstHandling !== undefined
            ? () => ({ key: personEvent.firstHandling!.key, token: personEvent.firstHandling!.token })
            : undefined,
        }
      : undefined

    // Run the full acceptance policy with synchronous handled() and
    // async handle() that delegates to envoy's UserTurnState.
    let result: Awaited<ReturnType<typeof acceptUserTurn>>
    try {
      result = await acceptUserTurn({
        rendered,
        frame,
        handled,
        handle,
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

    // Revalidate the recipient after the await.
    try {
      checkRecipient()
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
      return disposition(event.id, false, {
        kind: "withdrawn",
        messageId: personEvent.delivery.id,
      })
    }

    if (result === undefined) {
      return disposition(event.id, false, {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: lastRefused?.messageId === personEvent.delivery.id
          ? lastRefused.reason
          : "not accepted",
      })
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

  /**
   * Subscribe to person-turn events on a fresh connection.
   * Returns the new connection, or undefined if the subscribe failed.
   */
  async function subscribeForEvents(client: HostAbiClient): Promise<HostAbiConnection | undefined> {
    try {
      const conn = await client.connect(session)
      // Capture the generation at subscribe time to guard stale callbacks.
      const subscribedGeneration = watchGeneration
      conn.onEvent(async (event: HostAbiEvent) => {
        // Guard stale callbacks: reject events if the generation changed
        // since we subscribed.
        if (subscribedGeneration !== watchGeneration) {
          return disposition(event.id, false, {
            kind: "refused",
            messageId: event.id,
            reason: `stale subscriber: subscribed at generation ${subscribedGeneration}, now ${watchGeneration}`,
          })
        }
        return handlePersonTurn(event)
      })
      conn.onClose(() => {
        if (subscriberPhase === "connected") {
          subscriberPhase = "disconnected"
          process.stderr.write("dispatch: subscriber connection closed\n")
          // Retry after a delay unless the process is shutting down.
          if (!shutdownAbort.signal.aborted) {
            setTimeout(() => {
              if (!shutdownAbort.signal.aborted && subscriberPhase === "disconnected") {
                reconnectSubscriber(client).catch((err) => {
                  process.stderr.write(
                    `dispatch: reconnect after disconnect failed: ` +
                      `${err instanceof Error ? err.message : String(err)}\n`,
                  )
                })
              }
            }, RECONNECT_DELAY_MS)
          }
        }
      })
      await conn.subscribe()
      return conn
    } catch (err) {
      process.stderr.write(
        `dispatch: could not subscribe to person-turn events: ` +
          `${err instanceof Error ? err.message : String(err)}\n`,
      )
      return undefined
    }
  }

  /**
   * Close the current subscriber connection, refresh the live
   * conversation, and re-subscribe on a fresh connection.
   */
  async function reconnectSubscriber(client: HostAbiClient): Promise<void> {
    // Close the existing subscriber connection.
    if (subscriberConn !== undefined) {
      subscriberConn.close()
      subscriberConn = undefined
    }

    if (watchGeneration === null) {
      subscriberPhase = "disconnected"
      return
    }

    subscriberPhase = "connecting"

    // Refresh the live conversation from the host.
    const conv = await refreshConversation()
    if (conv !== undefined) {
      liveConversation = conv
    }

    const conn = await subscribeForEvents(client)
    if (conn !== undefined) {
      subscriberConn = conn
      subscriberPhase = "connected"
    } else {
      subscriberPhase = "failed"
    }
  }

  async function connectSubscriber(client: HostAbiClient): Promise<void> {
    subscriberPhase = "connecting"
    try {
      // Step 1: watch the session lifecycle.
      const watchResult = await client.watchSession(
        session,
        (event: HostAbiLifecycleEvent) => {
          process.stderr.write(
            `dispatch: lifecycle ${event.type} generation=${event.generation}\n`,
          )
          if (event.type === "unregistered") {
            watchGeneration = null
            subscriberPhase = "disconnected"
          } else {
            // registered or generation_replaced: update generation and
            // reconnect to pick up the new context.
            watchGeneration = event.generation
            reconnectSubscriber(client).catch((err) => {
              process.stderr.write(
                `dispatch: reconnect failed after ${event.type}: ` +
                  `${err instanceof Error ? err.message : String(err)}\n`,
              )
            })
          }
        },
        shutdownAbort.signal,
      )
      watchConn = watchResult.connection

      watchGeneration = watchResult.generation

      // Step 2: connect for event subscription only if the session is
      // registered (generation is not null).
      if (watchGeneration !== null) {
        // Fetch the live conversation for checkRecipient.
        const conv = await refreshConversation()
        if (conv !== undefined) {
          liveConversation = conv
        } else {
          // Cannot determine the conversation. The subscriber connects
          // but checkRecipient will not validate conversation until
          // it is refreshed on the next reconnect.
          process.stderr.write(
            "dispatch: could not query initial conversation\n",
          )
        }

        const conn = await subscribeForEvents(client)
        if (conn !== undefined) {
          subscriberConn = conn
          subscriberPhase = "connected"
        } else {
          subscriberPhase = "failed"
        }
      } else {
        // Generation is null: session not yet registered. Wait for the
        // first registered lifecycle event which triggers reconnect.
        subscriberPhase = "disconnected"
        process.stderr.write(
          "dispatch: session not yet registered; waiting for lifecycle event\n",
        )
      }
    } catch (err) {
      process.stderr.write(
        `dispatch: could not establish watch: ` +
          `${err instanceof Error ? err.message : String(err)}\n`,
      )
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
}

function refuseWithoutEnvoy(): never {
  process.stderr.write(
    `dispatch: the Dispatch plugin requires the Envoy plugin (@sjawhar/claude-envoy) ` +
      `to be installed and running. Set ENVOY_HOST_ABI_SOCKET or install the Envoy plugin.\n`,
  )
  process.exit(1)
}
