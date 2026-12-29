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
  fitStatusLine,
  forgetHookTakes,
  type HookTake,
  hookTakeState,
  hookTakes,
  inboxItemName,
  putInbox,
  retryHookTake,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "./codex-inbox"

export interface CodexInboxHandoff {
  readonly inbox: string
  readonly entry: string
}

export interface HookHeldItem extends CodexInboxHandoff {
  readonly thread: string
  readonly item: CodexInboxItem
  readonly isSame: boolean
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
  readonly managedHookTaken?:
    | ((sessionId: string, inbox: string, entry: string) => Promise<boolean>)
    | undefined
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
  readonly isWithCodex?: (
    sessionId: string,
    item: CodexInboxItem,
    waits: () => void,
  ) => Promise<boolean>
  readonly heldByHook?: (item: CodexInboxItem) => Promise<HookHeldItem | undefined>
  readonly hookTaken?:
    | ((
        thread: string,
        item: CodexInboxItem,
        takes: readonly HookTake[],
      ) => Promise<"shown" | "waiting" | "lost">)
    | undefined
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
  readonly confirmHookTake: (() => Promise<boolean>) | undefined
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
  let sweeping: Promise<void> = Promise.resolve()
  let handing: Promise<void> = Promise.resolve()
  let placing: Promise<void> = Promise.resolve()
  const halted = Promise.withResolvers<void>()

  const sweepOnce = async (): Promise<void> => {
    const directories = new Set([options.inboxDirectory(options.sessionId())])
    for (const waiter of waiting.values()) directories.add(waiter.directory)
    for (const directory of directories) {
      const recovered = (await options.recoverManagedHandoffs?.(directory)) ?? []
      for (const { name, item } of [...recovered, ...(await takeInbox(directory, "server"))]) {
        const handoff = { inbox: directory, entry: name }
        const waiter = waiting.get(name)
        if (waiter?.managed !== true) waiting.delete(name)
        try {
          await options.queue(item, undefined, handoff)
          if (waiter?.managed !== true) waiter?.resolve()
        } catch (error) {
          const failure = error instanceof Error ? error : new Error(messageFor(error))
          if (waiter === undefined || waiter.managed) {
            options.warn(`a waiting message could not be queued: ${failure.message}`)
          } else waiter.reject(failure)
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

  const hookTakeConfirmed = async (confirm: () => Promise<boolean>): Promise<boolean> => {
    try {
      return await confirm()
    } catch (error) {
      options.warn(`could not read the managed Codex hook take: ${messageFor(error)}`)
      return false
    }
  }

  const isSameTake = (left: readonly HookTake[], right: readonly HookTake[]): boolean =>
    left.length === right.length && left.every(({ id }) => right.some((take) => take.id === id))

  const check = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      const { confirmHookTake, directory, item, managed, thread } = waiter
      const isConfirmed = async (): Promise<boolean> =>
        confirmHookTake !== undefined && (await hookTakeConfirmed(confirmHookTake))
      let taken = managed && (await isConfirmed())
      if (!taken && (await takenBy(directory, name)) === "hook") {
        const takes = await hookTakes(directory, name)
        const state = (await options.hookTaken?.(thread, item, takes)) ?? "shown"
        if (state === "lost" && isSameTake(takes, await hookTakes(directory, name))) {
          if (managed) await options.returnManagedHandoff?.({ inbox: directory, entry: name })
          else retryHookTake(directory, name)
        }
        if (state !== "shown") continue
        taken = !managed && (confirmHookTake === undefined || (await isConfirmed()))
      }
      if (!taken) continue
      await forgetHookTakes(directory, name)
      if (waiting.delete(name)) waiter.resolve()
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
    const sessionId = options.sessionId()
    const requireSession = (): void => {
      requireOpen()
      if (options.sessionId() !== sessionId) {
        throw new Error("the Codex session changed while a message waited in its queue")
      }
    }
    const directory = options.inboxDirectory(sessionId)
    if (item.status === true) {
      await putInbox(directory, { ...item, content: fitStatusLine(item.content) })
      return
    }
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
    const managedHookTaken = options.managedHookTaken
    const managedTaken = options.managedHandoffTaken
    const confirmHookTake =
      managed !== undefined && managedTaken !== undefined
        ? () => managedTaken(managed)
        : plain && managedHookTaken !== undefined
          ? () => managedHookTaken(sessionId, inbox, name)
          : undefined
    const written = Promise.withResolvers<void>()
    written.promise.catch(() => undefined)
    const landed = Promise.withResolvers<boolean>()
    waiting.set(name, {
      directory: inbox,
      thread: held?.thread ?? sessionId,
      item: held?.item ?? item,
      done: written.promise,
      managed: managed !== undefined,
      confirmHookTake,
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
              const keep =
                waiter.confirmHookTake !== undefined &&
                (await options
                  .keepManagedHandoff?.({ inbox: waiter.directory, entry: name })
                  .catch(() => true)) === true
              if (!keep && (await withdrawWaiting(waiter.directory, name))) {
                waiter.reject(
                  new Error("the Codex session's delivery stopped before the message was taken"),
                )
              } else if (
                waiter.confirmHookTake !== undefined &&
                !(await hookTakeConfirmed(waiter.confirmHookTake))
              ) {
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
