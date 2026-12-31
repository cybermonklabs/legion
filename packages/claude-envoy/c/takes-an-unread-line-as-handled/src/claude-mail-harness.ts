import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
} from "@legion/envoy-client/delivery"
import { envoyNoticeText } from "@legion/envoy-client/delivery-ledger"
import type { DispatchClient, DispatchClientOptions } from "@legion/envoy-client/dispatch-http"
import { dispatchAnswer } from "@legion/envoy-client/host/dispatch-answer"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { DurableEffect } from "@legion/envoy-client/host/records"
import type {
  HostMessage,
  PersonEnd,
  Placed,
  SessionMailHarness,
  TakenBack,
} from "@legion/envoy-client/host/session-mail-host"
import type { UserTurnRefusal } from "@legion/pi-shared/accept-user-turn"
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn"
import {
  acceptUnlessStopped,
  CLAUDE_STOP_NOT_KNOWN,
  readAttempt,
  type ShownAttempt,
  STOP_WITHDREW,
  StopUnreadError,
  stopOutcome,
} from "@legion/pi-shared/stop-told"
import { type ClaudeRecordRuntime, markableCard } from "./claude-record-delivery"
import type { ChannelNotifier } from "./envoy-channel-server"
import type { ModSession } from "./mod-session"
import { type PlacedWork, place } from "./placed"
import { mayHoldTaken, openTake } from "./taken-lines"
import type { UserTurnRouter } from "./user-turn-router"

export interface ClaudeMailHarnessHost {
  readonly runtime: ClaudeRecordRuntime
  readonly notifier: Pick<ChannelNotifier, "card" | "notification">
  readonly turns: () => Pick<UserTurnRouter, "carryOut"> | undefined
  readonly mod: Pick<ModSession, "showLine" | "takeBack">
  readonly stopEnds: () => Promise<readonly string[] | undefined> | undefined
  readonly reply: (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    recipient: string,
    client?: DispatchClientOptions,
  ) => Promise<void>
  readonly dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>
  readonly listed: (rendered: RenderInboundResult, identity: HandledIdentity) => void
  readonly warn: (refusal: UserTurnRefusal) => void
}

type Shown =
  | Awaited<ReturnType<ChannelNotifier["notification"]>>
  | Awaited<ReturnType<ModSession["showLine"]>>
  | undefined

interface Given {
  readonly identity: HandledIdentity
  readonly eventId?: string | undefined
  readonly messageId?: string | undefined
  readonly isTurn?: boolean
  text: string
}

const isCommand = (text: string): boolean => text.startsWith("/")

function endOf(shown: Shown) {
  if (typeof shown !== "object") return undefined
  if ("outcome" in shown) {
    throw new Error(`the session gave this message back: ${shown.reason}`)
  }
  if ("settlement" in shown) return shown.settlement
  return "end" in shown ? shown.end : undefined
}

export function createClaudeMailHarness(host: ClaudeMailHarnessHost): SessionMailHarness {
  const { dispatch, mod, notifier, runtime } = host
  const { sessionId } = runtime.binding

  const takeOut = async (given: Given, forStop: boolean): Promise<TakenBack> => {
    const { eventId, identity, isTurn, messageId, text } = given
    if (forStop && messageId !== undefined) {
      const named = await host.stopEnds()
      if (named === undefined) return "seen"
      if (named.includes(messageId)) return "taken"
    }
    const end = await mod.takeBack({ eventId, messageId, text }).catch(() => "not-known" as const)
    if (end === "withdrawn") return "taken"
    if (!forStop) return end
    if (isTurn === true) {
      if (end === "not-known" && !runtime.wasCarried(identity)) return end
      const row = await runtime.find(identity).catch(() => undefined)
      return row === undefined ? "not-known" : "seen"
    }
    return end === "seen" && !runtime.wasCarried(identity) ? "not-known" : end
  }

  const writeLine = async (
    work: PlacedWork<DurableEffect>,
    identity: HandledIdentity,
    write: () => Promise<Shown>,
  ): Promise<DurableEffect | undefined> => {
    const check = (): void => work.signal.throwIfAborted()
    const isHeld = await runtime.isHeld(identity)
    if (work.isTaken()) return undefined
    work.hand()
    if (!isHeld) {
      const end = endOf(await write())
      if (end === undefined) runtime.carried(identity)
      else {
        const word = await runtime.carriedEnd(identity, end, check, work.signal)
        if (word === "withdrawn") return undefined
        if (word === "let go") throw new Error("Claude Code let this message go")
      }
    }
    return await runtime.row(identity, check, work.signal, isHeld)
  }

  const line = (
    given: Given,
    prepare: () => Promise<string>,
    write: (text: string) => Promise<Shown>,
  ): Placed<DurableEffect> =>
    place<DurableEffect>(
      async (work) => {
        given.text = await runtime.card(given.identity, await prepare())
        const effect = await writeLine(work, given.identity, () => write(given.text))
        if (effect !== undefined) work.end(effect)
      },
      (forStop) => takeOut(given, forStop),
    )
  const quietLine = (identity: HandledIdentity, prepare: () => Promise<string>) =>
    line({ identity, text: "" }, prepare, (text) => mod.showLine(text))

  const cardText = async ({ lines, rendered, subject }: HostMessage): Promise<string> => {
    const { envelope } = rendered
    const whole =
      envelope === undefined
        ? rendered
        : await renderWithWholeBody(rendered, sessionId, dispatch, (body) =>
            renderInbound(JSON.stringify(envelope), sessionId, subject, body, {
              namesRoleProject: true,
            }),
          )
    return [markableCard(whole.content), ...lines].join("\n")
  }

  const card = (message: HostMessage): Placed<DurableEffect> => {
    const { identity, rendered } = message
    const { delivery, envelope, payloadShownAsText } = rendered
    const eventId = envelope?.event_id
    const messageId =
      isTargetedPost(delivery) && payloadShownAsText === undefined ? delivery.id : undefined
    return line(
      { identity, eventId, messageId, text: "" },
      () => cardText(message),
      (content) => {
        const notification = {
          content,
          identity,
          ...(eventId === undefined ? {} : { eventId }),
          ...(messageId === undefined ? {} : { messageId, dispatchMessageId: messageId }),
        }
        return notifier.card === undefined
          ? notifier.notification(notification)
          : notifier.card(notification)
      },
    )
  }

  const listed = (
    { identity, rendered }: Pick<HostMessage, "identity" | "rendered">,
    placed: Placed<DurableEffect | PersonEnd>,
  ): void => {
    placed.effect.then(
      ({ kind }) => {
        if (kind === "conversation") host.listed(rendered, identity)
      },
      () => undefined,
    )
  }

  const attemptShown = async (
    post: Parameters<typeof readAttempt>[2],
  ): Promise<ShownAttempt | undefined> => {
    try {
      return await readAttempt(dispatch, sessionId, post)
    } catch (error) {
      if (error instanceof StopUnreadError && error.refused) return undefined
      throw error
    }
  }

  return {
    show(message) {
      const placed = message.startsTurn
        ? card(message)
        : quietLine(message.identity, () => cardText(message))
      listed(message, placed)
      return placed
    },
    note: ({ identity, text }) =>
      quietLine(identity, async () => `${envoyNoticeText({ notice: "Envoy" })}\n${text}`),
    isCommand,
    stopWords: { "not-run": STOP_WITHDREW, "not-known": CLAUDE_STOP_NOT_KNOWN },
    async accept(delivery, signal, rendered) {
      const answer = await acceptUnlessStopped({
        actorId: sessionId,
        checkRecipient: () => signal.throwIfAborted(),
        dispatch,
        frame: undefined,
        handle: async () => undefined,
        handled: () => false,
        stoppedAt: () => undefined,
        rendered: { ...rendered, delivery },
        warn: host.warn,
      })
      if (answer === undefined) return { kind: "card" }
      if ("stopped" in answer) return { kind: "ended", outcome: answer.stopped }
      const { turn } = answer
      return {
        kind: "taken",
        delivery: { ...answer.delivery, body: turn.body, mode: turn.mode },
      }
    },
    carryOut(message, begin) {
      const { delivery, identity, rendered } = message
      const given: Given = {
        identity,
        eventId: rendered.envelope?.event_id ?? delivery.id,
        messageId: delivery.id,
        isTurn: true,
        text: delivery.body,
      }
      const placed = place<PersonEnd>(
        async (work) => {
          const turns = host.turns()
          if (turns?.carryOut === undefined) {
            throw new Error("this session has no link to Claude Code")
          }
          await turns.carryOut(message, begin, work)
        },
        delivery.mode === "btw" || isCommand(delivery.body)
          ? async () => "seen"
          : (forStop) => takeOut(given, forStop),
      )
      listed(message, placed)
      return placed
    },
    async findAnswer(delivery) {
      const shown = await attemptShown(delivery)
      if (shown === undefined) return undefined
      const stopped = stopOutcome(shown, sessionId, delivery)
      if (stopped !== undefined) return stopped
      if (shown.delivery.reply_id == null) return undefined
      return {
        kind: "answered-command",
        shown: false,
        answer: dispatchAnswer(sessionId, delivery, runtime.now()),
      }
    },
    post: (delivery, result, client) => host.reply(delivery, result, sessionId, client),
    async mayHaveSeen(identity) {
      const take = openTake(await runtime.read(), identity, runtime.now())
      if (take === undefined) return false
      const lines = await runtime.takenLines()
      const { person } = identity
      if (lines === undefined || person === undefined) return true
      const present = (await attemptShown(person))?.body
      return await mayHoldTaken(lines, take, present ?? "", async () => present)
    },
    stillHandling: (identity) => runtime.stillHandling(identity),
    wasRead: async () => true,
  }
}
