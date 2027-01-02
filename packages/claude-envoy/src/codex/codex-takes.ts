import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery"
import type { HostRead, Unavailable } from "@legion/envoy-client/host/records"
import type { RecordsOutage } from "@legion/envoy-client/host/records-outage"
import { type CameBy, isMovedFrom } from "../came-by-move"
import { untilAborted } from "../claude-record-delivery"
import { HeldElsewhereError } from "../held-elsewhere"
import { StartupDeferral } from "../startup-deferral"
import {
  type CodexCommand,
  type CodexQueueAdmission,
  type CodexQueueReader,
  CodexQueueRefusedError,
  type CodexRelayBinding,
  codexQueueReader,
  fitArgument,
  queueCodexRelayDelivery,
  queueMessage,
  saysRepeat,
} from "./codex-cli"
import type { HeldEnd, Settled, SettleHelp } from "./codex-delivery"
import type { CodexHeldInput, CodexHostRecords, CodexQueueRun } from "./codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  forgetHookTakes,
  itemIdentity,
  recordQueued,
  shownContent,
  withdrawWaiting,
} from "./codex-inbox"
import { RUN_SAVE_MAX_MS } from "./codex-run-claims"
import type { CodexSessionsBefore, SessionBefore } from "./codex-sessions-before"
import {
  type AskedSession,
  decideCopy,
  decideEntry,
  decideMove,
  type EntryAnswer,
  type SessionStanding,
} from "./codex-take-rule"
import {
  type CodexHandoffSpot,
  type CodexPlaces,
  codexWhereabouts,
  type InboxEntry,
  type QueuedCopy,
  type Whereabouts,
} from "./codex-whereabouts"

export interface CodexTakes {
  queue(
    thread: string,
    item: CodexInboxItem,
    relay?: {
      readonly deliveryKey?: string | undefined
      readonly signal: AbortSignal
      readonly prepared?: CodexRelayBinding | undefined
      readonly admission?: CodexQueueAdmission | undefined
    },
  ): Promise<void>
  settle(thread: string, item: CodexInboxItem, help: SettleHelp): Promise<Settled>
  movedFrom(item: CodexInboxItem, thread: string): HandledIdentity | undefined
  entry(held: InboxEntry, current: string): Promise<EntryAnswer>
  whereIsEntry(held: InboxEntry): Promise<Whereabouts>
  isLost(thread: string, identity: HandledIdentity, signal: AbortSignal): Promise<boolean>
  takeBack(thread: string, identity: HandledIdentity, cameLate: () => void): Promise<boolean>
  mayHaveSeen(thread: string, identity: HandledIdentity): Promise<boolean>
}

export interface CodexAdds {
  readonly running: Map<string, PromiseWithResolvers<HeldEnd>>
  readonly refused: Set<string>
}

export function codexAdds(): CodexAdds {
  return { running: new Map(), refused: new Set() }
}

export interface CodexTakeOptions {
  readonly stateDirectory: string
  readonly adds: CodexAdds
  readonly command: () => CodexCommand
  readonly warn: (text: string) => void
  readonly sessionOf: (thread: string) => string
  readonly of: (sessionId: string) => CodexHostRecords
  readonly before: CodexSessionsBefore
  readonly handoffs: (identity: HandledIdentity) => Promise<readonly CodexHandoffSpot[]>
  readonly hold: (sessionId: string) => StoreHold | undefined
  readonly process: () => CodexHeldInput["process"]
  readonly standing: (left: string) => SessionStanding
  readonly outageOf: (thread: string) => Pick<RecordsOutage, "answered" | "refused" | "waits">
  readonly signal: AbortSignal
  readonly lookAgainMs?: number
  readonly lookAgainMaxMs?: number
  readonly beforeMaxMs?: number
}

const RECORD_RETRY_MS = 250
const LOOK_AGAIN_MS = 1_500
const LOOK_AGAIN_MAX_MS = 10_000
const BEFORE_MAX_MS = 60_000
const TAKE_BACK_MAX_MS = 4_000
const PLACES = "its inbox or Codex's queue"

interface Waits {
  readonly kind: "wait"
  readonly isWithCodex: boolean
  readonly unread?: string | undefined
  readonly end?: Promise<HeldEnd> | undefined
}

type Step = Settled | { readonly kind: "moved"; readonly mayBeRepeat: boolean } | Waits

const isUnavailable = (answer: { readonly kind: string }): answer is Unavailable =>
  answer.kind === "unavailable"

export function codexTakes(options: CodexTakeOptions): CodexTakes {
  const {
    stateDirectory,
    adds: { running, refused },
    warn,
    outageOf,
    signal: ends,
    lookAgainMs = LOOK_AGAIN_MS,
    lookAgainMaxMs = LOOK_AGAIN_MAX_MS,
    beforeMaxMs = BEFORE_MAX_MS,
  } = options
  let told: string | undefined
  const outageWait = async (reason: string): Promise<void> => {
    if (reason !== told) warn(`a Codex queue run waits for its record — ${reason}`)
    told = reason
    await delay(RECORD_RETRY_MS, undefined, { signal: ends })
  }
  const unopened = createStoreHold({ awaitRetry: outageWait })
  const ask = <Answer extends { readonly kind: string }>(
    sessionId: string,
    question: () => Promise<Answer | Unavailable>,
  ): Promise<Answer> =>
    (options.hold(sessionId) ?? unopened).ask(question, (work) => untilAborted(work, ends))
  const askOnce: CodexPlaces["ask"] = async (_sessionId, question) => {
    const answer = await untilAborted(question(), ends)
    if (isUnavailable(answer)) throw new Error(answer.reason)
    return answer
  }
  const untilSaved = async <Value>(
    sessionId: string,
    save: () => Promise<HostRead<Value>>,
  ): Promise<Value> => {
    for (;;) {
      const saved = await ask(sessionId, save)
      if (saved.kind === "found") return saved.value
      await outageWait("it was not saved")
    }
  }

  const over = new Set<string>()

  let reader: CodexQueueReader | undefined
  let lookers = 0
  const closeReader = (): void => {
    reader?.end()
    reader = undefined
  }
  const reading = async <Value>(read: (from: CodexQueueReader) => Promise<Value>) => {
    reader ??= codexQueueReader(options.command())
    try {
      return await read(reader)
    } catch (error) {
      closeReader()
      throw error
    }
  }
  const looking = async <Value>(look: () => Promise<Value>): Promise<Value> => {
    lookers += 1
    try {
      return await look()
    } finally {
      lookers -= 1
      if (lookers === 0) closeReader()
    }
  }
  const unread = new Map<SettleHelp, { readonly thread: string; readonly reason: string }>()
  const isRead = (help: SettleHelp): void => {
    const waited = unread.get(help)
    if (waited === undefined) return
    unread.delete(help)
    if (unread.values().some(({ thread }) => thread === waited.thread)) return
    outageOf(waited.thread).answered()
  }
  const isUnread = (thread: string, help: SettleHelp, reason: string): void => {
    if (!unread.values().some((known) => known.reason === reason)) {
      warn(`a message waits until every place where it can be was read — ${reason}`)
    }
    unread.set(help, { thread, reason })
    outageOf(thread).refused({ kind: "unavailable", reason }, PLACES)
  }
  const unanswered = new Map<string, { readonly since: number; readonly waits: Set<SettleHelp> }>()
  const isAnswered = (before: string, help: SettleHelp): void => {
    const waits = unanswered.get(before)?.waits
    waits?.delete(help)
    if (waits?.size === 0) unanswered.delete(before)
  }
  const isPastWait = (before: string, help: SettleHelp, reason: string): boolean => {
    const known = unanswered.get(before)
    if (known !== undefined) {
      known.waits.add(help)
      return performance.now() - known.since >= beforeMaxMs
    }
    unanswered.set(before, { since: performance.now(), waits: new Set([help]) })
    warn(
      `Codex session ${before} cannot be read: a message waits for it for ${beforeMaxMs / 1_000} seconds at most, and can then show a second time — ${reason}`,
    )
    return false
  }

  const places: CodexPlaces = {
    stateDirectory,
    records: options.of,
    ask,
    queue: { list: (thread) => reading((from) => from.list(thread)) },
    handoffs: options.handoffs,
    process: options.process,
    adds: {
      isRunning: (id) => running.has(id),
      isOver: (id) => over.has(id),
      refused,
    },
    signal: ends,
    lookAgainMs,
  }
  const whereabouts = codexWhereabouts(places)
  const whereaboutsBefore = codexWhereabouts({ ...places, ask: askOnce })

  const takeOut = async (
    sessionId: string,
    { thread, input, held }: QueuedCopy,
  ): Promise<boolean> => {
    const { id, clientId } = input
    if (held !== undefined && held.clientId === undefined && clientId !== undefined) {
      await ask(sessionId, () => options.of(sessionId).nameHeld(held, clientId))
    }
    return await reading((from) => from.remove(thread, id))
  }

  const endOfAdd = (held: CodexHeldInput | undefined): Promise<HeldEnd> | undefined =>
    held === undefined ? undefined : running.get(held.id)?.promise
  const endOf = (where: Whereabouts, help: SettleHelp): Promise<HeldEnd> | undefined => {
    if (where.kind === "in our inbox") return help.endOf(where.held)
    if (where.kind !== "with codex") return undefined
    return where.spot === "hook" ? help.endOf(where.held) : endOfAdd(where.held)
  }

  const stepOf = async (
    identity: HandledIdentity,
    thread: string,
    leftAt: number | undefined,
    help: SettleHelp,
  ): Promise<Step> => {
    const { isOwned } = help
    const asked: AskedSession = leftAt === undefined ? "own session" : "session before"
    const where =
      leftAt === undefined
        ? await whereabouts.whereIs(identity, thread)
        : await whereaboutsBefore.whereWas(identity, thread, leftAt)
    const wait = {
      kind: "wait",
      isWithCodex: where.kind === "with codex",
      unread: where.kind === "not known" ? where.reason : undefined,
      end: endOf(where, help),
    } as const
    const moved = (isMoved: boolean, mayBeRepeat: boolean): Step =>
      isMoved ? { kind: "moved", mayBeRepeat } : wait
    const answer = decideCopy(where, asked)
    switch (answer.kind) {
      case "wait":
        return wait
      case "stays":
        throw new HeldElsewhereError("Codex has this message for the session before this one")
      case "take out":
        return moved(
          await takeOut(identity.sessionId, answer.copy),
          saysRepeat(answer.copy.input.text),
        )
      case "take away": {
        const { held, isSame, lane } = answer
        if (await isOwned(held)) {
          return asked === "own session" ? { kind: "join", held: { ...held, isSame } } : wait
        }
        if (lane === "waiting") {
          return moved(
            await withdrawWaiting(held.inbox, held.entry),
            held.item.mayBeRepeat === true,
          )
        }
        forgetHookTakes(held.inbox, held.entry)
        return { kind: "moved", mayBeRepeat: true }
      }
      case "shown": {
        const { held, isSame } = answer
        if (held !== undefined && !(await isOwned(held))) {
          forgetHookTakes(held.inbox, held.entry)
        }
        if (asked === "session before") {
          throw new HeldElsewhereError("the session before this one showed this message")
        }
        if (!isSame) throw new StartupDeferral("another copy of this message was shown")
        return { kind: "shown" }
      }
      case "join":
        return { kind: "join", held: { ...answer.held, isSame: answer.isSame } }
      case "give":
        return answer
    }
  }

  const pauses = (help: Pick<SettleHelp, "waits">) => {
    let pause = lookAgainMs
    return async ({ isWithCodex, end }: Pick<Waits, "isWithCodex" | "end">): Promise<void> => {
      if (isWithCodex || end !== undefined || pause === lookAgainMaxMs) help.waits()
      const paused = delay(pause, undefined, { signal: ends })
      pause = Math.min(pause * 2, lookAgainMaxMs)
      await (end === undefined ? paused : Promise.race([paused, end]))
    }
  }

  const settleIn = async (
    identity: HandledIdentity,
    thread: string,
    leftAt: number | undefined,
    help: SettleHelp,
  ): Promise<Settled> => {
    let hasWaited = false
    let mayBeRepeat: boolean | undefined
    const pause = pauses(help)
    for (;;) {
      const step = await help.inTurn(async (): Promise<Step> => {
        try {
          return await stepOf(identity, thread, leftAt, help)
        } catch (error) {
          if (error instanceof HeldElsewhereError || error instanceof StartupDeferral) {
            if (leftAt !== undefined) isAnswered(identity.sessionId, help)
            throw error
          }
          ends.throwIfAborted()
          return { kind: "wait", isWithCodex: false, unread: messageFor(error) }
        }
      })
      const reason = step.kind === "wait" ? step.unread : undefined
      if (leftAt === undefined) {
        if (reason === undefined) isRead(help)
        else isUnread(thread, help, reason)
      } else if (reason === undefined) isAnswered(identity.sessionId, help)
      else if (isPastWait(identity.sessionId, help, reason)) {
        return { kind: "give", wasGiven: false }
      }
      if (step.kind === "moved") {
        hasWaited = false
        mayBeRepeat = mayBeRepeat === true || step.mayBeRepeat
        continue
      }
      if (step.kind === "give" && hasWaited && !step.wasGiven) {
        const answered = "another copy or a new record now answers for this message"
        throw leftAt === undefined
          ? new StartupDeferral(answered)
          : new HeldElsewhereError(answered)
      }
      if (step.kind === "give") return { kind: "give", wasGiven: mayBeRepeat ?? step.wasGiven }
      if (step.kind !== "wait") return step
      const { isWithCodex, end } = step
      if (isWithCodex || end !== undefined) hasWaited = true
      void end?.then((how) => {
        if (how === "free") hasWaited = false
      })
      await pause(step)
    }
  }

  const sessionsBefore = async (
    sessionId: string,
    thread: string,
    help: SettleHelp,
  ): Promise<readonly SessionBefore[]> => {
    const pause = pauses(help)
    for (;;) {
      try {
        const before = await options.before.of(sessionId)
        isRead(help)
        return before
      } catch (error) {
        ends.throwIfAborted()
        isUnread(thread, help, messageFor(error))
      }
      await pause({ isWithCodex: false })
    }
  }

  const settleBefore = async (
    identity: HandledIdentity,
    thread: string,
    by: CameBy,
    help: SettleHelp,
  ): Promise<void> => {
    const before = await sessionsBefore(identity.sessionId, thread, help)
    for (const { sessionId, leftAt, role } of before) {
      if (!isMovedFrom(role, by)) continue
      await settleIn({ ...identity, sessionId }, sessionId, leftAt, help).finally(() =>
        unanswered.get(sessionId)?.waits.delete(help),
      )
    }
  }

  const watchUnread = async (
    identity: HandledIdentity,
    thread: string,
    help: SettleHelp,
  ): Promise<void> => {
    const pause = pauses({ waits: () => undefined })
    while (unread.has(help)) {
      await pause({ isWithCodex: false })
      try {
        await options.before.of(identity.sessionId)
        const where = await whereabouts.whereIs(identity, thread)
        if (where.kind !== "not known") isRead(help)
      } catch {
        ends.throwIfAborted()
      }
    }
  }

  const notCleared = new Set<string>()
  const clearShown = async (sessionId: string, { isOwned }: SettleHelp): Promise<void> => {
    for (const held of await whereabouts.entriesWithHooks(sessionId)) {
      try {
        if (await isOwned(held)) continue
        if ((await whereabouts.whereIsEntry(held)).kind !== "shown") continue
        forgetHookTakes(held.inbox, held.entry)
      } catch (error) {
        ends.throwIfAborted()
        const reason = messageFor(error)
        if (!notCleared.has(reason)) {
          warn(`a message that a hook took is looked up again later — ${reason}`)
        }
        notCleared.add(reason)
      }
    }
  }

  const notOwn = (): StartupDeferral =>
    new StartupDeferral("the message belongs to the Codex session before this one")

  return {
    async queue(thread, item, relay) {
      const argument = fitArgument(shownContent(item), join(stateDirectory, "codex-long-messages"))
      const sessionId = options.sessionOf(thread)
      const identity = itemIdentity(item)
      if (identity !== undefined && identity.sessionId !== sessionId) throw notOwn()
      const clientId =
        relay === undefined ? undefined : (relay.admission?.clientId ?? Bun.randomUUIDv7())
      const command = options.command()
      const store = (): CodexHostRecords => options.of(sessionId)
      const runId = crypto.randomUUID()
      let run: CodexQueueRun | undefined
      let held: string | undefined
      for (;;) {
        const startedAt = Date.now()
        const earlier = held
        const heldId = crypto.randomUUID()
        try {
          run =
            identity?.person === undefined
              ? undefined
              : await untilSaved(sessionId, () =>
                  store().recordRun(identity, argument, clientId, runId),
                )
          recordQueued(
            codexInboxDirectory(stateDirectory, thread),
            argument,
            item,
            undefined,
            clientId,
            run?.runId,
          )
          if (identity !== undefined) {
            held = await untilSaved(sessionId, () =>
              store().recordHeld(identity, argument, thread, options.process(), heldId, clientId),
            )
          }
        } catch (error) {
          refused.add(heldId)
          throw error
        } finally {
          if (earlier !== undefined) refused.add(earlier)
        }
        if (Date.now() - startedAt < RUN_SAVE_MAX_MS) break
      }
      const add = Promise.withResolvers<HeldEnd>()
      if (held !== undefined) running.set(held, add)
      try {
        if (relay === undefined) await queueMessage(command, thread, argument)
        else {
          const remote = command.env["LEGION_CODEX_QUEUE_REMOTE"]
          if (remote === undefined) throw new Error("The Codex relay has no private queue")
          await queueCodexRelayDelivery(
            remote,
            command.codexHome,
            thread,
            argument,
            relay.deliveryKey,
            relay.signal,
            relay.prepared,
            relay.admission,
            clientId,
          )
        }
      } catch (error) {
        if (error instanceof CodexQueueRefusedError) {
          if (held !== undefined) refused.add(held)
          const made = run
          if (made !== undefined) {
            await ask(sessionId, () => store().recordRunOutcome(made, "refused"))
          }
        }
        throw error
      } finally {
        if (held !== undefined) {
          running.delete(held)
          over.add(held)
          add.resolve(refused.has(held) ? "free" : "answered")
        }
        await pastMillisecond(Date.now())
      }
      if (run === undefined) return
      const outcome = await store().recordRunOutcome(run, "queued")
      if (outcome.kind === "unavailable") {
        warn(`could not record that Codex queued a message — ${outcome.reason}`)
      }
    },
    async settle(thread, item, help) {
      const identity = itemIdentity(item)
      if (identity === undefined) return { kind: "give", wasGiven: false }
      const { sessionId } = identity
      if (sessionId !== options.sessionOf(thread)) throw notOwn()
      const settled = looking(async (): Promise<Settled> => {
        const own = await settleIn(identity, thread, undefined, help)
        await clearShown(sessionId, help)
        if (own.kind === "join") {
          const { held } = own
          return itemIdentity(held.item) === undefined
            ? { kind: "join", held: { ...held, item } }
            : own
        }
        const { cameBy } = item
        if (own.kind === "give" && cameBy !== undefined && !options.standing(sessionId).isPod) {
          await settleBefore(identity, thread, cameBy, help)
        }
        return own
      }).finally(() => {
        looking(() => watchUnread(identity, thread, help)).catch(() => undefined)
      })
      outageOf(thread).waits(settled)
      return await settled
    },
    movedFrom(item, thread) {
      const identity = itemIdentity(item)
      if (identity === undefined || identity.sessionId === options.sessionOf(thread)) {
        return undefined
      }
      if (decideMove(options.standing(identity.sessionId)) !== "next") throw notOwn()
      return identity
    },
    async entry(held, current) {
      const where = await whereabouts.whereIsEntry(held)
      const thread = held.thread === current ? "current" : "older"
      return decideEntry(where, { thread, ...options.standing(options.sessionOf(held.thread)) })
    },
    whereIsEntry: (held) => whereabouts.whereIsEntry(held),
    async isLost(thread, identity, signal) {
      return await looking(async () => {
        let pause = lookAgainMs
        for (;;) {
          signal.throwIfAborted()
          const where = await whereabouts.whereIs(identity, thread)
          if (where.kind === "shown") return false
          if (where.kind === "nowhere" && where.wasGiven) return true
          await delay(pause, undefined, { signal })
          pause = Math.min(pause * 2, lookAgainMaxMs)
        }
      })
    },
    async takeBack(thread, identity, cameLate) {
      const signal = AbortSignal.any([ends, AbortSignal.timeout(TAKE_BACK_MAX_MS)])
      const take = async (): Promise<boolean> => {
        for (;;) {
          const where = await whereabouts.whereIs(identity, thread)
          signal.throwIfAborted()
          if (where.kind !== "with codex" || where.spot === "hook") return false
          if (where.spot === "queue") {
            const { held, input } = where
            const isOut = await reading((from) => from.remove(where.thread, input.id))
            if (isOut && held !== undefined) refused.add(held.id)
            return isOut
          }
          const added = endOfAdd(where.held)
          if (added === undefined) return false
          await untilAborted(added, signal)
        }
      }
      const out = looking(take)
      try {
        return await untilAborted(out, signal)
      } catch (error) {
        out.then(
          (isOut) => {
            if (isOut) cameLate()
          },
          () => undefined,
        )
        throw error
      }
    },
    async mayHaveSeen(thread, identity) {
      const where = await looking(() => whereabouts.whereIs(identity, thread))
      if (where.kind === "nowhere") return where.wasGiven
      if (where.kind === "with codex") return where.spot !== "queue"
      return where.kind !== "in our inbox" || where.lane === "taken"
    },
  }
}

const PAST_MILLISECOND_MAX_MS = 1_000

async function pastMillisecond(ms: number): Promise<void> {
  const started = performance.now()
  while (Date.now() <= ms && performance.now() - started < PAST_MILLISECOND_MAX_MS) {
    await delay(1)
  }
}
