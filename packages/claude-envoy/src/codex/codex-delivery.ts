import { CODEX_REFUSAL } from "@legion/envoy-client/codex-dispatch"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type CodexInboxItem,
  fitStatusLine,
  hookTakeState,
  inboxItemName,
  putInbox,
  returnToWaiting,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "./codex-inbox"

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
  readonly inboxDirectory: (sessionId: string) => string
  readonly admission?: () => "admitted" | "refused" | "checking"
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
  readonly directory: string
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
        if (waiter?.managed === true) {
          options.warn(
            `a managed Codex handoff still waits in the server inbox: ${messageFor(error)}`,
          )
          continue
        }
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
        options.warn(
          `a message kept to wait again could not be put back, and the messages after it wait behind it: ${kept}`,
        )
        continue
      }
      const recovered = (await options.recoverManagedHandoffs?.(directory)) ?? []
      const lines = [...recovered, ...(await takeInbox(directory, "server"))]
      for (const [index, { name, item }] of lines.entries()) {
        const handoff = { inbox: directory, entry: name }
        const waiter = waiting.get(name)
        if (waiter?.managed !== true) waiting.delete(name)
        try {
          await options.queue(item, undefined, handoff)
          if (waiter?.managed !== true) waiter?.resolve()
        } catch (error) {
          const failure = error instanceof Error ? error : new Error(messageFor(error))
          const managed =
            index < recovered.length ||
            waiter?.managed === true ||
            (waiter === undefined &&
              (await options.keepManagedHandoff?.(handoff).catch(() => true)) === true)
          if (managed) {
            options.warn(`a waiting message could not be queued: ${failure.message}`)
            continue
          }
          waiter?.reject(failure)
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
        if (stopped) return
        await check().catch((error: unknown) => options.warn(messageFor(error)))
        const admission = options.admission?.()
        if (admission === "refused") {
          for (const [name, waiter] of waiting) {
            if (!(await waiter.landed)) continue
            if ((await withdrawOrConfirm(name, waiter)) === "taken") waiter.resolve()
            else waiter.reject(new Error(CODEX_REFUSAL))
            waiting.delete(name)
          }
          return
        }
        if (stopped || running || ended || admission === "checking") return
        await sweepOnce()
      })
      .catch((error: unknown) => {
        options.warn(`the Codex inbox could not be swept, and will be again: ${messageFor(error)}`)
      })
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

  const wasTaken = async (name: string, waiter: Waiter): Promise<boolean> => {
    if (waiter.managed) {
      return waiter.confirmHookTake !== undefined && (await hookTakeConfirmed(waiter.confirmHookTake))
    }
    return (
      (await takenBy(waiter.directory, name)) === "hook" &&
      (waiter.confirmHookTake === undefined || (await hookTakeConfirmed(waiter.confirmHookTake)))
    )
  }

  const withdrawOrConfirm = async (
    name: string,
    waiter: Waiter,
  ): Promise<"taken" | "withdrawn" | "pending"> => {
    if (await wasTaken(name, waiter)) return "taken"
    const keep =
      waiter.confirmHookTake !== undefined &&
      (await options.keepManagedHandoff?.({ inbox: waiter.directory, entry: name }).catch(() => true)) === true
    const withdrawn = !keep && (await withdrawWaiting(waiter.directory, name))
    if (await wasTaken(name, waiter)) return "taken"
    return withdrawn ? "withdrawn" : "pending"
  }

  const check = async (): Promise<void> => {
    for (const [name, waiter] of [...waiting]) {
      if (!(await wasTaken(name, waiter))) continue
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
    if (options.admission?.() === "refused") throw new Error(CODEX_REFUSAL)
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
      const sessionId = options.sessionId()
      const directory = options.inboxDirectory(sessionId)
      if (item.status === true) {
        await putInbox(directory, { ...item, content: fitStatusLine(item.content) })
        return
      }
      const dispatchMessageId = item.dispatchMessageId
      const take = item.take?.sessionId === sessionId ? item.take : undefined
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
        await options.queue(item, deliveryKey)
        return
      }
      requireOpen()
      if (bindingCurrent !== undefined && !bindingCurrent()) {
        throw new Error("the Codex session changed while preparing its handoff")
      }
      const name = (managed ?? proposed).entry
      const alreadyWaiting = waiting.get(name)
      if (alreadyWaiting !== undefined) return alreadyWaiting.done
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
        directory,
        done: written.promise,
        managed: managed !== undefined,
        confirmHookTake,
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
              const settlement = await withdrawOrConfirm(name, waiter)
              if (settlement === "taken") {
                waiter.resolve()
                return
              }
              if (settlement === "withdrawn" || options.admission?.() === "refused") {
                waiter.reject(
                  new Error("the Codex session's delivery stopped before the message was taken"),
                )
              } else if (waiter.managed || waiter.confirmHookTake !== undefined) {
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
