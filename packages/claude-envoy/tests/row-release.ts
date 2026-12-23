// The release of what a row started (its server, hub, mod and scratch), which runs after the row's
// body has ended (`rowReleases`), so that a release's failure never takes the place of the row's
// own.
import { afterAll, afterEach } from "bun:test"
import { readFileSync } from "node:fs"
import { messageFor } from "@legion/envoy-client/errors"
import { parseProcStat } from "@legion/test-fixtures/process-end"
import { settled } from "@legion/test-fixtures/wait"

/** One step of a row's release. */
export type Release = () => Promise<void>

/** What a wait on a `node:fs/promises` call adds once it gives up: the call takes no signal, so it
 *  goes on in the background. */
export const UNCANCELLABLE = "the call keeps running: node:fs/promises gives it no cancel"

/** What `rowReleases`' hook holds for `reportReleaseFailures`' hooks: the running row's release
 *  failure, and those of earlier rows whose report a failure of a hook between the two skipped. */
interface Held {
  readonly row: unknown[]
  readonly skipped: unknown[]
}

const held = new WeakMap<Release[], Held>()

/**
 * The list each row of the calling file adds its releases to, each as soon as what it releases
 * exists, and the `afterEach` that runs them through `releaseTogether`. Call it at the file's
 * module scope above every other hook of the file: the row-deadline preload marks the end of a
 * row's body right before the first `afterEach` alone, so only a wait there counts from the row's
 * end, and a wait in a later one has lost the time the hooks before it took
 * (`@legion/test-fixtures/row-deadline`). A release's failure is thrown there, unless the file
 * hands the list to `reportReleaseFailures`.
 */
export function rowReleases(): Release[] {
  const releases: Release[] = []
  afterEach(async () => {
    const report = held.get(releases)
    if (report !== undefined) report.skipped.push(...report.row.splice(0))
    try {
      await releaseTogether(releases)
    } catch (error) {
      if (report === undefined) throw error
      report.row.push(error)
    }
  }, 150_000)
  return releases
}

/**
 * Starts every release `releases` holds at once, the last added first, and empties the list. Each
 * waits on its own fact until the row's deadline: one after another, a release whose fact never
 * came (a server that does not exit) would use the whole window and leave each release after it
 * a timer of 0 ms to race, which a loaded machine loses. Once all have ended, a failure is thrown
 * as it is, and several as an `AggregateError`, the last added first, named `<n> of the row's
 * releases failed`.
 */
export async function releaseTogether(releases: Release[]): Promise<void> {
  const ended = await Promise.allSettled(
    releases
      .splice(0)
      .reverse()
      .map(async (release) => release()),
  )
  const failures = ended.flatMap((end) => (end.status === "rejected" ? [end.reason] : []))
  if (failures.length === 1) throw failures[0]
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} of the row's releases failed`)
  }
}

/**
 * For a file whose `rowReleases` hook is followed by other `afterEach` hooks: that hook then holds
 * a release's failure, and the `afterEach` registered here throws it, as the row's error after the
 * row's own. Call it below every other `afterEach` of the file: measured on Bun 1.4.4, no later
 * `afterEach` of a row runs once one throws, so a failure thrown at the releases would skip the
 * row's other cleanups. The `afterAll` registered here throws each failure whose report a failure
 * of a hook between the two skipped.
 */
export function reportReleaseFailures(releases: Release[]): void {
  const report: Held = { row: [], skipped: [] }
  held.set(releases, report)
  afterEach(() => {
    const failures = report.row.splice(0)
    if (failures.length > 0) throw failures[0]
  }, 150_000)
  afterAll(() => {
    const lost = [...report.skipped.splice(0), ...report.row.splice(0)]
    if (lost.length > 0) {
      throw new AggregateError(lost, "release failures whose report a failed afterEach skipped")
    }
  }, 150_000)
}

/** What `settledNaming` adds to its failures. */
interface Naming {
  /** Read at the failure and named after it, such as a server's state. */
  readonly state?: () => string
  /** Added where `settled` gave up, for a call that nothing cancels (`UNCANCELLABLE`). */
  readonly abandoned?: string
}

/**
 * `promise`'s value, waited on until the row's deadline (`settled`). A give-up names `what`, as
 * `settled` does, and so does the promise's own failure; each ends with what `state` reports then,
 * where one is given. A call this stops waiting for keeps running: nothing here cancels it, and a
 * give-up says so with `abandoned`, where one is given; a failure of the call itself, which ended
 * it, does not.
 */
export async function settledNaming<T>(
  what: string,
  promise: Promise<T>,
  { state, abandoned }: Naming = {},
): Promise<T> {
  const tail = (): string => (state === undefined ? "" : `; ${state()}`)
  // A value either way, so that the call's own failure is told apart from settled giving up.
  const outcome = promise.then(
    (value) => ({ value }),
    (error: unknown) => ({ error }),
  )
  const ended = await settled(what, outcome).catch((error: unknown) => {
    const left = abandoned === undefined ? "" : `; ${abandoned}`
    throw new Error(`${messageFor(error)}${left}${tail()}`, { cause: error })
  })
  if ("error" in ended) {
    throw new Error(`${what} failed: ${messageFor(ended.error)}${tail()}`, { cause: ended.error })
  }
  return ended.value
}

/**
 * What /proc says of process `pid` now: its state, from /proc/<pid>/stat (`D` is a sleep that
 * SIGKILL ends only once its I/O returns), and the kernel function it sleeps in, from
 * /proc/<pid>/wchan, each "unreadable" with the reason where this host gives none.
 */
export function processState(pid: number): string {
  const state = procFile(pid, "stat", (text) => parseProcStat(text).state)
  const wchan = procFile(pid, "wchan", (text) => text.trim())
  return `/proc/${pid}/stat state ${state}; /proc/${pid}/wchan ${wchan}`
}

/** What `read` makes of /proc/<pid>/<file>, or "unreadable" with the reason. */
function procFile(pid: number, file: string, read: (text: string) => string): string {
  try {
    return read(readFileSync(`/proc/${pid}/${file}`, "utf8")) || "empty"
  } catch (error) {
    return `unreadable (${messageFor(error)})`
  }
}
