import type { DeliveryReplyArgs, DispatchDelivery } from "@legion/envoy-client/delivery"
import {
  DispatchWriteLandedError,
  stillRunningText,
  writeOutcomeUnknown,
  writeStillRunning,
} from "@legion/envoy-client/dispatch-http"
import { pictureAddresses } from "@legion/envoy-client/dispatch-pictures"
import { messageFor } from "@legion/envoy-client/errors"
import { type HandledIdentity, wordsKey } from "@legion/envoy-client/host/identity"
import { type DurableEffect } from "@legion/envoy-client/host/records"
import { NeverShownError, type StopEnd } from "@legion/envoy-client/host/session-mail-host"
import { terminalShellCommand } from "@legion/envoy-client/shell-host"
import { type UserTurnRefusal } from "@legion/pi-shared/accept-user-turn"
import { withDeliveredPictures } from "@legion/pi-shared/delivery-pictures"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import type { ContentBlock } from "@legion/pi-shared/pi-types"
import type { ModContentBlock } from "../hooks/mod-protocol"
import { ChangedWordsError } from "./claude-record-delivery"
import type { ModHolder } from "./mod-holder"
import { ModRequestGoneError, ModRequestUnansweredError } from "./mod-link"
import {
  ComposerSendUnsure,
  type MessageEnd,
  MessageWithdrawn,
  NoteRefused,
  PromptDropped,
} from "./mod-session"
import { StartupDeferral } from "./startup-deferral"
import {
  COMMAND_WAITING_MS,
  type UserTurnMod,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "./user-turn-router"

export const PICTURES_TIMEOUT_MS = 20_000

const LATE_ROW_MS = 2_000

export function acceptRefused(refusal: UserTurnRefusal): string {
  const { id } = refusal.delivery
  return refusal.reason === "withdrawn"
    ? `Dispatch refused the take of message ${id} because a Stop of this session withdrew it; it is dropped, neither a turn nor a card`
    : `Dispatch message ${id} arrives as a card (${refusal.reason === "failed" ? messageFor(refusal.error) : refusal.reason})`
}

export function commandStillRunning(command: string): string {
  return `${command} is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.`
}

export function commandPrintedNothing(command: string): string {
  return `${command} ran in this session and printed nothing.`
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

interface PersonGiven {
  readonly identity: HandledIdentity
  readonly delivery: DispatchDelivery
  readonly eventId: string | undefined
  readonly body: string
  readonly blocks: readonly ModContentBlock[]
  readonly mayWrite: () => Promise<void>
  readonly isEnded: () => boolean
  readonly sessionId: string
}

type GivenWord =
  | { readonly as: "taken"; readonly end?: Promise<MessageEnd> | undefined }
  | { readonly as: "withdrawn"; readonly reason: string }
  | { readonly as: "not-known"; readonly reason: string }
  | { readonly as: "refused"; readonly reason: string }

export async function shellReply(
  run: NonNullable<UserTurnRouterOptions["shellCommand"]>,
  command: string,
  body: string,
  id: string,
  sessionId: string,
) {
  const outcome = await run(command, body, id, sessionId)
  const command_outcome: "refused" | "not_sent" | "ran" =
    outcome.refusal === "busy"
      ? "refused"
      : outcome.refusal !== undefined
        ? "not_sent"
        : outcome.started
          ? "ran"
          : "refused"
  return { body: outcome.report, command_outcome } as const
}

export function createRecordedUserTurns<Effort>(
  options: UserTurnRouterOptions,
  mod: UserTurnMod<Effort>,
): UserTurnRouter {
  const { records: runtime, reply, warn } = options
  const waitingMs = options.commandWaitingMs ?? COMMAND_WAITING_MS
  const shownPictures = new Set<string>()
  const shell = options.shellCommand
  const commandBody = (body: string): boolean =>
    body.startsWith("/") || (shell !== undefined && terminalShellCommand(body) !== undefined)

  const askAside = async (question: string): Promise<DeliveryReplyArgs> => {
    try {
      if (!mod.connected()) throw new Error("this session has no link to Claude Code")
      return { body: await mod.fork(question) }
    } catch (error) {
      return { error: messageFor(error) }
    }
  }

  const pickEffort = async (effort: Effort): Promise<string> =>
    mod.effortSet((await mod.setEffort(effort)) ?? effort)

  const runCommand = async (
    delivery: DispatchDelivery,
    body: string,
    sessionId: string,
    admit: () => void,
  ): Promise<DeliveryReplyArgs> => {
    const command = terminalShellCommand(body)
    if (shell !== undefined && command !== undefined) {
      const result = shellReply(shell, command, body, delivery.id, sessionId)
      admit()
      return await result
    }
    const typed = /^\/(\S+)/.exec(body)
    const name = typed?.[1] ?? ""
    const value = body.slice(typed?.[0].length ?? 0).trim()
    const effort = name === "effort" ? mod.effort(value) : undefined
    const launched = !mod.connected()
      ? Promise.reject(new Error("this session has no link to Claude Code"))
      : name === "model" && value !== ""
        ? mod.pickModel(value)
        : effort !== undefined
          ? pickEffort(effort)
          : mod.runCommand(name, value, body)
    admit()
    let running = true
    const waiting = setTimeout(() => {
      if (!running) return
      void reply(delivery, { body: commandStillRunning(`/${name}`) }, sessionId).catch(
        (error: unknown) => warn(replyWarning(delivery.id, error)),
      )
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
    return {
      body: said,
      followUp: true,
      ...(told === undefined ? {} : { command_outcome: told }),
    }
  }

  const giveToMod = (
    person: PersonGiven,
  ): {
    readonly stillTaken: () => void
    readonly unsaved: Promise<never>
    readonly word: Promise<GivenWord>
  } => {
    const { identity, delivery, eventId, body, blocks, isEnded, mayWrite, sessionId } = person
    const unsaved = Promise.withResolvers<never>()
    unsaved.promise.catch(() => undefined)
    let isNamed = false
    let taker: ModHolder | undefined
    let late: AbortSignal | undefined
    let attempted = false
    const noteUnsure = (): void => {
      if (attempted || isNamed) runtime.mayHaveShown(identity)
    }
    const stillTaken = (): void => {
      if (taker?.isGivenUp !== true) return
      late ??= AbortSignal.timeout(options.lateRowMs ?? LATE_ROW_MS)
      if (!late.aborted) return
      noteUnsure()
      throw new ModRequestGoneError(
        "the mod that took this message is gone, and the line is not there",
      )
    }
    const comesLate = async (): Promise<boolean> => {
      const late = AbortSignal.timeout(options.lateRowMs ?? LATE_ROW_MS)
      return await runtime.row(identity, () => undefined, late).then(
        () => true,
        () => !late.aborted,
      )
    }
    const endsWithLine = async (end: Promise<MessageEnd>): Promise<MessageEnd> => {
      const over = new AbortController()
      const line = runtime.row(identity, () => undefined, over.signal).then(() => "taken" as const)
      line.catch(() => undefined)
      return await Promise.race([end, line]).finally(() => over.abort())
    }
    const endsUnsure = (error: ModRequestUnansweredError): MessageEnd => {
      if (isEnded()) return "let go"
      if (error instanceof ModRequestGoneError) noteUnsure()
      else runtime.mayHaveShown(identity)
      throw error
    }
    const endsUnanswered = async (error: ModRequestUnansweredError): Promise<MessageEnd> =>
      (await comesLate()) ? "taken" : endsUnsure(error)
    const savesRefusal = async (end: Promise<MessageEnd>): Promise<MessageEnd> => {
      try {
        return await end
      } catch (error) {
        if (error instanceof NoteRefused && attempted) await runtime.attemptRefused(identity)
        if (error instanceof ModRequestUnansweredError) return endsUnsure(error)
        throw error
      }
    }
    const give = async (): Promise<GivenWord> => {
      try {
        const { end, isStepOpen } = await mod.deliver({
          text: body,
          messageId: delivery.id,
          attempt: delivery.attempt,
          content: blocks,
          eventId: eventId ?? delivery.id,
          mayWrite,
          saveAttempt: async () => {
            attempted = false
            try {
              await mayWrite()
              await runtime.attempt(identity, body)
              attempted = true
              await mayWrite()
            } catch (error) {
              if (attempted) await runtime.attemptRefused(identity)
              attempted = false
              unsaved.reject(error)
              throw error
            }
          },
          attribute: async (row) => {
            await runtime.attribute(identity, row, body)
            isNamed = true
          },
          recordRecovered: (row) => runtime.attribute(identity, row, body),
          takenBy: (holder) => {
            taker = holder
          },
          sessionId,
        })
        if (end === undefined) {
          runtime.carried(identity)
          return { as: "taken" }
        }
        const saved = savesRefusal(isStepOpen === true ? endsWithLine(end) : end)
        saved.catch(() => undefined)
        return { as: "taken", end: saved }
      } catch (error) {
        if (error instanceof MessageWithdrawn) return { as: "withdrawn", reason: error.message }
        if (error instanceof ModRequestUnansweredError) {
          const end = endsUnanswered(error)
          end.catch(() => undefined)
          return { as: "taken", end }
        }
        if (error instanceof ComposerSendUnsure) return { as: "not-known", reason: error.message }
        if (mod.turnRefused(error) || error instanceof PromptDropped) {
          return { as: "refused", reason: error.message }
        }
        if (error instanceof StartupDeferral) throw error
        if (isEnded()) return { as: "taken" }
        if (!attempted) throw error
        if (error instanceof NoteRefused) {
          await runtime.attemptRefused(identity)
          throw error
        }
        if (!(await comesLate())) throw error
        return { as: "taken" }
      }
    }
    return { stillTaken, unsaved: unsaved.promise, word: give() }
  }

  const deliveredPictures = (body: string) =>
    withDeliveredPictures(
      body,
      pictureAddresses(body),
      () => options.dispatch(PICTURES_TIMEOUT_MS),
      false,
      shownPictures,
    )

  return {
    async carryOut({ delivery, identity, lines, rendered }, begin, work) {
      const { sessionId } = runtime.binding
      if (delivery.mode === "btw") {
        work.hand()
        const result = await askAside(delivery.body)
        return work.end({ kind: "answered-side-question", result })
      }
      if (commandBody(delivery.body)) {
        await begin(delivery.body)
        if (work.isTaken()) return
        const result = await runCommand(delivery, delivery.body, sessionId, work.hand)
        return work.end({ kind: "answered-command", result })
      }
      const refuse = async (error: string): Promise<never> => {
        await runtime.answer(delivery, { error }, (client) =>
          reply(delivery, { error }, sessionId, client),
        )
        throw new NeverShownError(error)
      }
      const checked = (): void => work.signal.throwIfAborted()
      const giveUp = (end: StopEnd): void =>
        work.giveUp(end === "not-run" ? "taken" : end, { kind: "stopped", end })
      const body = [delivery.body, ...lines].join("\n")
      const pictures = await deliveredPictures(body)
      const isHeld = await runtime.isHeld(identity)
      const words = wordsKey(identity)
      const losesRow =
        words !== undefined && (await runtime.read()).personAttributions.has(words) && !isHeld
      if (losesRow && !work.isTaken()) await runtime.attempt(identity, body)
      if (work.isTaken()) return
      work.hand()
      const given = isHeld
        ? undefined
        : giveToMod({
            identity,
            delivery,
            eventId: rendered.envelope?.event_id,
            body,
            blocks: claudeContentBlocks(pictures.content),
            mayWrite: async () => checked(),
            isEnded: work.isTaken,
            sessionId,
          })
      const word: GivenWord = (await given?.word) ?? { as: "taken" }
      if (word.as === "withdrawn") return giveUp("not-run")
      if (word.as === "refused") return await refuse(word.reason)
      if (word.as === "not-known") {
        const shown = await runtime.find(identity)
        return shown === undefined
          ? giveUp("not-known")
          : work.end({ kind: "conversation", effect: shown })
      }
      const { end } = word
      const row = (async (): Promise<DurableEffect | StopEnd> => {
        const ended = end && (await runtime.carriedEnd(identity, end, checked, work.signal))
        if (ended === "withdrawn") return "not-run"
        if (ended === "let go") return "not-known"
        return await runtime.row(
          identity,
          () => {
            checked()
            given?.stillTaken()
          },
          work.signal,
          isHeld,
        )
      })()
      let effect: DurableEffect | StopEnd
      try {
        effect = await (given === undefined ? row : Promise.race([row, given.unsaved]))
      } catch (error) {
        row.catch(() => undefined)
        if (!(error instanceof ChangedWordsError)) throw error
        return await refuse(error.message)
      }
      if (typeof effect === "string") return giveUp(effect)
      for (const address of pictures.shown) shownPictures.add(address)
      work.end({ kind: "conversation", effect })
    },
  }
}
