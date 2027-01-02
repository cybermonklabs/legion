import {
  legacyAgentSubject,
  ROLE_TOPIC_PREFIX,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { z } from "zod"
import { type PullRequestCardHandoff, renderInbound } from "../../envoy-client/src/delivery"
import { messageFor } from "../../envoy-client/src/errors"
import {
  followRefusal,
  subscribeAnswer,
  unsubscribeAnswer,
} from "../../envoy-client/src/host/follow-answers"
import { FollowedTopics, noLongerFollowed } from "../../envoy-client/src/host/followed-topics"
import { type RemovalRequest, removalRequest } from "../../envoy-client/src/host/removals"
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
import type { PullRequestLifecycle } from "../../envoy-client/src/pull-request-view"
import { decodeRelayFrame } from "../../envoy-client/src/relay-frame"
import { refusingEmptyTopics, warningsForNamedTopics } from "../../envoy-client/src/stream-topics"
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
  expandSubscriptionTopics,
  mergeInterestSources,
} from "../../envoy-client/src/transport"
import { realZodSchemaApi } from "../../envoy-client/src/zod-schema-api"
import { deliveryIdentity, relayDeliveryKey } from "./channel-topics"

export type { AcpContentBlock, LauncherDeliveryOutcome, StopAnswer }
export { LAUNCHER_SOCKET_VARIABLE }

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
  heldMessages: readonly HeldMessage[]
  endedTurns: ReadonlySet<string>
}

export interface FallbackReader {
  readonly deliver: (
    messageId: string,
    blocks: readonly AcpContentBlock[],
    checks?: PullRequestCardHandoff,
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
  readonly relay?: {
    readonly connection: InboundConnection
    readonly sessionId: string
    readonly followsReady?: Promise<void>
  }
  readonly follows?: {
    readonly topics: () => readonly string[] | undefined
    readonly asked?: () => readonly string[]
    readonly followedAfter?: (topic: string, at: number) => boolean
    readonly end: (
      topics: readonly string[],
      closedAt: number | undefined,
      id: string,
      pullRequest?: string,
      lifecycle?: PullRequestLifecycle,
    ) => Promise<unknown>
    readonly removeRequested?: (request: RemovalRequest) => Promise<void>
    readonly reopened?: (event: PullRequestLifecycle) => Promise<void>
  }
  readonly progressIntervalMs?: number
}

const ENDED_TURNS_CAP = 50
class SkippedCheckCard extends Error {}
export function createFallbackReader(
  client: LauncherClient,
  warn: (text: string) => void,
): FallbackReader {
  const endedTurns = new Set<string>()
  const reader: FallbackReaderState = {
    conversation: undefined,
    cwd: undefined,
    currentTurn: undefined,
    conversationOpen: false,
    heldMessages: [],
    endedTurns,
  }

  let shuttingDown = false
  const turnEndWaiters: Array<{ resolve: () => void; reject: (e: Error) => void }> = []
  const openWaiters: Array<{ resolve: () => void; reject: (e: Error) => void }> = []
  const busyEndedWaiters: Array<{ turn: string; resolve: () => void; reject: (e: Error) => void }> =
    []
  const conversationChangeWaiters: Array<{ resolve: () => void; reject: (e: Error) => void }> = []
  let busySignalCounter = 0
  let conversationGeneration = 0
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
    conversationGeneration++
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
      endedTurns.add(update.ended.turn)
      if (endedTurns.size > ENDED_TURNS_CAP) {
        const excess = endedTurns.size - ENDED_TURNS_CAP
        let count = 0
        for (const key of endedTurns) {
          if (count >= excess) break
          endedTurns.delete(key)
          count++
        }
      }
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
    deliver(messageId, blocks, checks) {
      const work = deliveryLock.then(async () => {
        if (shuttingDown) throw new Error("the fallback reader is shutting down")
        if (reader.conversation === undefined) throw new Error("the conversation is not open")

        while (reader.currentTurn !== undefined) {
          warn(`a turn runs; holding message ${messageId} until it ends`)
          await waitForTurnEnd()
          if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
        }

        for (;;) {
          const liveConversation: string | undefined = reader.conversation
          if (liveConversation === undefined)
            throw new Error("the conversation closed while waiting")

          const first = blocks[0]
          const prepared =
            checks === undefined || first?.type !== "text" ? undefined : checks(first.text)
          const text = prepared instanceof Promise ? await prepared : prepared
          if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
          if (liveConversation !== reader.conversation) continue
          if (checks !== undefined && text === undefined) throw new SkippedCheckCard()
          const signalBefore = busySignalCounter
          const generationBefore = conversationGeneration
          const result = await client.deliver(
            liveConversation,
            messageId,
            text === undefined ? blocks : [{ type: "text", text }, ...blocks.slice(1)],
          )

          if (result.outcome === "confirmed") {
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
            if (endedTurns.has(result.turn)) {
              continue
            }
            if (busySignalCounter === signalBefore) {
              await waitForBusyTurnEnd(result.turn)
            }
            if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
            continue
          }

          if (result.outcome === "refused" && result.code === "other-conversation") {
            warn(`message ${messageId} refused: other-conversation; waiting for new conversation`)
            if (conversationGeneration === generationBefore) {
              await waitForConversationChange()
              if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
            }
            continue
          }

          if (result.outcome === "refused" && result.code === "not-open") {
            warn(`message ${messageId} refused: not-open; waiting for conversation to open`)
            if (conversationGeneration === generationBefore) {
              await waitForConversationChange()
              if (shuttingDown) throw new Error("the fallback reader shut down while waiting")
            }
            while (reader.conversation === undefined) {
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

export interface TopicTracker {
  readonly epoch: string
  readonly followed: FollowedTopics
  save(): Promise<void>
  inOrder<T>(change: () => Promise<T>): Promise<T>
}

export function createTopicTracker(
  save?: () => Promise<void>,
  warn: (text: string) => void = console.warn,
): TopicTracker {
  let changes: Promise<unknown> = Promise.resolve()
  return {
    epoch: crypto.randomUUID(),
    followed: new FollowedTopics(),
    async save() {
      try {
        await save?.()
      } catch (error) {
        warn(`could not save follows: ${messageFor(error)}`)
      }
    },
    inOrder(change) {
      const changed = changes.then(change)
      changes = changed.catch(() => undefined)
      return changed
    },
  }
}

export async function executeFallbackTool(
  identity: FallbackIdentity,
  client: EnvoyClient,
  topicTracker: TopicTracker,
  name: string,
  input: unknown,
  stopping: boolean,
  exactTopics = false,
): Promise<unknown> {
  const refusal = followRefusal(name, { stopping })
  if (refusal !== undefined) throw new Error(refusal)
  const { epoch, followed } = topicTracker
  const inbox = legacyAgentSubject(identity.id)
  const spec = envoyToolSpecs.find((candidate) => candidate.name === name)
  if (spec === undefined) throw new Error(`unsupported Envoy tool: ${name}`)
  const op = spec.operation
  switch (op) {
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
      const { named, refusals } = refusingEmptyTopics(args.topics)
      return await topicTracker.inOrder(async () => {
        const at = Date.now()
        const { requested, followedBefore, fresh } = followed.follow(named, inbox, at)
        const answer = await client
          .subscribe({
            sessionID: identity.id,
            topics: [...followed],
            exactTopics: true,
            directory: identity.directory,
            port: 0,
            title: "envoy-fallback",
            driving: false,
            delivery: { consumer: true, epoch },
            plugin: { name: "envoy-fallback", version: "1.0.0" },
            transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
          })
          .catch((error: unknown) => {
            for (const topic of fresh) followed.delete(topic)
            throw error
          })
        followed.ask(named, at, at)
        await topicTracker.save()
        const warnings = [...refusals, ...warningsForNamedTopics(answer, named)]
        return subscribeAnswer({ requested, followedBefore, warnings })
      })
    }
    case EnvoyToolOperation.unsubscribe: {
      const args = parseArguments(spec, input)
      return await topicTracker.inOrder(async () => {
        const named =
          args.topics === undefined
            ? undefined
            : exactTopics
              ? args.topics
              : followed.endedBy(args.topics)
        const ending = (named ?? [...followed]).filter((topic) => followed.has(topic))
        const isForRole = (topic: string): boolean => topic.startsWith(ROLE_TOPIC_PREFIX)
        const followedForRole = ending.filter(isForRole)
        const ended = new Set(ending.filter((topic) => !isForRole(topic)))
        const topics = noLongerFollowed(
          exactTopics ? [...ended] : expandSubscriptionTopics([...ended]),
          (form) => form === inbox || (followed.has(form) && !ended.has(form)),
        )
        if (topics.length > 0) {
          await client.unsubscribe({ sessionID: identity.id, topics, exactTopics: true })
        }
        const removed = [...ended].filter((topic) => followed.delete(topic))
        await topicTracker.save()
        return unsubscribeAnswer({ named, removed, inbox, followedForRole })
      })
    }
    case EnvoyToolOperation.listInterests: {
      parseArguments(spec, input)
      const registry = await client.getInterest(identity.id)
      const interests = mergeInterestSources(registry.topics, [...followed])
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
      throw new Error(`unsupported Envoy tool operation: ${op}`)
  }
}
export type { EnvoyClient, EnvoyClientConfig }
export { createEnvoyClient }

export interface FallbackServer {
  readonly reader: FallbackReader
  readonly shutdown: () => void
  readonly whenReady: () => Promise<void>
}

export function primaryPluginActive(): boolean {
  const v = process.env[PRIMARY_PLUGIN_VARIABLE]
  return v !== undefined && v !== "" && v !== "0"
}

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
  let cleanupProgress: (() => void) | undefined
  const relayReady = options.relay !== undefined ? Promise.withResolvers<void>() : undefined
  const relayReadyPromise = relayReady?.promise ?? Promise.resolve()
  if (options.relay !== undefined) {
    const { connection, sessionId } = options.relay
    const progressMs = options.progressIntervalMs ?? 20_000
    const encoder = new TextEncoder()
    const delivered = new Set<string>()
    const inFlight = new Map<string, string[]>()
    const closes = new Map<string, () => Promise<unknown>>()
    const progressTimers = new Map<string, ReturnType<typeof setInterval>>()

    const ack = (reply: string, body: string): void => {
      if (reply === "") return
      connection.publish(reply, encoder.encode(body))
    }

    const startProgress = (msgId: string): void => {
      if (progressTimers.has(msgId)) return
      const timer = setInterval(() => {
        const replies = inFlight.get(msgId)
        if (replies === undefined) {
          clearInterval(timer)
          progressTimers.delete(msgId)
          return
        }
        for (const r of replies) ack(r, "progress")
      }, progressMs)
      progressTimers.set(msgId, timer)
    }

    const stopProgress = (msgId: string): void => {
      const timer = progressTimers.get(msgId)
      if (timer !== undefined) {
        clearInterval(timer)
        progressTimers.delete(msgId)
      }
    }

    const stopAllProgress = (): void => {
      for (const timer of progressTimers.values()) clearInterval(timer)
      progressTimers.clear()
    }
    cleanupProgress = stopAllProgress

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
      storedAtMs: number,
    ): Promise<void> => {
      const identity = deliveryIdentity(data)
      const messageId = identity?.event_id ?? relayDeliveryKey(identity, subject)

      if (messageId === undefined) {
        options.warn(
          `relay: no stable event ID in frame at seq ${streamSeq}; skipping (cannot deduplicate)`,
        )
        ack(reply, "done")
        return
      }
      if (delivered.has(messageId)) {
        ack(reply, "done")
        return
      }

      const existing = inFlight.get(messageId)
      if (existing !== undefined) {
        for (const r of existing) ack(r, "progress")
        inFlight.set(messageId, [reply])
        ack(reply, "received")
        return
      }

      const retryClose = closes.get(messageId)
      const request = removalRequest({ data, storedAtMs }, sessionId, options.warn)
      if (request !== undefined) {
        try {
          await options.follows?.removeRequested?.(request)
        } catch (error) {
          options.warn(`could not save a subscription removal: ${String(error)}`)
          ack(reply, "nak")
          return
        }
      }
      const processed = Promise.withResolvers<void>()
      const follows = options.follows?.topics()
      const rendered = renderInbound(data, sessionId, subject, undefined, {
        follows,
        currentFollows: options.follows?.topics,
        reofferChecks: (again) => {
          void processed.promise
            .then(async () => {
              if (controller.signal.aborted) return
              await deliverRelayMessage(again, subject, "", streamSeq, storedAtMs)
            })
            .catch((error: unknown) =>
              options.warn(`a reinstated check settlement was not shown: ${String(error)}`),
            )
        },
        askedFollows: options.follows?.asked?.(),
        followedAfter: options.follows?.followedAfter,
        followsUnknown: options.follows !== undefined && follows === undefined,
      })
      const lifecycle = rendered.pullRequestLifecycle
      if (lifecycle?.action === "reopened") {
        try {
          await options.follows?.reopened?.(lifecycle)
        } catch (error) {
          options.warn(`could not save the reopen: ${String(error)}`)
          ack(reply, "nak")
          return
        }
      }
      if (delivered.has(messageId) || (rendered.skip && retryClose === undefined)) {
        ack(reply, "done")
        return
      }

      const blocks: AcpContentBlock[] = [{ type: "text", text: rendered.content }]
      if (rendered.pictures !== undefined) {
        for (const url of rendered.pictures) {
          blocks.push({ type: "resource_link", name: url, uri: url })
        }
      }

      ack(reply, "received")
      inFlight.set(messageId, [reply])
      startProgress(messageId)
      try {
        if (rendered.startsTurn === false) options.warn(rendered.content)
        const result =
          retryClose === undefined && rendered.startsTurn !== false
            ? await reader.deliver(messageId, blocks, rendered.pullRequestCardAtHandoff)
            : undefined
        if (result === undefined || result.outcome === "confirmed") {
          if (retryClose !== undefined) {
            await retryClose()
          } else {
            const ended = rendered.afterPullRequestCardShown?.()
            const unknown = rendered.closeWithoutFollowsWhenShown?.() === true
            const followState = options.follows
            if (followState !== undefined && (ended !== undefined || unknown)) {
              const save = async () => {
                const topics = rendered.afterPullRequestCardShown?.()
                const unresolved = rendered.closeWithoutFollowsWhenShown?.() === true
                if (topics === undefined && !unresolved) return
                await followState.end(
                  topics ?? [],
                  rendered.envelope?.issued_at,
                  messageId,
                  unresolved ? (rendered.envelope?.topic ?? subject) : undefined,
                  lifecycle,
                )
              }
              closes.set(messageId, save)
              await save()
            }
          }
          closes.delete(messageId)
          delivered.add(messageId)
          evictDelivered()
        }
        stopProgress(messageId)
        const replies = inFlight.get(messageId) ?? []
        inFlight.delete(messageId)
        if (delivered.has(messageId)) {
          for (const r of replies) ack(r, "done")
        } else {
          for (const r of replies) ack(r, "nak")
        }
      } catch (error) {
        stopProgress(messageId)
        const errReplies = inFlight.get(messageId) ?? [reply]
        inFlight.delete(messageId)
        if (error instanceof SkippedCheckCard) {
          for (const r of errReplies) ack(r, "done")
          return
        }
        const message = error instanceof Error ? error.message : "unknown"
        options.warn(`relay delivery failed: ${message}`)
        for (const r of errReplies) ack(r, "nak")
      } finally {
        rendered.discardPullRequestCard?.()
        processed.resolve()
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
            await options.relay?.followsReady
            for await (const message of sub) {
              const decoded = decodeRelayFrame(message)
              if ("error" in decoded) {
                options.warn(`relay: undecodable frame: ${decoded.error}`)
                if (message.reply) ack(message.reply, "nak")
                continue
              }
              const { frame } = decoded
              void deliverRelayMessage(
                frame.data,
                frame.subject,
                frame.reply,
                frame.streamSeq,
                frame.storedAtMs,
              )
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
      cleanupProgress?.()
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
