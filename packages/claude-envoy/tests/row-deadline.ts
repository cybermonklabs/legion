/**
 * A wait of a row that starts a child process, which ends on what the child does and fails by name
 * when that never comes, before the row's hang guard does.
 *
 * `ROW_GUARD_MS` is the default of the files that set `setDefaultTimeout(ROW_GUARD_MS)` and the
 * default guard of `untilTheGuard`, `beforeTheGuard` and `exitBeforeTheGuard`. The slowest measured
 * row took 39.7 s with its whole file on one CPU shared by 200 busy loops. The MCP dial row passes
 * its own `ROW_TIMEOUT_MS` to `untilTheGuard` instead, and the open-asks scan its row's
 * `SCAN_ROW_LIMIT_MS` (`./hook-wait-sites.ts`).
 *
 * These waits give up `NAMED_BEFORE_GUARD_MS` before their guard, counted from `rowStarted`.
 * `beforeTheGuard` names the fact it waited for and what the child wrote. Other waits go through
 * `@legion/test-fixtures/wait`, to the row's deadline (the command's guard, or the row's own by
 * `useRowGuard`), and can still use `collected` to read child output.
 */
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import type { Subprocess } from "bun"

/** The default hang guard of the waits below. */
export const ROW_GUARD_MS = HANG_GUARD_MS
/** How long before the guard a wait here gives up: room for the row's last steps after it and
 *  for its failure to be printed, where Bun's own timeout line would name nothing. */
export const NAMED_BEFORE_GUARD_MS = 5_000

let rowStartedAt = performance.now()

/** Marks the row's start: each file that waits here calls it from a `beforeEach` of its own, since
 *  a hook this shared module registered would take the scope of the first file that imported it. */
export function rowStarted(): void {
  rowStartedAt = performance.now()
}

/** A stream read as it arrives (`collected`). */
export interface Collected {
  /** What the stream has carried so far. */
  readonly text: () => string
  /** Settles with all it carried once the stream ends, or once `cancel` ends the read. */
  readonly ended: Promise<string>
  /** Ends the read where it is, so `ended` settles though a writer still holds the stream. */
  readonly cancel: () => void
}

/** What a stream has carried so far, read as it arrives, so a wait that gives up can say it. */
export function collected(stream: ReadableStream<Uint8Array>): Collected {
  let text = ""
  const decoder = new TextDecoder()
  const reader = stream.getReader()
  const ended = (async () => {
    for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
      text += decoder.decode(chunk.value, { stream: true })
    }
    text += decoder.decode()
    return text
  })()
  // A failed read is `ended`'s to report.
  const cancel = () => void reader.cancel().catch(() => undefined)
  return { text: () => text, ended, cancel }
}

/** The milliseconds left until a wait here gives up, `NAMED_BEFORE_GUARD_MS` before the row's
 *  guard: the deadline to hand a wait that names itself when it gives up (an MCP `connect`'s or
 *  request's `timeout`), so it fails by its own name where Bun's line would name nothing.
 *  `guardMs` is the limit the row states, `ROW_GUARD_MS` unless the row states another, such as
 *  the 600 s of a row that chains whole server steps (`ROW_TIMEOUT_MS`, `./reopen-server.ts`). */
export function untilTheGuard(guardMs: number = ROW_GUARD_MS): number {
  return Math.max(0, rowStartedAt + guardMs - NAMED_BEFORE_GUARD_MS - performance.now())
}

/** Waits for `promise` until `NAMED_BEFORE_GUARD_MS` before the row's guard, `guardMs`
 *  (`ROW_GUARD_MS` unless the row states another), then fails naming `what` and `state()`, after
 *  calling `onLate`. */
export async function beforeTheGuard<T>(
  promise: Promise<T>,
  what: string,
  state: () => string,
  onLate?: () => void,
  guardMs: number = ROW_GUARD_MS,
): Promise<T> {
  const left = untilTheGuard(guardMs)
  const late = Promise.withResolvers<{ readonly late: true }>()
  const timer = setTimeout(() => late.resolve({ late: true }), left)
  try {
    const first = await Promise.race([promise.then((value) => ({ value })), late.promise])
    if ("value" in first) return first.value
    onLate?.()
    throw new Error(
      `${what} had not happened ${guardMs - NAMED_BEFORE_GUARD_MS} ms into the row: ${state()}`,
    )
  } finally {
    clearTimeout(timer)
  }
}

export function exitBeforeTheGuard(
  child: Subprocess,
  what: string,
  wrote: () => string,
): Promise<number> {
  return beforeTheGuard(child.exited, `${what}'s exit`, wrote, () => child.kill("SIGKILL"))
}
