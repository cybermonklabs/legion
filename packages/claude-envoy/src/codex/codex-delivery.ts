import { messageFor } from "@legion/envoy-client/errors"
import {
  type CodexInboxItem,
  inboxItemName,
  putInbox,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "./codex-inbox"

/**
 * Puts a line into a Codex session's conversation.
 *
 * Codex has no call that writes into a running conversation, so a line takes one of two ways in:
 *
 * - While the session is idle, `codex queue`, which the Codex terminal takes as a new turn a few
 *   seconds later.
 * - While a turn runs, the plugin's inbox (`./codex-inbox`): the `PostToolUse` hook hands it to
 *   the model at the turn's next tool call, and when the turn ends with it still waiting, this
 *   hands it to `codex queue` for the next turn. A Claude Code session reads a line that arrives
 *   mid-turn at the same point, its next request, or after the turn.
 *
 * Whether a turn runs is what the session's transcript last said (`turnStarted`, `turnEnded`,
 * from `./codex-transcript`). A write resolves once the line is in the session - Codex stored
 * it in its queue, or the hook took it into the turn - and rejects when `codex queue` failed, so
 * the Envoy frame it carries is not answered and the listener sends it again.
 *
 * Every write settles, because the session's frames are written one behind another and one that
 * never settled would hold back every later one: a write's waiter is in place before its line can
 * be seen, so whatever takes the line, a sweep or the hook, finds the write to settle; a line the
 * hook did not take is queued at the turn's end, and, while no turn runs, by a sweep every
 * `pollMs`; a sweep looks at the inbox of every session a line still waits in, so a `/new` that
 * moves the session to another id while a line waits for the old one queues it for the new one;
 * and a sweep that fails is logged and tried again rather than ending the ones after it.
 */
export interface CodexDeliveryOptions {
  readonly sessionId: () => string
  readonly inboxDirectory: (sessionId: string) => string
  /** Refreshes turn state behind prior sweeps and returns a synchronous check that its binding
   *  still owns that state when the delivery resumes to classify and choose its target. */
  readonly synchronize?: () => Promise<() => boolean>
  /** `codex queue` for the session the process runs now, handed the whole message, so that it
   *  keeps what it handed Codex for the transcript reader (`recordQueued`, `./codex-inbox`). */
  readonly queue: (item: CodexInboxItem) => Promise<void>
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

export interface CodexDelivery {
  deliver(item: CodexInboxItem): Promise<void>
  turnStarted(): void
  turnEnded(): Promise<void>
  /** The session ended (`SessionEnd`, which Codex runs when it unloads the thread,
   *  `thread_unload_delay` after it is idle with no subscriber, 60 s by default, or at exit): every
   *  write from now is refused, so its Envoy frame stays unanswered and is sent again, until
   *  `rebind` names a session that has not ended or `sessionResumed` says this one runs again. */
  sessionEnded(): void
  sessionResumed(): Promise<void>
  rebind(ended?: boolean): Promise<void>
  turnRunning(): boolean
  stop(): Promise<void>
}

const WAITING_POLL_MS = 250

interface Waiter {
  readonly directory: string
  /** Whether the line's file is in place: false when writing it failed, and the write then rejects
   *  with that failure itself. */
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
  /** Sweeps and delivery reads take turns here; a new card cannot land inside an older sweep. */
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
    // Once stop() has run, every line left is stop()'s to withdraw or find taken: a sweep that
    // queued one now would leave stop() a line it cannot withdraw and whose queueing it never saw.
    if (stopped) return sweeping
    sweeping = sweeping
      .then(async () => {
        await check().catch((error: unknown) => options.warn(messageFor(error)))
        // A replayed end may be followed by a newer start before this sweep gets its turn.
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
      // Reserve the read's place synchronously, before it can replay an end that asks for a
      // sweep. Older sweeps finish first; sweeps requested by the read run after classification
      // and check whether its newest turn is still running. Do not hold this chain on the write:
      // an end or stop must be able to take a card even while putInbox is still returning.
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
      // A status line asks nothing of the model, so it starts no turn: it waits in the inbox for
      // the hook, which hands it over at the next tool call, and no sweep queues it. Its write is
      // done once the line is in place, with no waiter: nothing but a tool call takes it, which
      // can be hours away, and the session's later frames are written behind this one. A line
      // left when this server stops is removed by the next one (`discardWaiting`).
      if (item.status === true) {
        await putInbox(options.inboxDirectory(options.sessionId()), item)
        return
      }
      if (!running) {
        await options.queue(item)
        return
      }
      const directory = options.inboxDirectory(options.sessionId())
      // The waiter is in place before the write of its line starts. A waiter registered only once
      // the write returned missed a sweep or a stop() that came between: the sweep queued the line
      // with no write to settle, or stop() did not see it, and the write never settled.
      const name = inboxItemName()
      const written = Promise.withResolvers<void>()
      // A sweep can settle the write before putInbox returns; the write is awaited below.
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
      // The turn may have ended while the line was being written, after its sweep ran. A session
      // that ended meanwhile gets the line once it runs again, as the poll waits for that too.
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
      // A refused write leaves its Envoy frame unanswered, so Envoy sends it again. Each line is
      // withdrawn before its write is refused, so the hook cannot deliver it as well; a line the
      // hook took first was delivered, and its write resolves. A sweep that already started
      // settles the writes of the lines it takes, so stop() takes what is left only once it ends.
      return sweeping
        .then(() => {
          const left = [...waiting]
          waiting.clear()
          return Promise.all(
            left.map(async ([name, waiter]) => {
              // A write whose line never landed rejects with its own failure.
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
        .then(() => undefined)
    },
  }
}
