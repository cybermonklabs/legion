import { lastTraversedTo } from "../../lib/page-address";

const KEPT_ENTRIES = 50;

const NEAR_EACH_SIDE = 3;

/** The row the reader left a list from, for one history entry: its id, the ids of the rows nearest
 *  it in the order that takes its place when it goes, and where its top stood in the window. */
export interface KeptRow {
  readonly id: string;
  readonly near: readonly string[];
  readonly top: number;
}

const keptRows = new Map<string, KeptRow>();

/** The rows of a list in the order that takes the place of the row at `at` when it goes: the rows
 *  after it, then the rows before it from the nearest up. */
export function byNearness<T>(order: readonly T[], at: number): T[] {
  return [...order.slice(at + 1), ...order.slice(0, Math.max(at, 0)).reverse()];
}

/** Keeps the row at `at` of the list's row ids for the history entry, with the rows beside it. */
export function keepRow(entry: string, ids: readonly string[], at: number, top: number): void {
  const id = ids[at];
  if (id === undefined) return;
  const from = Math.max(at - NEAR_EACH_SIDE, 0);
  keptRows.delete(entry);
  keptRows.set(entry, {
    id,
    near: byNearness(ids.slice(from, at + NEAR_EACH_SIDE + 1), at - from),
    top,
  });
  for (const old of keptRows.keys()) {
    if (keptRows.size <= KEPT_ENTRIES) break;
    keptRows.delete(old);
  }
}

/** The row kept for the history entry. */
export function keptRowOf(entry: string): KeptRow | undefined {
  return keptRows.get(entry);
}

/** The row kept for the history entry, or the nearest of the rows kept beside it, that `listed`
 *  still holds, when the reader came back to that entry by Back or Forward: where a list that
 *  chooses its own row goes when the row left is gone. */
export function keptRowAmong(entry: string, listed: (id: string) => boolean): string | undefined {
  const kept = entry === lastTraversedTo() ? keptRows.get(entry) : undefined;
  return kept === undefined ? undefined : [kept.id, ...kept.near].find(listed);
}
