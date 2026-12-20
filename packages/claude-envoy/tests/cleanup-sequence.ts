import * as wait from "@legion/test-fixtures/wait"

/**
 * The waits of one `afterEach`'s stops, which share the hook's deadline. Each waits by name
 * (`settled`, `until`) until one gives up or its promise rejects, and that first failure is kept.
 * Past the deadline a named wait would give up at once, and its error would stand in for the
 * first: so from then on each wait ends with what it waits for, and each later failure is kept
 * behind the first. No wait throws, so no failure skips a later step of a stop.
 */
export interface CleanupSequence {
  /** Whether a wait of the sequence, or a stop before this one, has failed. */
  readonly failed: boolean
  /** Waits for `promise`: by name while nothing has failed, else until it settles. A failure is
   *  kept with `state()`, if given, after its message. */
  settled(what: string, promise: PromiseLike<unknown>, state?: () => string): Promise<void>
  /** Waits until `probe` holds: by name while nothing has failed, else reading `probe` again at
   *  each turn of the event loop. A failure is kept with `state()`, if given, after its message. */
  until(what: string, probe: () => boolean, state?: () => string): Promise<void>
}

/** A stop a row registers for its `afterEach`; one with no wait ignores the sequence. */
export type Stop = (cleanup: CleanupSequence) => Promise<void> | void

/**
 * Runs and empties `stops`, the last registered first, each one even after another has failed: a
 * stop left out would leave its processes and servers running into later rows. A stop that throws
 * fails the sequence as a wait does. Throws the first failure alone, or with each later one behind
 * it in an `AggregateError` whose message is the first's.
 */
export async function runStops(stops: Stop[]): Promise<void> {
  const failures: unknown[] = []
  const keep = (error: unknown, state?: () => string): void => {
    if (state === undefined) failures.push(error)
    else {
      const message = error instanceof Error ? error.message : String(error)
      failures.push(new Error(`${message}; ${state()}`, { cause: error }))
    }
  }
  const cleanup: CleanupSequence = {
    get failed() {
      return failures.length > 0
    },
    async settled(what, promise, state) {
      try {
        if (failures.length === 0) await wait.settled(what, promise)
        else await promise
      } catch (error) {
        keep(error, state)
      }
    },
    async until(what, probe, state) {
      try {
        if (failures.length === 0) await wait.until(what, probe)
        else {
          while (!probe()) {
            const turn = Promise.withResolvers<void>()
            setImmediate(turn.resolve)
            await turn.promise
          }
        }
      } catch (error) {
        keep(error, state)
      }
    },
  }
  for (const stop of stops.splice(0).reverse()) {
    try {
      await stop(cleanup)
    } catch (error) {
      keep(error)
    }
  }
  const [first] = failures
  if (failures.length === 0) return
  if (failures.length === 1) throw first
  throw new AggregateError(failures, first instanceof Error ? first.message : String(first))
}
