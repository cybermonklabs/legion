import type { HandoffSummary } from "@legion/contracts";
import { type InboxListRow, rowId } from "../inbox/list-row";
import { comparePositions, threadPosition } from "./issue-thread-rows";

export interface HandoffRow {
  readonly kind: "handoff";
  readonly handoff: HandoffSummary;
}

export type ThreadsRow = InboxListRow | HandoffRow;

export type HandoffHead = Omit<HandoffSummary, "author"> & {
  readonly author?: HandoffSummary["author"] | undefined;
};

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

export function handoffPosition(handoff: Pick<HandoffSummary, "created_at" | "id">): string {
  return threadPosition(handoff.created_at, handoff.id);
}

export function placeHandoffs<T, H>(
  entries: readonly T[],
  position: (entry: T) => string,
  handoffs: readonly HandoffSummary[],
  boundary: string | undefined,
  entryOf: (handoff: HandoffSummary) => H
): (T | H)[] {
  const drawn = handoffs
    .map((handoff) => ({ handoff, position: handoffPosition(handoff) }))
    .filter((each) => boundary === undefined || comparePositions(each.position, boundary) >= 0)
    .sort((one, two) => comparePositions(two.position, one.position));
  const placed: (T | H)[] = [];
  let next = 0;
  for (const entry of entries) {
    while (next < drawn.length) {
      const each = drawn[next];
      if (each === undefined || comparePositions(each.position, position(entry)) < 0) break;
      placed.push(entryOf(each.handoff));
      next += 1;
    }
    placed.push(entry);
  }
  for (const each of drawn.slice(next)) placed.push(entryOf(each.handoff));
  return placed;
}
