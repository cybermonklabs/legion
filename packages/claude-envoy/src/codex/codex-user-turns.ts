import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { attemptKey } from "@legion/envoy-client/host/identity"
import type { ConfirmedOutcome, DeliveryWork } from "@legion/envoy-client/host/records"
import { lostAnswers } from "@legion/envoy-client/lost-answer"
import {
  acceptUserTurn,
  isUserTurnCandidate,
  type UserTurnAcceptance,
} from "@legion/pi-shared/accept-user-turn"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { readAttempt, WITHDRAWN_AT_DISPATCH } from "@legion/pi-shared/stop-told"
import type { ClaudeRecordRuntime } from "../claude-record-delivery"
import {
  acceptLanded,
  answerBtw,
  type PreparedRecordedTurn,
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
  readonly records?: ClaudeRecordRuntime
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
}

export const CODEX_COMMAND_REFUSAL =
  "a Codex session runs only the commands typed at its own terminal; nothing was sent"

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): UserTurnRouter {
  const { state, warn } = options
  const writes = routerWrites(options.taken, state, warn)
  const lost = lostAnswers((notice, sessionId) => options.tell?.(notice, sessionId))

  return {
    async prepareRecorded({ rendered, identity, view, check, start, frame }) {
      const runtime = options.records
      if (runtime === undefined) throw new Error("Codex recorded turns require HostRecords")
      const acceptingSessionId = options.sessionId()
      const delivery = rendered.delivery
      if (delivery === undefined) return undefined
      const checked = (): void => {
        check()
        if (options.sessionId() !== acceptingSessionId) {
          throw new Error("the original Dispatch recipient visit ended")
        }
      }
      const postFinal = (result: Parameters<UserTurnRouterOptions["reply"]>[1]) =>
        runtime.answer(delivery, () => options.reply(delivery, result, acceptingSessionId))
      const work = (
        effect: (admit: () => void) => Promise<ConfirmedOutcome>,
      ): DeliveryWork<ConfirmedOutcome> => {
        const admitted = Promise.withResolvers<void>()
        const completion = effect(admitted.resolve)
        completion.then(() => admitted.resolve(), admitted.reject)
        return { admitted: admitted.promise, effect: completion }
      }
      if (delivery.mode === "btw") {
        return {
          kind: "side-question",
          work: () =>
            work(async (admit) => {
              checked()
              start()
              const asking = options.ask(delivery.body)
              admit()
              let body: string
              try {
                body = await asking
              } catch (error) {
                const reason = messageFor(error)
                await postFinal({ error: reason })
                return { kind: "failed", shown: false, reason }
              }
              const answer = await postFinal({ body })
              return "refused" in answer
                ? { kind: "failed", shown: false, reason: answer.refused }
                : { kind: "answered-side-question", shown: true, answer }
            }),
        }
      }
      if (!isUserTurnCandidate(rendered)) return undefined
      const key = attemptKey(identity)
      const retained = options.managedAcceptance?.(acceptingSessionId)
      const withdrawn: PreparedRecordedTurn = {
        kind: "stopped",
        work: () => work(async () => WITHDRAWN_AT_DISPATCH),
      }
      const refusedCommand = (command: string): PreparedRecordedTurn => ({
        kind: "command",
        work: () =>
          work(async (admit) => {
            checked()
            start()
            void retained?.forget(delivery).catch((error: unknown) => warn(messageFor(error)))
            admit()
            const body = typedInputReply(command, { error: CODEX_COMMAND_REFUSAL })
            if (body === undefined) {
              return { kind: "refused", shown: false, reason: CODEX_COMMAND_REFUSAL }
            }
            const answer = await postFinal({ body, command_outcome: "refused" })
            return "refused" in answer
              ? { kind: "failed", shown: false, reason: answer.refused }
              : {
                  kind: "answered-command",
                  shown: false,
                  answer: { ...answer, body, commandOutcome: "failed" },
                }
          }),
      })
      if (key !== undefined && view.attempts.has(key)) {
        const shown = await readAttempt(options.dispatch, acceptingSessionId, delivery)
        checked()
        if (shown?.delivery.withdrawn_at != null) {
          await retained?.forget(delivery)
          return withdrawn
        }
        if (shown?.delivery.accepted_at != null && shown.body.startsWith("/")) {
          return refusedCommand(shown.body)
        }
        if (retained === undefined) return undefined
      }
      checked()
      const accepted = await acceptUserTurn({
        actorId: acceptingSessionId,
        checkRecipient: checked,
        dispatch: options.dispatch,
        frame,
        handled: () => key !== undefined && view.attempts.has(key),
        handle: async () => {
          checked()
          await runtime.append([
            runtime.record("acceptance-attempt", { identity, acceptedAt: runtime.now() }),
          ])
          checked()
        },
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
      checked()
      if (accepted === undefined) return undefined
      if (accepted === "withdrawn") return withdrawn
      const { delivery: acceptedDelivery, turn } = accepted
      if (turn.body.startsWith("/")) return refusedCommand(turn.body)
      const item: CodexInboxItem & { readonly dispatchMessageId: string } = {
        content: turn.body,
        dispatchMessageId: turn.messageId,
        dispatchAttempt: acceptedDelivery.attempt,
        identity,
        take: { sessionId: acceptingSessionId, messageId: turn.messageId },
        ...(rendered.envelope?.event_id === undefined
          ? {}
          : { eventId: rendered.envelope.event_id }),
      }
      return {
        kind: "plain",
        work: () =>
          work(async (admit) => {
            checked()
            start()
            if (retained !== undefined) {
              await retained.handoff(acceptedDelivery, item)
              checked()
            }
            const handed = options.deliver(item)
            admit()
            await handed
            runtime.rowsChanged()
            return {
              kind: "conversation",
              shown: true,
              effect: await runtime.row(identity, checked),
            }
          }),
      }
    },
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
