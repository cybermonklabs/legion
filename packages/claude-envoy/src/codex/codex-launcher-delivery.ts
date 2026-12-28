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
  // Track ends by turn ID so waitForTurnEnd can find an end that arrived
  // before the caller subscribed.
  const endedTurns = new Map<string, LauncherEndReason>()
  const stateListeners: Array<(state: ConversationState) => void> = []

  // --- Foreign-set conversation tracking ---
  //
  // Every conversation seen on the state stream that does not match the
  // current conversationId is added to foreignConversations.  When the
  // launcher says "other-conversation", awaitingConversationSwitch opens
  // the gate: the state handler then accepts the FIRST conversation NOT
  // in the foreign set (i.e. a genuinely new ID) and writes it directly
  // to conversationId.  The deliver loop NEVER sends payload to an
  // unverified conversation — it waits for the state handler to commit
  // the switch, then retries with the known-good conversationId.
  //
  // This prevents payload leakage: a helper thread's conversation was
  // seen before the switch gate opened and is in the foreign set, so the
  // state handler ignores it.
  const foreignConversations = new Set<string>()
  let awaitingConversationSwitch = false
  // Callbacks invoked when awaitingConversationSwitch transitions to false
  // (the state handler accepted a new conversation).
  const switchWaiters: Array<() => void> = []

  const ownedClient = options.client === undefined
  const client = options.client ?? createLauncherClient({
    socketPath: options.socketPath,
    signal,
    onError: (error) => warn(`launcher: ${messageFor(error)}`),
    onDisconnected: () => warn("launcher: socket disconnected"),
  })

  // Subscribe to conversation state to track turns and cwd.
  // Guard: when several threads share the same launcher socket, the
  // subscription delivers state for EVERY conversation.  Only process
  // turn/ended for OUR conversation.  Foreign conversations are
  // recorded in the foreign set.  When awaitingConversationSwitch is
  // true, the first conversation NOT in the foreign set replaces
  // conversationId and closes the gate — no deliver ever touches an
  // unverified conversation.
  const watcher = client.watchConversation((state) => {
    if (state.state === "open") {
      if (state.conversation !== conversationId) {
        if (awaitingConversationSwitch && !foreignConversations.has(state.conversation)) {
          // Genuinely new conversation — accept it as ours.
          conversationId = state.conversation
          awaitingConversationSwitch = false
          warn(`launcher: conversation switch accepted: ${state.conversation}`)
          // Process turn/ended from this event (fall through below).
          for (const cb of switchWaiters.splice(0)) {
            try { cb() } catch { /* swallow */ }
          }
        } else {
          // Known foreign conversation (or a foreign one seen for the
          // first time outside the switch gate).
          foreignConversations.add(state.conversation)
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
    // If we already saw the end for this turn, return immediately.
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
    // Double-check: the end may have arrived while we were setting up.
    const arrived = endedTurns.get(busyTurn)
    if (arrived !== undefined) {
      cleanup()
      return arrived
    }
    return promise
  }

  /**
   * Wait for the state stream to accept a new conversation.  Returns
   * when awaitingConversationSwitch transitions to false (meaning
   * conversationId has been updated).  Resolves immediately if the
   * switch already completed.
   */
  async function waitForConversationSwitch(combined: AbortSignal): Promise<void> {
    if (!awaitingConversationSwitch) return
    const { promise, resolve } = Promise.withResolvers<void>()
    const done = (): void => {
      cleanup()
      resolve()
    }
    const abort = (): void => {
      cleanup()
      resolve()
    }
    const cleanup = (): void => {
      const idx = switchWaiters.indexOf(done)
      if (idx >= 0) switchWaiters.splice(idx, 1)
      combined.removeEventListener("abort", abort)
    }
    switchWaiters.push(done)
    combined.addEventListener("abort", abort, { once: true })
    // Double-check: might have completed between entering and registering.
    if (!awaitingConversationSwitch) {
      cleanup()
      return
    }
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

    // Only pass `existing` when the launcher has confirmed the message was
    // written to the transcript. Busy proves nothing was written — no row.
    let existing: LauncherExistingMessage | undefined

    for (let attempt = 0; ; attempt++) {
      combined.throwIfAborted()

      // The deliver loop sends ONLY to conversationId, which the state
      // handler has verified.  No unverified candidate ever receives
      // payload blocks.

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
          // Another turn is running. Wait for it to end, then re-request.
          // Per draft9-v12: after EVERY end (including stopped), ask again.
          // Only the launcher's response to the re-request decides whether
          // to defer (stopped refusal) or start a new turn.
          warn(`launcher: turn busy (turn ${outcome.turn}), waiting for it to end`)
          const endReason = await waitForTurnEnd(outcome.turn)
          combined.throwIfAborted()

          // Busy proves nothing was written. Do not set existing — no row.

          if (endReason) {
            warn(`launcher: busy turn ended (${endReason}), re-requesting`)
          }
          // Always re-request. The launcher decides:
          // - started: the conversation already shows the message (repeated proof)
          // - stopped: the launcher answered busy for this message before the stop
          // - new turn: the message was not in the stopped turn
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
            // The conversation changed (e.g. after /new).  Open the
            // switch gate so the state handler can accept the genuine
            // new conversation from the foreign-set filter.  The
            // deliver loop does NOT send payload to any candidate — it
            // waits for the state handler to commit the new ID.
            awaitingConversationSwitch = true
            warn("launcher: conversation changed, waiting for state stream to identify new conversation")
            await waitForConversationSwitch(combined)
            combined.throwIfAborted()
            // conversationId has been updated by the state handler.
            // Retry the deliver with the verified conversation.
            continue
          }
          // v9/v12: "stopped" = person stopped the turn before the model read
          // the message, OR the launcher answered busy before that stop.
          // Keep the message for the next human turn, never restart.
          if (outcome.code === "stopped") {
            warn("launcher: turn stopped before model read, keeping message for next turn")
            return { outcome: "stopped" }
          }
          // closing or unknown: treat as closing
          return { outcome: "closing" }

        case "closing":
          return { outcome: "closing" }

        case "stopped":
          // Façade result from client: same as refused stopped.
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
