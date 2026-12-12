import { useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import type { HistoryDay, HistoryEntry } from "./history-model";

/** How many entries the first slice of a draw across tasks draws (`useHistoryPaint`), in the task
 *  that draws the list: more than a phone's screen of Details, so a history of that length is
 *  drawn in that one commit, with no timer round trip behind Details' other tasks for its last
 *  entries; a longer first page still draws the rest across tasks. */
export const FIRST_SLICE = 16;

/** How long each later slice of a draw across tasks works for (`useHistoryPaint`): it draws as
 *  many entries as fit in this long at the pace of the slice before it, at least one. The bound is
 *  a time, not a count, since an entry is one line or a run with its handoff's fields. */
const SLICE_MS = 30;

/** The first `count` entries of `days`, in their order, each under its day, with the line that
 *  says what is new where an entry under it is among them. */
function firstEntries(days: readonly HistoryDay[], count: number): readonly HistoryDay[] {
  const kept: HistoryDay[] = [];
  let left = count;
  for (const day of days) {
    if (left <= 0) break;
    const entries: HistoryEntry[] = [];
    for (const entry of day.entries) {
      if (left <= 0) break;
      entries.push(entry);
      if (entry.kind !== "unread") left -= 1;
    }
    if (entries.length > 0) kept.push({ ...day, entries });
  }
  return kept;
}

/**
 * What the history draws now of `days`, the entries its list draws (`IssueHistory`'s `drawn`),
 * and whether that is every one of them (`done`).
 *
 * Where `sliced`, the first draw of the list - the render in which `listDrawn` first holds - draws
 * its first `FIRST_SLICE` entries, from the top of the list, which Details shows first, and each
 * task after it draws on, in a commit of its own (`flushSync`), as many entries as fit in
 * `SLICE_MS`, until every entry of `days` is drawn: no task draws the whole list after its reads
 * answer. Each entry drawn stays where it stands as the next are drawn under it, so the reader's
 * place, and a landing on the heading, stay as they are. From then on, and wherever not `sliced`,
 * every entry is drawn in the render that holds it, as every later draw of the list is.
 */
export function useHistoryPaint(
  days: readonly HistoryDay[],
  listDrawn: boolean,
  sliced: boolean
): { readonly days: readonly HistoryDay[]; readonly done: boolean } {
  // How many entries the first draw has drawn while it is drawn across tasks; undefined before
  // it, once every entry is drawn, and wherever the list is drawn whole.
  const [painted, setPainted] = useState<number | undefined>(undefined);
  // Whether a commit has drawn the list: only its first draw is drawn across tasks.
  const drawnOnce = useRef(false);
  useEffect(() => {
    if (listDrawn) drawnOnce.current = true;
  });
  // The entries of `days`, the line that says what is new not among them.
  const total = days.reduce(
    (count, day) => count + day.entries.filter((entry) => entry.kind !== "unread").length,
    0
  );
  let count = painted;
  if (count === undefined && sliced && listDrawn && !drawnOnce.current) count = FIRST_SLICE;
  if (count !== undefined && count >= total) count = undefined;
  if (count !== painted) setPainted(count);
  // How many entries the next slice draws, from the pace of the slice before it.
  const step = useRef(FIRST_SLICE);
  useEffect(() => {
    if (count === undefined) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      if (cancelled) return;
      const adding = step.current;
      const started = performance.now();
      flushSync(() => setPainted((held) => (held === undefined ? held : held + adding)));
      const each = (performance.now() - started) / adding;
      step.current = each > 0 ? Math.max(1, Math.floor(SLICE_MS / each)) : adding * 2;
    }, 0);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [count]);
  return count === undefined
    ? { days, done: true }
    : { days: firstEntries(days, count), done: false };
}
