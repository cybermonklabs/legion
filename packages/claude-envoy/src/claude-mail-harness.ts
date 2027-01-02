import { senderLabel } from "@legion/envoy-client/delivery"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type HandledIdentity,
  isSameMessage,
  MAY_BE_A_REPEAT,
} from "@legion/envoy-client/host/identity"
import { type PlacedWork, place } from "@legion/envoy-client/host/placed"
import { bound } from "@legion/envoy-client/host/record-delivery"
import type { DurableEffect } from "@legion/envoy-client/host/records"
import {
  type HostMessage,
  lineIdentityIn,
  type PersonEnd,
  type Placed,
  type SessionMailHarness,
  type TakenBack,
} from "@legion/envoy-client/host/session-mail-host"
import {
  HANDLED_ELSEWHERE,
  handledElsewhereWords,
} from "@legion/envoy-client/host/session-mail-words"
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn"
import { attemptShown, CLAUDE_STOP_NOT_KNOWN, STOP_WITHDREW } from "@legion/pi-shared/stop-told"
import type { ChannelNotifier } from "./envoy-channel-server"
import { ModRequestUnansweredError } from "./mod-link"
import type { ModSession } from "./mod-session"
import { createOpenCards, type OpenCards, type SaveCard } from "./open-cards"
import {
  createMailHarness,
  isCommand,
  type MailHarness,
  type MailHarnessHost,
  type MailHarnessWays,
  noteText,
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
  isSentTwice?: boolean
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
  const openCards = new Set<HandledIdentity>()
  const unread = createOpenCards((line) => process.stderr.write(line))
  return (host) => createClaudeMailHarness(host, mod, openCards, unread)
}

function createClaudeMailHarness(
  host: MailHarnessHost,
  mod: ClaudeMod,
  openCards: Set<HandledIdentity>,
  unread: OpenCards,
): SessionMailHarness {
  const { notifier, runtime } = host
  const openCard = (identity: HandledIdentity): HandledIdentity | undefined =>
    [...openCards].find((card) => isSameMessage(card, { ...identity, sessionId: card.sessionId }))
  const forgetCard = (identity: HandledIdentity): void => {
    const card = openCard(identity)
    if (card !== undefined) openCards.delete(card)
  }
  const beginCard = async ({ identity, lines }: HostMessage): Promise<void> => {
    if (openCard(identity) === undefined && !lines.includes(MAY_BE_A_REPEAT)) {
      openCards.add(identity)
    }
    await runtime.handOver(identity)
  }

  const open = new Set<Given>()
  const opens = <Effect>(given: Given, placed: Placed<Effect>): Placed<Effect> => {
    const { messageId } = given
    for (const other of open) {
      if (messageId === undefined || other.messageId !== messageId) continue
      other.isSentTwice = true
      given.isSentTwice = true
    }
    open.add(given)
    const ends = (): void => void open.delete(given)
    placed.effect.then(ends, ends)
    return {
      ...placed,
      async takeBack(forStop) {
        const word = await placed.takeBack(forStop)
        if (word === "taken" || (forStop && word !== "seen")) ends()
        return word
      },
    }
  }

  const takeOut = async (given: Given, forStop: boolean): Promise<TakenBack> => {
    const { eventId, identity, isTurn, messageId, text } = given
    if (forStop && messageId !== undefined) {
      const named = await host.stopEnds()
      if (named === undefined) return "seen"
      const isNamed = isTurn === true || given.isSentTwice !== true
      if (isNamed && named.includes(messageId)) return "taken"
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
    message: HostMessage | undefined,
    write: () => Promise<Shown>,
    owe: SaveCard | undefined,
  ): Promise<DurableEffect | undefined> => {
    const check = (): void => work.signal.throwIfAborted()
    const held = await runtime.heldWords(identity)
    const isHeld = held !== undefined
    if (!isHeld && !work.isTaken() && message !== undefined) await beginCard(message)
    if (work.isTaken()) return undefined
    work.hand()
    if (isHeld) {
      if (message !== undefined) await noteHandled(message, held, work.signal)
    } else {
      const end = endOf(await write())
      if (end === undefined) runtime.carried(identity)
      else {
        const word = await unread.whileOpen(owe, () =>
          runtime.carriedEnd(identity, end, check, work.signal),
        )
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
    message?: HostMessage,
    owe?: SaveCard,
  ): Placed<DurableEffect> => {
    const placed = place<DurableEffect>(
      async (work) => {
        given.text = await runtime.card(given.identity, await prepare())
        const mayWrite =
          given.identity.person === undefined
            ? undefined
            : async (): Promise<void> => work.signal.throwIfAborted()
        const effect = await writeLine(
          work,
          given.identity,
          message,
          () => write(given.text, mayWrite),
          owe,
        ).catch((error: unknown) => {
          if (error instanceof ModRequestUnansweredError) {
            runtime.mayHaveShown(given.identity)
            forgetCard(given.identity)
          }
          throw error
        })
        if (effect === undefined) return
        forgetCard(given.identity)
        work.end(effect)
      },
      (forStop) => takeOut(given, forStop),
    )
    return opens(given, placed)
  }

  const showLine = (
    identity: HandledIdentity,
    text: () => Promise<string>,
    message?: HostMessage,
  ) =>
    line(
      { identity, text: "" },
      text,
      (content, mayWrite) => mod.showLine(content, mayWrite, identity.sessionId),
      message,
    )

  const noteHandled = async (
    { lines, rendered: { envelope } }: HostMessage,
    held: string,
    signal: AbortSignal,
  ): Promise<void> => {
    const id = envelope?.event_id
    if (envelope === undefined || id === undefined) return
    if (!lines.includes(HANDLED_ELSEWHERE) || held.includes(HANDLED_ELSEWHERE)) return
    const note = showLine(
      lineIdentityIn(runtime.binding.sessionId)(`handled-elsewhere:${id}`),
      async () => noteText(handledElsewhereWords(id, senderLabel(envelope))),
    )
    await bound(note.effect, signal).catch((error: unknown) => {
      signal.throwIfAborted()
      process.stderr.write(
        `envoy-channel: no line says that another session handled ${id}: ${messageFor(error)}\n`,
      )
    })
  }

  const card: MailHarnessWays["card"] = (message, text, owe) => {
    const { identity, rendered } = message
    const { delivery, payloadShownAsText } = rendered
    const { eventId } = identity
    const messageId =
      isTargetedPost(delivery) && payloadShownAsText === undefined ? delivery.id : undefined
    const write = (content: string, mayWrite: MayWrite): Promise<Shown> => {
      const notification = {
        content,
        identity,
        cameFor: identity.sessionId,
        ...(eventId === undefined ? {} : { eventId }),
        ...(messageId === undefined
          ? {}
          : {
              messageId,
              dispatchMessageId: messageId,
              attribute: (row: string) => runtime.attribute(identity, row),
            }),
        ...(mayWrite === undefined ? {} : { mayWrite }),
      }
      return notifier.card === undefined
        ? notifier.notification(notification)
        : notifier.card(notification)
    }
    return line({ identity, eventId, messageId, text: "" }, text, write, message, owe)
  }

  return createMailHarness(host, {
    stopWords: { "not-run": STOP_WITHDREW, "not-known": CLAUDE_STOP_NOT_KNOWN },
    card,
    line: showLine,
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
      return opens(given, placed)
    },
    knowsHandOver: (identity) => openCard(identity) !== undefined,
    isUnread: (line) => runtime.isUnread(line),
    async mayHaveSeen(identity) {
      if (runtime.mayBeRepeat(identity)) return true
      const take = openTake(await runtime.read(), identity, runtime.now())
      if (take === undefined) return false
      const lines = await runtime.takenLines()
      const { person } = identity
      if (lines === undefined || person === undefined) return true
      const present = (await attemptShown(host.dispatch, runtime.binding.sessionId, person))?.body
      return await mayHoldTaken(lines, take, present ?? "", async () => present)
    },
  })
}
