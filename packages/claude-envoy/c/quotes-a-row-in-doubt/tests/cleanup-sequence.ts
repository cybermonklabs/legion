export type Stop = () => Promise<void> | void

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

export async function afterKill(look: () => boolean): Promise<void> {
  while (!look()) await Bun.sleep(LOOK_PACE_MS)
}
