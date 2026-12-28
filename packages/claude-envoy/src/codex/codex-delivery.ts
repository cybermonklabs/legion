import { messageFor } from "@legion/envoy-client/errors"
import type { HookTakeState } from "./codex-admission"
import {
  type CodexInboxItem,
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

export interface CodexDeliveryOptions {
  readonly sessionId: () => string
  readonly inboxDirectory: (sessionId: string) => string
  readonly synchronize?: () => Promise<() => boolean>
  readonly queue: (item: CodexInboxItem) => Promise<void>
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
  deliver(item: CodexInboxItem): Promise<void>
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
  readonly item: CodexInboxItem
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
  let inserting: Promise<void> = Promise.resolve()

  const sweepOnce = async (): Promise<void> => {
    const directories = new Set([options.inboxDirectory(options.sessionId())])
    for (const waiter of waiting.values()) directories.add(waiter.directory)
    for (const directory of directories) {
      for (const { name, item } of await takeInbox(directory, "server")) {
        const waiter = waiting.get(name)
        waiting.delete(name)
        try {
          await options.queue({ ...item, content: queuedPrompt(item) })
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

  const check = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      if ((await takenBy(waiter.directory, name)) !== "hook") continue
      const outcome = await hookOutcome(waiter, name)
      if (outcome === undefined || outcome === "running") continue
      if (outcome === "dropped") {
        await returnDropped(waiter.directory, name)
        continue
      }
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

  const insert = async (item: CodexInboxItem) => {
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
    if (!running) {
      await options.queue({ ...item, content: queuedPrompt(item) })
      return
    }
    const sessionId = options.sessionId()
    const directory = options.inboxDirectory(sessionId)
    const name = inboxItemName()
    const written = Promise.withResolvers<void>()
    written.promise.catch(() => undefined)
    const landed = Promise.withResolvers<boolean>()
    waiting.set(name, {
      sessionId,
      directory,
      item,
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
    return { taken: written.promise }
  }

  return {
    async deliver(item) {
      const inserted = inserting.then(() => insert(item))
      inserting = inserted.then(
        () => undefined,
        () => undefined,
      )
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
              const taker = (await withdrawWaiting(waiter.directory, name))
                ? undefined
                : await takenBy(waiter.directory, name)
              if (
                taker === undefined ||
                (taker === "hook" && (await hookOutcome(waiter, name)) !== "handed")
              ) {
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
