import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  actOnAttempt,
  isUserTurnCandidate,
  recoverReservations,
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

/**
 * What a frame from Dispatch's Agents page becomes in a Codex session, the Codex
 * counterpart of `../user-turn-router`.
 *
 * - A BTW is answered in a throwaway copy of the session's conversation (`askSideQuestion`,
 *   `./codex-cli`) and the answer posted back as its reply; the session's own conversation is
 *   left as it was.
 * - A person's Send or Aside is accepted through the step both other hosts take
 *   (`acceptUserTurn`, `@legion/pi-shared/accept-user-turn`), and the body Dispatch stored is put
 *   into the session as the person's own words, with the Dispatch message it is
 *   (`deliver`, `./codex-delivery`), which the session's inbox keeps for the live view.
 * - A `/` message is answered that it was not run, with the one reply every path posts
 *   (`codexCommandRefusal`): Codex runs no command it did not read from its own terminal.
 *
 * Everything else keeps the card it renders as. A write Dispatch made and gave no copy of its
 * answer for (`DispatchWriteLandedError`: an accept, a reply, a BTW answer) is said as made, in
 * the words `../user-turn-router` says it in (`acceptLanded`, `replyWarning`, `btwAnswerWarning`
 * through `answerBtw`).
 *
 * Every refusal, reply, handoff and write receipt of an attempt is one action on the attempt's
 * owner (`actOnAttempt`), which a recovery pass's step holds too. A frame starts its native queue
 * call inside its handoff's action, then releases the owner before waiting for the call to return.
 * Its claim on the attempt's handoff lasts until the frame ends. The owner stays free for the
 * confirmation of a Send Codex writes while the queue call is in flight.
 */
export interface CodexUserTurnOptions {
  readonly sessionId: () => string
  readonly state: UserTurnState
  /** The session's Dispatch for one request, with `ms` to answer; undefined when Dispatch is not
   *  configured, and a rejection when its configuration cannot be read. */
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: UserTurnRouterOptions["reply"]
  readonly deliver: (item: CodexInboxItem) => Promise<void>
  /** Answers a side question in a throwaway copy of the session's conversation. */
  readonly ask: (question: string) => Promise<string>
  /** Tells the live view the user message a person's message is about to become. */
  readonly expect: (text: string, dispatchMessageId: string, receipt: CodexExpectedReceipt) => void
  readonly taken: UserTurnRouterOptions["taken"]
  readonly warn: (text: string) => void
  /** Where the router says what it does that is no failure: a recovery step that waits behind
   *  another action on its attempt, and that step's end (`recoveryQueuedLine`). */
  readonly log?: (text: string) => void
  readonly wasWritten?: (messageId: string) => boolean
  readonly nativeReady?: () => Promise<void>
  readonly nativeAdmission?: {
    ready(): boolean | Promise<boolean>
    held(messageId: string): boolean
  }
}

const ACCEPT_TIMEOUT_MS = 10_000

/** Codex's reply to every `/` Send, whichever path posts it: the frame, a recovery pass, the
 *  recovery of command replies after a restart and a closed relay. Codex runs only what is typed
 *  at its own terminal, so the reply reports the command `refused`. */
export function codexCommandRefusal(): CommandRefusalReply {
  return {
    body: "This command was not run: a Codex session runs only commands typed at its own terminal. Nothing was sent.",
    command_outcome: "refused",
  }
}

export const CODEX_ADMISSION_REFUSAL =
  "This Send did not reach the agent: the plugin's UserPromptSubmit hook is missing, disabled, untrusted, or its configuration could not be verified. Enable and trust the plugin's UserPromptSubmit hook in /hooks, then send it again."

/** The Codex router, which also hears each end of the session's turns. */
export interface CodexUserTurnRouter extends UserTurnRouter {
  /** A turn of the session ended (`turn-ended` in its transcript). A Send this server handed Codex
   *  before then, whose row Codex did not write, Codex holds no more: its admission hook stopped
   *  it, or its hook-taken text never reached the turn. A recovery pass asks Dispatch about it
   *  again and may queue it once more, which the admission claim admits once. */
  turnEnded(): void
}

export function createCodexUserTurnRouter(options: CodexUserTurnOptions): CodexUserTurnRouter {
  const { log, state, warn } = options
  const writes = routerWrites(options.taken, state, warn)
  /** The attempts this server queued to Codex: a queue can be repeated after a restart, but need
   *  not be flooded within this server's lifetime. The handoff reads it as its action on the
   *  attempt, and so does a recovery pass's step, which asks Dispatch nothing of such a Send
   *  until Codex writes it. Each is true once Codex has the Send (its queue stored it, or the hook
   *  took it), and false while the call runs. Bounded as `UserTurnState.queuedAtHost`'s record is. */
  const submitted = new Map<string, boolean>()
  let recovering: Promise<void> | undefined

  /** Whether Codex wrote the Send the attempt `key` names: the write this session's state
   *  recorded, or the Send's marked row in the session's transcript, which is all a process that
   *  ended before recording the write leaves. */
  const hostWrote = (key: string): boolean => {
    if (state.nativeWritten(key)) return true
    const attempt = parseAttemptKey(key)
    return attempt !== undefined && options.wasWritten?.(attempt.messageId) === true
  }
  /** Whether Codex holds the Send the attempt `key` names, not yet written: this server queued it
   *  (`submitted`) and no turn ended without its row since, or the hook's admission record names a
   *  live Codex taking it into a turn. A `hostQueued` record alone is no such hold: after a
   *  restart, the Codex it names may be gone. */
  const codexHolds = (key: string): boolean => {
    if (submitted.has(key)) return true
    const attempt = parseAttemptKey(key)
    return attempt !== undefined && options.nativeAdmission?.held(attempt.messageId) === true
  }
  /** Whether Codex wrote or holds the Send the attempt `key` names, so its native row is, or
   *  will be, the attempt's outcome, and no admission refusal may answer it. */
  const codexTook = (key: string): boolean => hostWrote(key) || codexHolds(key)
  /** The session's reservations as the shared accept step reads them, whose native evidence is
   *  `hostWrote`: a settled answer and a recovery pass post the write Codex made. */
  const reservations: UserTurnReservations = {
    receiptAttempts: state.receiptAttempts,
    retireReservation: state.retireReservation,
    confirmReceipt: state.confirmReceipt,
    nativeWritten: hostWrote,
    settleNativeWrite: state.settleNativeWrite,
  }

  const checkActor = (actorId: string): void => {
    if (options.sessionId() !== actorId) throw new Error("the Codex session changed before handoff")
  }
  const unavailable = async (): Promise<string | undefined> => {
    try {
      if ((await options.nativeAdmission?.ready()) === true) return undefined
      return CODEX_ADMISSION_REFUSAL
    } catch (error) {
      // A claim store that cannot be read now says nothing of the hook: the frame or pass that
      // asked comes again, and no refusal answers the Send meanwhile.
      if (error instanceof AdmissionUnknownError) throw error
      return `${CODEX_ADMISSION_REFUSAL} Capability check: ${messageFor(error)}`
    }
  }
  /** Posts `reason` as the attempt's error reply, then records with `confirm`, where given, that
   *  Dispatch holds the attempt's outcome, so no recovery pass and no frame of it acts on it again.
   *  Its caller holds the attempt's owner, under which this reads the attempt's saved facts right
   *  before the post: an attempt whose outcome Dispatch holds (`receiptConfirmed`), as a refusal
   *  that came before this turn left it, is not refused again, and neither is a Send Codex wrote
   *  or holds (`codexTook`), whose write receipt follows its native row. A refusal that fails
   *  leaves the attempt to the next frame or pass. */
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
      // An error reply is an explicit no-delivery outcome, never a command or write receipt.
      await options.reply(delivery, { error: reason })
    } catch (error) {
      if (!(error instanceof DispatchWriteLandedError)) throw error
      warn(replyWarning(delivery.id, error))
    }
    check()
    if (confirm !== undefined) await confirm(key)
  }

  /** The settlement of a saved outcome, or undefined when none stands (`savedSendOutcome`).
   *  A native write gets its receipt posted; an outcome Dispatch holds needs no post.
   *  This reads synchronously so no native confirmation can slip between the read and a queue.
   *  Codex has no Stop; its own hold of the Send is read at the queue. */
  const settleSavedOutcome = (
    accepted: Extract<AcceptedUserTurnDelivery, { receipt: "legacy" | "unwritten" }>,
    key: string,
  ): Promise<void> | undefined => {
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

  /** Starts an accepted Send's native queue call, or settles its saved outcome or admission
   *  refusal without another queue. Its caller holds the attempt's owner: a frame takes it
   *  (`prepare`), and a recovery pass's step already holds it. It reads the saved outcomes
   *  for the attempt (`settleSavedOutcome`) before the admission check and again right after it,
   *  before any refusal or queue: the check reads files and runs Codex, and Codex can write the Send,
   *  and its write receipt can be confirmed, meanwhile. A Send with a saved outcome is neither refused
   *  nor queued again, and neither is a Send Codex holds (`codexHolds`), read after the check
   *  too. A Send Codex holds is still expected on the live view, also in a process that
   *  restarted since it was queued, so its row confirms its write. A legacy accept's
   *  `hostQueued` record keeps it from being queued again, but not from a refusal.
   *
   *  The confirmation of the Send's native write posts its receipt as one action on the
   *  attempt's owner: a write Codex makes while another action holds the attempt, a recovery
   *  pass's step that waits for its queue call or `/recover` answer among them, is confirmed once
   *  that action ends. Its native evidence, the row's Dispatch message, is recorded at once, and
   *  the action is queued at the row, before that record's save ends, so a pass that comes
   *  during the save waits behind the receipt rather than asking Dispatch to recover the Send.
   *  Once that record is saved, the Send's take is recorded under `actorId`, the session that
   *  accepted it (`taken`), as a row recorded on the other hosts records it. */
  const handoff = async (
    accepted: Extract<AcceptedUserTurnDelivery, { receipt: "legacy" | "unwritten" }>,
    actorId: string,
    check: () => void,
    eventId?: string,
  ): Promise<{ readonly queued: Promise<void> } | undefined> => {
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
    // Return a non-thenable so the owner covers initiation, never the native completion wait.
    return { queued }
  }

  /** Puts an accepted Send into Codex's queue (`deliver`), with its take under `actorId`, the
   *  session that accepted it, which the queue or the hook records once Codex has the Send. Its
   *  caller holds the attempt's owner when starting the call, immediately after the saved-fact
   *  checks (`handoff`). Codex holds the Send (`submitted`) from the call's start, so no refusal
   *  answers it while the call runs; a call that fails leaves it to the next frame or pass, and
   *  once the call returns the next turn to end takes it in or drops it (`turnEnded`). A
   *  recovery pass awaits it inside its owned step. A frame returns the promise inside an object
   *  and waits after releasing the owner, so a native write's confirmation can take the owner
   *  before the call completes. */
  const queueToCodex = async (
    accepted: Extract<AcceptedUserTurnDelivery, { receipt: "legacy" | "unwritten" }>,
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

  const recover = async (): Promise<void> => {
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
      // Codex runs no `/` Send, so no command of an attempt is ever running: a recorded command
      // is answered with Codex's refusal instead.
      commandRunning: () => false,
      // A Send this server queued to Codex and Codex has not written is Codex's to write, and its
      // row's receipt (`expect`) confirms it, so no pass asks Dispatch about it meanwhile, until a
      // turn ends without its row (`turnEnded`). A written Send whose receipt has not posted is
      // recovered, and a restarted server, which queued nothing, still recovers a Send a live
      // Codex claimed, so that its pass expects the Send's row.
      hostHolds: (key) => submitted.has(key) && !hostWrote(key),
      recovery: {
        kind: "handoff",
        async handoff(accepted) {
          checkActor(actorId)
          const { delivery, turn } = accepted
          const key = handledAttemptKey(delivery.id, delivery.attempt)
          if (turn.body.startsWith("/")) {
            // Under the owner, Dispatch's unsettled answer shows it holds no reply, also for a
            // command a frame started whose refusal did not reach it: such a command is queued to
            // be refused here, once. An answered command keeps its state.
            if (state.command(key) !== "answered") await state.queueCommand(key)
            checkActor(actorId)
            await state.settleCommand(key, async () => {
              checkActor(actorId)
              // As on the frame, only the session that accepted the line reports its outcome, and
              // its take is recorded under that session once the refusal posted or landed.
              await postThenRecordTake(
                () => options.reply(delivery, codexCommandRefusal(), actorId),
                () => writes.take({ sessionId: actorId, messageId: delivery.id }),
              )
              return true
            })
          } else {
            const check = (): void => checkActor(actorId)
            const started = await handoff(accepted, actorId, check)
            await started?.queued
          }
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
    // No Codex Stop runs the channel's Stop (`finish`, `../envoy-channel-server`), its one caller.
    coverHanded: () => Promise.resolve(),
    async prepare(rendered, checkRecipient, startHandoff, frameOptions) {
      // The session that accepts the frame: a BTW's answer and every reply of an accepted Send
      // name it, and its takes are recorded under it, after a `/new` too.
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
        // The admission gate is for a new turn. A Send Codex already wrote or holds goes on to
        // the accept, whose recovery settles its receipt or expects its row (`handoff`). That is
        // read again after the admission check, which reads files and runs Codex, and once more
        // under the attempt's owner before a refusal posts (`refuse`). A session with no Dispatch
        // has nothing to accept with and no refusal to post, so a Send the gate would refuse
        // stays the card it is (`acceptUserTurn`); a client that cannot be built is no proof of
        // that, and the Send is refused.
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
                // Record a fresh refusal without creating a reservation a pass could accept.
                // A saved reservation remains until the refusal posts and is confirmed.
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
        // A legacy accept has no receipt recovery. Return its disposition even after closure so
        // the original relay can post its moved-Send reply; handoff still checks before any work.
        if (accepted.receipt !== "legacy") check()
        if (accepted.receipt === "settled" || accepted.receipt === "written") {
          // The accept step saved the settled answer before releasing the attempt's owner.
          return { handoff: startHandoff }
        }
        if (turn.body.startsWith("/")) {
          return {
            acceptedKind: "command",
            handoff: () => {
              // The refusal writes nothing into Codex, so it still goes out after the live session
              // moved; only the session that accepted the line reports its outcome
              // (`postDispatchReply`), and its take is recorded under that session once the
              // refusal posted or landed (`postThenRecordTake`).
              checkRecipient()
              void actOnAttempt(key, async () => {
                // The frame's command-start marker denotes a refusal to post, not execution.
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
            startHandoff()
            const started = await actOnAttempt(key, () =>
              handoff(accepted, actorId, check, rendered.envelope?.event_id),
            )
            await started?.queued
          },
        }
      })
    },
    idle: writes.idle,
    observe() {
      // Codex reports no mod events: the live view tags a person's row from the transcript.
    },
    turnEnded() {
      for (const [key, had] of submitted) {
        if (had && !hostWrote(key)) submitted.delete(key)
      }
    },
  }
}
