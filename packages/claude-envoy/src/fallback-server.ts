import { z } from "zod"
import { renderInbound } from "../../envoy-client/src/delivery"
import type {
  InboundConnection,
  InboundSubscription,
} from "../../envoy-client/src/inbound-connection"
import {
  type AcpContentBlock,
  type ConversationState,
  type ConversationWatcher,
  createLauncherClient,
  LAUNCHER_SOCKET_VARIABLE,
  type LauncherClient,
  type LauncherDeliveryOutcome,
  type StopAnswer,
} from "../../envoy-client/src/launcher-client"
import { machineID } from "../../envoy-client/src/machine"
import { decodeRelayFrame } from "../../envoy-client/src/relay-frame"
import {
  EnvoyToolOperation,
  envoyToolSpecs,
  keyTakenDetails,
  keyTakenText,
  publishConfirmationText,
  publishResultDetails,
  sendConfirmationText,
  type ToolArgumentsByOperation,
  type ToolSpec,
  toMessageMetadata,
} from "../../envoy-client/src/tool-contract"
import {
  createEnvoyClient,
  type EnvoyClient,
  type EnvoyClientConfig,
  mergeInterestSources,
} from "../../envoy-client/src/transport"
import { realZodSchemaApi } from "../../envoy-client/src/zod-schema-api"

export type { AcpContentBlock, LauncherDeliveryOutcome, StopAnswer }
export { LAUNCHER_SOCKET_VARIABLE }

/**
 * The environment variable set by a primary Envoy plugin (claude-envoy channel
 * server, pi-envoy, codex plugin) to signal that it owns the session's Envoy
 * registration. When set, the fallback server must not start a second reader.
 */
export const PRIMARY_PLUGIN_VARIABLE = "ENVOY_PRIMARY_PLUGIN"

export interface HeldMessage {
  readonly messageId: string
  readonly blocks: readonly AcpContentBlock[]
}

export interface FallbackReaderState {
  conversation: string | undefined
  cwd: string | undefined
  currentTurn: string | undefined
  conversationOpen: boolean
  /** Messages whose turns were stopped by a person before the model read them. */
  heldMessages: readonly HeldMessage[]
}

export interface FallbackReader {
  /**
   * Deliver a message through the launcher. Waits for any running turn to end
   * before requesting a new one. Serialises concurrent deliveries through a
   * mutex so each message gets its own turn request in order.
   */
  readonly deliver: (
    messageId: string,
    blocks: readonly AcpContentBlock[],
  ) => Promise<LauncherDeliveryOutcome>
  readonly stop: (turn: string) => Promise<StopAnswer>
  readonly state: () => Readonly<FallbackReaderState>
  readonly shutdown: () => void
  readonly waitForOpen: () => Promise<void>
}

export interface FallbackServerOptions {
  readonly socketPath: string
  readonly warn: (text: string) => void
  readonly signal?: AbortSignal
  /**
   * When set, the server subscribes to inbound Envoy messages on this relay
   * connection after the conversation opens, using ConsumerDelivery.
   * This is the production inbound path: Envoy's authenticated listener relay
   * transport delivers messages through the WebSocket, not through an HTTP POST.
   */
  readonly relay?: {
    readonly connection: InboundConnection
    readonly sessionId: string
  }
}

export function createFallbackReader(
  client: LauncherClient,
  warn: (text: string) => void,
): FallbackReader {
  const reader: FallbackReaderState = {
    conversation: undefined,
    cwd: undefined,
    currentTurn: undefined,
    conversationOpen: false,
    heldMessages: [],
  }

  let shuttingDown = false
  const turnEndWaiters: Array<{ resolve: () => void; reject: (e: Error) => void }> = []
  const openWaiters: Array<{ resolve: () => void; reject: (e: Error) => void }> = []
  const busyEndedWaiters: Array<{ turn: string; resolve: () => void; reject: (e: Error) => void }> =
    []
  const conversationChangeWaiters: Array<{ resolve: () => void; reject: (e: Error) => void }> = []
  // Monotonic counter incremented by fireBusyEnded and fireAllBusyEnded.
  // The deliver loop captures this before client.deliver() and skips the
  // wait if it changed — handling the race where the ended/not-open/gap
  // update arrives in the same socket data event as the busy answer.
  let busySignalCounter = 0
  let deliveryLock: Promise<void> = Promise.resolve()
  let watcher: ConversationWatcher | undefined

  const fireBusyEnded = (endedTurn: string): void => {
    busySignalCounter++
    for (let i = busyEndedWaiters.length - 1; i >= 0; i--) {
      const waiter = busyEndedWaiters[i]
      if (waiter?.turn === endedTurn) {
        waiter.resolve()
        busyEndedWaiters.splice(i, 1)
      }
    }
  }

  const fireAllBusyEnded = (): void => {
    busySignalCounter++
    for (const w of busyEndedWaiters.splice(0)) w.resolve()
  }

  const fireConversationChange = (): void => {
    for (const w of conversationChangeWaiters.splice(0)) w.resolve()
  }

  const handleState = (update: ConversationState): void => {
    if (shuttingDown) return
    if (update.state === "not-open") {
      reader.conversation = undefined
      reader.currentTurn = undefined
      fireAllBusyEnded()
      fireConversationChange()
      for (const w of turnEndWaiters.splice(0)) w.resolve()
      return
    }

    const previousConversation = reader.conversation
    reader.conversation = update.conversation
    reader.cwd = update.cwd

    // Fire when the conversation changes: either between two different IDs
    // (other-conversation) or from undefined to a value (reopen after not-open).
    if (previousConversation !== update.conversation) {
      fireConversationChange()
    }

    if (!reader.conversationOpen) {
      reader.conversationOpen = true
      for (const w of openWaiters.splice(0)) w.resolve()
    }

    if (update.gap === true) {
      fireAllBusyEnded()
    }

    if (update.ended !== undefined) {
      fireBusyEnded(update.ended.turn)
      if (reader.currentTurn === update.ended.turn) {
        reader.currentTurn = undefined
        for (const w of turnEndWaiters.splice(0)) w.resolve()
      }
      return
    }

    if (update.turn !== undefined) {
      reader.currentTurn = update.turn
    } else if (reader.currentTurn !== undefined) {
      reader.currentTurn = undefined
      for (const w of turnEndWaiters.splice(0)) w.resolve()
    }
  }

  watcher = client.watchConversation(handleState)

  const waitForTurnEnd = (): Promise<void> => {
    if (reader.currentTurn === undefined) return Promise.resolve()
    const { promise, resolve, reject } = Promise.withResolvers<void>()
    turnEndWaiters.push({ resolve, reject })
    return promise
  }

  const waitForBusyTurnEnd = (turn: string): Promise<void> => {
    const { promise, resolve, reject } = Promise.withResolvers<void>()
    busyEndedWaiters.push({ turn, resolve, reject })
    return promise
  }

  const waitForConversationChange = (): Promise<void> => {
    const { promise, resolve, reject } = Promise.withResolvers<void>()
    conversationChangeWaiters.push({ resolve, reject })
    return promise
  }

  const rejectAll = (reason: string): void => {
    const error = new Error(reason)
    for (const w of turnEndWaiters.splice(0)) w.reject(error)
    for (const w of openWaiters.splice(0)) w.reject(error)
    for (const w of busyEndedWaiters.splice(0)) w.reject(error)
    for (const w of conversationChangeWaiters.splice(0)) w.reject(error)
  }

  return {
    deliver(messageId, blocks) {
      const work = deliveryLock.then(async () => {
        if (shuttingDown) throw new Error("the fallback reader is shutting down")
        if (reader.conversation === undefined) throw new Error("the conversation is not open")

        while (reader.currentTurn !== undefined) {
          warn(`a turn runs; holding message ${messageId} until it ends`)
          await waitForTurnEnd()
          if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
        }

        for (;;) {
          const liveConversation = reader.conversation
          if (liveConversation === undefined)
            throw new Error("the conversation closed while waiting")

          const signalBefore = busySignalCounter
          const result = await client.deliver(liveConversation, messageId, blocks)

          if (result.outcome === "confirmed") {
            reader.currentTurn = result.turn
            if (reader.heldMessages.length > 0) {
              reader.heldMessages = reader.heldMessages.filter((h) => h.messageId !== messageId)
            }
            return result
          }

          if (result.outcome === "stopped") {
            if (!reader.heldMessages.some((h) => h.messageId === messageId)) {
              reader.heldMessages = [...reader.heldMessages, { messageId, blocks }]
            }
            warn(`message ${messageId} stopped by a person; kept for the next turn`)
            return result
          }

          if (result.outcome === "busy") {
            warn(`message ${messageId} got busy (turn ${result.turn}); waiting for turn to end`)
            if (busySignalCounter === signalBefore) {
              await waitForBusyTurnEnd(result.turn)
            }
            if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
            continue
          }

          if (result.outcome === "refused" && result.code === "other-conversation") {
            warn(`message ${messageId} refused: other-conversation; waiting for new conversation`)
            if (reader.conversation === liveConversation) {
              await waitForConversationChange()
              if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
            }
            continue
          }

          if (result.outcome === "refused" && result.code === "not-open") {
            // Contract line 34: "Asks again." Wait for the conversation
            // to open (or reopen after close) without tight-looping.
            warn(`message ${messageId} refused: not-open; waiting for conversation to open`)
            if (reader.conversation === undefined) {
              await waitForConversationChange()
              if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
            }
            continue
          }

          return result
        }
      })
      deliveryLock = work.then(
        () => {},
        () => {},
      )
      return work
    },

    stop(turn) {
      const conversation = reader.conversation
      if (conversation === undefined) return Promise.resolve({ state: "nothing" } as StopAnswer)
      return client.stop(conversation, turn)
    },

    state() {
      return { ...reader }
    },

    shutdown() {
      if (shuttingDown) return
      shuttingDown = true
      reader.heldMessages = []
      rejectAll("the fallback reader is shutting down")
      watcher?.stop()
      client.destroy()
    },

    waitForOpen() {
      if (reader.conversationOpen) return Promise.resolve()
      const { promise, resolve, reject } = Promise.withResolvers<void>()
      openWaiters.push({ resolve, reject })
      return promise
    },
  }
}

/**
 * Session identity for the fallback server's tool handling.
 */
export interface FallbackIdentity {
  readonly id: string
  readonly directory: string
}

const argumentSchemas = new WeakMap<ToolSpec, z.ZodObject<z.ZodRawShape>>()
function argumentsSchema(spec: ToolSpec): z.ZodObject<z.ZodRawShape> {
  let schema = argumentSchemas.get(spec)
  if (schema === undefined) {
    schema = z.object(spec.arguments(realZodSchemaApi) as z.ZodRawShape)
    argumentSchemas.set(spec, schema)
  }
  return schema
}

function parseArguments<Operation extends EnvoyToolOperation>(
  spec: ToolSpec & { readonly operation: Operation },
  input: unknown,
): ToolArgumentsByOperation[Operation] {
  return argumentsSchema(spec).parse(input) as ToolArgumentsByOperation[Operation]
}

/**
 * Tool definitions for the MCP server. Returns the envoy tool specs with
 * JSON schemas for each tool's arguments.
 */
export function fallbackToolDefinitions() {
  return envoyToolSpecs.map((spec) => ({
    name: spec.name,
    description: spec.description,
    inputSchema: z.toJSONSchema(argumentsSchema(spec)),
  }))
}

export function mcpResult(value: unknown): {
  readonly content: readonly { readonly type: "text"; readonly text: string }[]
} {
  return { content: [{ type: "text", text: JSON.stringify(value) }] }
}

/**
 * Tracks the topics this fallback server follows. A simple in-memory set.
 */
export interface TopicTracker {
  add(topics: readonly string[]): string[]
  remove(topics?: readonly string[]): string[]
  topics(): readonly string[]
}

export function createTopicTracker(): TopicTracker {
  const followed = new Set<string>()
  return {
    add(topics: readonly string[]): string[] {
      const added: string[] = []
      for (const t of topics) {
        if (!followed.has(t)) {
          followed.add(t)
          added.push(t)
        }
      }
      return added
    },
    remove(topics?: readonly string[]): string[] {
      if (topics === undefined) {
        const removed = [...followed]
        followed.clear()
        return removed
      }
      const removed: string[] = []
      for (const t of topics) {
        if (followed.delete(t)) removed.push(t)
      }
      return removed
    },
    topics(): readonly string[] {
      return [...followed]
    },
  }
}

/**
 * Execute an Envoy tool call against the given Envoy HTTP client.
 * Handles subscribe, unsubscribe, send, publish, whoami, listSessions,
 * setRole, getRole, listInterests, and inbox.
 */
export async function executeFallbackTool(
  identity: FallbackIdentity,
  client: EnvoyClient,
  topicTracker: TopicTracker,
  name: string,
  input: unknown,
): Promise<unknown> {
  const spec = envoyToolSpecs.find((candidate) => candidate.name === name)
  if (spec === undefined) throw new Error(`unsupported Envoy tool: ${name}`)
  switch (spec.operation) {
    case EnvoyToolOperation.send: {
      const args = parseArguments(spec, input)
      const result = await client.send({
        source: "agent",
        sourceSessionID: identity.id,
        targetSessionID: args.session_id,
        message: args.message,
        ...(args.idempotency_key === undefined ? {} : { idempotencyKey: args.idempotency_key }),
        ...toMessageMetadata(args),
      })
      if (result.keyTaken !== undefined) {
        return { message: keyTakenText(result, "envoy_send"), ...keyTakenDetails(result) }
      }
      return {
        message: sendConfirmationText(result),
        event_id: result.envelope.event_id,
        recipient: result.recipient,
        recipient_state: result.recipientState,
        confirmed: result.confirmed,
        state: result.state,
        ...(result.lastSeen === undefined ? {} : { last_seen: result.lastSeen }),
      }
    }
    case EnvoyToolOperation.publish: {
      const args = parseArguments(spec, input)
      const result = await client.publish({
        source: "agent",
        sourceSessionID: identity.id,
        topic: args.topic,
        message: args.message,
        ...toMessageMetadata(args),
      })
      if (result.keyTaken !== undefined) {
        return { message: keyTakenText(result, "envoy_publish"), ...keyTakenDetails(result) }
      }
      return {
        message: publishConfirmationText(result, { senderNamed: true }),
        event_id: result.envelope.event_id,
        topic: result.envelope.topic,
        ...publishResultDetails(result),
      }
    }
    case EnvoyToolOperation.subscribe: {
      const args = parseArguments(spec, input)
      const added = topicTracker.add(args.topics)
      const result = await client.subscribe({
        sessionID: identity.id,
        topics: topicTracker.topics() as string[],
        directory: identity.directory,
        port: 0,
        title: "envoy-fallback",
        driving: false,
        delivery: { consumer: true, epoch: crypto.randomUUID() },
        plugin: { name: "envoy-fallback", version: "1.0.0" },
      })
      return { added, ...result }
    }
    case EnvoyToolOperation.unsubscribe: {
      const args = parseArguments(spec, input)
      const removed = topicTracker.remove(args.topics)
      return { removed, kept: [] }
    }
    case EnvoyToolOperation.listInterests: {
      parseArguments(spec, input)
      const registry = await client.getInterest(identity.id)
      const interests = mergeInterestSources(registry.topics, topicTracker.topics() as string[])
      return {
        ...registry,
        topics: [...interests.keys()],
        interests: [...interests].map(([topic, source]) => ({ topic, source })),
      }
    }
    case EnvoyToolOperation.whoami:
      parseArguments(spec, input)
      return { session_id: identity.id, machine_id: machineID(), dir: identity.directory }
    case EnvoyToolOperation.listSessions: {
      const args = parseArguments(spec, input)
      const sessions = await client.listSessions({
        ...(args.dir === undefined ? {} : { directory: args.dir }),
        ...(args.title === undefined ? {} : { title: args.title }),
        include: "unresponsive",
      })
      return sessions
    }
    case EnvoyToolOperation.setRole: {
      const args = parseArguments(spec, input)
      const result = await client.setRole({
        sessionID: identity.id,
        role: args.role,
      })
      return result
    }
    case EnvoyToolOperation.getRole: {
      const args = parseArguments(spec, input)
      return client.getRole(args.role)
    }
    case EnvoyToolOperation.inbox:
      parseArguments(spec, input)
      return { deliveries: [] }
    case EnvoyToolOperation.slackPost:
      throw new Error("slack_post is not supported by the fallback server")
    default:
      throw new Error(`unsupported Envoy tool operation: ${spec.operation}`)
  }
}
export type { EnvoyClient, EnvoyClientConfig }
export { createEnvoyClient }

export interface FallbackServer {
  readonly reader: FallbackReader
  readonly shutdown: () => void
  /**
   * Resolves when the conversation is open and the relay subscription (if any)
   * is established. The caller should await this before claiming readiness.
   */
  readonly whenReady: () => Promise<void>
}

/**
 * Returns true when a primary Envoy plugin is active for this session. The
 * fallback server must not start in that case — a second reader would
 * duplicate deliveries or fight for the Envoy subscription.
 */
export function primaryPluginActive(): boolean {
  const v = process.env[PRIMARY_PLUGIN_VARIABLE]
  return v !== undefined && v !== "" && v !== "0"
}

/**
 * Maximum number of delivered message IDs to retain for deduplication.
 * When the cap is reached, the oldest entries are evicted (FIFO order,
 * which JS Set insertion order guarantees).
 */
const DELIVERED_ID_CAP = 10_000

export function createFallbackServer(options: FallbackServerOptions): FallbackServer {
  const controller = new AbortController()
  const client = createLauncherClient({
    socketPath: options.socketPath,
    signal: controller.signal,
    onError: (error) => options.warn(`launcher: ${error.message}`),
  })
  const reader = createFallbackReader(client, options.warn)

  let relaySubscription: InboundSubscription | undefined
  const relayReady = options.relay !== undefined ? Promise.withResolvers<void>() : undefined
  const relayReadyPromise = relayReady?.promise ?? Promise.resolve()

  if (options.relay !== undefined) {
    const { connection, sessionId } = options.relay
    const encoder = new TextEncoder()
    // Deduplication: track message IDs that were successfully delivered
    // (ACKed). After a relay disconnect + reconnect, the relay re-delivers
    // unacknowledged messages. Without dedup, the same message would create
    // multiple turn requests. NAKed messages are NOT tracked — the relay
    // should retry those. The set is capped to prevent unbounded growth.
    const delivered = new Set<string>()

    const ack = (reply: string, body: string): void => {
      connection.publish(reply, encoder.encode(body))
    }

    const evictDelivered = (): void => {
      if (delivered.size <= DELIVERED_ID_CAP) return
      const excess = delivered.size - DELIVERED_ID_CAP
      let count = 0
      for (const key of delivered) {
        if (count >= excess) break
        delivered.delete(key)
        count++
      }
    }

    const deliverRelayMessage = async (
      data: string,
      subject: string,
      reply: string,
      streamSeq: number,
    ): Promise<void> => {
      // Extract stable message identity. Without event_id or dedupe_key the
      // message cannot be safely deduped across restarts — NAK so the relay
      // retries rather than inventing a sequence-based ID that breaks on
      // reconnect.
      let messageId: string | undefined
      try {
        const parsed = JSON.parse(data) as Record<string, unknown>
        const id = parsed["event_id"] ?? parsed["dedupe_key"]
        messageId = typeof id === "string" && id !== "" ? id : undefined
      } catch {
        // JSON parse failure — no stable identity available
      }

      if (messageId === undefined) {
        options.warn(`relay: no stable event ID in frame at seq ${streamSeq}; NAKing`)
        ack(reply, "nak")
        return
      }

      // Skip duplicate: already ACKed in a prior delivery.
      if (delivered.has(messageId)) {
        ack(reply, "done")
        return
      }

      const rendered = renderInbound(data, sessionId, subject)
      if (rendered.skip) {
        ack(reply, "done")
        return
      }

      const blocks: AcpContentBlock[] = [{ type: "text", text: rendered.content }]
      // Include non-text content from the rendered input. Pictures arrive
      // as URLs; pass them as resource_link blocks so the launcher can
      // substitute a text placeholder when the program does not take images.
      if (rendered.pictures !== undefined) {
        for (const url of rendered.pictures) {
          blocks.push({ type: "resource_link", name: url, uri: url })
        }
      }

      try {
        const result = await reader.deliver(messageId, blocks)
        if (result.outcome === "confirmed") {
          delivered.add(messageId)
          evictDelivered()
          ack(reply, "done")
        } else {
          // stopped, closing, or any other refusal: NAK so Envoy keeps
          // the message. Do NOT add to delivered — the relay should retry.
          ack(reply, "nak")
        }
      } catch (error) {
        const message = error instanceof Error ? error.message : "unknown"
        options.warn(`relay delivery failed: ${message}`)
        ack(reply, "nak")
      }
    }

    void reader.waitForOpen().then(() => {
      if (reader.state().conversationOpen) {
        const deliverSub = `notifications.envoy.deliver.${sessionId}`
        const sub = connection.subscribe(deliverSub)
        relaySubscription = sub
        relayReady?.resolve()
        void (async () => {
          try {
            for await (const message of sub) {
              const decoded = decodeRelayFrame(message)
              if ("error" in decoded) {
                options.warn(`relay: undecodable frame: ${decoded.error}`)
                // NAK undecodable frames so the relay can retry with a
                // corrected frame or after a protocol upgrade, instead of
                // silently losing the message.
                if (message.reply) ack(message.reply, "nak")
                continue
              }
              const { frame } = decoded
              void deliverRelayMessage(frame.data, frame.subject, frame.reply, frame.streamSeq)
            }
          } catch (error) {
            const msg = error instanceof Error ? error.message : "unknown"
            options.warn(`relay subscription ended: ${msg}`)
          }
        })()
      }
    })
  }

  return {
    reader,
    shutdown() {
      controller.abort()
      relaySubscription?.unsubscribe()
      reader.shutdown()
    },
    async whenReady() {
      await reader.waitForOpen()
      await relayReadyPromise
    },
  }
}
