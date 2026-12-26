import { messageFor } from "@legion/envoy-client/errors"
import { readTakenMessages, type TakenMessage } from "../taken-messages"
import {
  type CodexInboxItem,
  inboxItemName,
  putInbox,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "./codex-inbox"

export interface CodexDeliveryOptions {
  readonly sessionId: () => string
  readonly inboxDirectory: (sessionId: string) => string
  readonly managedHookTakeStateDirectory?: string | undefined
  readonly synchronize?: () => Promise<() => boolean>
  readonly queue: (item: CodexInboxItem, deliveryKey?: string) => Promise<void>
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

interface ManagedHookTake extends TakenMessage {
  readonly stateDirectory: string
}

interface Waiter {
  readonly directory: string
  readonly managedHookTake: ManagedHookTake | undefined
  readonly landed: Promise<boolean>
  readonly resolve: () => void
  readonly reject: (error: Error) => void
}

export function createCodexDelivery(options: CodexDeliveryOptions): CodexDelivery {
  const pollMs = options.pollMs ?? WAITING_POLL_MS
  let running = false
  let stopped = false
  let ended = false
  const waiting = new Map<string, Waiter>()
  let sweeping: Promise<void> = Promise.resolve()

  const sweepOnce = async (): Promise<void> => {
    const directories = new Set([options.inboxDirectory(options.sessionId())])
    for (const waiter of waiting.values()) directories.add(waiter.directory)
    for (const directory of directories) {
      for (const { name, item } of await takeInbox(directory, "server")) {
        const waiter = waiting.get(name)
        waiting.delete(name)
        try {
          await options.queue(item)
          waiter?.resolve()
        } catch (error) {
          const failure = error instanceof Error ? error : new Error(messageFor(error))
          if (waiter === undefined) {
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
        await check().catch((error: unknown) => options.warn(messageFor(error)))
        if (stopped || running || ended) return
        await sweepOnce()
      })
      .catch((error: unknown) => {
        options.warn(`the Codex inbox could not be swept, and will be again: ${messageFor(error)}`)
      })
    return sweeping
  }

  const hookTakeConfirmed = async (receipt: ManagedHookTake): Promise<boolean> => {
    try {
      const taken = await readTakenMessages(
        receipt.stateDirectory,
        receipt.sessionId,
        new Set([receipt.messageId]),
      )
      return taken.has(receipt.messageId)
    } catch (error) {
      options.warn(`could not read the managed Codex hook take: ${messageFor(error)}`)
      return false
    }
  }

  const check = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      if ((await takenBy(waiter.directory, name)) !== "hook") continue
      if (waiter.managedHookTake !== undefined && !(await hookTakeConfirmed(waiter.managedHookTake)))
        continue
      if (!waiting.delete(name)) continue
      waiter.resolve()
    }
  }
  const timer = setInterval(() => {
    if (waiting.size === 0) return
    void sweep()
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

  return {
    async deliver(item, deliveryKey) {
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
      if (!running || deliveryKey !== undefined) {
        await options.queue(item, deliveryKey)
        return
      }
      const sessionId = options.sessionId()
      const directory = options.inboxDirectory(sessionId)
      const stateDirectory = options.managedHookTakeStateDirectory
      const managedHookTake =
        stateDirectory !== undefined &&
        item.dispatchMessageId !== undefined &&
        item.take?.sessionId === sessionId &&
        item.take.messageId === item.dispatchMessageId
          ? { stateDirectory, sessionId, messageId: item.dispatchMessageId }
          : undefined
      const name = inboxItemName()
      const written = Promise.withResolvers<void>()
      written.promise.catch(() => undefined)
      const landed = Promise.withResolvers<boolean>()
      waiting.set(name, {
        directory,
        managedHookTake,
        landed: landed.promise,
        resolve: written.resolve,
        reject: written.reject,
      })
      try {
        await putInbox(directory, item, name)
        landed.resolve(true)
      } catch (error) {
        landed.resolve(false)
        waiting.delete(name)
        throw error
      }
      if (!running && !ended) void sweep()
      await written.promise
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
              if (await withdrawWaiting(waiter.directory, name)) {
                waiter.reject(
                  new Error("the Codex session's delivery stopped before the message was taken"),
                )
              } else if (
                waiter.managedHookTake !== undefined && !(await hookTakeConfirmed(waiter.managedHookTake))
              ) {
                waiter.reject(
                  new Error("the Codex session's delivery stopped before the hook's take was confirmed"),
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
