import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type HandledIdentity,
  heldAs,
  isSameMessage,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity"
import type { Unavailable } from "@legion/envoy-client/host/records"
import { processExists } from "../session-identity"
import type { CodexQueueReader, QueuedInput } from "./codex-cli"
import type { CodexHeldInput, CodexHostRecords } from "./codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  type HookTake,
  hookFinishedAt,
  hookTakeState,
  hookTakes,
  inboxItemTime,
  inputDigest,
  itemIdentity,
  itemsWithHooks,
  waitingItems,
} from "./codex-inbox"
import { olderIdentity } from "./codex-older-item"
import { hasProcessEnded, processStartTime } from "./codex-process-reads"
import type { CodexTurn } from "./codex-record-rows"
import { claimRuns, RUN_ID_MAX_MS, uuidV7Time } from "./codex-run-claims"
import { codexThreadGone } from "./codex-session-record"
import { type HookFact, isWithHook } from "./codex-take-rule"

const SPOTS = ["record", "handoff", "inbox", "hook", "queue", "row"] as const
type Spot = (typeof SPOTS)[number]

export interface InboxEntry {
  readonly inbox: string
  readonly entry: string
  readonly thread: string
  readonly item: CodexInboxItem
}

export interface QueuedCopy {
  readonly kind: "with codex"
  readonly spot: "queue"
  readonly isSame: boolean
  readonly isUnserved: boolean
  readonly thread: string
  readonly input: QueuedInput
  readonly held: CodexHeldInput | undefined
}

export type Whereabouts =
  | {
      readonly kind: "shown"
      readonly isSame: boolean
      readonly held?: InboxEntry | undefined
    }
  | QueuedCopy
  | {
      readonly kind: "with codex"
      readonly spot: "running add" | "open turn"
      readonly isSame: boolean
      readonly held?: CodexHeldInput | undefined
    }
  | {
      readonly kind: "with codex"
      readonly spot: "hook"
      readonly isSame: boolean
      readonly held: InboxEntry
    }
  | {
      readonly kind: "in our inbox"
      readonly lane: "waiting" | "taken"
      readonly isSame: boolean
      readonly held: InboxEntry
    }
  | { readonly kind: "nowhere"; readonly wasGiven: boolean }
  | { readonly kind: "not known"; readonly reason: string }

export interface CodexHandoffSpot {
  readonly clientId: string
  readonly thread: string
  readonly admission: "prepared" | "attempted" | "accepted"
}

export interface CodexPlaces {
  readonly stateDirectory: string
  readonly records: (sessionId: string) => CodexHostRecords
  readonly ask: <Answer extends { readonly kind: string }>(
    sessionId: string,
    question: () => Promise<Answer | Unavailable>,
  ) => Promise<Answer>
  readonly queue: Pick<CodexQueueReader, "list">
  readonly handoffs: (identity: HandledIdentity) => Promise<readonly CodexHandoffSpot[]>
  readonly process: () => CodexHeldInput["process"]
  readonly adds: {
    readonly isRunning: (heldId: string) => boolean
    readonly isOver: (heldId: string) => boolean
    readonly refused: ReadonlySet<string>
  }
  readonly signal: AbortSignal
  readonly lookAgainMs: number
}

export interface CodexWhereabouts {
  whereIs(identity: HandledIdentity, thread: string): Promise<Whereabouts>
  whereWas(identity: HandledIdentity, thread: string, before: number): Promise<Whereabouts>
  whereIsEntry(entry: InboxEntry): Promise<Whereabouts>
  entriesWithHooks(sessionId: string): Promise<readonly InboxEntry[]>
}

interface Trace {
  readonly identity: HandledIdentity
  readonly thread: string
  turn?: CodexTurn | undefined
  isShown?: boolean
}

interface GivenTrace extends Trace {
  readonly held: CodexHeldInput | undefined
  readonly clientId: string | undefined
  queued?: QueuedInput
}

interface KeptTrace extends Trace {
  readonly entry: InboxEntry
}

interface TakenTrace extends KeptTrace {
  readonly hooks: readonly HookFact[]
}

interface Look {
  readonly identity: HandledIdentity
  readonly thread: string
  readonly before: number
  given: GivenTrace[]
  waiting: KeptTrace[]
  taken: TakenTrace[]
}

export function codexWhereabouts(places: CodexPlaces): CodexWhereabouts {
  const { ask, adds, signal, stateDirectory, lookAgainMs } = places

  const hookFact = async (
    { inbox, thread }: InboxEntry,
    sessionId: string | undefined,
    { id, hook, codex, turnId, toolUseId }: HookTake,
  ): Promise<HookFact> => {
    if (!(await hasProcessEnded(hook))) return { state: "runs" }
    const finishedAt = await hookFinishedAt(inbox, id)
    if (finishedAt === undefined) return { state: "ended without its note" }
    const isCodexOver =
      (await hasProcessEnded(codex)) || (await codexThreadGone(stateDirectory, thread, codex))
    const canAsk = !isCodexOver && turnId !== null && sessionId !== undefined
    const calls = canAsk
      ? (await ask(sessionId, () => places.records(sessionId).endedTurnCalls(thread, turnId))).value
      : undefined
    const turn = calls === undefined ? "open" : "over"
    return {
      state: "finished",
      isCodexOver,
      turn: canAsk ? turn : "not known",
      isCallInRollout: toolUseId !== null && calls?.has(toolUseId) === true,
      sinceNoteMs: Date.now() - finishedAt,
    }
  }

  const hookFacts = async (
    entry: InboxEntry,
    sessionId: string | undefined,
    takes: readonly HookTake[],
  ): Promise<readonly HookFact[]> =>
    await Promise.all(takes.map((take) => hookFact(entry, sessionId, take)))

  const entriesOf = async (
    sessionId: string,
    itemsOf: typeof waitingItems,
  ): Promise<readonly InboxEntry[]> => {
    const named = await ask(sessionId, () => places.records(sessionId).nameThread())
    const entries: InboxEntry[] = []
    for (const thread of named.kind === "found" ? named.value : []) {
      const inbox = codexInboxDirectory(stateDirectory, thread)
      for (const { name, item } of await itemsOf(inbox)) {
        entries.push({ inbox, entry: name, thread, item })
      }
    }
    return entries
  }

  const kept = async (
    { identity, before }: Look,
    itemsOf: typeof waitingItems,
  ): Promise<readonly KeptTrace[]> =>
    (await entriesOf(identity.sessionId, itemsOf)).flatMap((entry) => {
      if (inboxItemTime(entry.entry) > before) return []
      const own = itemIdentity(entry.item)
      const names = own ?? olderIdentity(entry.item, identity.sessionId)
      return names !== undefined && repeats(heldAs(names, STILL_HELD), identity, Date.now())
        ? [{ identity: own ?? identity, thread: entry.thread, entry }]
        : []
    })

  const isRunningAdd = ({ held }: GivenTrace): boolean => {
    if (held === undefined) return false
    if (adds.isRunning(held.id)) return true
    const mayOutliveUs = held.clientId === undefined && !adds.isOver(held.id)
    return mayOutliveUs && Date.now() - held.at < RUN_ID_MAX_MS
  }

  const isTurnOpen = async (look: Look, { thread, turn, held }: GivenTrace): Promise<boolean> => {
    if (turn?.state !== "running") return false
    const isCurrent = thread === look.thread && look.before === Infinity
    const by = isCurrent ? undefined : held?.process
    if (by !== undefined && (await codexThreadGone(stateDirectory, thread, by))) return false
    const { pid } = by ?? places.process()
    const started = await processStartTime(pid)
    return started === undefined ? processExists(pid) : turn.at >= started
  }

  const isUnserved = async (look: Look, { thread, turn, held }: GivenTrace): Promise<boolean> => {
    if (thread === look.thread) return false
    if (turn?.state === "interrupted") return true
    return held !== undefined && (await codexThreadGone(stateDirectory, thread, held.process))
  }

  const readers: Record<Spot, (look: Look) => Promise<void>> = {
    async record(look) {
      const { identity, before } = look
      const { sessionId } = identity
      const open = await ask(sessionId, () =>
        places.records(sessionId).openInputs(identity, adds.refused),
      )
      for (const held of open.kind === "found" ? open.value : []) {
        const { identity: named, thread, clientId, at } = held
        if (at <= before) look.given.push({ identity: named, thread, clientId, held })
      }
    },
    async handoff(look) {
      for (const { clientId, thread, admission } of await places.handoffs(look.identity)) {
        const isKnown = look.given.some((trace) => trace.clientId === clientId)
        if (admission === "prepared") {
          look.given = look.given.filter((trace) => trace.clientId !== clientId)
        } else if (!isKnown) {
          look.given.push({ identity: look.identity, thread, clientId, held: undefined })
        }
      }
    },
    async inbox(look) {
      look.waiting.push(...(await kept(look, waitingItems)))
    },
    async hook(look) {
      const { sessionId } = look.identity
      for (const trace of await kept(look, itemsWithHooks)) {
        const { inbox, entry } = trace.entry
        const takes = await hookTakes(inbox, entry)
        const hooks = await hookFacts(trace.entry, sessionId, takes)
        look.taken.push({ ...trace, hooks })
      }
      if (look.taken.length > 0) return
      const again = await kept(look, waitingItems)
      if (again.length > 0) look.waiting = [...again]
    },
    async queue({ identity: { sessionId }, given }) {
      for (const trace of given) {
        const { thread, clientId, held } = trace
        const inputs = await places.queue.list(thread)
        const known = inputs.find((input) => input.clientId === clientId)
        if (clientId !== undefined && known !== undefined) trace.queued = known
        if (clientId !== undefined || held === undefined) continue
        const saved = await ask(sessionId, () => places.records(sessionId).heldInputs(thread))
        const runs = saved.kind === "found" ? saved.value : []
        const claims = claimRuns(
          runs.filter(({ id }) => !adds.refused.has(id)),
          inputs,
          (input) => ({ digest: inputDigest(input.text), clientId: input.clientId }),
        )
        const isUndatedCard = ({ clientId: id, text }: QueuedInput): boolean =>
          (process.env["LEGION_CONTROL"] === "a7" || trace.identity.person === undefined) &&
          (id === undefined || uuidV7Time(id) === undefined) &&
          inputDigest(text) === held.digest
        const own =
          inputs.find((input) => claims.get(input)?.id === held.id) ??
          inputs.find((input) => !claims.has(input) && isUndatedCard(input))
        if (own !== undefined) trace.queued = own
      }
    },
    async row(look) {
      const { identity } = look
      const { sessionId } = identity
      const records = places.records(sessionId)
      const isCurrent = async (trace: Trace): Promise<boolean> => {
        const read = await ask(sessionId, () => records.whereShown(trace.identity, trace.thread))
        trace.turn = read.value.turn
        trace.isShown = read.value.isShown
        if (!trace.isShown || isSameMessage(trace.identity, identity)) return true
        return (await ask(sessionId, () => records.repeatedRow(identity))).kind === "found"
      }
      const current = async <Each extends Trace>(traces: readonly Each[]): Promise<Each[]> => {
        const left: Each[] = []
        for (const trace of traces) if (await isCurrent(trace)) left.push(trace)
        return left
      }
      look.given = await current(look.given)
      look.waiting = await current(look.waiting)
      look.taken = await current(look.taken)
    },
  }

  const answerOf = async (look: Look, unread: readonly string[]): Promise<Whereabouts> => {
    const { given, waiting, taken } = look
    const isSame = (trace: Trace): boolean => isSameMessage(trace.identity, look.identity)
    const isShown = (trace: Trace): boolean => trace.isShown === true
    const withFile = [...taken, ...waiting].find(isShown)
    const shown = withFile ?? given.find(isShown)
    if (shown !== undefined) {
      return { kind: "shown", isSame: isSame(shown), held: withFile?.entry }
    }
    for (const trace of given) {
      const { queued: input, thread, held } = trace
      const known = { kind: "with codex", isSame: isSame(trace) } as const
      if (input !== undefined) {
        const left = await isUnserved(look, trace)
        return { ...known, spot: "queue", isUnserved: left, thread, input, held }
      }
      if (isRunningAdd(trace)) return { ...known, spot: "running add", held }
      if (await isTurnOpen(look, trace)) return { ...known, spot: "open turn" }
    }
    const withHook = taken.find(({ hooks, turn }) => isWithHook(hooks, turn?.state))
    if (withHook !== undefined) {
      const held = withHook.entry
      return { kind: "with codex", spot: "hook", isSame: isSame(withHook), held }
    }
    const [reason] = unread
    if (reason !== undefined) return { kind: "not known", reason }
    const [left] = taken
    if (left !== undefined) {
      return { kind: "in our inbox", lane: "taken", isSame: isSame(left), held: left.entry }
    }
    const [first] = waiting
    return first === undefined
      ? { kind: "nowhere", wasGiven: given.length > 0 }
      : { kind: "in our inbox", lane: "waiting", isSame: isSame(first), held: first.entry }
  }

  const lookOnce = async (
    identity: HandledIdentity,
    thread: string,
    before: number,
  ): Promise<Whereabouts> => {
    const look: Look = { identity, thread, before, given: [], waiting: [], taken: [] }
    const unread: string[] = []
    for (const spot of SPOTS) {
      try {
        await readers[spot](look)
      } catch (error) {
        signal.throwIfAborted()
        unread.push(messageFor(error))
      }
    }
    return await answerOf(look, unread)
  }

  const isShownWithoutIdentity = (
    { dispatchMessageId }: CodexInboxItem,
    hooks: readonly HookFact[],
  ): boolean | undefined => {
    if (dispatchMessageId !== undefined) return undefined
    return hooks.length === 0 || hooks.some(({ state }) => state === "finished")
  }

  const takesOf = async ({ inbox, entry }: InboxEntry): Promise<readonly HookTake[] | undefined> =>
    (await hookTakeState(inbox, entry)) === "hook" ? await hookTakes(inbox, entry) : undefined

  const isTakenAs = (then: readonly HookTake[], now: readonly HookTake[] | undefined): boolean =>
    then.length === now?.length && then.every(({ id }) => now.some((take) => take.id === id))

  const whereIsTaken = async (held: InboxEntry): Promise<Whereabouts> => {
    const moved = { kind: "not known", reason: "the message was moved in the inbox" } as const
    const takes = await takesOf(held)
    if (takes === undefined) return moved
    const identity = itemIdentity(held.item)
    const hooks = await hookFacts(held, identity?.sessionId, takes)
    const read =
      identity === undefined
        ? { turn: undefined, isShown: isShownWithoutIdentity(held.item, hooks) }
        : (
            await ask(identity.sessionId, () =>
              places.records(identity.sessionId).whereShown(identity, held.thread),
            )
          ).value
    if (!isTakenAs(takes, await takesOf(held))) return moved
    if (read.isShown === undefined) {
      return { kind: "not known", reason: "the older message names no session" }
    }
    if (read.isShown) return { kind: "shown", isSame: true }
    return isWithHook(hooks, read.turn?.state)
      ? { kind: "with codex", spot: "hook", isSame: true, held }
      : { kind: "in our inbox", lane: "taken", isSame: true, held }
  }

  const lookTwice = async (
    identity: HandledIdentity,
    thread: string,
    before = Infinity,
  ): Promise<Whereabouts> => {
    const first = await lookOnce(identity, thread, before)
    if (first.kind !== "nowhere" || !first.wasGiven) return first
    await delay(lookAgainMs, undefined, { signal })
    const second = await lookOnce(identity, thread, before)
    const isAnswered = second.kind === "nowhere" && !second.wasGiven
    return isAnswered ? { kind: "shown", isSame: false } : second
  }

  return {
    whereIs: (identity, thread) => lookTwice(identity, thread),
    async whereWas(identity, thread, before) {
      const where = await lookTwice(identity, thread, before)
      if (where.kind !== "nowhere") return where
      const { sessionId } = identity
      const had = await ask(sessionId, () => places.records(sessionId).hadHandled(identity, before))
      return had.value ? { kind: "shown", isSame: true } : where
    },
    async whereIsEntry(held) {
      switch (await hookTakeState(held.inbox, held.entry)) {
        case undefined:
          return { kind: "nowhere", wasGiven: false }
        case "server":
          return { kind: "with codex", spot: "running add", isSame: true }
        case "waiting":
          return { kind: "in our inbox", lane: "waiting", isSame: true, held }
        case "hook":
          return await whereIsTaken(held)
      }
    },
    entriesWithHooks: (sessionId) => entriesOf(sessionId, itemsWithHooks),
  }
}
