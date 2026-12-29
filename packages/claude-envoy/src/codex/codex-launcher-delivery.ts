import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AcpContentBlock,
  type ConversationState,
  createLauncherClient,
  LAUNCHER_SOCKET_VARIABLE,
  type LauncherClient,
  type LauncherDeliveryOutcome,
  type LauncherEndReason,
  type LauncherExistingMessage,
  type LauncherProof,
  type StopAnswer,
} from "@legion/envoy-client/launcher-client"
import type { CodexInboxItem } from "./codex-inbox"

export interface LauncherTurnDelivery {
  deliver(item: CodexInboxItem, signal: AbortSignal): Promise<LauncherTurnDeliveryResult>

  stop(turn: string): Promise<StopAnswer>

  readonly conversation: string

  readonly rootId: string

  readonly currentTurn: string | undefined

  readonly lastEndReason: LauncherEndReason | undefined

  onConversationState(cb: (state: ConversationState) => void): void

  destroy(): void
}

export interface LauncherTurnDeliveryResult {
  readonly outcome: "confirmed" | "closing" | "stopped"
  readonly turn?: string
  readonly proof?: LauncherProof
}

export interface LauncherTurnDeliveryOptions {
  readonly socketPath: string
  readonly sessionId: string
  readonly rootId?: string
  readonly client?: LauncherClient
  readonly warn: (text: string) => void
  readonly signal: AbortSignal
}

const NOT_OPEN_RETRY_MS = 1_000
const MAX_NOT_OPEN_RETRIES = 30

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

  let latestConversation = sessionId
  let awaitingConversationSwitch = false
  const switchWaiters: Array<() => void> = []

  const ownedClient = options.client === undefined
  const client =
    options.client ??
    createLauncherClient({
      socketPath: options.socketPath,
      signal,
      onError: (error) => warn(`launcher: ${messageFor(error)}`),
      onDisconnected: () => warn("launcher: socket disconnected"),
    })

  function commitConversationSwitch(): void {
    conversationId = latestConversation
    awaitingConversationSwitch = false
    warn(`launcher: conversation switch accepted: ${conversationId}`)
    for (const cb of switchWaiters.splice(0)) {
      try {
        cb()
      } catch {}
    }
  }

  const watcher = client.watchConversation((state) => {
    if (state.state === "open") {
      latestConversation = state.conversation
      if (state.conversation !== conversationId) {
        if (awaitingConversationSwitch) {
          commitConversationSwitch()
        } else {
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
      throw new Error(
        "launcher: message has no stable Envoy identity (eventId, dispatchMessageId, or cardDispatchMessageId)",
      )
    }
    const blocks = contentBlocks(item)
    const combined = AbortSignal.any([signal, deliverySignal])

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
