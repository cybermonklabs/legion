export type Stop = () => Promise<void> | void

/**
 * Not envoy-client's `releaseAll`, though the loop is the same: when two or more stops fail,
 * `releaseAll` throws `<n> of <what> failed`, and this keeps the first failure's own message,
 * so the wait that gave up still names its fact.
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

export function stopEach(stops: readonly (() => void)[], failures: unknown[]): void {
  for (const stop of stops) {
    try {
      stop()
    } catch (error) {
      failures.push(error)
    }
  }
}

export function throwFirst(failures: readonly unknown[]): void {
  const [first] = failures
  if (failures.length === 0) return
  if (failures.length === 1) throw first
  throw new AggregateError(failures, first instanceof Error ? first.message : String(first))
}

const LOOK_PACE_MS = 10

/**
 * Has no deadline: it is only for a stop's kill phase, whose `look` reads the end of processes
 * that stop has just killed. A named wait there, past the row's deadline, would give up at its
 * first look and leave running a process the next look would have killed.
 */
export async function afterKill(look: () => boolean): Promise<void> {
  while (!look()) await Bun.sleep(LOOK_PACE_MS)
}
