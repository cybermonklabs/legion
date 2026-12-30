import type { HandoffSummary } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { type InboxListRow, rowId } from "../inbox/list-row";

export interface HandoffRow {
  readonly kind: "handoff";
  readonly handoff: HandoffSummary;
}

export type ThreadsRow = InboxListRow | HandoffRow;

export function handoffTitle({
  phase,
  version,
}: Pick<HandoffSummary, "phase" | "version">): string {
  const words = phase.replaceAll("-", " ");
  return `${words.charAt(0).toUpperCase()}${words.slice(1)} handoff, version ${version}`;
}

export function handoffRowId(handoff: Pick<HandoffSummary, "id">): string {
  return `handoff:${handoff.id}`;
}

export function threadsRowId(row: ThreadsRow): string {
  return row.kind === "handoff" ? handoffRowId(row.handoff) : rowId(row);
}

export function handoffSearchHaystack(handoff: HandoffSummary): string {
  const { author } = handoff;
  const parts: (string | null | undefined)[] = [handoffTitle(handoff), handoff.phase, author.id];
  if (author.kind === "session") parts.push(author.origin?.session_title, author.owner);
  return parts.filter(Boolean).join(" ").toLowerCase();
}

export function placeHandoffs<T, H>(
  entries: readonly T[],
  at: (entry: T) => string,
  handoffs: readonly HandoffSummary[],
  boundary: string | undefined,
  entryOf: (handoff: HandoffSummary) => H
): (T | H)[] {
  const drawn = handoffs
    .filter(
      (handoff) => boundary === undefined || compareTimestamps(handoff.created_at, boundary) >= 0
    )
    .sort(
      (one, two) =>
        compareTimestamps(two.created_at, one.created_at) || one.id.localeCompare(two.id)
    );
  const placed: (T | H)[] = [];
  let next = 0;
  for (const entry of entries) {
    while (next < drawn.length) {
      const handoff = drawn[next];
      if (handoff === undefined || compareTimestamps(handoff.created_at, at(entry)) < 0) break;
      placed.push(entryOf(handoff));
      next += 1;
    }
    placed.push(entry);
  }
  for (const handoff of drawn.slice(next)) placed.push(entryOf(handoff));
  return placed;
}
