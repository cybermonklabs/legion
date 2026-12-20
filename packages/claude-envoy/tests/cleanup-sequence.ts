import { readFileSync } from "node:fs"

/**
 * A stop a row registers for its `afterEach`. Each stop chooses on its own how it ends what it
 * started: by its named waits (`settled`, `until`), or, once one of them fails or its fixture has
 * failed, by a kill followed by plain waits only for what that kill makes certain.
 */
export type Stop = () => Promise<void> | void

/**
 * Runs each of `stops`, the last registered first, until none is left, one registered while this
 * runs included, each even after another has failed: a stop left out would leave its processes
 * and servers running into later rows. Throws the first failure alone, or with each later one
 * behind it in an `AggregateError` whose message is the first's (`throwFirst`).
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

/** The pace of `afterKill`'s looks: the pace `until` of `@legion/test-fixtures/wait` asks at. */
const LOOK_PACE_MS = 10

/**
 * Looks with `look` until it returns true, with no deadline: for a stop's kill phase alone, whose
 * `look` reads the end of processes that stop has just killed, so the looks end however late the
 * stop runs. A named wait there, past the row's deadline, would give up at its first look and
 * leave a process the next look would have killed. Its looks come at `until`'s pace, since each
 * may read every process's command line.
 */
export async function afterKill(look: () => boolean): Promise<void> {
  while (!look()) await Bun.sleep(LOOK_PACE_MS)
}

/** A process by its pid and its start (`/proc/<pid>/stat`), so that a later process that took the
 *  pid is never taken for it. */
export interface Owned {
  readonly pid: number
  readonly start: string
}

/** Process `pid`'s state (`S`, `R`, `Z`...), process group and start, from `/proc/<pid>/stat`;
 *  undefined once it is gone. */
export function procStat(
  pid: number,
): { readonly state: string; readonly group: number; readonly start: string } | undefined {
  let stat: string
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8")
  } catch {
    return undefined
  }
  // "pid (comm) state ppid pgrp ...": comm can hold spaces and parentheses, so the fields are read
  // after its last ")". The start is field 22, the 20th after comm.
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ")
  return { state: fields[0] ?? "", group: Number(fields[2]), start: fields[19] ?? "" }
}

/** Process `pid` with its start read now, as the one element, or none once it is gone. */
export function ownedNow(pid: number): Owned[] {
  const start = procStat(pid)?.start
  return start === undefined ? [] : [{ pid, start }]
}

/** Whether `owned` still runs: its pid names it still, and it is no zombie. */
export function runs(owned: Owned): boolean {
  const stat = procStat(owned.pid)
  return stat !== undefined && stat.start === owned.start && stat.state !== "Z"
}

/** Sends SIGKILL to `owned` if its pid still names it. */
export function killProcess(owned: Owned): void {
  if (procStat(owned.pid)?.start !== owned.start) return
  try {
    process.kill(owned.pid, "SIGKILL")
  } catch {
    // It ended between the look and the kill.
  }
}
