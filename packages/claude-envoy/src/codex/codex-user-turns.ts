import { messageDeliveryFields } from "@legion/contracts"
import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { type AcceptedUserTurnDelivery, acceptUserTurn } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey, typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import {
  acceptLanded,
  answerBtw,
  recoverCommandReplies,
  replyWarning,
  type UserTurnRouter,
} from "../user-turn-router"
import type { UserTurnState } from "../user-turn-state"
import type { CodexInboxItem } from "./codex-inbox"

/**
 * What a frame from Dispatch's Agents page becomes in a Codex session, the Codex
 * counterpart of `../user-turn-router`.
 *
 * - A BTW is answered in a throwaway copy of the session's conversation (`askSideQuestion`,
 *   `./codex-cli`) and the answer posted back as its reply; the session's own conversation is
 *   left as it was.
 * - A person's Send or Aside is accepted through the step both other hosts take
 *   (`acceptUserTurn`, `@legion/pi-shared/accept-user-turn`), and the body Dispatch stored is put
 *   into the session as the person's own words (`deliver`, `./codex-delivery`).
 * - A `/` message is answered that it was not run: Codex runs no command it did not read from its
 *   own terminal.
 *
 * Everything else keeps the card it renders as. A write Dispatch made and gave no copy of its
 * answer for (`DispatchWriteLandedError`: an accept, a reply, a BTW answer) is said as made, in
 * the words `../user-turn-router` says it in (`acceptLanded`, `replyWarning`, `btwAnswerWarning`
 * through `answerBtw`).
 */
export interface CodexUserTurnOptions {
  readonly sessionId: () => string
  readonly state: UserTurnState
  /** The session's Dispatch for one request, with `ms` to answer; undefined when Dispatch is not
   *  configured, and a rejection when its configuration cannot be read. */
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: (
    delivery: DispatchDelivery,
    result: { readonly body?: string; readonly error?: string },
  ) => Promise<void>
  readonly deliver: (item: CodexInboxItem) => Promise<void>
  /** Answers a side question in a throwaway copy of the session's conversation. */
  readonly ask: (question: string) => Promise<string>
  /** Tells the live view the user message a person's message is about to become. */
  readonly expect: (
    text: string,
    dispatchMessageId: string,
    written?: (row: string) => Promise<void>,
  ) => void
  readonly warn: (text: string) => void
  readonly wasWritten?: (messageId: string) => boolean
  readonly nativeReady?: () => Promise<void>
  readonly admission?: {
    ready(): boolean | Promise<boolean>
    held(messageId: string): boolean
  }
}

const ACCEPT_TIMEOUT_MS = 10_000

export const CODEX_COMMAND_REFUSAL =
  "a Codex session runs only the commands typed at its own terminal; nothing was sent"

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): UserTurnRouter {
  const { state, warn } = options
  // A queue can be repeated after a restart, but need not be flooded within this server lifetime.
  const submitted = new Set<string>()
  let recovering: Promise<void> | undefined

  const handoff = async (accepted: AcceptedUserTurnDelivery, eventId?: string): Promise<void> => {
    const { delivery, turn } = accepted
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (accepted.alreadyWritten === true) {
      await accepted.written?.()
      await state.confirmReceipt(key)
      return
    }
    options.expect(
      turn.body,
      turn.messageId,
      accepted.written === undefined
        ? undefined
        : async (row) => {
            await state.delivered(row, turn.messageId)
            await accepted.written?.()
            await state.confirmReceipt(key)
          },
    )
    if (submitted.has(key)) return
    if (accepted.written !== undefined) {
      try {
        const admission = options.admission
        if (admission === undefined || (await admission.ready()) !== true)
          throw new Error(
            "the native UserPromptSubmit admission hook has not run, is disabled, untrusted, absent, or its configuration changed",
          )
        if (admission.held(turn.messageId)) return
      } catch (error) {
        warn(
          `Dispatch message ${delivery.id} remains unconfirmed: ${messageFor(error)}; nothing was queued`,
        )
        return
      }
    } else if (state.hostQueued(key)) return // Legacy accepts retain their once-only queue convention.
    // Recorded before the queue call, so a heartbeat recovery racing this handoff queues nothing.
    submitted.add(key)
    try {
      await options.deliver({
        content: turn.body,
        dispatchMessageId: turn.messageId,
        ...(eventId === undefined ? {} : { eventId }),
      })
    } catch (error) {
      submitted.delete(key)
      throw error
    }
    await state.queuedAtHost(key)
  }

  const recover = async (): Promise<void> => {
    await options.nativeReady?.()
    await recoverCommandReplies(options, CODEX_COMMAND_REFUSAL)
    for (const key of state.receiptAttempts()) {
      const split = key.lastIndexOf("#")
      const id = key.slice(0, split)
      const attempt = Number(key.slice(split + 1))
      if (split < 1 || !Number.isSafeInteger(attempt) || attempt < 1) continue
      try {
        const client = await options.dispatch(ACCEPT_TIMEOUT_MS)
        if (client === undefined) continue
        const actor = { actor: { id: options.sessionId(), kind: "session" as const } }
        const answer = z
          .object({
            message_id: z.string(),
            body: z.string(),
            delivery: z.enum(["aside", "steer"]),
            write_receipt: messageDeliveryFields.write_receipt,
            answered: z.boolean().optional(),
            reply_id: z.string().nullish(),
          })
          .parse(await client.acceptMessageDelivery(id, attempt, actor, undefined, "recover"))
        if (answer.message_id !== id) throw new Error("recovery answered for another message")
        if (answer.write_receipt == null) {
          await state.receiptMode(key, false)
          continue
        }
        if (
          answer.answered === true ||
          answer.reply_id != null ||
          answer.write_receipt === "written"
        ) {
          await state.confirmReceipt(key)
          continue
        }
        const delivery: DispatchDelivery = {
          id,
          attempt,
          mode: answer.delivery,
          resource: "message",
          issueKey: null,
          body: answer.body,
          replyPath: `/api/v1/messages/${encodeURIComponent(id)}/reply`,
          replyFields: { attempt: String(attempt) },
        }
        if (answer.body.startsWith("/")) {
          await state.queueCommand(key)
          if (
            await state.settleCommand(key, async () => {
              await options.reply(delivery, {
                body:
                  typedInputReply(answer.body, { error: CODEX_COMMAND_REFUSAL }) ??
                  CODEX_COMMAND_REFUSAL,
              })
              return true
            })
          )
            await state.confirmReceipt(key)
          continue
        }
        await handoff({
          delivery,
          turn: { body: answer.body, messageId: id, mode: answer.delivery },
          ...(options.wasWritten?.(id) === true ? { alreadyWritten: true } : {}),
          written: async () => {
            await client.acceptMessageDelivery(id, attempt, actor, undefined, "written")
          },
        })
      } catch (error) {
        // Dispatch's definitive answer that this session holds no accepted reservation ends it.
        if (
          error instanceof DispatchServiceError &&
          error.fromDispatch &&
          error.code === "ACCEPT_ALREADY_ACCEPTED"
        ) {
          await state.receiptMode(key, false)
          continue
        }
        warn(`could not recover Codex message ${id}: ${messageFor(error)}`)
      }
    }
  }

  return {
    recover: () => {
      recovering ??= recover().finally(() => {
        recovering = undefined
      })
      return recovering
    },
    commandRefusal: CODEX_COMMAND_REFUSAL,
    async prepare(rendered, checkRecipient, startHandoff) {
      const btw = rendered.delivery
      if (btw?.mode === "btw") {
        return {
          handoff: () => {
            startHandoff()
            answerBtw(btw, options.ask, options.reply, warn)
          },
        }
      }
      await options.nativeReady?.()
      const accepted = await acceptUserTurn({
        actorId: options.sessionId(),
        checkRecipient,
        dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
        handle: state.handle,
        handled: state.handled,
        recoverHandled:
          rendered.delivery !== undefined &&
          state.canRecover(handledAttemptKey(rendered.delivery.id, rendered.delivery.attempt)),
        wasWritten: (delivery) => options.wasWritten?.(delivery.id) === true,
        receiptMode: state.receiptMode,
        rendered,
        warn: (refusal) => {
          if (refusal.reason === "landed") {
            warn(acceptLanded(refusal.delivery.id, refusal.error))
            return
          }
          warn(
            `Dispatch message ${refusal.delivery.id} arrives as a card (${refusal.reason === "failed" ? messageFor(refusal.error) : refusal.reason})`,
          )
        },
      })
      if (accepted === undefined) return undefined
      const { delivery, turn } = accepted
      if (accepted.answered === true) return { handoff: startHandoff }
      if (turn.body.startsWith("/")) {
        return {
          acceptedKind: "command",
          handoff: () => {
            const said = typedInputReply(turn.body, { error: CODEX_COMMAND_REFUSAL })
            if (said !== undefined) {
              void options.reply(delivery, { body: said }).catch((error: unknown) => {
                warn(replyWarning(delivery.id, error))
              })
            }
          },
        }
      }
      return {
        acceptedKind: "plain",
        ...(accepted.written === undefined ? {} : { unconfirmedWrite: true }),
        handoff: async () => {
          startHandoff()
          await handoff(accepted, rendered.envelope?.event_id)
        },
      }
    },
    observe() {
      // Codex reports no mod events: the live view tags a person's row from the transcript.
    },
  }
}
