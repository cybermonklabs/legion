/**
 * A wait of a row that starts a child process, which ends on what the child does and fails by name
 * when that never comes, before the row's hang guard does.
 *
 * `ROW_GUARD_MS` is the default of the files that set `setDefaultTimeout(ROW_GUARD_MS)` and the
 * default guard of `untilTheGuard`, `beforeTheGuard` and `exitBeforeTheGuard`. The slowest measured
 * row took 39.7 s with its whole file on one CPU shared by 200 busy loops. The open-asks scan
 * row passes its `SCAN_ROW_LIMIT_MS` (`./open-asks-hook.test.ts`) to `untilTheGuard` instead,
 * through `waitSites` (`./hook-wait-sites.ts`).
 *
 * These waits give up `NAMED_BEFORE_GUARD_MS` before their guard, counted from `rowStarted`, and
 * `beforeTheGuard` names the fact it waited for and what the child wrote. In a row on the
 * command's longer guard they would give up inside `ROW_GUARD_MS`, so such a row waits here only
 * for a cleanup after it has failed, as `heldOnTurnRecord` (`./envoy-channel-server.test.ts`)
 * does; any other wait of such a row goes through `@legion/test-fixtures/wait` and ends at the
 * row's deadline, and `collected` still reads child output for it.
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

/** What a stream has carried so far, read as it arrives, so a wait that gives up can say it. */
export function collected(stream: ReadableStream<Uint8Array>): {
  readonly text: () => string
  readonly ended: Promise<string>
} {
  let text = ""
  const decoder = new TextDecoder()
  const ended = (async () => {
    for await (const chunk of stream) text += decoder.decode(chunk, { stream: true })
    text += decoder.decode()
    return text
  })()
  return { text: () => text, ended }
}

/** The milliseconds left until a wait here gives up, `NAMED_BEFORE_GUARD_MS` before `guardMs`
 *  from the row's start: the timeout to hand a step that names itself when it gives up (the timer
 *  of `beforeTheGuard`, a spawn's `timeout`), so it fails by its own name where Bun's line would
 *  name nothing. `guardMs` is `ROW_GUARD_MS` unless the caller names another, such as the
 *  open-asks scan row's `SCAN_ROW_LIMIT_MS` (`./open-asks-hook.test.ts`), which `waitSites`
 *  (`./hook-wait-sites.ts`) passes on. */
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
