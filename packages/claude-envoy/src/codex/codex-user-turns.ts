import { setTimeout as delay } from "node:timers/promises"
import type { DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import { messageFor } from "@legion/envoy-client/errors"
import { terminalShellCommand } from "@legion/envoy-client/shell-host"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { SESSION_START_HOOK_TIMEOUT_MS } from "../../hooks/codex-hook-bounds"
import type { ClaudeRecordRuntime } from "../claude-record-delivery"
import { shellReply } from "../recorded-user-turns"
import { type UserTurnRouter, type UserTurnRouterOptions } from "../user-turn-router"
import type { CodexInboxItem } from "./codex-inbox"

export interface CodexUserTurnOptions {
  readonly runningSession: () => string
  readonly records: ClaudeRecordRuntime
  readonly deliver: (item: CodexInboxItem) => Promise<void>
  readonly ask: (question: string, sessionId: string) => Promise<string>
  readonly shellCommand?: UserTurnRouterOptions["shellCommand"]
}

export const CODEX_COMMAND_REFUSAL =
  "a Codex session runs only the commands typed at its own terminal; nothing was sent"

export const CODEX_BETWEEN_SESSIONS_REFUSAL =
  "The message was not sent: this Codex is on its way from one session to another, and the move has not ended. Send it again later."

const MOVE_POLL_MS = 100

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): UserTurnRouter {
  const isRunning = async (sessionId: string, check: () => void): Promise<boolean> => {
    for (
      let left = SESSION_START_HOOK_TIMEOUT_MS;
      options.runningSession() !== sessionId;
      left -= MOVE_POLL_MS
    ) {
      if (left <= 0) return false
      await delay(MOVE_POLL_MS)
      check()
    }
    return true
  }
  const askAside = (question: string, sessionId: string): Promise<DeliveryReplyArgs> =>
    options.ask(question, sessionId).then(
      (body) => ({ body }),
      (error: unknown) => ({ error: messageFor(error) }),
    )

  return {
    async carryOut({ delivery, identity, lines, rendered }, begin, work) {
      const runtime = options.records
      const { sessionId } = runtime.binding
      const check = (): void => work.signal.throwIfAborted()
      if (delivery.mode === "btw") {
        work.hand()
        const result = (await isRunning(sessionId, check))
          ? await askAside(delivery.body, sessionId)
          : { error: CODEX_BETWEEN_SESSIONS_REFUSAL }
        return work.end({ kind: "answered-side-question", result })
      }
      const shell = options.shellCommand
      const command = terminalShellCommand(delivery.body)
      if (shell !== undefined && command !== undefined) {
        await begin(delivery.body)
        if (work.isTaken()) return
        const result = shellReply(shell, command, delivery.body, delivery.id, sessionId)
        work.hand()
        return work.end({ kind: "answered-command", result: await result })
      }
      if (delivery.body.startsWith("/")) {
        const refusal = typedInputReply(delivery.body, { error: CODEX_COMMAND_REFUSAL })
        const body = refusal ?? CODEX_COMMAND_REFUSAL
        return work.end({
          kind: "answered-command",
          result: { body, command_outcome: "refused" },
        })
      }
      const handed = options.deliver({
        content: [delivery.body, ...lines].join("\n"),
        dispatchMessageId: delivery.id,
        dispatchAttempt: delivery.attempt,
        identity,
        take: { sessionId, messageId: delivery.id },
        ...(rendered.envelope?.event_id === undefined
          ? {}
          : { eventId: rendered.envelope.event_id }),
      })
      work.hand()
      await handed
      runtime.rowsChanged()
      const effect = await runtime.row(identity, check, work.signal)
      work.end({ kind: "conversation", effect })
    },
  }
}
