import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  actOnAttempt,
  handoffRecords,
  isUserTurnCandidate,
  recoverReservations,
  type SendHandoffRecord,
  savedSendOutcome,
  type UserTurnReservations,
} from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey, parseAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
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

export const CODEX_ADMISSION_REFUSAL =
  "This Send did not reach the agent: the plugin's UserPromptSubmit hook is missing, disabled, untrusted, or its configuration could not be verified. Enable and trust the plugin's UserPromptSubmit hook in /hooks, then send it again."

export interface CodexUserTurnRouter extends UserTurnRouter {
  turnEnded(): void
}

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): CodexUserTurnRouter {
  const { log, state, warn } = options
  const writes = routerWrites(options.taken, state, warn)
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
  const unavailable = async (): Promise<string | undefined> => {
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
    const reason = codexHolds(key) ? undefined : await unavailable()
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
    if (record !== undefined && !codexHolds(key)) {
      const recorded = await record.step()
      if (recorded === "held") return RECORD_HELD
      if (recorded === "refused" || recorded === "settled") {
        await state.confirmReceipt(key)
        return undefined
      }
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
              const recorded = state.delivered(row, turn.messageId, "identity")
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
    if (codexHolds(key) || (accepted.receipt === "legacy" && state.hostQueued(key)))
      return undefined
    const queued = queueToCodex(accepted, actorId, check, eventId)
    void queued.catch(() => undefined)
    return { queued }
  }

  const queueToCodex = async (
    accepted: UnwrittenSend,
    actorId: string,
    check: () => void,
    eventId?: string,
  ): Promise<void> => {
    const { delivery, turn } = accepted
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    rememberBoundedEntry(submitted, key, false, HANDLED_ATTEMPTS_MAX)
    try {
      await options.deliver({
        content: turn.body,
        dispatchMessageId: turn.messageId,
        take: { sessionId: actorId, messageId: turn.messageId },
        ...(eventId === undefined ? {} : { eventId }),
      })
    } catch (error) {
      submitted.delete(key)
      throw error
    }
    if (submitted.has(key)) submitted.set(key, true)
    await state.queuedAtHost(key)
    check()
  }

  // A recovery pass takes its place in the handoff queue when it starts, before its first wait,
  // so a frame that arrives while it waits for Codex or for saved replies goes after every Send it
  // restores. The pass leaves the queue once each Send is submitted to Codex: Codex's own take of
  // a Send, which can wait for a hook or a sweep, is awaited outside the queue and the attempt.
  // A Send the pass leaves to its attempt's current owner and hands over later takes a place of
  // its own.
  const recover = async (): Promise<void> => {
    const native: Promise<void>[] = []
    let inPass = true
    await inOrder(async () => {
      try {
        await recoveryPass(native, () => inPass)
      } finally {
        inPass = false
      }
    })
    for (const result of await Promise.allSettled(native)) {
      if (result.status === "rejected") {
        warn(`could not recover a Codex message: ${messageFor(result.reason)}`)
      }
    }
  }

  const recoveryPass = async (native: Promise<void>[], inPass: () => boolean): Promise<void> => {
    const actorId = options.sessionId()
    try {
      await options.nativeReady?.()
    } catch (error) {
      warn(`could not recover Codex messages: ${messageFor(error)}`)
      return
    }
    if (options.sessionId() !== actorId) return
    await recoverCommandReplies({ ...options, taken: writes.take }, codexCommandRefusal(), actorId)
    await recoverReservations({
      actorId,
      dispatch: async () => {
        checkActor(actorId)
        const client = await options.dispatch(ACCEPT_TIMEOUT_MS)
        checkActor(actorId)
        return client
      },
      state: reservations,
      recordsHandoff: () => true,
      acceptedPending: records.acceptedPending,
      commandRunning: () => false,
      hostHolds: (key) => submitted.has(key) && !hostWrote(key),
      recovery: {
        kind: "handoff",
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
          const handOver = () =>
            handOverOnceRecorded(
              accepted,
              actorId,
              () => checkActor(actorId),
              () => undefined,
              (act) => act(),
            )
          if (inPass()) {
            const handed = await handOver()
            if (handed !== undefined) native.push(handed.queued)
            return
          }
          const handed = await inOrder(handOver)
          await handed?.queued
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
      const btw = rendered.delivery
      if (btw?.mode === "btw") {
        return {
          handoff: () => {
            startHandoff()
            answerBtw(
              btw,
              options.ask,
              (target, result) => options.reply(target, result, actorId),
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
      if (isUserTurnCandidate(rendered)) {
        const { delivery } = rendered
        const key = handledAttemptKey(delivery.id, delivery.attempt)
        if (state.handled(key) && state.receiptConfirmed(key)) return { handoff: startHandoff }
        const reason = codexTook(key) ? undefined : await unavailable()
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
        const accepted = await acceptUserTurn({
          actorId,
          canRecover: state.canRecover,
          checkRecipient: check,
          dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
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
            if (refusal.reason === "landed") {
              warn(acceptLanded(refusal.delivery.id, refusal.error))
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
        if (accepted === "taken") return { handoff: startHandoff }
        const { delivery, turn } = accepted
        const key = handledAttemptKey(delivery.id, delivery.attempt)
        if (accepted.receipt !== "legacy") check()
        if (accepted.receipt === "settled" || accepted.receipt === "written") {
          return { handoff: startHandoff }
        }
        if (turn.body.startsWith("/")) {
          return {
            acceptedKind: "command",
            handoff: () => {
              checkRecipient()
              void actOnAttempt(key, async () => {
                if (state.command(key) !== "answered") await state.queueCommand(key)
                await state.settleCommand(key, async () => {
                  await postThenRecordTake(
                    () => options.reply(delivery, codexCommandRefusal(), actorId),
                    () => writes.take({ sessionId: actorId, messageId: delivery.id }),
                  )
                  return true
                })
              }).catch((error: unknown) => {
                warn(replyWarning(delivery.id, error))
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
                rendered.envelope?.event_id,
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
