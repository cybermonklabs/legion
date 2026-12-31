import { messageFor } from "@legion/envoy-client/errors"
import {
  type HandledIdentity,
  heldAs,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity"
import { StartupDeferral } from "../startup-deferral"
import { CodexQueueUnansweredError } from "./codex-cli"
import {
  asPossibleRepeat,
  type CodexInboxItem,
  fitStatusLine,
  forgetHookTakes,
  hasReadOutage,
  hookTakeState,
  inboxItemName,
  markPossibleRepeat,
  putInbox,
  retryHookTake,
  returnServerTake,
  takeInbox,
  waitingItems,
  withdrawUnreadLines,
  withdrawWaiting,
  withRepeatOf,
} from "./codex-inbox"
import { olderIdentity } from "./codex-older-item"
import type { EntryAnswer, MoveAnswer } from "./codex-take-rule"
import type { InboxEntry } from "./codex-whereabouts"

export interface CodexInboxHandoff {
  readonly inbox: string
  readonly entry: string
}

export type Settled =
  | { readonly kind: "shown" }
  | { readonly kind: "give"; readonly wasGiven: boolean }
  | { readonly kind: "join"; readonly held: InboxEntry & { readonly isSame: boolean } }

export type HeldEnd = "free" | "answered"

export interface SettleHelp {
  readonly waits: () => void
  readonly isOwned: (handoff: CodexInboxHandoff) => Promise<boolean>
  readonly endOf: (handoff: CodexInboxHandoff) => Promise<HeldEnd> | undefined
  readonly inTurn: <Value>(work: () => Promise<Value>) => Promise<Value>
}

interface ManagedHandoff extends CodexInboxHandoff {
  readonly item: CodexInboxItem
  readonly stage: boolean
}

export interface ManagedHandoffs {
  readonly prepare: (
    handoff: CodexInboxHandoff,
    item: CodexInboxItem & { readonly dispatchMessageId: string },
  ) => Promise<ManagedHandoff | undefined>
  readonly resume: (inbox: string, card: HandledIdentity) => Promise<ManagedHandoff | undefined>
  readonly giveAgain: (handoff: CodexInboxHandoff) => Promise<ManagedHandoff | undefined>
  readonly isPending: (handoff: CodexInboxHandoff) => Promise<boolean>
  readonly isTaken: (handoff: CodexInboxHandoff) => Promise<boolean>
  readonly confirm: (handoff: CodexInboxHandoff) => Promise<void>
  readonly putBack: (handoff: CodexInboxHandoff) => Promise<void>
  readonly recover: (
    inbox: string,
  ) => Promise<readonly { readonly name: string; readonly item: CodexInboxItem }[]>
}

export function isKeptHandoffOf(kept: CodexInboxItem, card: HandledIdentity): boolean {
  const { eventId, dispatchMessageId: id, dispatchAttempt: attempt } = kept
  const person =
    card.person === undefined || id === undefined || attempt === undefined
      ? undefined
      : { ...card.person, id, attempt, edited_at: undefined }
  const named: HandledIdentity = {
    sessionId: card.sessionId,
    source: "dispatch",
    ...(eventId === undefined ? {} : { eventId }),
    ...(person === undefined ? {} : { person }),
  }
  return [named, kept.identity ?? named].some((identity) =>
    repeats(heldAs(identity, STILL_HELD), card, Infinity),
  )
}

export interface CodexDeliveryOptions {
  readonly sessionId: () => string
  readonly inboxDirectory: (sessionId: string) => string
  readonly managed: ManagedHandoffs | undefined
  readonly synchronize: () => Promise<() => boolean>
  readonly queue: (
    item: CodexInboxItem,
    deliveryKey?: string,
    handoff?: CodexInboxHandoff,
  ) => Promise<void>
  readonly passOn: (item: CodexInboxItem) => Promise<void> | undefined
  readonly settle: (sessionId: string, item: CodexInboxItem, help: SettleHelp) => Promise<Settled>
  readonly entry: (held: InboxEntry, current: string) => Promise<EntryAnswer>
  readonly move: () => MoveAnswer
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

export interface CodexDelivery {
  deliver(item: CodexInboxItem, deliveryKey?: string, about?: string): Promise<void>
  turnStarted(): void
  turnEnded(): Promise<void>
  turnForgotten(): void
  sessionEnded(): void
  sessionResumed(): Promise<void>
  rebind(ended?: boolean): Promise<void>
  turnRunning(): boolean
  stop(): Promise<void>
}

const WAITING_POLL_MS = 250

class SessionLeftError extends Error {}

interface Waiter {
  readonly directory: string
  readonly thread: string
  readonly item: CodexInboxItem
  readonly isNotice: boolean
  readonly managed: boolean
  readonly landed: Promise<boolean>
  readonly resolve: () => void
  readonly done: Promise<void>
  readonly reject: (error: Error) => void
  readonly ended: PromiseWithResolvers<HeldEnd>
}

export function createCodexDelivery(options: CodexDeliveryOptions): CodexDelivery {
  const { managed: handoffs, pollMs = WAITING_POLL_MS } = options
  let running = false
  let stopped = false
  let ended = false
  const waiting = new Map<string, Waiter>()
  const forwarded = new Set<string>()
  const failures = new Map<string, string>()
  let sweeping: Promise<void> = Promise.resolve()
  let handing: Promise<void> = Promise.resolve()
  let placing: Promise<void> = Promise.resolve()
  const halted = Promise.withResolvers<void>()

  const isOwned = async (handoff: CodexInboxHandoff): Promise<boolean> => {
    if (waiting.has(handoff.entry)) return true
    return (await handoffs?.isPending(handoff).catch(() => true)) === true
  }

  const sweepOnce = async (): Promise<void> => {
    const sessionId = options.sessionId()
    const own = options.inboxDirectory(sessionId)
    const directories = new Set([own])
    for (const waiter of waiting.values()) directories.add(waiter.directory)
    for (const directory of directories) {
      const recovered = (await handoffs?.recover(directory)) ?? []
      const isLeft = async (entry: string, item: CodexInboxItem): Promise<boolean> =>
        directory === own
          ? olderIdentity(item, sessionId) !== undefined &&
            !(await isOwned({ inbox: directory, entry }))
          : !forwarded.has(entry)
      const taken = await takeInbox(directory, "server", undefined, async (name, item) =>
        (await isLeft(name, item)) ? false : undefined,
      )
      for (const { name, item: file } of [...recovered, ...taken]) {
        forwarded.delete(name)
        const handoff = { inbox: directory, entry: name }
        const waiter = waiting.get(name)
        const item = waiter?.managed === false ? withRepeatOf(waiter.item, file) : file
        let passedOn: Promise<void> | undefined
        try {
          passedOn = options.passOn(item)
        } catch (error) {
          if (!(error instanceof StartupDeferral)) throw error
          // The role can turn unknown between the check that forwarded this line and the take.
          returnServerTake(directory, name)
          continue
        }
        if (waiter?.managed !== true) {
          waiting.delete(name)
          waiter?.ended.resolve("free")
        }
        const failed = (error: unknown): void => {
          const failure = error instanceof Error ? error : new Error(messageFor(error))
          const isTriedAgain =
            waiter?.managed === true && !(failure instanceof CodexQueueUnansweredError)
          if (waiter === undefined || isTriedAgain) {
            options.warn(`a waiting message could not be queued: ${failure.message}`)
            return
          }
          if (waiting.get(name) === waiter) waiting.delete(name)
          waiter.ended.resolve("free")
          waiter.reject(failure)
        }
        if (passedOn !== undefined) {
          void passedOn.then(() => waiter?.resolve(), failed)
          continue
        }
        try {
          await options.queue(item, undefined, handoff)
          if (waiter?.managed !== true) waiter?.resolve()
        } catch (error) {
          failed(error)
        }
      }
    }
  }
  const handOver = (): Promise<void> => {
    handing = handing
      .then(async () => {
        if (stopped) return
        await check().catch((error: unknown) => options.warn(messageFor(error)))
        if (stopped || running || ended) return
        await sweepOnce()
      })
      .catch((error: unknown) => {
        options.warn(`the Codex inbox could not be swept, and will be again: ${messageFor(error)}`)
      })
    return handing
  }
  const sweep = (): Promise<void> => {
    if (!stopped) sweeping = sweeping.then(handOver)
    return sweeping
  }

  const inTurn = <Value>(work: () => Promise<Value>): Promise<Value> => {
    const done = handing.then(work)
    handing = done.then(
      () => undefined,
      () => undefined,
    )
    return done
  }

  const endOf = ({ entry }: CodexInboxHandoff): Promise<HeldEnd> | undefined =>
    waiting.get(entry)?.ended.promise

  const isManagedTaken = async (handoff: CodexInboxHandoff): Promise<boolean> => {
    try {
      return (await handoffs?.isTaken(handoff)) === true
    } catch (error) {
      options.warn(`could not read the managed Codex hook take: ${messageFor(error)}`)
      return false
    }
  }

  const decide = async (name: string, waiter: Waiter): Promise<void> => {
    const { directory, item, managed, thread } = waiter
    forwarded.delete(name)
    const handoff = { inbox: directory, entry: name }
    const settle = (): void => {
      forgetHookTakes(directory, name)
      waiter.ended.resolve("answered")
      if (waiting.delete(name)) waiter.resolve()
    }
    if (managed && (await isManagedTaken(handoff))) return settle()
    const current = options.sessionId()
    const lane = await hookTakeState(directory, name)
    if (lane !== "hook" && (lane === "server" || thread === current)) return
    const answer = await options.entry({ ...handoff, thread, item }, current)
    if (options.sessionId() !== current || answer === "wait") return
    if (answer === "shown") {
      if (managed) await handoffs?.confirm(handoff)
      return settle()
    }
    if (!(process.env["LEGION_CONTROL"] === "leave_withdraws") && answer === "leave" && waiter.isNotice) {
      if (lane === "hook") {
        if (!(process.env["LEGION_CONTROL"] === "unmarked")) markPossibleRepeat(directory, name)
        retryHookTake(directory, name)
      }
      waiter.ended.resolve("free")
      if (waiting.delete(name)) waiter.resolve()
      return
    }
    if (answer === "leave") {
      if (lane === "hook") forgetHookTakes(directory, name)
      else if (!(await withdrawWaiting(directory, name))) return
      waiter.ended.resolve("free")
      if (waiting.delete(name)) {
        waiter.reject(
          new Error(
            "the Codex session changed before it took the message; the message stays with its own session",
          ),
        )
      }
      return
    }
    if (lane === "hook") {
      if (answer === "again") markPossibleRepeat(directory, name)
      if (managed) await handoffs?.putBack(handoff)
      else retryHookTake(directory, name)
    }
    if (answer === "next") forwarded.add(name)
  }

  const check = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      try {
        await decide(name, waiter)
        failures.delete(name)
      } catch (error) {
        const reason = messageFor(error)
        if (failures.get(name) !== reason) options.warn(reason)
        failures.set(name, reason)
      }
    }
  }
  let polled = false
  const timer = setInterval(() => {
    if (waiting.size === 0 || polled) return
    polled = true
    void sweep().finally(() => {
      polled = false
    })
  }, pollMs)
  timer.unref?.()

  const requireOpen = (thread = options.sessionId()): void => {
    if (stopped) throw new Error("the Codex session's delivery has stopped")
    if (ended && thread === options.sessionId()) {
      throw new SessionLeftError(
        "the Codex session ended; the message is sent again once the session that follows starts",
      )
    }
  }

  const place = async (
    item: CodexInboxItem,
    deliveryKey: string | undefined,
    about: string | undefined,
    earlier: Promise<void>,
    placed: () => void,
  ): Promise<void> => {
    const swept = sweeping
    const ready = Promise.race([earlier, halted.promise])
      .then(() => swept)
      .then(() => options.synchronize())
    sweeping = ready.then(
      () => undefined,
      () => undefined,
    )
    const bindingCurrent = await ready
    if (!(process.env["LEGION_CONTROL"] === "placed_where_it_runs") && about !== undefined && about !== options.sessionId()) {
      requireOpen(about)
      const move = options.move()
      if (move === "wait") {
        throw new StartupDeferral("it is not known yet whether the Codex session holds a role")
      }
      if (move === "leave") {
        await putInbox(options.inboxDirectory(about), item)
        if (about === options.sessionId() && !running && !ended) void sweep()
        return
      }
    }
    requireOpen()
    if (!bindingCurrent()) {
      throw new SessionLeftError(
        "the Codex session changed while its transcript was being read; the message is sent again",
      )
    }
    const passedOn = options.passOn(item)
    if (passedOn !== undefined) {
      placed()
      return await passedOn
    }
    const sessionId = options.sessionId()
    const requireSession = (): void => {
      requireOpen()
      if (options.sessionId() !== sessionId) {
        throw new SessionLeftError("the Codex session changed while a message waited in its queue")
      }
    }
    const directory = options.inboxDirectory(sessionId)
    const dispatchMessageId = item.dispatchMessageId
    const plain =
      dispatchMessageId !== undefined &&
      item.take?.sessionId === sessionId &&
      item.take.messageId === dispatchMessageId
    const card = item.cardIdentity?.sessionId === sessionId ? item.cardIdentity : undefined
    const proposed = { inbox: directory, entry: inboxItemName() }
    let managed =
      plain && deliveryKey === undefined
        ? await handoffs?.prepare(proposed, { ...item, dispatchMessageId })
        : card === undefined
          ? undefined
          : await handoffs?.resume(directory, card)
    let held: Extract<Settled, { readonly kind: "join" }>["held"] | undefined
    let given = item
    if (managed?.stage !== true) {
      const waits = (): void => {
        requireSession()
        placed()
      }
      const settled = await options.settle(sessionId, item, { waits, isOwned, endOf, inTurn })
      const isShown = settled.kind === "shown"
      if (settled.kind === "join") held = settled.held
      if (settled.kind === "give" && settled.wasGiven) given = asPossibleRepeat(item)
      if (managed !== undefined) {
        if (isShown && !(await isManagedTaken(managed))) await handoffs?.confirm(managed)
        if (settled.kind === "give") {
          const again = await handoffs?.giveAgain(managed)
          managed = again && { ...again, item: withRepeatOf(again.item, given) }
        }
        if (held !== undefined && held.entry !== managed?.entry) managed = undefined
      }
      if (isShown) return
    }
    const kept = held ?? managed
    const requireAnswer = (): void => {
      if (held?.isSame === false) {
        throw new StartupDeferral("another copy of this message was with a hook of Codex")
      }
    }
    requireSession()
    if (kept === undefined && !running) await handOver()
    requireOpen()
    if (!bindingCurrent()) {
      throw new SessionLeftError("the Codex session changed while preparing its handoff")
    }
    if (kept === undefined && (!running || deliveryKey !== undefined)) {
      await options.queue(given, deliveryKey)
      return
    }
    const { inbox, entry: name } = kept ?? proposed
    const alreadyWaiting = waiting.get(name)
    if (alreadyWaiting !== undefined) {
      placed()
      await alreadyWaiting.done
      return requireAnswer()
    }
    const written = Promise.withResolvers<void>()
    written.promise.catch(() => undefined)
    const landed = Promise.withResolvers<boolean>()
    waiting.set(name, {
      directory: inbox,
      thread: held?.thread ?? sessionId,
      item: held?.item ?? given,
      isNotice: about !== undefined,
      done: written.promise,
      managed: managed !== undefined,
      landed: landed.promise,
      resolve: written.resolve,
      reject: written.reject,
      ended: Promise.withResolvers(),
    })
    try {
      if (
        kept === undefined ||
        (managed?.stage === true && (await hookTakeState(inbox, name)) === undefined)
      ) {
        await putInbox(inbox, managed?.item ?? given, name)
      }
      landed.resolve(true)
      placed()
    } catch (error) {
      landed.resolve(false)
      waiting.delete(name)
      throw error
    }
    if (!running && !ended) void sweep()
    await written.promise
    requireAnswer()
  }

  let linesPlaced: Promise<void> = Promise.resolve()
  const placeStatusLine = async (directory: string, item: CodexInboxItem): Promise<void> => {
    const { line } = item
    if (line !== undefined && line.of !== "listener") {
      const had = process.env["LEGION_CONTROL"] === "withdrawal_ends" && (await waitingItems(directory)).length > 0
      await withdrawUnreadLines(directory, line)
      if (line.isOver && (had || (!(process.env["LEGION_CONTROL"] === "unread_end") && !(await hasReadOutage(directory, line))))) return
    }
    await putInbox(directory, { ...item, content: fitStatusLine(item.content) })
  }

  return {
    async deliver(item, deliveryKey, about) {
      if (item.status === true) {
        requireOpen(about)
        const directory = options.inboxDirectory(about ?? options.sessionId())
        const placed = linesPlaced.then(() => placeStatusLine(directory, item))
        linesPlaced = placed.catch(() => undefined)
        return await placed
      }
      const placed = Promise.withResolvers<void>()
      const earlier = placing
      placing = placed.promise
      try {
        requireOpen(about)
        await place(item, deliveryKey, about, earlier, placed.resolve)
      } catch (error) {
        if (process.env["LEGION_CONTROL"] === "no_deferral" || about === undefined || !(error instanceof SessionLeftError)) throw error
        throw new StartupDeferral(error.message)
      } finally {
        placed.resolve()
      }
    },
    turnStarted() {
      running = true
    },
    turnForgotten() {
      running = false
    },
    turnEnded() {
      running = false
      return sweep()
    },
    sessionEnded() {
      ended = true
      running = false
    },
    async sessionResumed() {
      ended = false
      await sweep()
    },
    async rebind(endedNow = false) {
      ended = endedNow
      running = false
      if (!ended) await sweep()
    },
    turnRunning: () => running,
    stop() {
      stopped = true
      halted.resolve()
      clearInterval(timer)
      return sweeping
        .then(() => handing)
        .then(() => {
          const left = [...waiting]
          waiting.clear()
          return Promise.all(
            left.map(async ([name, waiter]) => {
              if (!(await waiter.landed)) return
              const handoff = { inbox: waiter.directory, entry: name }
              const keep =
                waiter.managed && (await handoffs?.isPending(handoff).catch(() => true)) === true
              if (!keep && (await withdrawWaiting(waiter.directory, name))) {
                waiter.reject(
                  new Error("the Codex session's delivery stopped before the message was taken"),
                )
              } else if (waiter.managed && !(await isManagedTaken(handoff))) {
                waiter.reject(
                  new Error(
                    "the Codex session's delivery stopped before the hook's take was confirmed",
                  ),
                )
              } else {
                waiter.resolve()
              }
            }),
          )
        })
        .then(() => undefined)
    },
  }
}
