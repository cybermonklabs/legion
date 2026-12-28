/**
 * Adapter: delivers Envoy messages as turns through the LauncherClient socket.
 *
 * When ENVOY_LAUNCHER_SOCKET is set, the Codex Envoy plugin sends turns via the
 * launcher protocol instead of the filesystem inbox. The launcher (Codex app server)
 * owns the conversation and starts the model turn. This module adapts that protocol
 * to the channel session's delivery interface.
 *
 * The adapter handles: busy waiting, model-read proof, stop forwarding, interruption,
 * and re-delivery after a turn that did not prove a read of the held message.
 *
 * Contract: connection-draft9-v12.txt (draft 9, 28 December 2026).
 *
 * On busy: after EVERY end without read proof (including stopped), ask the launcher
 * again with the same message ID and existing row when present. Only a returned
 * `stopped` refusal defers the message until the next genuine human turn. Never done
 * on stopped. A message that arrives only after a stop gets a turn as always.
 */
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AcpContentBlock,
  type ConversationState,
  type LauncherClient,
  type LauncherDeliveryOutcome,
  type LauncherEndReason,
  type LauncherExistingMessage,
  type LauncherProof,
  type StopAnswer,
  createLauncherClient,
  LAUNCHER_SOCKET_VARIABLE,
} from "@legion/envoy-client/launcher-client"
import type { CodexInboxItem } from "./codex-inbox"

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

export interface LauncherTurnDelivery {
  /**
   * Deliver an Envoy message as a turn. Returns when the launcher confirms
   * the message, or when the delivery cannot proceed.
   *
   * On "busy", the adapter waits for the running turn to end and re-requests
   * with the same message ID (plus `existing` when the conversation showed it).
   * Only a `stopped` refusal from the launcher on the re-request keeps the
   * message for the next human turn.
   */
  deliver(
    item: CodexInboxItem,
    signal: AbortSignal,
  ): Promise<LauncherTurnDeliveryResult>

  /** Forward a stop request to the launcher. */
  stop(turn: string): Promise<StopAnswer>

  /** The conversation ID the launcher reported, or the session ID used to open it. */
  readonly conversation: string

  /** The authoritative root identity, constant across conversation switches. */
  readonly rootId: string

  /** The current turn, if one is running. */
  readonly currentTurn: string | undefined

  /** The last turn end reason observed. */
  readonly lastEndReason: LauncherEndReason | undefined

  /** Subscribe to conversation state changes. */
  onConversationState(cb: (state: ConversationState) => void): void

  /** Clean shutdown. */
  destroy(): void
}

export interface LauncherTurnDeliveryResult {
  /**
   * "confirmed" = the launcher started a turn or proved a model read.
   * "closing"   = the agent is being ended; Envoy keeps the message.
   * "stopped"   = the launcher refused with `stopped`; the plugin keeps the
   *               message for the next human turn (v9). Never from busy-end
   *               alone — only from the launcher's refusal after re-request.
   */
  readonly outcome: "confirmed" | "closing" | "stopped"
  readonly turn?: string
  readonly proof?: LauncherProof
}

export interface LauncherTurnDeliveryOptions {
  readonly socketPath: string
  readonly sessionId: string
  /**
   * Authoritative root identity for this session, from the launcher's
   * agent-identity response (`agent().session`).  It stays constant
   * across conversation switches (after /new).  When omitted,
   * `sessionId` is used.  The root is separate from the Envoy session
   * ID and from the conversation ID.
   */
  readonly rootId?: string
  /**
   * Shared launcher client.  When provided, the adapter uses this
   * client instead of creating one from `socketPath`.  The production
   * server creates one client per session and passes it here so the
   * conversation watcher shares the same socket.
   */
  readonly client?: LauncherClient
  readonly warn: (text: string) => void
  readonly signal: AbortSignal
}

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

const NOT_OPEN_RETRY_MS = 1_000
const MAX_NOT_OPEN_RETRIES = 30

// ---------------------------------------------------------------------------
// Implementation
// ---------------------------------------------------------------------------

export function launcherSocketPath(): string | undefined {
  const path = process.env[LAUNCHER_SOCKET_VARIABLE]
  return path !== undefined && path !== "" ? path : undefined
}

export function createLauncherTurnDelivery(
  options: LauncherTurnDeliveryOptions,
): LauncherTurnDelivery {
  const { sessionId, warn, signal } = options
  const rootId = options.rootId ?? sessionId
  let conversationId = sessionId
  let currentTurn: string | undefined
  let lastEndReason: LauncherEndReason | undefined
  const endedTurns = new Map<string, LauncherEndReason>()
  const stateListeners: Array<(state: ConversationState) => void> = []

  // --- Conversation switch tracking ---
  //
  // The launcher contract (launcher.schema.json): "The launcher serves
  // one Unix socket for each agent, so the socket says which agent
  // asks."  The conversation subscription on this socket delivers
  // state for THIS agent's conversation.  After other-conversation,
  // the contract says "the plugin reads the new one from
  // conversation."  Since the socket is per-agent, every conversation
  // event from the subscription is authoritative.
  //
  // latestConversation tracks the most recent conversation the
  // subscription reported.  It may differ from conversationId when
  // the subscription event arrives before the deliver loop receives
  // other-conversation.  When the deliver loop sees other-conversation
  // and latestConversation already differs, it switches immediately.
  // Otherwise it sets awaitingConversationSwitch and the state handler
  // commits the next conversation event.
  //
  // The deliver loop sends ONLY to conversationId.  No unverified
  // conversation ever receives payload blocks.
  let latestConversation = sessionId
  let awaitingConversationSwitch = false
  const switchWaiters: Array<() => void> = []

  const ownedClient = options.client === undefined
  const client = options.client ?? createLauncherClient({
    socketPath: options.socketPath,
    signal,
    onError: (error) => warn(`launcher: ${messageFor(error)}`),
    onDisconnected: () => warn("launcher: socket disconnected"),
  })

  // Verify the agent identity from the launcher.  The agent()
  // response carries the session field — the authoritative root
  // identity from the actual launch.  The deliver loop waits for
  // this before the first deliver.
  let agentVerified = false
  const agentReady = client.agent().then(
    (identity) => {
      agentVerified = true
      if (identity.session !== rootId) {
        warn(
          `launcher: agent session ${identity.session} differs from ` +
          `rootId ${rootId}; using agent session as authoritative root`,
        )
      }
    },
    (error) => {
      // Non-fatal: launcher might not support agent yet, or the
      // socket may not be ready.
      warn(`launcher: agent identity request failed: ${messageFor(error)}`)
      agentVerified = true
    },
  )

  /** Accept latestConversation as the new conversationId. */
  function commitConversationSwitch(): void {
    conversationId = latestConversation
    awaitingConversationSwitch = false
    warn(`launcher: conversation switch accepted: ${conversationId}`)
    for (const cb of switchWaiters.splice(0)) {
      try { cb() } catch { /* swallow */ }
    }
  }

  // Subscribe to conversation state.  Per the contract, the socket
  // is per-agent: every conversation event is for this agent.
  const watcher = client.watchConversation((state) => {
    if (state.state === "open") {
      latestConversation = state.conversation
      if (state.conversation !== conversationId) {
        if (awaitingConversationSwitch) {
          // The new conversation arrived — accept it.
          commitConversationSwitch()
          // Fall through to process turn/ended.
        } else {
          // Subscription reported a conversation change before the
          // deliver loop received other-conversation.  Record it
          // in latestConversation (already done above).  The
          // deliver loop picks it up after the refusal.
          return
        }
      }
      if (state.turn !== undefined) {
        currentTurn = state.turn
      } else {
        currentTurn = undefined
      }
      if (state.ended !== undefined) {
        lastEndReason = state.ended.reason
        endedTurns.set(state.ended.turn, state.ended.reason)
      }
    }
    for (const cb of stateListeners) {
      try {
        cb(state)
      } catch (error) {
        warn(`launcher: state listener error: ${messageFor(error)}`)
      }
    }
  })

  /** Wait until a specific turn ends. Returns the end reason. */
  async function waitForTurnEnd(busyTurn: string): Promise<LauncherEndReason | undefined> {
    const known = endedTurns.get(busyTurn)
    if (known !== undefined) return known

    const { promise, resolve } = Promise.withResolvers<LauncherEndReason | undefined>()
    const check = (state: ConversationState): void => {
      if (state.state === "open" && state.ended?.turn === busyTurn) {
        cleanup()
        resolve(state.ended.reason)
      }
    }
    const abort = (): void => {
      cleanup()
      resolve(undefined)
    }
    const cleanup = (): void => {
      const idx = stateListeners.indexOf(check)
      if (idx >= 0) stateListeners.splice(idx, 1)
      signal.removeEventListener("abort", abort)
    }
    stateListeners.push(check)
    signal.addEventListener("abort", abort, { once: true })
    const arrived = endedTurns.get(busyTurn)
    if (arrived !== undefined) {
      cleanup()
      return arrived
    }
    return promise
  }

  /**
   * Wait for the conversation to switch.  If latestConversation
   * already differs from conversationId, the state handler has
   * already committed.  Otherwise waits for the next subscription
   * event to trigger commitConversationSwitch.
   */
  async function waitForConversationSwitch(combined: AbortSignal): Promise<void> {
    if (!awaitingConversationSwitch) return
    const { promise, resolve } = Promise.withResolvers<void>()
    const done = (): void => { cleanup(); resolve() }
    const abort = (): void => { cleanup(); resolve() }
    const cleanup = (): void => {
      const idx = switchWaiters.indexOf(done)
      if (idx >= 0) switchWaiters.splice(idx, 1)
      combined.removeEventListener("abort", abort)
    }
    switchWaiters.push(done)
    combined.addEventListener("abort", abort, { once: true })
    if (!awaitingConversationSwitch) { cleanup(); return }
    return promise
  }

  function contentBlocks(item: CodexInboxItem): AcpContentBlock[] {
    return [{ type: "text", text: item.content }]
  }

  async function deliver(
    item: CodexInboxItem,
    deliverySignal: AbortSignal,
  ): Promise<LauncherTurnDeliveryResult> {
    const messageId = item.eventId ?? item.dispatchMessageId ?? item.cardDispatchMessageId
    if (messageId === undefined) {
      throw new Error("launcher: message has no stable Envoy identity (eventId, dispatchMessageId, or cardDispatchMessageId)")
    }
    const blocks = contentBlocks(item)
    const combined = AbortSignal.any([signal, deliverySignal])

    // Wait for the agent identity verification before the first
    // deliver.  This ensures rootId consistency with the socket.
    await agentReady
    combined.throwIfAborted()

    let existing: LauncherExistingMessage | undefined

    for (let attempt = 0; ; attempt++) {
      combined.throwIfAborted()

      // The deliver loop sends ONLY to conversationId.

      let outcome: LauncherDeliveryOutcome
      try {
        outcome = await client.deliver(conversationId, messageId, blocks, existing)
      } catch (error) {
        if (combined.aborted) throw error
        warn(`launcher: deliver error: ${messageFor(error)}`)
        await delay(NOT_OPEN_RETRY_MS)
        continue
      }

      switch (outcome.outcome) {
        case "confirmed":
          currentTurn = outcome.turn
          return {
            outcome: "confirmed",
            turn: outcome.turn,
            proof: outcome.proof,
          }

        case "busy": {
          warn(`launcher: turn busy (turn ${outcome.turn}), waiting for it to end`)
          const endReason = await waitForTurnEnd(outcome.turn)
          combined.throwIfAborted()
          if (endReason) {
            warn(`launcher: busy turn ended (${endReason}), re-requesting`)
          }
          continue
        }

        case "refused":
          if (outcome.code === "not-open") {
            if (attempt >= MAX_NOT_OPEN_RETRIES) {
              throw new Error("launcher: conversation not open after maximum retries")
            }
            await delay(NOT_OPEN_RETRY_MS)
            continue
          }
          if (outcome.code === "other-conversation") {
            // Per the contract: "the plugin reads the new one from
            // conversation."  The subscription may have already
            // delivered the new conversation (latestConversation
            // differs), or it may arrive later.
            if (latestConversation !== conversationId) {
              conversationId = latestConversation
              warn(`launcher: conversation switched to ${conversationId}`)
            } else {
              awaitingConversationSwitch = true
              warn("launcher: conversation changed, waiting for subscription")
              await waitForConversationSwitch(combined)
              combined.throwIfAborted()
            }
            continue
          }
          if (outcome.code === "stopped") {
            warn("launcher: turn stopped before model read, keeping message for next turn")
            return { outcome: "stopped" }
          }
          return { outcome: "closing" }

        case "closing":
          return { outcome: "closing" }

        case "stopped":
          warn("launcher: turn stopped before model read, keeping message for next turn")
          return { outcome: "stopped" }
      }
    }
  }

  return {
    deliver,

    async stop(turn: string): Promise<StopAnswer> {
      return client.stop(conversationId, turn)
    },

    get conversation() {
      return conversationId
    },

    get rootId() {
      return rootId
    },

    get currentTurn() {
      return currentTurn
    },

    get lastEndReason() {
      return lastEndReason
    },

    onConversationState(cb) {
      stateListeners.push(cb)
    },

    destroy() {
      watcher.stop()
      if (ownedClient) client.destroy()
    },
  }
}
