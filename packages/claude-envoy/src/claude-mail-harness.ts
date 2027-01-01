import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { DurableEffect } from "@legion/envoy-client/host/records"
import type {
  PersonEnd,
  Placed,
  SessionMailHarness,
  TakenBack,
} from "@legion/envoy-client/host/session-mail-host"
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn"
import { CLAUDE_STOP_NOT_KNOWN, STOP_WITHDREW } from "@legion/pi-shared/stop-told"
import type { ChannelNotifier } from "./envoy-channel-server"
import type { ModSession } from "./mod-session"
import { type PlacedWork, place } from "./placed"
import {
  attemptShown,
  createMailHarness,
  isCommand,
  type MailHarness,
  type MailHarnessHost,
  type MailHarnessWays,
} from "./session-mail-harness"
import { mayHoldTaken, openTake } from "./taken-lines"

type ClaudeMod = Pick<ModSession, "showLine" | "takeBack">
type MayWrite = (() => Promise<void>) | undefined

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

function endOf(shown: Shown) {
  if (typeof shown !== "object") return undefined
  if ("outcome" in shown) {
    throw new Error(`the session gave this message back: ${shown.reason}`)
  }
  if ("settlement" in shown) return shown.settlement
  return "end" in shown ? shown.end : undefined
}

export function claudeMailHarness(mod: ClaudeMod): MailHarness {
  return (host) => createClaudeMailHarness(host, mod)
}

function createClaudeMailHarness(host: MailHarnessHost, mod: ClaudeMod): SessionMailHarness {
  const { notifier, runtime } = host

  const takeOut = async (given: Given, forStop: boolean): Promise<TakenBack> => {
    const { eventId, identity, isTurn, messageId, text } = given
    if (forStop && messageId !== undefined) {
      const named = await host.stopEnds()
      if (named === undefined) return "seen"
      if (named.includes(messageId)) return "taken"
    }
    const { sessionId } = identity
    const end = await mod
      .takeBack({ eventId, messageId, sessionId, text })
      .catch(() => "not-known" as const)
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
    write: (text: string, mayWrite: MayWrite) => Promise<Shown>,
  ): Placed<DurableEffect> =>
    place<DurableEffect>(
      async (work) => {
        given.text = await runtime.card(given.identity, await prepare())
        const mayWrite =
          given.identity.person === undefined
            ? undefined
            : async (): Promise<void> => work.signal.throwIfAborted()
        const effect = await writeLine(work, given.identity, () => write(given.text, mayWrite))
        if (effect !== undefined) work.end(effect)
      },
      (forStop) => takeOut(given, forStop),
    )

  const card: MailHarnessWays["card"] = ({ identity, rendered }, text) => {
    const { delivery, envelope, payloadShownAsText } = rendered
    const eventId = envelope?.event_id
    const messageId =
      isTargetedPost(delivery) && payloadShownAsText === undefined ? delivery.id : undefined
    return line({ identity, eventId, messageId, text: "" }, text, (content, mayWrite) => {
      const notification = {
        content,
        identity,
        cameFor: identity.sessionId,
        ...(eventId === undefined ? {} : { eventId }),
        ...(messageId === undefined ? {} : { messageId, dispatchMessageId: messageId }),
        ...(mayWrite === undefined ? {} : { mayWrite }),
      }
      return notifier.card === undefined
        ? notifier.notification(notification)
        : notifier.card(notification)
    })
  }

  return createMailHarness(host, {
    stopWords: { "not-run": STOP_WITHDREW, "not-known": CLAUDE_STOP_NOT_KNOWN },
    card,
    line: (identity, text) =>
      line({ identity, text: "" }, text, (content, mayWrite) =>
        mod.showLine(content, mayWrite, identity.sessionId),
      ),
    carryOut(message, begin) {
      const { delivery, identity, rendered } = message
      const given: Given = {
        identity,
        eventId: rendered.envelope?.event_id ?? delivery.id,
        messageId: delivery.id,
        isTurn: true,
        text: delivery.body,
      }
      return place<PersonEnd>(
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
    },
    async mayHaveSeen(identity) {
      if (runtime.mayBeRepeat(identity)) return true
      const take = openTake(await runtime.read(), identity, runtime.now())
      if (take === undefined) return false
      const lines = await runtime.takenLines()
      const { person } = identity
      if (lines === undefined || person === undefined) return true
      const present = (await attemptShown(host, person))?.body
      return await mayHoldTaken(lines, take, present ?? "", async () => present)
    },
  })
}
