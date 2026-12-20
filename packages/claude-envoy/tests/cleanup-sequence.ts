/**
 * A stop a row registers for its `afterEach`. Each stop chooses on its own how it ends what it
 * started: by its named waits (`settled`, `until`), or, once one of them fails or its fixture has
 * failed, by a kill followed by plain waits only for what that kill makes certain.
 */
export type Stop = () => Promise<void> | void

/**
 * Runs each of `stops`, the last registered first, until none is left, one registered while this
 * runs included, each even after another has failed: a stop left out would leave its processes
 * and servers running into later rows. Then throws as `throwFirst` does.
 *
 * `releaseAll` of `@legion/envoy-client/test/envoy-stack` runs its releases the same way, but
 * names its `AggregateError` `<n> of <what> failed`. A stop's first failure here is often the
 * named failure the row must fail with, so the message stays that failure's own.
 */
export async function runStops(stops: Stop[]): Promise<void> {
  const failures: unknown[] = []
  for (let stop = stops.pop(); stop !== undefined; stop = stops.pop()) {
    try {
      await stop()
    } catch (error) {
      failures.push(error)
    }
  }
  throwFirst(failures)
}

/** Throws the first of `failures` alone, or with each later one behind it in an `AggregateError`
 *  whose message is the first's; returns when there is none. */
export function throwFirst(failures: readonly unknown[]): void {
  const [first] = failures
  if (failures.length === 0) return
  if (failures.length === 1) throw first
  throw new AggregateError(failures, first instanceof Error ? first.message : String(first))
}

/** The pause between `afterKill`'s looks. A SIGKILLed process ends within milliseconds, so the
 *  pause adds little to the stop, and a look that walks every process of /proc runs at most a
 *  hundred times a second. */
const LOOK_PACE_MS = 10

/**
 * Looks with `look` until it returns true, with no deadline: for a stop's kill phase alone, whose
 * `look` reads the end of processes that stop has just killed, so the looks end however late the
 * stop runs. A named wait there, past the row's deadline, would give up at its first look and
 * leave a process the next look would have killed.
 */
export async function afterKill(look: () => boolean): Promise<void> {
  while (!look()) await Bun.sleep(LOOK_PACE_MS)
}
