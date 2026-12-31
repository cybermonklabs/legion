import type { DeliveryReplyArgs, DispatchDelivery } from "@legion/envoy-client/delivery"
import {
  DispatchWriteLandedError,
  stillRunningText,
  writeOutcomeUnknown,
  writeStillRunning,
} from "@legion/envoy-client/dispatch-http"
import { pictureAddresses } from "@legion/envoy-client/dispatch-pictures"
import { messageFor } from "@legion/envoy-client/errors"
import { personInputUuid } from "@legion/envoy-client/host/card-correlation"
import { deliveryTarget } from "@legion/envoy-client/host/frame-identity"
import { attemptKey, sayingRepeat, wordsKey } from "@legion/envoy-client/host/identity"
import { decideCommand, queuedCommand } from "@legion/envoy-client/host/legacy-takeover"
import {
  COMMAND_LATE_REPLY,
  COMMAND_START_LIMIT_MS,
} from "@legion/envoy-client/host/record-delivery"
import {
  type ConfirmedOutcome,
  type DeliveryWork,
  type DurableEffect,
  showsAgain,
} from "@legion/envoy-client/host/records"
import { isUserTurnCandidate } from "@legion/pi-shared/accept-user-turn"
import { withDeliveredPictures } from "@legion/pi-shared/delivery-pictures"
import { type AcceptedUserTurn, typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import type { ContentBlock } from "@legion/pi-shared/pi-types"
import {
  acceptUnlessStopped,
  CLAUDE_STOP_NOT_KNOWN,
  readAttempt,
  stopOutcome as stopShownBy,
} from "@legion/pi-shared/stop-told"
import type { ModContentBlock } from "../hooks/mod-protocol"
import { ChangedWordsError } from "./claude-record-delivery"
import { hostRecordsProof } from "./host-records-proof"
import type { ModHolder } from "./mod-holder"
import { ModRequestGoneError, ModRequestUnansweredError } from "./mod-link"
import {
  ComposerSendUnsure,
  type DeliveredMessage,
  MessageStopped,
  MessageWithdrawn,
  NoteRefused,
  PromptDropped,
} from "./mod-session"
import { StartupDeferral } from "./startup-deferral"
import type {
  PersonWriteOutcome,
  PreparedRecordedTurn,
  UserTurnMod,
  UserTurnRouter,
  UserTurnRouterOptions,
} from "./user-turn-router"

export const PICTURES_TIMEOUT_MS = 20_000

const LATE_ROW_MS = 2_000

export function commandStillRunning(command: string): string {
  return `${command} is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.`
}

export function commandPrintedNothing(command: string): string {
  return `${command} ran in this session and printed nothing.`
}

export function takeWithdrawn(messageId: string): string {
  return `Dispatch refused the take of message ${messageId} because a Stop of this session withdrew it; it is dropped, neither a turn nor a card`
}

export function answeredCommand(
  sessionId: string,
  delivery: DispatchDelivery,
  confirmedAt: number,
): ConfirmedOutcome {
  const { resource, id, attempt, mode } = delivery
  const target = deliveryTarget(sessionId, delivery)
  return {
    kind: "answered-command",
    shown: false,
    answer: {
      kind: "dispatch-answer",
      resource,
      id,
      attempt,
      target,
      mode,
      confirmedAt,
    },
  }
}

export function replyWarning(messageId: string, error: unknown): string {
  if (writeStillRunning(error)) {
    return `a reply to message ${messageId} ${stillRunningText(error.running.told)} on Dispatch under key ${error.key}`
  }
  if (error instanceof DispatchWriteLandedError) {
    return `a reply to message ${messageId} landed on Dispatch, which gave no copy of its answer — ${error.message}`
  }
  if (writeOutcomeUnknown(error)) {
    return `a reply to message ${messageId} may or may not have been posted — ${messageFor(error)}`
  }
  return `a reply to message ${messageId} was not posted — ${messageFor(error)}`
}

export function claudeContentBlocks(content: string | readonly ContentBlock[]): ModContentBlock[] {
  if (typeof content === "string") return [{ type: "text", text: content }]
  return content.map((block) =>
    block.type === "text"
      ? { type: "text", text: block.text }
      : {
          type: "image",
          source: { type: "base64", media_type: block.mimeType, data: block.data },
        },
  )
}

export function createRecordedUserTurns<Effort>(
  options: UserTurnRouterOptions,
  mod: UserTurnMod<Effort>,
  shared: {
    readonly inPane: boolean
    readonly waitingMs: number
    readonly shownPictures: Set<string>
  },
): Pick<UserTurnRouter, "prepareRecorded"> {
  const { reply, warn } = options
  const { inPane, waitingMs, shownPictures } = shared

  return {
    async prepareRecorded({ rendered, identity, view, check, start, guard, stopped, frame }) {
      const runtime = options.records
      if (runtime === undefined) throw new Error("Claude recorded turns require HostRecords")
      const acceptingSessionId = options.sessionId()
      const delivery = rendered.delivery
      if (delivery === undefined) return undefined
      const checked = (): void => {
        check()
        if (options.sessionId() !== acceptingSessionId) {
          throw new Error("the original Dispatch recipient visit ended")
        }
      }
      const postFinal = (result: DeliveryReplyArgs) =>
        runtime.answer(delivery, result, (client) =>
          reply(delivery, result, acceptingSessionId, client),
        )
      const answerOnce = (result: DeliveryReplyArgs): Promise<ConfirmedOutcome> =>
        runtime.answerOnce(identity, delivery, result, (sent, client) =>
          reply(delivery, sent, acceptingSessionId, client),
        )
      const withdrawn = (): ConfirmedOutcome => ({
        kind: "withdrawn",
        shown: false,
        reason: "withdrawn before Claude Code got the message",
      })
      const work = (
        effect: (admit: () => void) => Promise<ConfirmedOutcome>,
      ): DeliveryWork<ConfirmedOutcome> => {
        const admitted = Promise.withResolvers<void>()
        const completion = effect(admitted.resolve)
        completion.then(() => admitted.resolve(), admitted.reject)
        return { admitted: admitted.promise, effect: completion }
      }
      const pickEffort = async (effort: Effort): Promise<string> =>
        mod.effortSet((await mod.setEffort(effort)) ?? effort)
      if (delivery.mode === "btw") {
        return {
          kind: "side-question",
          work: () =>
            work(async (admit) => {
              checked()
              start()
              const asking = mod.connected()
                ? mod.fork(delivery.body)
                : Promise.reject(new Error("this session has no link to Claude Code"))
              admit()
              return await answerOnce(
                await asking.then(
                  (body) => ({ body }),
                  (error: unknown) => ({ error: messageFor(error) }),
                ),
              )
            }),
        }
      }
      if (!isUserTurnCandidate(rendered)) return undefined
      const authoritativeCreatedAt = rendered.envelope?.issued_at
      let body = delivery.body
      let turn: AcceptedUserTurn | undefined
      let losesRow = false
      const key = attemptKey(identity)
      const words = wordsKey(identity)
      const takenAt = key === undefined ? undefined : view.attempts.get(key)?.payload.acceptedAt
      const hasRow = words !== undefined && view.personAttributions.has(words)
      const sinceTakenMs = takenAt === undefined ? 0 : runtime.now() - takenAt
      const waitsOnlyForTurn =
        sinceTakenMs >= COMMAND_START_LIMIT_MS &&
        !inPane &&
        !hasRow &&
        (await mod.isUnread(delivery.id))
      const waitedMs = waitsOnlyForTurn ? 0 : sinceTakenMs
      const silentSince = runtime.now()
      const isLate = (): boolean =>
        waitedMs + runtime.silentMs(silentSince) >= COMMAND_START_LIMIT_MS
      const recoverCommand = (): PreparedRecordedTurn | undefined => {
        const decision = decideCommand(view, identity, authoritativeCreatedAt)
        if (decision.kind === "launch") return undefined
        return {
          kind: "recovered",
          command: { text: body, authoritativeCreatedAt },
          work: () => {
            throw new Error("the coordinator must recover this command")
          },
        }
      }
      if (body.startsWith("/")) {
        const recovered = recoverCommand()
        if (recovered !== undefined) return recovered
        const queued = queuedCommand(view, identity)
        if (queued !== undefined) {
          body = queued.command
          turn = { messageId: delivery.id, body, mode: delivery.mode }
        }
      }
      const endStopped = (outcome: ConfirmedOutcome): PreparedRecordedTurn => ({
        kind: "stopped",
        work: () => work(() => Promise.resolve(outcome)),
      })
      if (key !== undefined && view.attempts.has(key)) {
        const eventId = rendered.envelope?.event_id
        if (
          turn === undefined &&
          !inPane &&
          eventId !== undefined &&
          words !== undefined &&
          !view.personAttributions.has(words) &&
          mod.connected()
        ) {
          const row = await mod.recordedRow(eventId)
          checked()
          if (row !== undefined && (await runtime.names(identity, row))) {
            await runtime.attribute(identity, row)
            if ((await runtime.find(identity)) !== undefined) return undefined
          }
        }
        const shown = await readAttempt(options.dispatch, acceptingSessionId, delivery)
        checked()
        const told = shown && stopShownBy(shown, acceptingSessionId, delivery)
        if (told !== undefined) return endStopped(told)
        const isAnswered = shown?.delivery.reply_id != null
        if (turn !== undefined) {
          if (isAnswered) {
            return endStopped(answeredCommand(acceptingSessionId, delivery, runtime.now()))
          }
        } else {
          if (isAnswered || showsAgain(view, delivery)) return undefined
          if (shown?.delivery.accepted_at == null) return undefined
          if (!shown.body.startsWith("/") && (inPane || isLate())) return undefined
          turn = { messageId: delivery.id, body: shown.body, mode: delivery.mode }
          body = turn.body
          losesRow = hasRow
        }
      }
      if (turn === undefined) {
        checked()
        const accepted = await acceptUnlessStopped({
          rendered,
          frame,
          actorId: acceptingSessionId,
          checkRecipient: checked,
          handled: () => showsAgain(view, delivery),
          stoppedAt: runtime.stoppedAt,
          handle: async () => {
            checked()
            await runtime.append([
              runtime.record("acceptance-attempt", { identity, acceptedAt: runtime.now() }),
            ])
            checked()
          },
          dispatch: options.dispatch,
          warn: (refusal) =>
            warn(
              refusal.reason === "withdrawn"
                ? takeWithdrawn(delivery.id)
                : `Dispatch message ${delivery.id} arrives as a card (${refusal.reason === "failed" ? messageFor(refusal.error) : refusal.reason})`,
            ),
        })
        if (accepted === undefined) return undefined
        if ("stopped" in accepted) return endStopped(accepted.stopped)
        turn = accepted.turn
        body = turn.body
      }
      if (body.startsWith("/")) {
        const recovered = recoverCommand()
        if (recovered !== undefined) return recovered
        await runtime.append([
          runtime.record("command-state", { identity, command: body, state: "queued" }),
        ])
        const late = {
          isDue: isLate,
          work: () =>
            work(() => answerOnce({ body: COMMAND_LATE_REPLY, command_outcome: "not_sent" })),
        }
        if (isLate()) return { kind: "stopped", work: late.work }
        return {
          kind: "command",
          command: { text: body, authoritativeCreatedAt },
          late,
          work: () =>
            work(async (admit) => {
              checked()
              start()
              const typed = /^\/(\S+)/.exec(body)
              const name = typed?.[1] ?? ""
              const value = body.slice(typed?.[0].length ?? 0).trim()
              const effort = name === "effort" ? mod.effort(value) : undefined
              const launched = !mod.connected()
                ? Promise.reject(new Error("this session has no link to Claude Code"))
                : name === "model" && value !== ""
                  ? mod.pickModel(value, inPane)
                  : effort !== undefined
                    ? pickEffort(effort)
                    : mod.runCommand(name, value, body)
              admit()
              let running = true
              const waiting = setTimeout(() => {
                if (!running) return
                void reply(
                  delivery,
                  { body: commandStillRunning(`/${name}`) },
                  acceptingSessionId,
                ).catch((error: unknown) => warn(replyWarning(delivery.id, error)))
              }, waitingMs)
              waiting.unref()
              let said: string
              let told: DeliveryReplyArgs["command_outcome"]
              try {
                const output = await launched
                const invalid = mod.commandRefused(name, output)
                said = output.trim() === "" ? commandPrintedNothing(`/${name}`) : output
                told = invalid ? "refused" : "ran"
              } catch (error) {
                told = mod.errorOutcome(error)
                said =
                  told === undefined
                    ? `The outcome of /${name} is not known: ${messageFor(error)}`
                    : (typedInputReply(body, { error: messageFor(error) }) ?? messageFor(error))
              } finally {
                running = false
                clearTimeout(waiting)
                options.refreshSettings()
              }
              return await answerOnce({
                body: said,
                followUp: true,
                ...(told === undefined ? {} : { command_outcome: told }),
              })
            }),
        }
      }
      const acceptedTurn = turn
      const said = runtime.mayBeRepeat(identity)
        ? sayingRepeat(acceptedTurn.body)
        : acceptedTurn.body
      const inTime = (): void => {
        checked()
        if (isLate()) throw new StartupDeferral("the store kept the message for a minute")
      }
      return {
        kind: "plain",
        work: () =>
          work(async (admit) => {
            const pictures = await withDeliveredPictures(
              said,
              pictureAddresses(acceptedTurn.body),
              () => options.dispatch(PICTURES_TIMEOUT_MS),
              false,
              shownPictures,
            )
            const isHeld = await runtime.isHeld(identity)
            checked()
            const blocks = claudeContentBlocks(pictures.content)
            const uuid = personInputUuid(identity)
            let end: DeliveredMessage["end"]
            let named: string | undefined
            let taker: ModHolder | undefined
            let late: AbortSignal | undefined
            const stillTaken = (): void => {
              checked()
              if (taker?.isGivenUp !== true) return
              late ??= AbortSignal.timeout(options.lateRowMs ?? LATE_ROW_MS)
              if (late.aborted) {
                throw new ModRequestGoneError(
                  "the mod that took this message is gone, and the line is not there",
                )
              }
            }
            let attempted = false
            const unsaved = Promise.withResolvers<never>()
            unsaved.promise.catch(() => undefined)
            let isStopped = false
            void stopped.then(() => {
              isStopped = true
            })
            if (options.inbox !== undefined) {
              await runtime.attribute(identity, uuid, said)
            } else if (losesRow && !isHeld) await runtime.attempt(identity, said)
            const sent = await guard(async (): Promise<PersonWriteOutcome> => {
              if (isHeld) checked()
              else inTime()
              if (options.inbox !== undefined) {
                start()
                await hostRecordsProof("hand-over", { binding: runtime.binding, identity, recordIds: ["a-turn"] })
                const sending = options.inbox({
                  content: said,
                  eventId: rendered.envelope?.event_id ?? delivery.id,
                  messageId: delivery.id,
                  inputUuid: uuid,
                  ...(blocks.length > 1 ? { blocks } : {}),
                })
                admit()
                return await sending
              }
              start()
              if (isHeld) {
                admit()
                return "taken"
              }
              const mayWrite = async (): Promise<void> => {
                checked()
                if (isStopped) throw new MessageStopped()
              }
              try {
                await hostRecordsProof("hand-over", { binding: runtime.binding, identity, recordIds: ["a-turn"] })
                const delivered = await mod.deliver({
                  text: said,
                  messageId: delivery.id,
                  attempt: delivery.attempt,
                  content: blocks,
                  eventId: rendered.envelope?.event_id ?? delivery.id,
                  mayWrite,
                  saveAttempt: async () => {
                    attempted = false
                    try {
                      await mayWrite()
                      inTime()
                      await runtime.attempt(identity, said)
                      attempted = true
                      await mayWrite()
                      inTime()
                    } catch (error) {
                      if (attempted) await runtime.attemptRefused(identity)
                      attempted = false
                      unsaved.reject(error)
                      throw error
                    }
                  },
                  attribute: async (row) => {
                    checked()
                    await runtime.attribute(identity, row, said)
                    named = row
                    checked()
                  },
                  recordRecovered: (row) => runtime.attribute(identity, row, said),
                  takenBy: (holder) => {
                    taker = holder
                  },
                })
                end = delivered.end
                if (end === undefined) runtime.carried(identity)
              } catch (error) {
                if (error instanceof MessageWithdrawn) {
                  admit()
                  return { outcome: "withdrawn", reason: error.message }
                }
                if (error instanceof ModRequestUnansweredError) {
                  admit()
                  return "taken"
                }
                if (error instanceof ComposerSendUnsure) {
                  admit()
                  return { outcome: "not-known", reason: error.message }
                }
                if (mod.turnRefused(error) || error instanceof PromptDropped) {
                  admit()
                  await postFinal({ error: error.message })
                  return "refused"
                }
                if (error instanceof StartupDeferral) throw error
                if (isStopped) {
                  admit()
                  return "taken"
                }
                if (!attempted) throw error
                if (error instanceof NoteRefused) {
                  await runtime.attemptRefused(identity)
                  throw error
                }
                const late = AbortSignal.timeout(options.lateRowMs ?? LATE_ROW_MS)
                const isWritten = await runtime.row(identity, checked, late).then(
                  () => true,
                  () => !late.aborted,
                )
                if (!isWritten) throw error
                admit()
                return "taken"
              }
              admit()
              return "taken"
            })
            admit()
            if (sent === "withdrawn") return withdrawn()
            if (sent === "refused") {
              return { kind: "refused", shown: false, reason: "Claude Code refused the prompt" }
            }
            const known = end === undefined ? await runtime.find(identity) : undefined
            checked()
            if (known !== undefined) return { kind: "conversation", shown: true, effect: known }
            const unsure = typeof sent === "object" && "outcome" in sent ? sent : undefined
            if (unsure?.outcome === "withdrawn") {
              return { kind: "withdrawn", shown: false, reason: unsure.reason }
            }
            let stop: "withdrawn" | "not-known" | undefined =
              unsure?.outcome === "not-known" ? "not-known" : undefined
            if (stop === undefined) {
              const polling = new AbortController()
              const row = (async (): Promise<DurableEffect | "withdrawn" | "not-known"> => {
                const ended =
                  end && (await runtime.carriedEnd(identity, end, checked, polling.signal))
                if (ended === "withdrawn") return ended
                if (ended === "let go") return "not-known"
                return await runtime.row(identity, stillTaken, polling.signal, isHeld)
              })()
              const inDoubt = options.inbox === undefined || unsure !== undefined
              try {
                const result = await (inDoubt ? Promise.race([row, stopped, unsaved.promise]) : row)
                if (typeof result !== "string") {
                  for (const address of pictures.shown) shownPictures.add(address)
                  return { kind: "conversation", shown: true, effect: result }
                }
                stop = result
              } catch (error) {
                if (error instanceof NoteRefused && attempted) {
                  await runtime.attemptRefused(identity)
                }
                const mayBeWritten = attempted || named !== undefined
                if (mayBeWritten && error instanceof ModRequestGoneError) {
                  runtime.mayHaveShown(identity)
                }
                if (!(error instanceof ChangedWordsError)) throw error
                await postFinal({ error: error.message })
                return { kind: "refused", shown: false, reason: error.message }
              } finally {
                polling.abort()
                row.catch(() => undefined)
              }
            }
            const isTakenBack =
              stop === "withdrawn" && end !== undefined && !runtime.wasCarried(identity)
            const isOnDisk = named === undefined || (await runtime.names(identity, named))
            if (isTakenBack && isOnDisk) return withdrawn()
            const isLetGo = (await Promise.race([end, undefined])) === "let go"
            const effect = isTakenBack || isLetGo ? undefined : await runtime.find(identity)
            if (effect !== undefined) return { kind: "conversation", shown: true, effect }
            if (stop === "withdrawn" && isOnDisk) return withdrawn()
            const answer = await postFinal({ error: CLAUDE_STOP_NOT_KNOWN })
            return "refused" in answer
              ? { kind: "failed", shown: false, reason: answer.refused }
              : { kind: "stop-not-known", shown: false, answer }
          }),
      }
    },
  }
}
