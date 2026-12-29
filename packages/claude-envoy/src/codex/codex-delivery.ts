import { messageFor } from "@legion/envoy-client/errors"
import {
  type HandledIdentity,
  heldAs,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity"
import { StartupDeferral } from "../startup-deferral"
import {
  type CodexInboxItem,
  discardWaiting,
  fitStatusLine,
  forgetHookTakes,
  type HookTake,
  hookTakeState,
  hookTakes,
  inboxItemName,
  itemIdentity,
  putInbox,
  readWaiting,
  retryHookTake,
  returnServerTake,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "./codex-inbox"
import { olderIdentity } from "./codex-older-item"
import type { TakeAnswer } from "./codex-take-rule"

export interface CodexInboxHandoff {
  readonly inbox: string
  readonly entry: string
}

export interface HookHeldItem extends CodexInboxHandoff {
  readonly thread: string
  readonly item: CodexInboxItem
  readonly isSame: boolean
}

export interface HeldMessage {
  readonly thread: string
  readonly item: CodexInboxItem
  readonly takes?: readonly HookTake[] | undefined
}

interface ManagedHandoff extends CodexInboxHandoff {
  readonly item: CodexInboxItem
  readonly stage: boolean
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
  readonly prepareManagedHandoff?:
    | ((
        handoff: CodexInboxHandoff,
        item: CodexInboxItem & { readonly dispatchMessageId: string },
      ) => Promise<ManagedHandoff | undefined>)
    | undefined
  readonly resumeManagedHandoff?:
    | ((inbox: string, card: HandledIdentity) => Promise<ManagedHandoff | undefined>)
    | undefined
  readonly keepManagedHandoff?: ((handoff: CodexInboxHandoff) => Promise<boolean>) | undefined
  readonly managedHandoffTaken?: ((handoff: CodexInboxHandoff) => Promise<boolean>) | undefined
  readonly confirmManagedHandoff?: ((handoff: CodexInboxHandoff) => Promise<void>) | undefined
  readonly returnManagedHandoff?: ((handoff: CodexInboxHandoff) => Promise<void>) | undefined
  readonly recoverManagedHandoffs?:
    | ((
        inbox: string,
      ) => Promise<readonly { readonly name: string; readonly item: CodexInboxItem }[]>)
    | undefined
  readonly synchronize?: () => Promise<() => boolean>
  readonly queue: (
    item: CodexInboxItem,
    deliveryKey?: string,
    handoff?: CodexInboxHandoff,
  ) => Promise<void>
  readonly passOn?: (item: CodexInboxItem) => Promise<void> | undefined
  readonly isWithCodex?: (
    sessionId: string,
    item: CodexInboxItem,
    waits: () => void,
  ) => Promise<boolean>
  readonly heldByHook?: (item: CodexInboxItem) => Promise<HookHeldItem | undefined>
  readonly answer: (current: string, held: HeldMessage) => Promise<TakeAnswer>
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

export interface CodexDelivery {
  deliver(item: CodexInboxItem, deliveryKey?: string): Promise<void>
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

interface Waiter {
  readonly directory: string
  readonly thread: string
  readonly item: CodexInboxItem
  readonly managed: boolean
  readonly landed: Promise<boolean>
  readonly resolve: () => void
  readonly done: Promise<void>
  readonly reject: (error: Error) => void
}

export function createCodexDelivery(options: CodexDeliveryOptions): CodexDelivery {
  const pollMs = options.pollMs ?? WAITING_POLL_MS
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
    const keeping = options.keepManagedHandoff?.(handoff)
    return (await keeping?.catch(() => true)) === true
  }

  const sweepOnce = async (): Promise<void> => {
    const sessionId = options.sessionId()
    const own = options.inboxDirectory(sessionId)
    const directories = new Set([own])
    for (const waiter of waiting.values()) directories.add(waiter.directory)
    for (const directory of directories) {
      const recovered = (await options.recoverManagedHandoffs?.(directory)) ?? []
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
        const item = waiter?.managed === false ? waiter.item : file
        let passedOn: Promise<void> | undefined
        try {
          passedOn = options.passOn?.(item)
        } catch (error) {
          if (!(error instanceof StartupDeferral)) throw error
          // The role can turn unknown between the check that forwarded this line and the take.
          returnServerTake(directory, name)
          continue
        }
        if (waiter?.managed !== true) waiting.delete(name)
        const failed = (error: unknown): void => {
          const failure = error instanceof Error ? error : new Error(messageFor(error))
          if (waiter === undefined || waiter.managed) {
            options.warn(`a waiting message could not be queued: ${failure.message}`)
          } else waiter.reject(failure)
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

  const withdrawOlderCopies = (directory: string, item: CodexInboxItem): Promise<void> => {
    const next = itemIdentity(item)
    if (next === undefined) return Promise.resolve()
    const isKept = async (entry: string): Promise<boolean> => {
      const older = await readWaiting(directory, entry)
      const own =
        older === undefined
          ? undefined
          : (itemIdentity(older) ?? olderIdentity(older, next.sessionId))
      if (own === undefined || !repeats(heldAs(own, STILL_HELD), next, Date.now())) return true
      return await isOwned({ inbox: directory, entry })
    }
    const withdrawn = handing.then(async () => {
      await discardWaiting(directory, isKept)
    })
    handing = withdrawn.catch(() => undefined)
    return withdrawn
  }

  const isManagedTaken = async (handoff: CodexInboxHandoff): Promise<boolean> => {
    try {
      return (await options.managedHandoffTaken?.(handoff)) === true
    } catch (error) {
      options.warn(`could not read the managed Codex hook take: ${messageFor(error)}`)
      return false
    }
  }

  const isSameTake = (left: readonly HookTake[], right: readonly HookTake[]): boolean =>
    left.length === right.length && left.every(({ id }) => right.some((take) => take.id === id))

  const decide = async (name: string, waiter: Waiter): Promise<void> => {
    const { directory, item, managed, thread } = waiter
    forwarded.delete(name)
    const handoff = { inbox: directory, entry: name }
    const settle = async (): Promise<void> => {
      await forgetHookTakes(directory, name)
      if (waiting.delete(name)) waiter.resolve()
    }
    if (managed && (await isManagedTaken(handoff))) return await settle()
    const current = options.sessionId()
    const taker = await takenBy(directory, name)
    if (taker === "server" || (taker === undefined && thread === current)) return
    const takesNow = async (): Promise<readonly HookTake[] | undefined> =>
      (await takenBy(directory, name)) === "hook" ? await hookTakes(directory, name) : undefined
    const takes = taker === "hook" ? await hookTakes(directory, name) : undefined
    const answer = await options.answer(current, { thread, item, takes })
    const now = await takesNow()
    const isUnchanged =
      options.sessionId() === current &&
      (takes === undefined) === (now === undefined) &&
      isSameTake(takes ?? [], now ?? [])
    if (!isUnchanged || answer === "wait") return
    if (answer === "shown") {
      if (managed) await options.confirmManagedHandoff?.(handoff)
      return await settle()
    }
    if (answer === "leave") {
      if (takes !== undefined) await forgetHookTakes(directory, name)
      else if (!(await withdrawWaiting(directory, name))) return
      if (waiting.delete(name)) {
        waiter.reject(
          new Error(
            "the Codex session changed before it took the message; the message stays with its own session",
          ),
        )
      }
      return
    }
    if (takes !== undefined) {
      if (managed) await options.returnManagedHandoff?.(handoff)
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

  const requireOpen = (): void => {
    if (stopped) throw new Error("the Codex session's delivery has stopped")
    if (ended) {
      throw new Error(
        "the Codex session ended; the message is sent again once the session that follows starts",
      )
    }
  }

  const place = async (
    item: CodexInboxItem,
    deliveryKey: string | undefined,
    earlier: Promise<void>,
    placed: () => void,
  ): Promise<void> => {
    const swept = sweeping
    const ready = Promise.race([earlier, halted.promise])
      .then(() => swept)
      .then(() => options.synchronize?.())
    sweeping = ready.then(
      () => undefined,
      () => undefined,
    )
    const bindingCurrent = await ready
    requireOpen()
    if (bindingCurrent !== undefined && !bindingCurrent()) {
      throw new Error(
        "the Codex session changed while its transcript was being read; the message is sent again",
      )
    }
    const passedOn = options.passOn?.(item)
    if (passedOn !== undefined) {
      placed()
      return await passedOn
    }
    const sessionId = options.sessionId()
    const requireSession = (): void => {
      requireOpen()
      if (options.sessionId() !== sessionId) {
        throw new Error("the Codex session changed while a message waited in its queue")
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
    const managed =
      plain && deliveryKey === undefined
        ? await options.prepareManagedHandoff?.(proposed, { ...item, dispatchMessageId })
        : card === undefined
          ? undefined
          : await options.resumeManagedHandoff?.(directory, card)
    if (managed === undefined && deliveryKey === undefined) {
      await withdrawOlderCopies(directory, item)
    }
    const isWithCodex =
      managed === undefined &&
      deliveryKey === undefined &&
      (await options.isWithCodex?.(sessionId, item, () => {
        requireSession()
        placed()
      })) === true
    if (isWithCodex) return
    const held =
      managed === undefined && deliveryKey === undefined
        ? await options.heldByHook?.(item)
        : undefined
    const kept = managed ?? held
    const requireAnswer = (): void => {
      if (held?.isSame === false) {
        throw new StartupDeferral("another copy of this message was with a hook of Codex")
      }
    }
    requireSession()
    if (kept === undefined && !running) await handOver()
    requireOpen()
    if (bindingCurrent !== undefined && !bindingCurrent()) {
      throw new Error("the Codex session changed while preparing its handoff")
    }
    if (kept === undefined && (!running || deliveryKey !== undefined)) {
      await options.queue(item, deliveryKey)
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
      item: held?.item ?? item,
      done: written.promise,
      managed: managed !== undefined,
      landed: landed.promise,
      resolve: written.resolve,
      reject: written.reject,
    })
    try {
      if (
        kept === undefined ||
        (managed?.stage === true && (await hookTakeState(inbox, name)) === undefined)
      ) {
        await putInbox(inbox, managed?.item ?? item, name)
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

  return {
    async deliver(item, deliveryKey) {
      requireOpen()
      if (item.status === true) {
        const directory = options.inboxDirectory(options.sessionId())
        await putInbox(directory, { ...item, content: fitStatusLine(item.content) })
        return
      }
      const placed = Promise.withResolvers<void>()
      const earlier = placing
      placing = placed.promise
      try {
        await place(item, deliveryKey, earlier, placed.resolve)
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
                waiter.managed &&
                (await options.keepManagedHandoff?.(handoff).catch(() => true)) === true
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
