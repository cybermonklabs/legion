import { messageFor } from "@legion/envoy-client/errors"
import {
  type CodexInboxItem,
  inboxItemName,
  putInbox,
  returnToWaiting,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "./codex-inbox"

export interface CodexDeliveryOptions {
  readonly sessionId: () => string
  readonly inboxDirectory: (sessionId: string) => string
  readonly synchronize?: () => Promise<() => boolean>
  readonly queue: (item: CodexInboxItem) => Promise<void>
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
  readonly directory: string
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
  const stranded = new Map<string, { readonly name: string; readonly item: CodexInboxItem }[]>()

  const putBack = async (
    directory: string,
    lines: readonly { readonly name: string; readonly item: CodexInboxItem }[],
    failure: Error,
  ): Promise<void> => {
    let back = 0
    for (const line of lines) {
      try {
        await returnToWaiting(directory, line.name)
        back += 1
      } catch (error) {
        const waiter = waiting.get(line.name)
        if (waiter === undefined) {
          options.warn(
            `a waiting message was not queued, nor put back to wait, and is kept to wait again: ${failure.message}; ${messageFor(error)}`,
          )
          stranded.set(directory, [...(stranded.get(directory) ?? []), line])
          continue
        }
        options.warn(
          `a waiting message was not queued, nor put back to wait: ${failure.message}; ${messageFor(error)}`,
        )
        waiting.delete(line.name)
        waiter.reject(new Error(`the message could not wait again: ${messageFor(error)}`))
      }
    }
    if (back > 0) {
      options.warn(
        `a waiting message could not be queued, and ${back} wait again: ${failure.message}`,
      )
    }
  }
  const restore = async (directory: string): Promise<string | undefined> => {
    const lines = stranded.get(directory) ?? []
    for (let line = lines[0]; line !== undefined; line = lines[0]) {
      try {
        await putInbox(directory, line.item, line.name)
      } catch (error) {
        return messageFor(error)
      }
      lines.shift()
    }
    stranded.delete(directory)
    return undefined
  }
  const sweepOnce = async (): Promise<void> => {
    const directories = new Set([options.inboxDirectory(options.sessionId())])
    for (const waiter of waiting.values()) directories.add(waiter.directory)
    for (const directory of stranded.keys()) directories.add(directory)
    for (const directory of directories) {
      const kept = await restore(directory)
      if (kept !== undefined) {
        // A line queued now would reach the session before the kept one.
        options.warn(
          `a message kept to wait again could not be put back, and the messages after it wait behind it: ${kept}`,
        )
        continue
      }
      const lines = await takeInbox(directory, "server")
      for (const [index, { name, item }] of lines.entries()) {
        const waiter = waiting.get(name)
        waiting.delete(name)
        try {
          await options.queue(item)
          waiter?.resolve()
        } catch (error) {
          const failure = error instanceof Error ? error : new Error(messageFor(error))
          waiter?.reject(failure)
          // A later line queued now would reach the session before this one.
          await putBack(directory, lines.slice(waiter === undefined ? index : index + 1), failure)
          break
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

  const check = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      if ((await takenBy(waiter.directory, name)) !== "hook") continue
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
    async deliver(item) {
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
        await options.queue(item)
        return
      }
      const directory = options.inboxDirectory(options.sessionId())
      const name = inboxItemName()
      const written = Promise.withResolvers<void>()
      written.promise.catch(() => undefined)
      const landed = Promise.withResolvers<boolean>()
      waiting.set(name, {
        directory,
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
              } else {
                waiter.resolve()
              }
            }),
          )
        })
        .then(async () => {
          for (const [directory, lines] of [...stranded]) {
            const kept = await restore(directory)
            if (kept === undefined) continue
            stranded.delete(directory)
            options.warn(
              `${lines.length} waiting message(s) that no write waits on could not be put back to wait before the delivery stopped, and are lost: ${kept}`,
            )
          }
        })
    },
  }
}
