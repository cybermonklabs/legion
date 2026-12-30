import type { Facts } from "./facts";

export function waitUntil({ at, ms }: { readonly at: number; readonly ms: number }): number {
  return at + Math.max(1_000, Math.min(86_400_000, ms));
}

/** @internal No answer and no new connection shortens a wait that the service has named, and the longest one counts. */
export function longestOf(
  waits: Facts["waits"],
  key: string,
  wait: { readonly call: number; readonly at: number; readonly ms: number }
): Facts["waits"] {
  const before = waits.get(key);
  return before !== undefined && waitUntil(before) > waitUntil(wait)
    ? waits
    : new Map(waits).set(key, wait);
}
