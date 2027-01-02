import { messageFor } from "@legion/envoy-client/errors"
import { type HandledIdentity } from "@legion/envoy-client/host/identity"
import { StartupDeferral } from "../startup-deferral"
import {
  asPossibleRepeat,
  type CodexInboxItem,
  fitStatusLine,
  forgetHookTakes,
  hasReadOutage,
  hookTakeState,
  inboxItemName,
  itemIdentity,
  markPossibleRepeat,
  putGapLine,
  putInbox,
  retryHookTake,
  returnServerTake,
  takeInbox,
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

export class TakenBackError extends Error {
  override readonly name = "TakenBackError"

  constructor() {
    super("the message was taken back before Codex had it")
  }
}

export interface SettleHelp {
  readonly waits: () => void
  readonly isOwned: (handoff: CodexInboxHandoff) => boolean
  readonly endOf: (handoff: CodexInboxHandoff) => Promise<HeldEnd> | undefined
  readonly inTurn: <Value>(work: () => Promise<Value>) => Promise<Value>
}

export interface CodexDeliveryOptions {
  readonly sessionId: () => string
  readonly inboxDirectory: (sessionId: string) => string
  readonly synchronize: () => Promise<() => boolean>
  readonly queue: (item: CodexInboxItem) => Promise<void>
  readonly passOn: (item: CodexInboxItem) => Promise<void> | undefined
  readonly settle: (sessionId: string, item: CodexInboxItem, help: SettleHelp) => Promise<Settled>
  readonly entry: (held: InboxEntry, current: string) => Promise<EntryAnswer>
  readonly move: (about: string) => MoveAnswer
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

export interface CodexDelivery {
  deliver(item: CodexInboxItem, about?: string): Promise<void>
  showLine(item: CodexInboxItem & { readonly status: true }): Promise<void>
  takeBack(identity: HandledIdentity): Promise<boolean>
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
  readonly landed: Promise<boolean>
  readonly resolve: () => void
  readonly done: Promise<void>
  readonly reject: (error: Error) => void
  readonly ended: PromiseWithResolvers<HeldEnd>
  isBack: boolean
}

interface Flight {
  isTaken: boolean
  isFree: () => boolean | Promise<boolean>
}

export function createCodexDelivery(options: CodexDeliveryOptions): CodexDelivery {
  const { pollMs = WAITING_POLL_MS } = options
  let running = false
  let stopped = false
  let ended = false
  const waiting = new Map<string, Waiter>()
  const forwarded = new Set<string>()
  const failures = new Map<string, string>()
  const flights = new WeakMap<HandledIdentity, Flight>()
  let sweeping: Promise<void> = Promise.resolve()
  let handing: Promise<void> = Promise.resolve()
  let placing: Promise<void> = Promise.resolve()
  const halted = Promise.withResolvers<void>()

  const isOwned = ({ entry }: CodexInboxHandoff): boolean => waiting.has(entry)

  const sweepOnce = async (): Promise<void> => {
    const sessionId = options.sessionId()
    const own = options.inboxDirectory(sessionId)
    const directories = new Set([own])
    for (const waiter of waiting.values()) directories.add(waiter.directory)
    for (const directory of directories) {
      const isLeft = (entry: string, item: CodexInboxItem): boolean =>
        directory === own
          ? olderIdentity(item, sessionId) !== undefined && !isOwned({ inbox: directory, entry })
          : !forwarded.has(entry)
      const taken = await takeInbox(directory, "server", undefined, async (name, item) =>
        isLeft(name, item) ? false : undefined,
      )
      for (const { name, item: file } of taken) {
        forwarded.delete(name)
        const waiter = waiting.get(name)
        const item = waiter === undefined ? file : withRepeatOf(waiter.item, file)
        let passedOn: Promise<void> | undefined
        try {
          passedOn = options.passOn(item)
        } catch (error) {
          if (!(error instanceof StartupDeferral)) throw error
          // The role can turn unknown between the check that forwarded this line and the take.
          returnServerTake(directory, name)
          continue
        }
        waiting.delete(name)
        waiter?.ended.resolve("free")
        const failed = (error: unknown): void => {
          const failure = error instanceof Error ? error : new Error(messageFor(error))
          if (waiter === undefined) {
            options.warn(`a waiting message could not be queued: ${failure.message}`)
            return
          }
          waiter.reject(failure)
        }
        if (passedOn !== undefined) {
          void passedOn.then(() => waiter?.resolve(), failed)
          continue
        }
        try {
          await options.queue(item)
          waiter?.resolve()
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

  const openWaiter = (
    name: string,
    of: Pick<Waiter, "directory" | "isNotice" | "item" | "thread">,
  ) => {
    const written = Promise.withResolvers<void>()
    written.promise.catch(() => undefined)
    const landed = Promise.withResolvers<boolean>()
    const waiter: Waiter = {
      ...of,
      done: written.promise,
      landed: landed.promise,
      resolve: written.resolve,
      reject: written.reject,
      ended: Promise.withResolvers(),
      isBack: false,
    }
    waiting.set(name, waiter)
    const land = async (put: () => Promise<unknown>): Promise<void> => {
      try {
        await put()
        landed.resolve(true)
      } catch (error) {
        landed.resolve(false)
        waiting.delete(name)
        throw error
      }
    }
    return { waiter, land }
  }

  const giveBack = (name: string, waiter: Waiter, why: Error): void => {
    waiter.isBack = true
    waiting.delete(name)
    waiter.ended.resolve("free")
    waiter.reject(why)
  }

  const withdraw = async (name: string, waiter: Waiter): Promise<boolean> => {
    if (waiter.isBack || !(await waiter.landed)) return true
    if (!(await withdrawWaiting(waiter.directory, name))) return waiter.isBack
    giveBack(name, waiter, new TakenBackError())
    return true
  }

  const decide = async (name: string, waiter: Waiter): Promise<void> => {
    const { directory, item, thread } = waiter
    forwarded.delete(name)
    const current = options.sessionId()
    const lane = await hookTakeState(directory, name)
    if (lane !== "hook" && (lane === "server" || thread === current)) return
    const answer = await options.entry({ inbox: directory, entry: name, thread, item }, current)
    if (options.sessionId() !== current || answer === "wait") return
    if (answer === "shown") {
      forgetHookTakes(directory, name)
      waiter.ended.resolve("answered")
      if (waiting.delete(name)) waiter.resolve()
      return
    }
    if (answer === "leave" && waiter.isNotice) {
      if (lane === "hook") {
        markPossibleRepeat(directory, name)
        retryHookTake(directory, name)
      }
      waiter.ended.resolve("free")
      if (waiting.delete(name)) waiter.resolve()
      return
    }
    if (answer === "leave") {
      if (lane === "hook") forgetHookTakes(directory, name)
      else if (!(await withdrawWaiting(directory, name))) return
      giveBack(
        name,
        waiter,
        new Error(
          "the Codex session changed before it took the message; the message stays with its own session",
        ),
      )
      return
    }
    if (lane === "hook") {
      if (answer === "again") markPossibleRepeat(directory, name)
      retryHookTake(directory, name)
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
  const isIdle = ({ item }: Waiter): boolean => item.status === true && !running
  const timer = setInterval(() => {
    if (polled || waiting.values().every(isIdle)) return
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
    about: string | undefined,
    earlier: Promise<void>,
    placed: () => void,
    flight: Flight,
  ): Promise<void> => {
    const requireHere = (): void => {
      requireOpen()
      if (flight.isTaken) throw new TakenBackError()
    }
    const swept = sweeping
    const ready = Promise.race([earlier, halted.promise])
      .then(() => swept)
      .then(() => options.synchronize())
    sweeping = ready.then(
      () => undefined,
      () => undefined,
    )
    const bindingCurrent = await ready
    if (about !== undefined && about !== options.sessionId()) {
      requireOpen(about)
      const move = options.move(about)
      if (move === "wait") {
        throw new StartupDeferral("it is not known yet whether the Codex session holds a role")
      }
      if (move === "leave") {
        await putInbox(options.inboxDirectory(about), item)
        if (about === options.sessionId() && !running && !ended) void sweep()
        return
      }
    }
    requireHere()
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
      requireHere()
      if (options.sessionId() !== sessionId) {
        throw new SessionLeftError("the Codex session changed while a message waited in its queue")
      }
    }
    const directory = options.inboxDirectory(sessionId)
    const proposed = { inbox: directory, entry: inboxItemName() }
    const waits = (): void => {
      requireSession()
      placed()
    }
    const settling = options.settle(sessionId, item, {
      waits,
      isOwned,
      endOf,
      async inTurn(work) {
        if (flight.isTaken) throw new TakenBackError()
        return await inTurn(work)
      },
    })
    const isGiven = settling.then(
      ({ kind }) => kind === "give",
      () => false,
    )
    flight.isFree = () => isGiven
    const settled = await settling
    if (settled.kind === "shown") return
    const held = settled.kind === "join" ? settled.held : undefined
    const given = settled.kind === "give" && settled.wasGiven ? asPossibleRepeat(item) : item
    const requireAnswer = (): void => {
      if (held?.isSame === false) {
        throw new StartupDeferral("another copy of this message was with a hook of Codex")
      }
    }
    requireSession()
    if (held === undefined && !running) await handOver()
    requireHere()
    if (!bindingCurrent()) {
      throw new SessionLeftError("the Codex session changed while preparing its handoff")
    }
    if (held === undefined && !running) {
      flight.isFree = () => false
      await options.queue(given)
      return
    }
    const { inbox, entry: name } = held ?? proposed
    const alreadyWaiting = waiting.get(name)
    if (alreadyWaiting !== undefined) {
      placed()
      await alreadyWaiting.done
      return requireAnswer()
    }
    const { waiter, land } = openWaiter(name, {
      directory: inbox,
      thread: held?.thread ?? sessionId,
      item: held?.item ?? given,
      isNotice: about !== undefined,
    })
    if (held === undefined) flight.isFree = () => withdraw(name, waiter)
    await land(async () => {
      if (held === undefined) await putInbox(inbox, given, name)
    })
    placed()
    if (!running && !ended) void sweep()
    await waiter.done
    requireAnswer()
  }

  let linesPlaced: Promise<void> = Promise.resolve()
  const placeStatusLine = async (directory: string, item: CodexInboxItem): Promise<void> => {
    if (item.retentionGap && item.eventId) {
      return await putGapLine(directory, item.eventId, fitStatusLine(item.content))
    }
    const { line } = item
    if (line !== undefined && line.of !== "listener") {
      await withdrawUnreadLines(directory, line)
      if (line.isOver && !(await hasReadOutage(directory, line))) return
    }
    await putInbox(directory, { ...item, content: fitStatusLine(item.content) })
  }

  return {
    async deliver(item, about) {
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
      const flight: Flight = { isTaken: false, isFree: () => true }
      const identity = itemIdentity(item)
      if (identity !== undefined) flights.set(identity, flight)
      try {
        requireOpen(about)
        await place(item, about, earlier, placed.resolve, flight)
      } catch (error) {
        if (about === undefined || !(error instanceof SessionLeftError)) throw error
        throw new StartupDeferral(error.message)
      } finally {
        placed.resolve()
      }
    },
    async showLine(line) {
      requireOpen()
      const passedOn = options.passOn(line)
      if (passedOn !== undefined) return await passedOn
      const thread = options.sessionId()
      const directory = options.inboxDirectory(thread)
      const name = inboxItemName()
      const item = { ...line, content: fitStatusLine(line.content) }
      const { waiter, land } = openWaiter(name, {
        directory,
        thread,
        item,
        isNotice: false,
      })
      const identity = itemIdentity(item)
      if (identity !== undefined) {
        flights.set(identity, { isTaken: false, isFree: () => withdraw(name, waiter) })
      }
      await land(() => putInbox(directory, item, name))
      await waiter.done
    },
    async takeBack(identity) {
      const flight = flights.get(identity)
      if (flight === undefined) return true
      flight.isTaken = true
      return await flight.isFree()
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
              if (await withdrawWaiting(waiter.directory, name)) {
                waiter.isBack = true
                waiter.reject(
                  new Error("the Codex session's delivery stopped before the message was taken"),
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
