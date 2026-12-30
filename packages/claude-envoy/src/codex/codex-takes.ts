import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery"
import type { HostRead, Unavailable } from "@legion/envoy-client/host/records"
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
} from "./codex-cli"
import type { HeldEnd, Settled, SettleHelp } from "./codex-delivery"
import type { CodexHeldInput, CodexHostRecords, CodexQueueRun } from "./codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  forgetHookTakes,
  itemIdentity,
  itemsWithHooks,
  recordQueued,
  waitingItems,
  withdrawWaiting,
} from "./codex-inbox"
import { RUN_ID_MAX_MS, RUN_SAVE_MAX_MS } from "./codex-run-claims"
import type { CodexSessionsBefore } from "./codex-sessions-before"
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
}

export interface CodexTakeOptions {
  readonly stateDirectory: string
  readonly command: () => CodexCommand
  readonly warn: (text: string) => void
  readonly sessionOf: (thread: string) => string
  readonly of: (sessionId: string) => CodexHostRecords
  readonly before: CodexSessionsBefore
  readonly handoffs: (identity: HandledIdentity) => Promise<readonly CodexHandoffSpot[]>
  readonly hold: (sessionId: string) => StoreHold | undefined
  readonly process: () => CodexHeldInput["process"]
  readonly standing: () => SessionStanding
  readonly signal: AbortSignal
}

const RECORD_RETRY_MS = 250
const LOOK_AGAIN_MS = 1_500
const LOOK_AGAIN_MAX_MS = 10_000

type Step =
  | Settled
  | { readonly kind: "moved" }
  | {
      readonly kind: "wait"
      readonly isWithCodex: boolean
      readonly end?: Promise<HeldEnd> | undefined
    }

export function codexTakes(options: CodexTakeOptions): CodexTakes {
  const { stateDirectory, warn, signal: ends } = options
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

  const running = new Map<string, PromiseWithResolvers<HeldEnd>>()
  const over = new Set<string>()
  const refused = new Set<string>()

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
  let unread: string | undefined
  const tellUnread = (reason: string | undefined): void => {
    if (reason !== undefined && reason !== unread) {
      warn(`a message waits until every place where it can be was read — ${reason}`)
    }
    unread = reason
  }

  const whereabouts = codexWhereabouts({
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
  })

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

  const endOf = (where: Whereabouts, help: SettleHelp): Promise<HeldEnd> | undefined => {
    if (where.kind === "in our inbox") return help.endOf(where.held)
    if (where.kind !== "with codex") return undefined
    if (where.spot === "hook") return help.endOf(where.held)
    return where.held === undefined ? undefined : running.get(where.held.id)?.promise
  }

  const stepOf = async (
    identity: HandledIdentity,
    thread: string,
    asked: AskedSession,
    help: SettleHelp,
  ): Promise<Step> => {
    const { isOwned } = help
    const where = await whereabouts.whereIs(identity, thread)
    tellUnread(where.kind === "not known" ? where.reason : undefined)
    const wait = {
      kind: "wait",
      isWithCodex: where.kind === "with codex",
      end: endOf(where, help),
    } as const
    const moved = (isMoved: boolean): Step => (isMoved ? { kind: "moved" } : wait)
    const answer = decideCopy(where, asked)
    switch (answer.kind) {
      case "wait":
        return wait
      case "stays":
        throw new HeldElsewhereError("Codex has this message for the session before this one")
      case "take out":
        return moved(await takeOut(identity.sessionId, answer.copy))
      case "take away": {
        const { held, isSame, lane } = answer
        if (await isOwned(held)) {
          return asked === "own session" ? { kind: "join", held: { ...held, isSame } } : wait
        }
        if (lane === "waiting") return moved(await withdrawWaiting(held.inbox, held.entry))
        await forgetHookTakes(held.inbox, held.entry)
        return { kind: "moved" }
      }
      case "shown": {
        const { held, isSame } = answer
        if (held !== undefined && !(await isOwned(held))) {
          await forgetHookTakes(held.inbox, held.entry)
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

  const settleIn = async (
    identity: HandledIdentity,
    thread: string,
    asked: AskedSession,
    help: SettleHelp,
  ): Promise<Settled> => {
    let hasWaited = false
    let pause = LOOK_AGAIN_MS
    for (;;) {
      const step = await help.inTurn(async (): Promise<Step> => {
        try {
          return await stepOf(identity, thread, asked, help)
        } catch (error) {
          if (error instanceof HeldElsewhereError || error instanceof StartupDeferral) throw error
          ends.throwIfAborted()
          tellUnread(messageFor(error))
          return { kind: "wait", isWithCodex: false }
        }
      })
      if (step.kind === "moved") {
        hasWaited = false
        continue
      }
      if (step.kind === "give" && hasWaited && !step.wasGiven) {
        const reason = "another copy or a new record now answers for this message"
        throw asked === "own session" ? new StartupDeferral(reason) : new HeldElsewhereError(reason)
      }
      if (step.kind !== "wait") return step
      const { isWithCodex, end } = step
      if (isWithCodex) help.waits()
      if (isWithCodex || end !== undefined) hasWaited = true
      void end?.then((how) => {
        if (how === "free") hasWaited = false
      })
      const paused = delay(pause, undefined, { signal: ends })
      await (end === undefined ? paused : Promise.race([paused, end]))
      pause = Math.min(pause * 2, LOOK_AGAIN_MAX_MS)
    }
  }

  const holdsNothing = async (sessionId: string): Promise<boolean> => {
    const inbox = codexInboxDirectory(stateDirectory, sessionId)
    if ((await waitingItems(inbox)).length > 0) return false
    if ((await itemsWithHooks(inbox)).length > 0) return false
    const store = options.of(sessionId)
    const open = await ask(sessionId, () => store.openInputs())
    for (const { identity, thread } of open.kind === "found" ? open.value : []) {
      const read = await ask(sessionId, () => store.whereShown(identity, thread))
      if (!read.value.isShown) return false
    }
    return true
  }

  const settleBefore = async (identity: HandledIdentity, help: SettleHelp): Promise<void> => {
    const { sessionId } = identity
    let pause = LOOK_AGAIN_MS
    for (;;) {
      try {
        for (const { sessionId: before, leftAt } of await options.before.of(sessionId)) {
          await settleIn({ ...identity, sessionId: before }, before, "session before", help)
          const isEveryAddOver = Date.now() - leftAt > RUN_ID_MAX_MS
          if (isEveryAddOver && (await holdsNothing(before))) {
            await options.before.drop(sessionId, before)
          }
        }
        return
      } catch (error) {
        if (error instanceof HeldElsewhereError) throw error
        ends.throwIfAborted()
        tellUnread(messageFor(error))
        await delay(pause, undefined, { signal: ends })
        pause = Math.min(pause * 2, LOOK_AGAIN_MAX_MS)
      }
    }
  }

  const clearShown = async (sessionId: string, { isOwned }: SettleHelp): Promise<void> => {
    for (const held of await whereabouts.entriesWithHooks(sessionId)) {
      if (await isOwned(held)) continue
      if ((await whereabouts.whereIsEntry(held)).kind !== "shown") continue
      await forgetHookTakes(held.inbox, held.entry)
    }
  }

  const notOwn = (): StartupDeferral =>
    new StartupDeferral("the message belongs to the Codex session before this one")

  return {
    async queue(thread, item, relay) {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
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
          const heldId = crypto.randomUUID()
          held = await untilSaved(sessionId, () =>
            store().recordHeld(identity, argument, thread, options.process(), heldId, clientId),
          )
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
      return await looking(async () => {
        const own = await settleIn(identity, thread, "own session", help)
        await clearShown(sessionId, help)
        if (own.kind === "join") {
          const { held } = own
          return itemIdentity(held.item) === undefined
            ? { kind: "join", held: { ...held, item } }
            : own
        }
        const hasSessionsBefore = !options.standing().isPod && identity.source !== "envoy"
        if (own.kind === "give" && hasSessionsBefore) await settleBefore(identity, help)
        return own
      })
    },
    movedFrom(item, thread) {
      const identity = itemIdentity(item)
      if (identity === undefined || identity.sessionId === options.sessionOf(thread)) {
        return undefined
      }
      if (decideMove(options.standing()) !== "next") throw notOwn()
      return identity
    },
    async entry(held, current) {
      const where = await whereabouts.whereIsEntry(held)
      const thread = held.thread === current ? "current" : "older"
      return decideEntry(where, { thread, ...options.standing() })
    },
    whereIsEntry: (held) => whereabouts.whereIsEntry(held),
    async isLost(thread, identity, signal) {
      return await looking(async () => {
        let pause = LOOK_AGAIN_MS
        for (;;) {
          signal.throwIfAborted()
          const where = await whereabouts.whereIs(identity, thread)
          if (where.kind === "shown") return false
          if (where.kind === "nowhere" && where.wasGiven) return true
          await delay(pause, undefined, { signal })
          pause = Math.min(pause * 2, LOOK_AGAIN_MAX_MS)
        }
      })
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
