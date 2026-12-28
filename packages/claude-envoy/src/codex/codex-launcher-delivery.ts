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
   * Authoritative root identity for this session, separate from the Envoy
   * session ID and from the conversation ID.  The root stays constant across
   * conversation switches (e.g. after /new).  When omitted, `sessionId` is
   * used.  After the launcher says "other-conversation", only a conversation
   * the launcher itself confirms (by accepting or returning "busy" on a
   * deliver) replaces conversationId — the state stream alone cannot
   * distinguish this session's new conversation from a helper thread's.
   */
  readonly rootId?: string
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
  const rootId = options.rootId ?? sessionId
  let conversationId = sessionId
  let currentTurn: string | undefined
  let lastEndReason: LauncherEndReason | undefined
  // Track ends by turn ID so waitForTurnEnd can find an end that arrived
  // before the caller subscribed.
  const endedTurns = new Map<string, LauncherEndReason>()
  const stateListeners: Array<(state: ConversationState) => void> = []
  // Set when the launcher says "other-conversation": state events with a
  // new conversation go into candidateConversation instead of replacing
  // conversationId directly.  The deliver loop validates the candidate by
  // attempting a deliver; only a confirmed or busy response from the
  // launcher promotes it.  This prevents an interleaved helper thread's
  // state event from hijacking delivery.
  let awaitingConversationSwitch = false
  // The candidate conversation observed from the state stream while
  // awaitingConversationSwitch is true.  Set to undefined until the state
  // stream delivers a conversation that differs from conversationId.
  let candidateConversation: string | undefined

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
  // conversationId).  When awaitingConversationSwitch is true, a
  // different conversation becomes a candidate — it is not accepted
  // until the deliver loop confirms it with the launcher.  Without
  // this two-step gate the first foreign update would rewrite
  // conversationId and all subsequent delivers would go to the wrong
  // thread.
  const watcher = client.watchConversation((state) => {
    if (state.state === "open") {
      if (state.conversation !== conversationId) {
        if (awaitingConversationSwitch) {
          // Store as candidate; the deliver loop validates it.
          candidateConversation = state.conversation
        }
        // Either way, do not process turn/ended for a foreign conversation.
        return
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

      // When a conversation switch is pending and the state stream has
      // offered a candidate, try the candidate — but only commit to it
      // if the launcher confirms or returns busy.
      const tryConversation = (awaitingConversationSwitch && candidateConversation !== undefined)
        ? candidateConversation
        : conversationId

      let outcome: LauncherDeliveryOutcome
      try {
        outcome = await client.deliver(tryConversation, messageId, blocks, existing)
      } catch (error) {
        if (combined.aborted) throw error
        warn(`launcher: deliver error: ${messageFor(error)}`)
        await delay(NOT_OPEN_RETRY_MS)
        continue
      }

      switch (outcome.outcome) {
        case "confirmed":
          // The launcher accepted; if we were trying a candidate,
          // promote it to the authoritative conversation.
          if (tryConversation !== conversationId) {
            conversationId = tryConversation
            candidateConversation = undefined
            awaitingConversationSwitch = false
          }
          currentTurn = outcome.turn
          return {
            outcome: "confirmed",
            turn: outcome.turn,
            proof: outcome.proof,
          }

        case "busy": {
          // The launcher accepted the conversation (busy means it found
          // our session's conversation).  Promote the candidate.
          if (tryConversation !== conversationId) {
            conversationId = tryConversation
            candidateConversation = undefined
            awaitingConversationSwitch = false
          }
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
            if (awaitingConversationSwitch && candidateConversation !== undefined) {
              // The candidate was wrong — it was a helper thread's
              // conversation.  Discard it and wait for the next one.
              warn(`launcher: candidate conversation ${candidateConversation} rejected, still waiting`)
              candidateConversation = undefined
            } else {
              // First time, or no candidate yet.  Open the gate so the
              // state stream stores the next different conversation as
              // a candidate.
              awaitingConversationSwitch = true
              candidateConversation = undefined
            }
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
      client.destroy()
    },
  }
}
