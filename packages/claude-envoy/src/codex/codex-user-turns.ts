import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { lostAnswers } from "@legion/envoy-client/lost-answer"
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  actOnAttempt,
  confirmWrite,
  handoffRecords,
  isUserTurnCandidate,
  recoverReservations,
  type SendHandoffRecord,
  savedSendOutcome,
  type UserTurnAcceptance,
  type UserTurnReservations,
} from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey, parseAttemptKey, typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { rememberBoundedEntry } from "../bounded-set"
import {
  acceptLanded,
  answerBtw,
  type CommandRefusalReply,
  logQueuedRecovery,
  postThenRecordTake,
  preparedFrame,
  recoverCommandReplies,
  replyWarning,
  routerWrites,
  stateMayWithdraw,
  type TellSession,
  takeWithdrawn,
  withdrawnTurn,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "../user-turn-router"
import { HANDLED_ATTEMPTS_MAX, type UserTurnState } from "../user-turn-state"
import { AdmissionUnknownError } from "./codex-admission"
import type { CodexExpectedReceipt } from "./codex-agent-stream"
import type { CodexInboxItem } from "./codex-inbox"

export interface CodexUserTurnOptions {
  readonly sessionId: () => string
  readonly state: UserTurnState
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: UserTurnRouterOptions["reply"]
  readonly deliver: (item: CodexInboxItem) => Promise<void>
  readonly ask: (question: string) => Promise<string>
  readonly expect: (text: string, dispatchMessageId: string, receipt: CodexExpectedReceipt) => void
  readonly taken: UserTurnRouterOptions["taken"]
  readonly warn: (text: string) => void
  readonly log?: (text: string) => void
  readonly wasWritten?: (messageId: string) => boolean
  readonly nativeReady?: () => Promise<void>
  readonly nativeAdmission?: {
    ready(): boolean | Promise<boolean>
    held(messageId: string): boolean
  }
  readonly retryAfter?: UserTurnRouterOptions["retryAfter"]
  readonly tell?: TellSession
  readonly managedAcceptance?:
    | ((sessionId: string, eventId?: string) =>
        | (UserTurnAcceptance & {
            readonly preparedBody: (delivery: DispatchDelivery) => Promise<string | undefined>
            readonly handoff: (
              delivery: DispatchDelivery,
              item: CodexInboxItem & { readonly dispatchMessageId: string },
            ) => Promise<void>
          })
        | undefined)
    | undefined
}

const ACCEPT_TIMEOUT_MS = 10_000

const RECORD_HELD: unique symbol = Symbol("the handoff record holds the Send")

type UnwrittenSend = Extract<AcceptedUserTurnDelivery, { receipt: "legacy" | "unwritten" }>

export function codexCommandRefusal(): CommandRefusalReply {
  return {
    body: "This command was not run: a Codex session runs only commands typed at its own terminal. Nothing was sent.",
    command_outcome: "refused",
  }
}

const noManagedEvent = "the managed Codex Send has no authenticated relay event"

export const CODEX_ADMISSION_REFUSAL =
  "This Send did not reach the agent: the plugin's UserPromptSubmit hook is missing, disabled, untrusted, or its configuration could not be verified. Enable and trust the plugin's UserPromptSubmit hook in /hooks, then send it again."

export interface CodexUserTurnRouter extends UserTurnRouter {
  turnEnded(): void
}

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): CodexUserTurnRouter {
  const { log, state, warn } = options
  const writes = routerWrites(options.taken, state, warn)
  const lost = lostAnswers((notice, sessionId) => options.tell?.(notice, sessionId))
  const submitted = new Map<string, boolean>()
  let recovering: Promise<void> | undefined

  const hostWrote = (key: string): boolean => {
    if (state.nativeWritten(key)) return true
    const attempt = parseAttemptKey(key)
    return attempt !== undefined && options.wasWritten?.(attempt.messageId) === true
  }
  const codexHolds = (key: string): boolean => {
    if (submitted.has(key)) return true
    const attempt = parseAttemptKey(key)
    return attempt !== undefined && options.nativeAdmission?.held(attempt.messageId) === true
  }
  const codexTook = (key: string): boolean => hostWrote(key) || codexHolds(key)
  const reservations: UserTurnReservations = {
    receiptAttempts: state.receiptAttempts,
    retireReservation: state.retireReservation,
    confirmReceipt: state.confirmReceipt,
    nativeWritten: hostWrote,
    settleNativeWrite: state.settleNativeWrite,
  }
  const records = handoffRecords({
    host: "Codex",
    dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
    warn,
    now: () => state.now(),
    ...(log === undefined ? {} : { log }),
    ...(options.retryAfter === undefined ? {} : { retryAfter: options.retryAfter }),
  })
  const handoffRecord = (
    accepted: UnwrittenSend,
    actorId: string,
  ): SendHandoffRecord | undefined => {
    if (accepted.receipt !== "unwritten" || accepted.handoffPending !== true) return undefined
    const { delivery } = accepted
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    return records.record({ messageId: delivery.id, attempt: delivery.attempt }, actorId, () =>
      state.canRecover(key),
    )
  }
  let handoffs: Promise<unknown> = Promise.resolve()
  const inOrder = <T>(act: () => Promise<T>): Promise<T> => {
    const turn = handoffs.then(act)
    handoffs = turn.catch(() => undefined)
    return turn
  }
  const handOverOnceRecorded = async (
    accepted: UnwrittenSend,
    actorId: string,
    check: () => void,
    started: () => void,
    underOwner: <T>(act: () => Promise<T>) => Promise<T>,
    eventId?: string,
  ): Promise<{ readonly queued: Promise<void> } | undefined> => {
    const record = handoffRecord(accepted, actorId)
    for (;;) {
      const handed = await underOwner(() =>
        handoff(accepted, actorId, check, record, started, eventId),
      )
      if (handed !== RECORD_HELD) return handed
      await record?.pause()
    }
  }

  const checkActor = (actorId: string): void => {
    if (options.sessionId() !== actorId) throw new Error("the Codex session changed before handoff")
  }
  const unavailable = async (managed: boolean): Promise<string | undefined> => {
    if (managed) return undefined
    try {
      if ((await options.nativeAdmission?.ready()) === true) return undefined
      return CODEX_ADMISSION_REFUSAL
    } catch (error) {
      if (error instanceof AdmissionUnknownError) throw error
      return `${CODEX_ADMISSION_REFUSAL} Capability check: ${messageFor(error)}`
    }
  }
  const refuse = async (
    delivery: DispatchDelivery,
    reason: string,
    check: () => void,
    confirm?: (key: string) => Promise<void>,
  ): Promise<void> => {
    check()
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    if (state.receiptConfirmed(key) || codexTook(key)) return
    try {
      await options.reply(delivery, { error: reason })
    } catch (error) {
      if (!(error instanceof DispatchWriteLandedError)) throw error
      warn(replyWarning(delivery.id, error))
    }
    check()
    if (confirm !== undefined) await confirm(key)
  }

  const settleSavedOutcome = (accepted: UnwrittenSend, key: string): Promise<void> | undefined => {
    const saved = savedSendOutcome({
      written: accepted.receipt === "unwritten" && hostWrote(key),
      confirmed: state.receiptConfirmed(key),
      held: false,
    })
    if (saved === undefined) return undefined
    return saved === "written" && accepted.receipt === "unwritten"
      ? state.settleNativeWrite(key, accepted.confirmWrite)
      : state.idle()
  }

  const handoff = async (
    accepted: UnwrittenSend,
    actorId: string,
    check: () => void,
    record: SendHandoffRecord | undefined,
    started: () => void,
    eventId?: string,
  ): Promise<{ readonly queued: Promise<void> } | typeof RECORD_HELD | undefined> => {
    check()
    const { delivery, turn } = accepted
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    let settlement = settleSavedOutcome(accepted, key)
    if (settlement !== undefined) {
      await settlement
      return undefined
    }
    const managed = options.managedAcceptance?.(actorId, eventId)
    const reason = codexHolds(key) ? undefined : await unavailable(managed !== undefined)
    check()
    settlement = settleSavedOutcome(accepted, key)
    if (settlement !== undefined) {
      await settlement
      return undefined
    }
    if (reason !== undefined && !codexHolds(key)) {
      await refuse(
        delivery,
        reason,
        check,
        accepted.receipt === "unwritten" ? state.confirmReceipt : undefined,
      )
      return undefined
    }
    if (record !== undefined) {
      const recorded = await record.step()
      if (recorded === "held") return RECORD_HELD
      if (recorded === "refused" || recorded === "settled") {
        await state.confirmReceipt(key)
        return undefined
      }
      check()
    }
    const item = {
      content: turn.body,
      dispatchMessageId: turn.messageId,
      dispatchAttempt: delivery.attempt,
      take: { sessionId: actorId, messageId: turn.messageId },
      ...(eventId === undefined ? {} : { eventId }),
    }
    const alreadyQueued = codexHolds(key) || (accepted.receipt === "legacy" && state.hostQueued(key))
    if (!alreadyQueued && managed !== undefined) {
      if (eventId === undefined) throw new Error(noManagedEvent)
      await managed.handoff(delivery, item)
      check()
    }
    started()
    options.expect(
      turn.body,
      turn.messageId,
      accepted.receipt === "legacy"
        ? { receipt: "legacy" }
        : {
            receipt: "unwritten",
            confirmWrite: (row) => {
              const recorded = state.delivered(row, turn.messageId, "identity", key)
              void writes.track(
                recorded.then(
                  () => writes.take({ sessionId: actorId, messageId: turn.messageId }),
                  () => undefined,
                ),
              )
              return actOnAttempt(key, async () => {
                await recorded
                await state.settleNativeWrite(key, accepted.confirmWrite)
              })
            },
          },
    )
    if (alreadyQueued) return undefined
    const queued = queueToCodex(item, key, check)
    void queued.catch(() => undefined)
    return { queued }
  }

  const queueToCodex = async (
    item: CodexInboxItem,
    key: string,
    check: () => void,
  ): Promise<void> => {
    rememberBoundedEntry(submitted, key, false, HANDLED_ATTEMPTS_MAX)
    try {
      await options.deliver(item)
    } catch (error) {
      submitted.delete(key)
      throw error
    }
    if (submitted.has(key)) submitted.set(key, true)
    await state.queuedAtHost(key)
    check()
  }

  const recover = async (): Promise<void> => {
    const native: Promise<void>[] = []
    await inOrder(() => recoveryPass(native))
    for (const result of await Promise.allSettled(native)) {
      if (result.status === "rejected") {
        warn(`could not recover a Codex message: ${messageFor(result.reason)}`)
      }
    }
  }

  const recoveryPass = async (native: Promise<void>[]): Promise<void> => {
    const actorId = options.sessionId()
    try {
      await options.nativeReady?.()
    } catch (error) {
      warn(`could not recover Codex messages: ${messageFor(error)}`)
      return
    }
    if (options.sessionId() !== actorId) return
    await recoverCommandReplies({ ...options, taken: writes.take }, codexCommandRefusal(), actorId)
    const retained = options.managedAcceptance?.(actorId)
    await recoverReservations({
      actorId,
      dispatch: async () => {
        checkActor(actorId)
        const client = await options.dispatch(ACCEPT_TIMEOUT_MS)
        checkActor(actorId)
        return client
      },
      state: reservations,
      retained,
      recordsHandoff: () => true,
      acceptedPending: records.acceptedPending,
      commandRunning: () => false,
      hostHolds: (key) => submitted.has(key) && !hostWrote(key),
      recovery: retained !== undefined
        ? { kind: "native-only" }
        : {
            kind: "handoff",
            ordered: true,
            async handoff(accepted) {
              checkActor(actorId)
              const { delivery, turn } = accepted
              const key = handledAttemptKey(delivery.id, delivery.attempt)
              if (turn.body.startsWith("/")) {
                if (state.command(key) !== "answered") await state.queueCommand(key)
                checkActor(actorId)
                await state.settleCommand(key, async () => {
                  checkActor(actorId)
                  await postThenRecordTake(
                    () => options.reply(delivery, codexCommandRefusal(), actorId),
                    () => writes.take({ sessionId: actorId, messageId: delivery.id }),
                  )
                  return true
                })
                return
              }
              const handed = await handOverOnceRecorded(
                accepted,
                actorId,
                () => checkActor(actorId),
                () => undefined,
                (act) => act(),
              )
              if (handed !== undefined) native.push(handed.queued)
            },
          },
      warn: (id, error) => warn(`could not recover Codex message ${id}: ${messageFor(error)}`),
      queued: (step) => logQueuedRecovery(log, step),
    })
  }

  return {
    recover: () => {
      recovering ??= recover().finally(() => {
        recovering = undefined
      })
      return recovering
    },
    commandRefusal: codexCommandRefusal(),
    holdsAttempt: codexHolds,
    canWithdraw: (key) => stateMayWithdraw(state, key, codexHolds(key)),
    coverHanded: () => Promise.resolve(),
    async prepare(rendered, checkRecipient, startHandoff, frameOptions) {
      const actorId = options.sessionId()
      const eventId = rendered.envelope?.event_id
      const btw = rendered.delivery
      if (btw?.mode === "btw") {
        return {
          handoff: () => {
            startHandoff()
            answerBtw(
              btw,
              options.ask,
              (target, result) => lost.watch(target, result, actorId, options.reply(target, result, actorId)),
              warn,
              () => writes.take({ sessionId: actorId, messageId: btw.id }),
            )
          },
        }
      }
      const check = (): void => {
        checkRecipient()
        checkActor(actorId)
      }
      check()
      await options.nativeReady?.()
      check()
      const retained = isUserTurnCandidate(rendered) ? options.managedAcceptance?.(actorId, eventId) : undefined
      if (isUserTurnCandidate(rendered)) {
        if (retained !== undefined && eventId === undefined) throw new Error(noManagedEvent)
        const { delivery } = rendered
        const key = handledAttemptKey(delivery.id, delivery.attempt)
        if (state.handled(key) && state.receiptConfirmed(key)) return { handoff: startHandoff }
        const reason = codexTook(key) ? undefined : await unavailable(retained !== undefined)
        const refusing =
          reason !== undefined &&
          (await options.dispatch(ACCEPT_TIMEOUT_MS).then(
            (client) => client !== undefined,
            () => true,
          ))
        check()
        if (reason !== undefined && refusing && !codexTook(key)) {
          return {
            handoff: async () => {
              check()
              startHandoff()
              await actOnAttempt(key, async () => {
                check()
                if (state.receiptConfirmed(key) || codexTook(key)) return
                await state.handleWithoutReservation(key)
                await refuse(delivery, reason, check, state.confirmRefusal)
              })
            },
          }
        }
      }
      return preparedFrame(frameOptions?.handoffEnds, async (frameEnds) => {
        const prepared = async (): Promise<UnwrittenSend | undefined> => {
          if (retained === undefined || !isUserTurnCandidate(rendered)) return undefined
          const { delivery } = rendered
          const body = await retained.preparedBody(delivery)
          check()
          if (body === undefined || !state.canRecover(handledAttemptKey(delivery.id, delivery.attempt)))
            return undefined
          return {
            delivery,
            turn: { body, messageId: delivery.id, mode: delivery.mode === "aside" ? "aside" : "steer" },
            receipt: "unwritten",
            confirmWrite: () =>
              confirmWrite(() => options.dispatch(ACCEPT_TIMEOUT_MS), actorId, delivery.id, delivery.attempt),
          }
        }
        const accepted = (await prepared()) ?? await acceptUserTurn({
          actorId,
          canRecover: state.canRecover,
          checkRecipient: check,
          dispatch: options.dispatch,
          retained,
          frame: frameOptions?.frame,
          handle: (key) => state.handle(key),
          handled: state.handled,
          handoffEnds: frameEnds,
          recordsHandoff: () => true,
          acceptedPending: records.acceptedPending,
          rendered,
          receiptConfirmed: state.receiptConfirmed,
          reservations,
          retireReservation: state.retireReservation,
          warn: (refusal) => {
            if (refusal.reason === "withdrawn") {
              warn(takeWithdrawn(refusal.delivery.id))
              return
            }
            if (refusal.reason === "landed") {
              warn(acceptLanded(refusal.delivery.id, refusal.error))
              return
            }
            if (refusal.reason === "handled") {
              warn(`Dispatch message ${refusal.delivery.id} arrives as a card (handled)`)
              return
            }
            warn(
              `Dispatch acceptance of message ${refusal.delivery.id} supplied no turn (${refusal.reason === "failed" ? messageFor(refusal.error) : refusal.reason})`,
            )
          },
        })
        if (accepted === undefined) {
          check()
          return undefined
        }
        if (accepted === "withdrawn") return withdrawnTurn(startHandoff)
        if (accepted === "taken") {
          return { handoff: startHandoff }
        }
        const { delivery, turn } = accepted
        const key = handledAttemptKey(delivery.id, delivery.attempt)
        if (accepted.receipt !== "legacy") check()
        if (accepted.receipt === "settled" || accepted.receipt === "written") {
          return { handoff: startHandoff }
        }
        if (turn.body.startsWith("/")) {
          const reply = codexCommandRefusal()
          const body =
            accepted.receipt === "legacy"
              ? typedInputReply(turn.body, {
                  error: "a Codex session runs only the commands typed at its own terminal; nothing was sent",
                }) ?? reply.body
              : reply.body
          return {
            acceptedKind: "command",
            handoff: () => {
              checkRecipient()
              void actOnAttempt(key, async () => {
                if (state.command(key) !== "answered") await state.queueCommand(key)
                await state.settleCommand(key, async () => {
                  await retained?.forget(delivery)
                  await postThenRecordTake(
                    () => options.reply(delivery, { ...reply, body }, actorId),
                    () => writes.take({ sessionId: actorId, messageId: delivery.id }),
                  )
                  return true
                })
              }).catch((error: unknown) => {
                warn(replyWarning(delivery.id, error))
                lost.tell(delivery, { body }, actorId, error)
              })
            },
          }
        }
        return {
          acceptedKind: "plain",
          ...(accepted.receipt === "unwritten" ? { unconfirmedWrite: true } : {}),
          handoff: async () => {
            check()
            let started = false
            const start = (): void => {
              if (started) return
              started = true
              startHandoff()
            }
            const handed = await inOrder(() =>
              handOverOnceRecorded(
                accepted,
                actorId,
                check,
                start,
                (act) => actOnAttempt(key, act),
                eventId,
              ),
            )
            start()
            await handed?.queued
          },
        }
      })
    },
    idle: writes.idle,
    observe() {},
    turnEnded() {
      for (const [key, had] of submitted) {
        if (had && !hostWrote(key)) submitted.delete(key)
      }
    },
  }
}
