import { setTimeout as delay } from "node:timers/promises"
import type { DeliveryReplyArgs, DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { attemptKey } from "@legion/envoy-client/host/identity"
import { COMMAND_LATE_REPLY, isStartLate } from "@legion/envoy-client/host/record-delivery"
import {
  type ConfirmedOutcome,
  type DeliveryWork,
  showsAgain,
} from "@legion/envoy-client/host/records"
import { isCommandBody, terminalShellCommand } from "@legion/envoy-client/shell-host"
import {
  acceptUserTurn,
  newUserTurnRequest,
  type RetainedUserTurnRequest,
  isUserTurnCandidate,
  type UserTurnAcceptance,
} from "@legion/pi-shared/accept-user-turn"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { readAttempt, WITHDRAWN_AT_DISPATCH } from "@legion/pi-shared/stop-told"
import { SESSION_START_HOOK_TIMEOUT_MS } from "../../hooks/codex-hook-bounds"
import { cameBy } from "../came-by-move"
import type { ClaudeRecordRuntime } from "../claude-record-delivery"
import { answeredCommand, shellReply, takeWithdrawn } from "../recorded-user-turns"
import {
  acceptLanded,
  type PreparedRecordedTurn,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "../user-turn-router"
import type { CodexPersonTurnGate } from "./codex-person-turn"
import type { CodexInboxItem } from "./codex-inbox"

export interface CodexUserTurnOptions {
  readonly sessionId: () => string
  readonly runningSession: () => string
  readonly records: ClaudeRecordRuntime
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: UserTurnRouterOptions["reply"]
  readonly deliver: (item: CodexInboxItem) => Promise<void>
  readonly ask: (question: string, sessionId: string) => Promise<string>
  readonly warn: (text: string) => void
  readonly personTurnGate?: CodexPersonTurnGate | undefined
  readonly shellCommand?: UserTurnRouterOptions["shellCommand"]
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

export const CODEX_BETWEEN_SESSIONS_REFUSAL =
  "The message was not sent: this Codex is on its way from one session to another, and the move has not ended. Send it again later."

const MOVE_POLL_MS = 100

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): UserTurnRouter {
  const { warn } = options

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
    async prepareRecorded({ rendered, identity, view, check, start, frame }) {
      const runtime = options.records
      const acceptingSessionId = options.sessionId()
      const delivery = rendered.delivery
      if (delivery === undefined) return undefined
      const checked = (): void => {
        check()
        if (options.sessionId() !== acceptingSessionId) {
          throw new Error("the original Dispatch recipient visit ended")
        }
      }
      const answerOnce = (result: DeliveryReplyArgs): Promise<ConfirmedOutcome> =>
        runtime.answerOnce(identity, delivery, result, (sent, client) =>
          options.reply(delivery, sent, acceptingSessionId, client),
        )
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
              admit()
              const isHere = await isRunning(acceptingSessionId, checked)
              start()
              return await answerOnce(
                isHere
                  ? await askAside(delivery.body, acceptingSessionId)
                  : { error: CODEX_BETWEEN_SESSIONS_REFUSAL },
              )
            }),
        }
      }
      if (!isUserTurnCandidate(rendered)) return undefined
      const startWait = { since: runtime.now(), waitedMs: 0 }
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
            if (terminalShellCommand(command) !== undefined) {
              return await answerOnce({
                body: "Shell command: Codex could not confirm whether this command started. It will not run it again.",
              })
            }
            const body = typedInputReply(command, { error: CODEX_COMMAND_REFUSAL })
            if (body === undefined) {
              return { kind: "refused", shown: false, reason: CODEX_COMMAND_REFUSAL }
            }
            return await answerOnce({ body, command_outcome: "refused" })
          }),
      })
      if (showsAgain(view, delivery)) return undefined
      const previous = key === undefined ? undefined : view.attempts.get(key)
      if (previous !== undefined) {
        const shown = await readAttempt(options.dispatch, acceptingSessionId, delivery)
        checked()
        if (shown?.delivery.withdrawn_at != null) {
          await retained?.forget(delivery)
          checked()
          return withdrawn
        }
        if (shown?.delivery.accepted_at != null && isCommandBody(shown.body)) {
          if (shown.delivery.reply_id == null) {
            return refusedCommand(shown.body)
          }
          await retained?.forget(delivery)
          checked()
          const answered = answeredCommand(acceptingSessionId, delivery, runtime.now())
          return { kind: "stopped", work: () => work(async () => answered) }
        }
        if (retained === undefined && previous.payload.request === undefined) return undefined
      }
      checked()
      const alreadyHandled = previous !== undefined
      const save = async (request?: RetainedUserTurnRequest) => {
        checked()
        await runtime.append([
          runtime.record("acceptance-attempt", {
            identity,
            acceptedAt: runtime.now(),
            ...(request === undefined ? {} : { request }),
          }),
        ])
        checked()
      }
      const gate = options.personTurnGate
      const prepare = async () => {
        checked()
        const create = () => newUserTurnRequest(frame)
        const request = retained === undefined
          ? previous === undefined ? create() : previous.payload.request
          : await retained.request(delivery, alreadyHandled ? undefined : create)
        checked()
        if (request === undefined) throw new Error("Missing recorded Dispatch acceptance request")
        if (!alreadyHandled) await save(retained === undefined ? request : undefined)
        checked()
        return request
      }
      const routed = gate === undefined || isCommandBody(delivery.body)
        ? "standalone"
        : await gate({ rendered, session: acceptingSessionId, prepare, check: checked })
      checked()
      if (routed === "standalone" && previous?.payload.request !== undefined) {
        throw new Error("The saved Dispatch acceptance is waiting for its subscriber")
      }
      if (routed !== "standalone" && routed.kind !== "accepted") {
        await retained?.forget(delivery)
        checked()
        if (routed.kind === "withdrawn") return withdrawn
        warn(`Dispatch refused person-turn ${delivery.id}: ${routed.reason}`)
        return undefined
      }
      const accepted = routed === "standalone" ? await acceptUserTurn({
        actorId: acceptingSessionId,
        checkRecipient: checked,
        dispatch: options.dispatch,
        frame,
        handled: () => alreadyHandled,
        handle: () => save(),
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
      }) : { delivery, turn: routed }
      if (accepted === undefined) return undefined
      if (accepted === "withdrawn") return withdrawn
      const { delivery: acceptedDelivery, turn } = accepted
      const { shellCommand } = options
      const shellCmd = terminalShellCommand(turn.body)
      if (shellCommand !== undefined && shellCmd !== undefined) {
        const late = {
          isDue: () => isStartLate(runtime.hold, startWait),
          work: () =>
            work(() => {
              checked()
              void retained
                ?.forget(acceptedDelivery)
                .catch((error: unknown) => warn(messageFor(error)))
              return answerOnce({ body: COMMAND_LATE_REPLY, command_outcome: "not_sent" })
            }),
        }
        if (late.isDue()) return { kind: "stopped", work: late.work }
        return {
          kind: "command",
          command: { text: turn.body, authoritativeCreatedAt: rendered.envelope?.issued_at },
          late,
          work: () =>
            work(async (admit) => {
              checked()
              start()
              void retained
                ?.forget(acceptedDelivery)
                .catch((error: unknown) => warn(messageFor(error)))
              admit()
              return await answerOnce(
                await shellReply(
                  shellCommand,
                  shellCmd,
                  turn.body,
                  acceptedDelivery.id,
                  acceptingSessionId,
                ),
              )
            }),
        }
      }
      if (turn.body.startsWith("/")) return refusedCommand(turn.body)
      const by = cameBy(rendered, frame, identity.sessionId)
      const item: CodexInboxItem & { readonly dispatchMessageId: string } = {
        content: turn.body,
        dispatchMessageId: turn.messageId,
        dispatchAttempt: acceptedDelivery.attempt,
        identity,
        take: { sessionId: acceptingSessionId, messageId: turn.messageId },
        ...(rendered.envelope?.event_id === undefined
          ? {}
          : { eventId: rendered.envelope.event_id }),
        ...(by === undefined ? {} : { cameBy: by }),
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
            checked()
            runtime.rowsChanged()
            return {
              kind: "conversation",
              shown: true,
              effect: await runtime.row(identity, checked),
            }
          }),
      }
    },
    idle: () => Promise.resolve(),
    observe() {},
  }
}
