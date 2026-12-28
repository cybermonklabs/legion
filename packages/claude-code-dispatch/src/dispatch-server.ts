/**
 * dispatch-server: the Dispatch plugin's MCP server process.
 *
 * Person-turn policy:
 *   The subscriber receives PersonTurnEvent data from the Envoy plugin's
 *   host-abi server. It runs the full acceptance policy from
 *   acceptUserTurn (pi-shared/accept-user-turn), which calls Dispatch's
 *   HTTP API, tracks first-handling proofs, and handles withdrawal (409
 *   ACCEPT_WITHDRAWN).
 *
 *   State delegation:
 *   The Envoy side owns the durable UserTurnState (file-backed, restored
 *   on startup). The subscriber queries the envoy's "turn-state" method
 *   for handled() lookups and delegates handle() through it. For the
 *   synchronous handled(key) that acceptUserTurn requires, the subscriber
 *   pre-fetches the durable state from the envoy BEFORE each call and
 *   caches it in a local Set. On restart, the first query to the envoy
 *   reads the durable state file, so the cache is correct from the first
 *   event.
 *
 *   Retained acceptance: a file-backed UserTurnAcceptance stores the
 *   first-handling proof and timing in CLAUDE_PLUGIN_DATA/retained-acceptance/.
 *   On process restart after an interrupted HTTP acceptance, the retained
 *   request file lets acceptUserTurn retry with the same proof/timing.
 *   After successful acceptance or withdrawal, the file is removed.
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
import { readFile, writeFile, mkdir } from "node:fs/promises"
import { join } from "node:path"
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
  type UserTurnAcceptance,
  type RetainedUserTurnRequest,
  type UserTurnRefusal,
} from "@legion/pi-shared/accept-user-turn"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "@legion/envoy-client/session-settings"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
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

/**
 * File-backed UserTurnAcceptance for the dispatch plugin.
 *
 * When acceptUserTurn handles a new delivery, it calls request(delivery, create).
 * The create callback builds a RetainedUserTurnRequest with the first-handling
 * proof and timing. This implementation stores that request in a JSON file so it
 * survives process restart.
 *
 * On restart, if handled(key) returns true (from durable envoy state) but the
 * HTTP acceptance was interrupted, request(delivery) returns the stored request
 * so acceptUserTurn can retry with the same proof/timing.
 *
 * After successful acceptance or withdrawal, forget(delivery) removes the file.
 */
function fileBackedRetained(stateDir: string): UserTurnAcceptance {
  const retainedDir = join(stateDir, "retained-acceptance")

  function filePath(delivery: DispatchDelivery): string {
    return join(retainedDir, `${delivery.id}_${delivery.attempt}.json`)
  }

  return {
    async request(
      delivery: DispatchDelivery,
      create?: () => RetainedUserTurnRequest,
    ): Promise<RetainedUserTurnRequest | undefined> {
      const path = filePath(delivery)
      // Try to read an existing retained request (from a prior interrupted attempt).
      try {
        const data = await readFile(path, "utf8")
        const parsed = JSON.parse(data) as RetainedUserTurnRequest
        if (typeof parsed.key === "string") return parsed
      } catch {
        // File does not exist or is corrupt — fall through.
      }
      // No existing request. If no create callback, return undefined.
      if (create === undefined) return undefined
      // Create a new request and persist it.
      const request = create()
      try {
        await mkdir(retainedDir, { recursive: true })
        await writeFile(path, JSON.stringify(request), "utf8")
      } catch {
        // Best-effort persistence. If the write fails, the request is
        // still returned (the current attempt proceeds), but a restart
        // will not find it. Dispatch's HTTP 409 guards against double
        // acceptance.
      }
      return request
    },
    async forget(delivery: DispatchDelivery): Promise<void> {
      const path = filePath(delivery)
      try {
        const { unlink } = await import("node:fs/promises")
        await unlink(path)
      } catch {
        // Best-effort cleanup.
      }
    },
  }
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

  // ---- Durable handled cache ----
  //
  // acceptUserTurn:69 requires handled(key): boolean (synchronous).
  // The canonical UserTurnState lives on the envoy side, backed by a
  // durable state file restored on startup. This local Set caches the
  // result of each pre-fetch query so handled() is synchronous.
  //
  // On each event, BEFORE calling acceptUserTurn, the subscriber queries
  // the envoy's turn-state method for the specific key. If the envoy
  // says it's handled, the key is added to the local Set. After acceptance,
  // handle() delegates to the envoy and adds to the cache only after
  // the delegation succeeds.
  //
  // On restart, the envoy's durable state file still has all prior keys.
  // The first query reads from that file, so the cache is correct from
  // the first event.
  const handledKeys = new Set<string>()

  /**
   * Pre-fetch the handled state for a key from the envoy's durable
   * UserTurnState. Populates the local cache so the synchronous
   * handled() check returns the correct value.
   *
   * On error, does NOT add the key -- treats it as not handled. This is
   * safe: Dispatch's HTTP 409 is the ultimate duplicate guard.
   */
  async function prefetchHandled(key: string): Promise<void> {
    try {
      const result = await hostAbi!.call(HOST_ABI_METHODS.turnState, session, {
        action: "handled",
        key,
      }) as { handled?: boolean } | undefined
      if (result?.handled === true) {
        handledKeys.add(key)
      }
    } catch {
      // Best-effort: treat as not handled. Dispatch 409 guards.
    }
  }

  /**
   * Synchronous handled check. Called by acceptUserTurn at line 171.
   * Returns the value from the pre-fetched cache.
   */
  function handled(key: string): boolean {
    return handledKeys.has(key)
  }

  /**
   * Mark a key as handled. Delegates to the envoy's durable UserTurnState
   * FIRST, then caches locally only on success. If delegation fails, the
   * key is NOT cached (safe: Dispatch 409 guards).
   */
  async function handle(key: string, _delivery?: DispatchDelivery): Promise<void> {
    try {
      await hostAbi!.call(HOST_ABI_METHODS.turnState, session, {
        action: "handle",
        key,
      })
      handledKeys.add(key)
    } catch {
      // If the envoy is unreachable, do NOT cache the key locally.
      // The next attempt will query the envoy again. Dispatch's HTTP
      // 409 prevents double acceptance.
    }
  }

  // ---- Retained acceptance (file-backed) ----
  // On process restart after an interrupted HTTP acceptance, the retained
  // request file lets acceptUserTurn retry with the same first-handling
  // proof and timing. Without this, handled(key) returns true (from
  // durable envoy state), request is undefined, and the turn is lost.
  let retained: UserTurnAcceptance | undefined
  try {
    const stateDir = pluginStateDirectory()
    retained = fileBackedRetained(stateDir)
  } catch {
    // CLAUDE_PLUGIN_DATA not set — no retained acceptance. Dispatch 409
    // is the fallback duplicate guard.
    process.stderr.write("dispatch: CLAUDE_PLUGIN_DATA unset; retained acceptance disabled\n")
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
  // and refreshed on every reconnect. undefined means unknown.
  let liveConversation: string | undefined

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
      return { id: event.id, accepted: false, result: { kind: "refused", messageId: event.id, reason: "not a person-turn" } }
    }
    if (data.session !== session) {
      return { id: event.id, accepted: false, result: { kind: "refused", messageId: event.id, reason: "wrong session" } }
    }
    if (data.delivery === undefined) {
      return { id: event.id, accepted: false, result: { kind: "refused", messageId: event.id, reason: "missing delivery" } }
    }

    const personEvent = data as unknown as PersonTurnEvent

    // Validate authoritative fields.
    if (personEvent.envelopeSource === undefined) {
      return { id: event.id, accepted: false, result: { kind: "refused", messageId: personEvent.delivery.id, reason: "missing envelope source" } }
    }
    if (personEvent.actor === undefined) {
      return { id: event.id, accepted: false, result: { kind: "refused", messageId: personEvent.delivery.id, reason: "missing actor" } }
    }

    // Generation is required.
    if (typeof personEvent.generation !== "number") {
      return { id: event.id, accepted: false, result: {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: "missing generation",
      } }
    }

    // Per-event state for checkRecipient. Captured once from the event
    // and closed over so a concurrent event cannot overwrite them.
    const eventGeneration = personEvent.generation
    const eventConversation = personEvent.conversation

    // Reject if watchGeneration is null (unregistered or not yet registered).
    if (watchGeneration === null) {
      return { id: event.id, accepted: false, result: {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: "session not registered (watchGeneration is null)",
      } }
    }

    // Reject if the event's generation does not match the live generation.
    if (eventGeneration !== watchGeneration) {
      return { id: event.id, accepted: false, result: {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: `stale generation: event ${eventGeneration} != live ${watchGeneration}`,
      } }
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
      if (liveConversation !== undefined && eventConversation !== undefined &&
          eventConversation !== liveConversation) {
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

    // Pre-fetch the handled state from the envoy's durable UserTurnState
    // BEFORE calling acceptUserTurn. This turns the synchronous handled()
    // from "empty on restart" to "durable lookup, cached synchronously".
    const attemptKey = handledAttemptKey(personEvent.delivery.id, personEvent.delivery.attempt)
    await prefetchHandled(attemptKey)

    // Post-I/O revalidation: the pre-fetch was an async call, so the
    // generation or conversation could have changed.
    try {
      checkRecipient()
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return { id: event.id, accepted: false, result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: error.message,
        } }
      }
      throw error
    }

    // Run the full acceptance policy with synchronous handled() (pre-fetched),
    // async handle() that delegates to envoy's durable UserTurnState, and
    // file-backed retained acceptance for interrupted HTTP accept retry.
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
        retained,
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
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return { id: event.id, accepted: false, result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: error.message,
        } }
      }
      throw error
    }

    // Post-await revalidation: the acceptance was an async call, so the
    // generation or conversation could have changed during it.
    try {
      checkRecipient()
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return { id: event.id, accepted: false, result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: error.message,
        } }
      }
      throw error
    }

    if (result === "withdrawn") {
      return { id: event.id, accepted: false, result: {
        kind: "withdrawn",
        messageId: personEvent.delivery.id,
      } }
    }

    if (result === undefined) {
      return { id: event.id, accepted: false, result: {
        kind: "refused",
        messageId: personEvent.delivery.id,
        reason: lastRefused?.messageId === personEvent.delivery.id
          ? lastRefused.reason
          : "not accepted",
      } }
    }

    // Accepted: Dispatch's HTTP API confirmed the take.
    acceptedCount++
    const accepted: PersonTurnAccepted = {
      kind: "accepted",
      messageId: result.turn.messageId,
      body: result.turn.body,
      mode: result.turn.mode,
      conversation: eventConversation ?? liveConversation ?? session,
    }
    lastAccepted = accepted
    return { id: event.id, accepted: true, result: accepted }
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
        if (subscribedGeneration !== watchGeneration) {
          return { id: event.id, accepted: false, result: {
            kind: "refused",
            messageId: event.id,
            reason: `stale subscriber: subscribed at generation ${subscribedGeneration}, now ${watchGeneration}`,
          } }
        }
        return handlePersonTurn(event)
      })
      conn.onClose(() => {
        if (subscriberPhase === "connected") {
          subscriberPhase = "disconnected"
          process.stderr.write("dispatch: subscriber connection closed\n")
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
    if (subscriberConn !== undefined) {
      subscriberConn.close()
      subscriberConn = undefined
    }

    if (watchGeneration === null) {
      subscriberPhase = "disconnected"
      return
    }

    subscriberPhase = "connecting"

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

      if (watchGeneration !== null) {
        const conv = await refreshConversation()
        if (conv !== undefined) {
          liveConversation = conv
        } else {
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
