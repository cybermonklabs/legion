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
 *   its current subscription, refreshes the conversation, and re-subscribes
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
import type { HostAbiLifecycleEvent } from "@legion/host-abi"
import { version as packageVersion } from "../package.json" with {
  type: "json",
}
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "@legion/envoy-client/session-settings"
import {
  type PersonTurnAccepted,
  type SubscriberPhase,
  type DispatchLiveView,
  HOST_ABI_METHODS,
} from "@legion/pi-shared/person-turn-event"
import { configuredValue, pluginStateDirectory } from "./claude-session"
import {
  createSubscriberHandler,
  fileBackedRetained,
  type SubscriberState,
} from "./dispatch-subscriber"

const DISPATCH_INSTRUCTIONS =
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."

export const MCP_SERVER_INFO = { name: "dispatch", version: packageVersion } as const

const HOST = "claude" as const

const DISPATCH_USER_AGENT = `dispatch-server/${packageVersion}`

const HOST_ABI_SOCKET_VARIABLE = "ENVOY_HOST_ABI_SOCKET"

const RECONNECT_DELAY_MS = 2_000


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

  // ---- Retained acceptance (file-backed) ----
  let retained = undefined as ReturnType<typeof fileBackedRetained> | undefined
  try {
    const stateDir = pluginStateDirectory()
    retained = fileBackedRetained(stateDir)
  } catch {
    process.stderr.write("dispatch: CLAUDE_PLUGIN_DATA unset; retained acceptance disabled\n")
  }

  // ---- Subscriber state and handler ----
  // The subscriber factory (dispatch-subscriber.ts) owns the event
  // handler, pre-fetch cache, and checkRecipient logic. Production
  // and tests use the same factory.
  const subscriberState: SubscriberState = {
    generation: null,
    conversation: undefined,
    acceptedCount: 0,
    lastAccepted: undefined,
    lastRefused: undefined,
  }
  let subscriberPhase: SubscriberPhase = "not-started"
  let subscriberConn: HostAbiConnection | undefined
  let watchConn: HostAbiConnection | undefined

  const handlePersonTurn = createSubscriberHandler({
    session,
    hostAbi: hostAbi!,
    dispatch: (ms) => createDispatchClient(session, ms),
    retained,
    state: subscriberState,
  })

  async function refreshConversation(): Promise<string | undefined> {
    try {
      const result = await hostAbi!.call(HOST_ABI_METHODS.conversation, session)
      const conv = result as { conversation?: string } | undefined
      return conv?.conversation
    } catch {
      return undefined
    }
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
      const subscribedGeneration = subscriberState.generation
      conn.onEvent(async (event: HostAbiEvent) => {
        if (subscribedGeneration !== subscriberState.generation) {
          return { id: event.id, accepted: false, result: {
            kind: "refused",
            messageId: event.id,
            reason: `stale subscriber: subscribed at generation ${subscribedGeneration}, now ${subscriberState.generation}`,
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

    if (subscriberState.generation === null) {
      subscriberPhase = "disconnected"
      return
    }

    subscriberPhase = "connecting"

    const conv = await refreshConversation()
    if (conv !== undefined) {
      subscriberState.conversation = conv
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
            subscriberState.generation = null
            subscriberPhase = "disconnected"
          } else {
            subscriberState.generation = event.generation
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

      subscriberState.generation = watchResult.generation

      if (subscriberState.generation !== null) {
        const conv = await refreshConversation()
        if (conv !== undefined) {
          subscriberState.conversation = conv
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
          generation: subscriberState.generation ?? undefined,
          conversation,
          subscriber: subscriberPhase,
          turns: {
            accepted: subscriberState.acceptedCount,
            last: subscriberState.lastAccepted !== undefined
              ? { messageId: subscriberState.lastAccepted.messageId, mode: subscriberState.lastAccepted.mode, at: Date.now() }
              : undefined,
          },
          lastRefused: subscriberState.lastRefused,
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
