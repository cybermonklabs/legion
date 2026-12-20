// The release of what a row started (its server, hub, mod and scratch), shaped so that a release
// never hides the row's own failure: each wait in it ends by the row's deadline
// (`@legion/test-fixtures/wait`), and a release's failure joins the row's error, never replaces it.
import { readFileSync } from "node:fs"
import { messageFor } from "@legion/envoy-client/errors"
import { settled } from "@legion/test-fixtures/wait"

/** One step of a row's release. */
export type Release = () => Promise<unknown>

/** What a wait on a `node:fs/promises` call adds once it gives up: the call takes no signal, so it
 *  goes on in the background. */
export const UNCANCELLABLE = "the call keeps running: node:fs/promises gives it no cancel"

/** Runs each of `releases` in turn, each one even when one before it failed, and answers their
 *  failures. An AggregateError gives its members, so a release made of releases adds no level. */
async function failuresOf(releases: readonly Release[]): Promise<unknown[]> {
  const failures: unknown[] = []
  for (const release of releases) {
    try {
      await release()
    } catch (error) {
      failures.push(...(error instanceof AggregateError ? error.errors : [error]))
    }
  }
  return failures
}

/**
 * The error a row ends with once `releases` have run after its own failure, `error`: `error`
 * itself when every release ran clean, else an AggregateError whose first error and `cause` are
 * `error`, each release's failure after it. Bun prints an aggregate's member errors and not its
 * message (`ownDatabase` in `@legion/test-fixtures/postgres`), so each member names its own step.
 */
export async function afterReleases(
  error: unknown,
  releases: readonly Release[],
): Promise<unknown> {
  const failures = await failuresOf(releases)
  if (failures.length === 0) return error
  // A row error that already carries its releases' failures keeps its own first error and cause.
  const held =
    error instanceof AggregateError && error.cause === error.errors[0] ? error.errors : [error]
  const message = "the row failed, and so did its release"
  return new AggregateError([...held, ...failures], message, { cause: held[0] })
}

/** Runs `releases` after a row that passed: one failure is thrown as it is, several together. */
export async function releaseInTurn(releases: readonly Release[]): Promise<void> {
  const failures = await failuresOf(releases)
  if (failures.length === 1) throw failures[0]
  if (failures.length > 1) throw new AggregateError(failures, `${failures.length} releases failed`)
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
  state?: () => string,
  abandoned?: string,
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
  const state = procFile(pid, "stat", stateOf)
  const wchan = procFile(pid, "wchan", (text) => text.trim())
  return `/proc/${pid}/stat state ${state}; /proc/${pid}/wchan ${wchan}`
}

/** The state field of a /proc/<pid>/stat line: the first after comm, which can hold spaces and
 *  parentheses, so it is read after comm's last ")". */
function stateOf(stat: string): string | undefined {
  return stat.slice(stat.lastIndexOf(")") + 2).split(" ")[0]
}

/** What `read` makes of /proc/<pid>/<file>, or "unreadable" with the reason. */
function procFile(pid: number, file: string, read: (text: string) => string | undefined): string {
  try {
    return read(readFileSync(`/proc/${pid}/${file}`, "utf8")) || "empty"
  } catch (error) {
    return `unreadable (${messageFor(error)})`
  }
}
