import { shellCommandFrom } from "@legion/contracts/agent-stream"
import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { lostAnswers } from "@legion/envoy-client/lost-answer"
import type { ShellCommandOutcome } from "@legion/envoy-client/shell-host"
import { acceptUserTurn, type UserTurnAcceptance } from "@legion/pi-shared/accept-user-turn"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import {
  acceptLanded,
  answerBtw,
  replyWarning,
  routerWrites,
  type TellSession,
  takeWithdrawn,
  type UserTurnRouter,
  type UserTurnRouterOptions,
  withdrawnTurn,
} from "../user-turn-router"
import type { UserTurnState } from "../user-turn-state"
import type { CodexInboxItem } from "./codex-inbox"

export interface CodexUserTurnOptions {
  readonly sessionId: () => string
  readonly state: UserTurnState
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: UserTurnRouterOptions["reply"]
  readonly deliver: (item: CodexInboxItem) => Promise<void>
  readonly ask: (question: string) => Promise<string>
  readonly taken: UserTurnRouterOptions["taken"]
  readonly warn: (text: string) => void
  readonly tell?: TellSession
  readonly shellCommand?: (
    command: string,
    line: string,
    messageId: string,
  ) => Promise<ShellCommandOutcome>
  readonly managedAcceptance?:
    | ((sessionId: string) =>
        | (UserTurnAcceptance & {
            readonly handoff: (
              delivery: DispatchDelivery,
              item: CodexInboxItem & { readonly dispatchMessageId: string },
            ) => Promise<void>
          })
        | undefined)
    | undefined
}

export const CODEX_COMMAND_REFUSAL =
  "a Codex session runs only the commands typed at its own terminal; nothing was sent"

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): UserTurnRouter {
  const { state, warn } = options
  const writes = routerWrites(options.taken, state, warn)
  const lost = lostAnswers((notice, sessionId) => options.tell?.(notice, sessionId))

  return {
    async prepare(rendered, checkRecipient, startHandoff, frame) {
      const acceptingSessionId = options.sessionId()
      const btw = rendered.delivery
      if (btw?.mode === "btw") {
        return {
          handoff: () => {
            startHandoff()
            answerBtw(
              btw,
              options.ask,
              (target, result) =>
                lost.watch(
                  target,
                  result,
                  acceptingSessionId,
                  options.reply(target, result, acceptingSessionId),
                ),
              warn,
              writes,
              acceptingSessionId,
            )
          },
        }
      }
      const retained = options.managedAcceptance?.(acceptingSessionId)
      const accepted = await acceptUserTurn({
        actorId: acceptingSessionId,
        checkRecipient,
        dispatch: options.dispatch,
        frame,
        handle: state.handle,
        handled: state.handled,
        rendered,
        retained,
        warn: (refusal) => {
          if (refusal.reason === "landed") {
            warn(acceptLanded(refusal.delivery.id, refusal.error))
            return
          }
          if (refusal.reason === "withdrawn") {
            warn(takeWithdrawn(refusal.delivery.id))
            return
          }
          warn(
            `Dispatch message ${refusal.delivery.id} arrives as a card (${refusal.reason === "failed" ? messageFor(refusal.error) : refusal.reason})`,
          )
        },
      })
      if (accepted === undefined) return undefined
      if (accepted === "withdrawn") return withdrawnTurn(startHandoff)
      const { delivery, turn } = accepted
      const shellCmd = options.shellCommand !== undefined ? shellCommandFrom(turn.body) : undefined
      if (shellCmd !== undefined) {
        return {
          acceptedKind: "command",
          handoff: () => {
            void (async () => {
              const outcome = await options.shellCommand?.(shellCmd, turn.body, delivery.id)
              if (outcome === undefined) return
              const commandOutcome =
                outcome.refusal === "busy"
                  ? "refused"
                  : outcome.refusal !== undefined
                    ? "not_sent"
                    : outcome.started
                      ? "ran"
                      : "refused"
              await writes.answer(
                () =>
                  options.reply(
                    delivery,
                    { body: outcome.report, command_outcome: commandOutcome },
                    acceptingSessionId,
                  ),
                { sessionId: acceptingSessionId, messageId: delivery.id },
              )
            })().catch((error: unknown) => {
              warn(replyWarning(delivery.id, error))
            })
          },
        }
      }
      if (turn.body.startsWith("/")) {
        return {
          acceptedKind: "command",
          handoff: () => {
            void retained?.forget(delivery).catch((error: unknown) => warn(messageFor(error)))
            const said = typedInputReply(turn.body, { error: CODEX_COMMAND_REFUSAL })
            if (said !== undefined) {
              writes
                .answer(
                  () =>
                    options.reply(
                      delivery,
                      { body: said, command_outcome: "refused" },
                      acceptingSessionId,
                    ),
                  { sessionId: acceptingSessionId, messageId: delivery.id },
                )
                .catch((error: unknown) => {
                  warn(replyWarning(delivery.id, error))
                  lost.tell(delivery, { body: said }, acceptingSessionId, error)
                })
            }
          },
        }
      }
      const item = {
        content: turn.body,
        dispatchMessageId: turn.messageId,
        dispatchAttempt: delivery.attempt,
        take: { sessionId: acceptingSessionId, messageId: turn.messageId },
        ...(rendered.envelope?.event_id === undefined
          ? {}
          : { eventId: rendered.envelope.event_id }),
      }
      return {
        acceptedKind: "plain",
        handoff: async (): Promise<void> => {
          startHandoff()
          if (retained !== undefined) {
            await retained.handoff(delivery, item)
            checkRecipient()
          }
          await options.deliver(item)
        },
      }
    },
    answersPosted: writes.answersPosted,
    idle: writes.idle,
    observe() {},
  }
}
