import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import type { Subprocess } from "bun"

export const ROW_GUARD_MS = HANG_GUARD_MS
export const NAMED_BEFORE_GUARD_MS = 5_000

let rowStartedAt = performance.now()

export function rowStarted(): void {
  rowStartedAt = performance.now()
}

export interface Collected {
  readonly text: () => string
  readonly ended: Promise<string>
  readonly cancel: () => void
}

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
  const cancel = () => void reader.cancel().catch(() => undefined)
  return { text: () => text, ended, cancel }
}

export function untilTheGuard(guardMs: number = ROW_GUARD_MS): number {
  return Math.max(0, rowStartedAt + guardMs - NAMED_BEFORE_GUARD_MS - performance.now())
}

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
