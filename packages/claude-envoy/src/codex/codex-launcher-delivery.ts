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
  const { socketPath, sessionId, warn, signal } = options
  let conversationId = sessionId
  let currentTurn: string | undefined
  let lastEndReason: LauncherEndReason | undefined
  // Track ends by turn ID so waitForTurnEnd can find an end that arrived
  // before the caller subscribed.
  const endedTurns = new Map<string, LauncherEndReason>()
  const stateListeners: Array<(state: ConversationState) => void> = []
  // Set when the launcher says "other-conversation": the next open
  // state from the stream replaces conversationId so the retry uses
  // the real conversation.  Reset once a state is accepted.
  let awaitingConversationSwitch = false

  const client = createLauncherClient({
    socketPath,
    signal,
    onError: (error) => warn(`launcher: ${messageFor(error)}`),
    onDisconnected: () => warn("launcher: socket disconnected"),
  })

  // Subscribe to conversation state to track turns and cwd.
  // Guard: when several threads share the same launcher socket, the
  // subscription delivers state for EVERY conversation.  Only process
  // state for OUR conversation (the one whose ID matches our current
  // conversationId, OR the next one after the launcher signals
  // "other-conversation").  Without this filter the first foreign
  // update rewrites conversationId and all subsequent delivers go to
  // the wrong thread.
  const watcher = client.watchConversation((state) => {
    if (state.state === "open") {
      if (state.conversation !== conversationId) {
        // Accept this conversation only if the launcher told us our
        // conversation changed (awaitingConversationSwitch).  Otherwise
        // this is a foreign thread's state — ignore it.
        if (!awaitingConversationSwitch) return
        conversationId = state.conversation
        awaitingConversationSwitch = false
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
            // The launcher says our conversation ID is stale.  Open the
            // watcher guard so the next state update replaces it, then
            // retry.  Without this, the guard would filter the
            // replacement and the loop would spin.
            awaitingConversationSwitch = true
            warn("launcher: conversation changed, waiting for updated conversation ID")
            await delay(NOT_OPEN_RETRY_MS)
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
      client.destroy()
    },
  }
}
