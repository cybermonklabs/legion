import {
  type HandledIdentity,
  heldAs,
  joins,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity"
import { type PlacedWork, place } from "@legion/envoy-client/host/placed"
import type { DurableEffect } from "@legion/envoy-client/host/records"
import {
  type PersonEnd,
  type Placed,
  type SessionMailHarness,
  SkippedChecksCard,
  type TakenBack,
} from "@legion/envoy-client/host/session-mail-host"
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn"
import { CODEX_STOP_NOT_KNOWN, STOP_WITHDREW } from "@legion/pi-shared/stop-told"
import {
  createMailHarness,
  isCommand,
  type MailHarness,
  type MailHarnessHost,
} from "../session-mail-harness"
import { StartupDeferral } from "../startup-deferral"
import { type CodexDelivery, TakenBackError } from "./codex-delivery"

export interface CodexMailParts {
  readonly delivery: Pick<CodexDelivery, "deliver" | "showLine" | "takeBack">
  readonly takeFromQueue: (identity: HandledIdentity, cameLate: () => void) => Promise<boolean>
  readonly mayHaveSeen: (identity: HandledIdentity) => Promise<boolean>
  readonly isLost: (identity: HandledIdentity, signal: AbortSignal) => Promise<boolean>
}

export function codexMailHarness(parts: CodexMailParts): MailHarness {
  return (host) => createCodexMailHarness(host, parts)
}

function createCodexMailHarness(
  host: MailHarnessHost,
  { delivery, isLost, mayHaveSeen, takeFromQueue }: CodexMailParts,
): SessionMailHarness {
  const { runtime } = host
  const waits = new Map<HandledIdentity, AbortController>()

  const takeOut = async (identity: HandledIdentity): Promise<TakenBack> => {
    const cameLate = (): void =>
      waits.get(identity)?.abort(new StartupDeferral("Codex gave this message back late"))
    if (await delivery.takeBack(identity)) return "taken"
    if (await takeFromQueue(identity, cameLate).catch(() => false)) return "taken"
    const row = await runtime.find(identity).catch(() => undefined)
    if (row !== undefined) return "seen"
    await runtime.append([runtime.record("hand-over", { identity })])
    return "not-known"
  }

  const placeItem = <Effect>(
    identity: HandledIdentity,
    run: (work: PlacedWork<Effect>) => Promise<void>,
  ): Placed<Effect> => {
    let word: Promise<TakenBack> | undefined
    return place<Effect>(
      async (work) => {
        const wait = new AbortController()
        waits.set(identity, wait)
        try {
          await run({ ...work, signal: AbortSignal.any([work.signal, wait.signal]) })
        } catch (error) {
          if (error instanceof TakenBackError && (await word) === "taken") return
          throw error
        } finally {
          waits.delete(identity)
          wait.abort()
        }
      },
      () => {
        word = takeOut(identity)
        return word
      },
    )
  }

  const show = (
    identity: HandledIdentity,
    text: () => Promise<string>,
    give: (content: string, signal: AbortSignal) => Promise<void>,
  ): Placed<DurableEffect> =>
    placeItem<DurableEffect>(identity, async (work) => {
      const content = await runtime.card(identity, await text())
      if (work.isTaken()) return
      const handed = give(content, work.signal)
      work.hand()
      await handed
      runtime.rowsChanged()
      work.end(await runtime.row(identity, () => work.signal.throwIfAborted(), work.signal))
    })

  const endWaitOfLost = (later: HandledIdentity): void => {
    for (const [earlier, wait] of waits) {
      if (joins(earlier, later)) continue
      if (!repeats(heldAs(earlier, STILL_HELD), later, runtime.now())) continue
      void isLost(earlier, wait.signal).then(
        (lost) => {
          if (lost) wait.abort(new StartupDeferral("Codex no longer has this message"))
        },
        () => undefined,
      )
    }
  }

  return createMailHarness(host, {
    stopWords: { "not-run": STOP_WITHDREW, "not-known": CODEX_STOP_NOT_KNOWN },
    card({ identity, rendered }, text) {
      const { delivery: target, envelope, payloadShownAsText } = rendered
      const eventId = envelope?.event_id
      const messageId =
        isTargetedPost(target) && payloadShownAsText === undefined ? target.id : undefined
      return show(identity, text, (content) =>
        delivery.deliver(
          {
            content,
            cardIdentity: identity,
            ...(eventId === undefined ? {} : { eventId }),
            ...(messageId === undefined ? {} : { cardDispatchMessageId: messageId }),
          },
          undefined,
          undefined,
          rendered.pullRequestCardAtHandoff,
        ),
      )
    },
    line: (identity, text, message) =>
      show(identity, text, async (content, signal) => {
        const handoff = message?.rendered.pullRequestCardAtHandoff
        const prepared = handoff === undefined ? content : handoff(content)
        const shown = prepared instanceof Promise ? await prepared : prepared
        signal.throwIfAborted()
        if (shown === undefined) throw new SkippedChecksCard()
        return delivery.showLine({ content: shown, cardIdentity: identity, status: true })
      }),
    carryOut(message, begin) {
      const run = async (work: PlacedWork<PersonEnd>): Promise<void> => {
        const turns = host.turns()
        if (turns?.carryOut === undefined) throw new Error("this session takes no messages yet")
        await turns.carryOut(message, begin, work)
      }
      const isAnswered = message.delivery.mode === "btw" || isCommand(message.delivery.body)
      return isAnswered ? place(run, async () => "seen") : placeItem(message.identity, run)
    },
    async mayHaveSeen(identity) {
      endWaitOfLost(identity)
      return await mayHaveSeen(identity)
    },
  })
}
