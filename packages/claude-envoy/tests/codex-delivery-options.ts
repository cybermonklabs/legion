import {
  type CodexDelivery,
  type CodexDeliveryOptions,
  createCodexDelivery,
  type ManagedHandoffs,
  type SettleHelp,
} from "../src/codex/codex-delivery"
import type { CodexHostRecords } from "../src/codex/codex-host-records"
import { retryHookTake, takenBy } from "../src/codex/codex-inbox"
import { codexSessionsBefore } from "../src/codex/codex-sessions-before"
import { decideEntry, type SessionStanding } from "../src/codex/codex-take-rule"
import {
  type CodexTakeOptions,
  type CodexTakes,
  codexAdds,
  codexTakes,
} from "../src/codex/codex-takes"

export const takenIsShownIn =
  (standing: () => SessionStanding): CodexDeliveryOptions["entry"] =>
  async (held, current) =>
    (await takenBy(held.inbox, held.entry)) === "hook"
      ? "shown"
      : decideEntry(
          { kind: "in our inbox", lane: "waiting", isSame: true, held },
          { thread: held.thread === current ? "current" : "older", ...standing() },
        )

type Needed = "sessionId" | "inboxDirectory" | "queue"

export function codexDelivery(
  given: Pick<CodexDeliveryOptions, Needed> & Partial<CodexDeliveryOptions>,
): CodexDelivery {
  return createCodexDelivery({
    managed: undefined,
    synchronize: async () => () => true,
    passOn: () => undefined,
    settle: async () => ({ kind: "give", wasGiven: false }),
    entry: takenIsShownIn(() => ({ isPod: true, role: "none" })),
    move: () => "next",
    warn: () => undefined,
    ...given,
  })
}

export function managedHandoffs(given: Partial<ManagedHandoffs>): ManagedHandoffs {
  return {
    prepare: async () => undefined,
    resume: async () => undefined,
    giveAgain: async () => undefined,
    isPending: async () => false,
    isTaken: async () => false,
    confirm: async () => undefined,
    putBack: async ({ inbox, entry }) => retryHookTake(inbox, entry),
    recover: async () => [],
    ...given,
  }
}

export const settleAlone: SettleHelp = {
  waits: () => undefined,
  isOwned: async () => false,
  endOf: () => undefined,
  inTurn: (work) => work(),
}

type NeededByTakes = "stateDirectory" | "command" | "of"

export function takesOf(
  given: Pick<CodexTakeOptions, NeededByTakes> & Partial<CodexTakeOptions>,
): CodexTakes {
  return codexTakes({
    adds: codexAdds(),
    warn: () => undefined,
    sessionOf: (thread) => thread,
    before: codexSessionsBefore(given.stateDirectory),
    handoffs: async () => [],
    hold: () => undefined,
    process: () => ({ pid: process.pid }),
    standing: () => ({ isPod: false, role: "none" }),
    outageOf: () => ({
      waits: () => undefined,
      refused: () => undefined,
      answered: () => undefined,
    }),
    signal: new AbortController().signal,
    ...given,
  })
}

export function takesWithoutRows(stateDirectory: string, signal: AbortSignal): CodexTakes {
  const recordsOf = (sessionId: string): CodexHostRecords => {
    const known: Partial<CodexHostRecords> = {
      nameThread: async () => ({ kind: "found", value: [sessionId] }),
      openInputs: async () => ({ kind: "absent" }),
      whereShown: async () => ({ kind: "found", value: { turn: undefined, isShown: false } }),
    }
    return known as CodexHostRecords
  }
  return takesOf({
    stateDirectory,
    command: () => {
      throw new Error("nothing asks Codex's queue")
    },
    warn: (text) => {
      throw new Error(text)
    },
    of: recordsOf,
    signal,
  })
}
