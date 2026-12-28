import { messageFor } from "@legion/envoy-client/errors"
import type { HookTakeState } from "./codex-admission"
import {
  type CodexInboxItem,
  fitStatusLine,
  hookTakeState,
  inboxItemName,
  putInbox,
  returnDropped,
  returnUndecided,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "./codex-inbox"
import { dispatchPrompt } from "./codex-message-id"

const queuedPrompt = (item: CodexInboxItem): string =>
  item.dispatchMessageId === undefined
    ? item.content
    : dispatchPrompt(item.dispatchMessageId, item.content)

export interface CodexInboxHandoff {
  readonly inbox: string
  readonly entry: string
}

interface ManagedHandoff extends CodexInboxHandoff {
  readonly item: CodexInboxItem
  readonly stage: boolean
}

export interface CodexDeliveryOptions {
  readonly sessionId: () => string
  readonly takeSessionId?: () => string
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
    | ((
        inbox: string,
        messageId: string,
        eventId: string | undefined,
      ) => Promise<ManagedHandoff | undefined>)
    | undefined
  readonly keepManagedHandoff?: ((handoff: CodexInboxHandoff) => Promise<boolean>) | undefined
  readonly managedHandoffTaken?: ((handoff: CodexInboxHandoff) => Promise<boolean>) | undefined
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
  readonly hookTake: (
    sessionId: string,
    messageId: string,
    line: string,
  ) => HookTakeState | undefined
  readonly nativeRow: (sessionId: string, messageId: string) => Promise<boolean>
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

export interface CodexDelivery {
  deliver(item: CodexInboxItem, deliveryKey?: string): Promise<void>
  turnStarted(): void
  turnEnded(): Promise<void>
  sessionEnded(): void
  sessionResumed(): Promise<void>
  rebind(ended?: boolean): Promise<void>
  turnRunning(): boolean
  stop(): Promise<void>
}

const WAITING_POLL_MS = 250

interface Waiter {
  readonly sessionId: string
  readonly directory: string
  readonly confirmHookTake: (() => Promise<boolean>) | undefined
  readonly managed: boolean
  readonly item: CodexInboxItem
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
  let inserting: Promise<void> = Promise.resolve()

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
          await options.queue({ ...item, content: queuedPrompt(item) }, undefined, handoff)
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
  const sweep = (): Promise<void> => {
    if (stopped) return sweeping
    sweeping = sweeping
      .then(async () => {
        if (stopped) return
        await returnLeft().catch((error: unknown) =>
          options.warn(
            `a line a hook left undecided could not be returned, and will be again: ${messageFor(error)}`,
          ),
        )
        await check().catch((error: unknown) => options.warn(messageFor(error)))
        if (stopped || running || ended) return
        await sweepOnce()
      })
      .catch((error: unknown) => {
        options.warn(`the Codex inbox could not be swept, and will be again: ${messageFor(error)}`)
      })
    return sweeping
  }

  const returnLeft = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      if (waiter.managed || waiter.confirmHookTake !== undefined) continue
      await returnUndecided(waiter.directory, name, (messageId) =>
        options.nativeRow(waiter.sessionId, messageId),
      )
    }
  }

  const hookOutcome = async (waiter: Waiter, name: string): Promise<HookTakeState | undefined> => {
    const messageId = waiter.item.dispatchMessageId
    if (messageId === undefined) return "handed"
    try {
      const state = options.hookTake(waiter.sessionId, messageId, name) ?? "handed"
      if (state !== "dropped") return state
      return (await options.nativeRow(waiter.sessionId, messageId)) ? "handed" : "dropped"
    } catch (error) {
      options.warn(
        `whether a hook handed Codex message ${messageId} is not yet known, and is read again at the next sweep: ${messageFor(error)}`,
      )
      return undefined
    }
  }

  const hookTakeConfirmed = async (confirm: () => Promise<boolean>): Promise<boolean> => {
    try {
      return await confirm()
    } catch (error) {
      options.warn(`could not read the managed Codex hook take: ${messageFor(error)}`)
      return false
    }
  }

  const check = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      if (!waiter.managed && waiter.confirmHookTake === undefined) {
        if ((await takenBy(waiter.directory, name)) !== "hook") continue
        const outcome = await hookOutcome(waiter, name)
        if (outcome === undefined || outcome === "running") continue
        if (outcome === "dropped") {
          await returnDropped(waiter.directory, name)
          continue
        }
      }
      const taken = waiter.managed
        ? waiter.confirmHookTake !== undefined && (await hookTakeConfirmed(waiter.confirmHookTake))
        : (await takenBy(waiter.directory, name)) === "hook" &&
          (waiter.confirmHookTake === undefined ||
            (await hookTakeConfirmed(waiter.confirmHookTake)))
      if (!taken) continue
      if (!waiting.delete(name)) continue
      waiter.resolve()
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

  const insert = async (item: CodexInboxItem, deliveryKey?: string) => {
      requireOpen()
      const ready = sweeping.then(() => options.synchronize?.())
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
      const directory = options.inboxDirectory(sessionId)
      if (item.status === true) {
        await putInbox(directory, { ...item, content: fitStatusLine(item.content) })
        return
      }
      const dispatchMessageId = item.dispatchMessageId
      const take = item.take?.sessionId === (options.takeSessionId?.() ?? sessionId) ? item.take : undefined
      const plain = dispatchMessageId !== undefined && take?.messageId === dispatchMessageId
      // Text rendering can omit the card's transcript ID while retaining the verified take.
      const cardMessageId =
        item.cardDispatchMessageId ??
        (dispatchMessageId === undefined ? take?.messageId : undefined)
      const proposed = { inbox: directory, entry: inboxItemName() }
      const managed =
        plain && deliveryKey === undefined
          ? await options.prepareManagedHandoff?.(proposed, { ...item, dispatchMessageId })
          : cardMessageId !== undefined && take?.messageId === cardMessageId
            ? await options.resumeManagedHandoff?.(directory, cardMessageId, item.eventId)
            : undefined
      if (managed === undefined && (!running || deliveryKey !== undefined)) {
        await options.queue({ ...item, content: queuedPrompt(item) }, deliveryKey)
        return
      }
      requireOpen()
      if (bindingCurrent !== undefined && !bindingCurrent()) {
        throw new Error("the Codex session changed while preparing its handoff")
      }
      const name = (managed ?? proposed).entry
      const alreadyWaiting = waiting.get(name)
      if (alreadyWaiting !== undefined) return { taken: alreadyWaiting.done }
      const managedHookTaken = options.managedHookTaken
      const managedTaken = options.managedHandoffTaken
      const confirmHookTake =
        managed !== undefined && managedTaken !== undefined
          ? () => managedTaken(managed)
          : plain && managedHookTaken !== undefined
            ? () => managedHookTaken(sessionId, directory, name)
            : undefined
      const written = Promise.withResolvers<void>()
      written.promise.catch(() => undefined)
      const landed = Promise.withResolvers<boolean>()
      waiting.set(name, {
        sessionId,
        directory,
        done: written.promise,
        managed: managed !== undefined,
        confirmHookTake,
        item,
        landed: landed.promise,
        resolve: written.resolve,
        reject: written.reject,
      })
      try {
        if (
          managed === undefined ||
          (managed.stage && (await hookTakeState(directory, name)) === undefined)
        ) {
          await putInbox(directory, managed?.item ?? item, name)
        }
        landed.resolve(true)
      } catch (error) {
        landed.resolve(false)
        waiting.delete(name)
        throw error
      }
      if (!running && !ended) void sweep()
      return { taken: written.promise }
  }

  return {
    async deliver(item, deliveryKey) {
      const inserted = inserting.then(() => insert(item, deliveryKey))
      inserting = inserted.then(() => undefined, () => undefined)
      await (await inserted)?.taken
    },
    turnStarted() {
      running = true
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
      clearInterval(timer)
      return sweeping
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
              const withdrawn = !keep && (await withdrawWaiting(waiter.directory, name))
              const unmanaged = !waiter.managed && waiter.confirmHookTake === undefined
              const taker = !withdrawn && unmanaged ? await takenBy(waiter.directory, name) : undefined
              if (withdrawn || (unmanaged && (taker === undefined || (taker === "hook" && (await hookOutcome(waiter, name)) !== "handed")))) {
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
