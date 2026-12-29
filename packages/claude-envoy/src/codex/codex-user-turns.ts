import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { lostAnswers } from "@legion/envoy-client/lost-answer"
import {
  acceptUserTurn,
  type UserTurnAcceptance,
  type UserTurnAcceptFrame,
} from "@legion/pi-shared/accept-user-turn"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import type { PersonTurnDisposition } from "@legion/pi-shared/person-turn-event"
import {
  acceptLanded,
  answerBtw,
  postThenRecordTake,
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
  /**
   * When present, the router sends person-turn events through this gate
   * instead of calling acceptUserTurn locally.  The gate forwards the
   * event to the dispatch subscriber via host-abi; the subscriber runs
   * acceptUserTurn and returns a disposition.
   *
   * Returns a PersonTurnDisposition, or throws on delivery failure
   * (NO_SUBSCRIBER, SUBSCRIBER_DISCONNECTED).
   *
   * "standalone" means STANDALONE was returned (session explicitly
   * registered as standalone with no subscriber expected) and the
   * caller should fall through to the in-process acceptUserTurn path.
   */
  readonly personTurnGate?:
    | ((
        rendered: RenderInboundResult,
        frame: UserTurnAcceptFrame | undefined,
        conversation: string | undefined,
      ) => Promise<PersonTurnDisposition | "standalone">)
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
              () => writes.take({ sessionId: acceptingSessionId, messageId: btw.id }),
            )
          },
        }
      }

      // When a person-turn gate is configured, the subscriber runs
      // acceptUserTurn.  "standalone" means no subscriber was present;
      // fall through to the in-process path.
      if (options.personTurnGate !== undefined) {
        const disposition = await options.personTurnGate(rendered, frame, undefined)
        if (disposition !== "standalone") {
          if (disposition.kind === "withdrawn") return withdrawnTurn(startHandoff)
          if (disposition.kind === "refused") {
            warn(`dispatch refused person-turn ${disposition.messageId}: ${disposition.reason}`)
            return undefined
          }
          // Accepted by the subscriber.  Construct the item from the
          // disposition and deliver without calling acceptUserTurn again.
          const item = {
            content: disposition.body,
            dispatchMessageId: disposition.messageId,
            take: { sessionId: acceptingSessionId, messageId: disposition.messageId },
            ...(rendered.envelope?.event_id === undefined
              ? {}
              : { eventId: rendered.envelope.event_id }),
          }
          return {
            acceptedKind: "plain" as const,
            handoff: async (): Promise<void> => {
              startHandoff()
              await options.deliver(item)
            },
          }
        }
        // "standalone": no subscriber.  Fall through to in-process acceptance.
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
      if (turn.body.startsWith("/")) {
        return {
          acceptedKind: "command",
          handoff: () => {
            void retained?.forget(delivery).catch((error: unknown) => warn(messageFor(error)))
            const said = typedInputReply(turn.body, { error: CODEX_COMMAND_REFUSAL })
            if (said !== undefined) {
              void postThenRecordTake(
                () =>
                  options.reply(
                    delivery,
                    { body: said, command_outcome: "refused" },
                    acceptingSessionId,
                  ),
                () => writes.take({ sessionId: acceptingSessionId, messageId: delivery.id }),
              ).catch((error: unknown) => {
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
    idle: writes.idle,
    observe() {},
  }
}
