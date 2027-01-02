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
} from "@legion/envoy-client/host/session-mail-host"
import { isCommandBody } from "@legion/envoy-client/shell-host"
import type { UserTurnRefusal } from "@legion/pi-shared/accept-user-turn"
import { acceptUnlessStopped, findAnswer } from "@legion/pi-shared/stop-told"
import { type ClaudeRecordRuntime, markableCard } from "./claude-record-delivery"
import type { ChannelNotifier } from "./envoy-channel-server"
import type { UserTurnRouter } from "./user-turn-router"

export interface MailHarnessHost {
  readonly runtime: ClaudeRecordRuntime
  readonly notifier: Pick<ChannelNotifier, "card" | "notification">
  readonly turns: () => Pick<UserTurnRouter, "carryOut"> | undefined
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
  readonly follows: () => readonly string[]
  readonly askedFollows: () => readonly string[]
  readonly followedAfter?: SessionMailHarness["followedAfter"]
  readonly followAskedAt?: SessionMailHarness["followAskedAt"]
  readonly restoreFollows?: SessionMailHarness["restoreFollows"]
  readonly endFollows: NonNullable<SessionMailHarness["endFollows"]>
}

export type MailHarness = (host: MailHarnessHost) => SessionMailHarness

export interface MailHarnessWays
  extends Pick<
    SessionMailHarness,
    "carryOut" | "isUnread" | "knowsHandOver" | "mayHaveSeen" | "stopWords"
  > {
  readonly card: (
    message: HostMessage,
    text: () => Promise<string>,
    owe?: () => Promise<void>,
  ) => Placed<DurableEffect>
  readonly line: (
    identity: HandledIdentity,
    text: () => Promise<string>,
    message?: HostMessage,
  ) => Placed<DurableEffect>
}

export { isCommandBody as isCommand }

export function createMailHarness(
  host: MailHarnessHost,
  { card, carryOut, isUnread, knowsHandOver, line, mayHaveSeen, stopWords }: MailHarnessWays,
): SessionMailHarness {
  const { dispatch, runtime } = host
  const { sessionId } = runtime.binding

  const cardText = async ({ lines, rendered, subject }: HostMessage): Promise<string> => {
    const { envelope } = rendered
    const whole =
      envelope === undefined
        ? rendered
        : await renderWithWholeBody(rendered, sessionId, dispatch, (body) =>
            renderInbound(JSON.stringify(envelope), sessionId, subject, body, {
              namesRoleProject: true,
              follows: host.follows(),
              askedFollows: host.askedFollows(),
              followedAfter: host.followedAfter,
            }),
          )
    return [markableCard(whole.content), ...lines].join("\n")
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

  return {
    show(message, _begin, owe) {
      const text = () => cardText(message)
      const placed = message.startsTurn
        ? card(message, text, owe)
        : line(message.identity, text, message)
      listed(message, placed)
      return placed
    },
    note: ({ identity, text }) =>
      line(identity, async () => `${envoyNoticeText({ notice: "Envoy" })}\n${text}`),
    isCommand: isCommandBody,
    stopWords,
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
      const placed = carryOut(message, begin)
      listed(message, placed)
      return placed
    },
    findAnswer: (delivery) =>
      findAnswer(dispatch, sessionId, delivery, () =>
        dispatchAnswer(sessionId, delivery, runtime.now()),
      ),
    post: (delivery, result, client) => host.reply(delivery, result, sessionId, client),
    knowsHandOver,
    ...(isUnread === undefined ? {} : { isUnread }),
    mayHaveSeen,
    stillHandling: (identity) => runtime.stillHandling(identity),
    follows: host.follows,
    askedFollows: host.askedFollows,
    ...(host.followedAfter === undefined ? {} : { followedAfter: host.followedAfter }),
    ...(host.followAskedAt === undefined ? {} : { followAskedAt: host.followAskedAt }),
    ...(host.restoreFollows === undefined ? {} : { restoreFollows: host.restoreFollows }),
    endFollows: host.endFollows,
  }
}
