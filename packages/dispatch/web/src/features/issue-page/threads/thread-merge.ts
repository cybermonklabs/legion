import type { AskThreadRow, CommentThreadRow, MessageThreadRow } from "@legion/contracts";

import { compareTimestamps } from "../../../lib/timestamps";
import { isViewer } from "../../refs/actor";
import { THREADS_PAGE } from "./thread-reads";
import { type ThreadRecord, type ThreadSource, threadRecords } from "./thread-records";

export interface ThreadPage {
  readonly threads: readonly (AskThreadRow | CommentThreadRow | MessageThreadRow)[] | null;
  readonly before: string | null;
  readonly remaining: number;
}

const recordsOfSource = new WeakMap<ThreadSource, readonly ThreadRecord[]>();

export function recordsOf(source: ThreadSource): readonly ThreadRecord[] {
  const held = recordsOfSource.get(source);
  if (held !== undefined) return held;
  const records = threadRecords(source);
  recordsOfSource.set(source, records);
  return records;
}

export interface MergedRows {
  readonly rows: readonly ThreadRecord[];
  readonly left: number;
  readonly refill: readonly number[];
}

interface Row {
  readonly route: number;
  readonly at: string;
  readonly record: ThreadRecord;
}

export function mergeThreads({
  mine,
  routes,
  shown,
}: {
  readonly mine?: string;
  readonly routes: readonly (readonly ThreadPage[])[];
  readonly shown: number;
}): MergedRows {
  if (routes.some((pages) => pages.length === 0)) return { left: 0, refill: [], rows: [] };
  const rows: Row[] = [];
  for (const [route, pages] of routes.entries()) {
    for (const source of pages.flatMap((page) => page.threads ?? [])) {
      for (const record of recordsOf(source)) {
        if (mine === undefined || record.writes.some((write) => isViewer(write.author, mine))) {
          rows.push({ at: source.last_activity_at, record, route });
        }
      }
    }
  }
  rows.sort(
    (one, two) =>
      compareTimestamps(two.at, one.at) ||
      (two.record.thread === one.record.thread ? 0 : two.record.thread > one.record.thread ? 1 : -1)
  );
  const seen = new Set<string>();
  const read = rows.filter((row) => {
    if (seen.has(row.record.id)) return false;
    seen.add(row.record.id);
    return true;
  });
  const before = read.slice(0, Math.max(0, shown - THREADS_PAGE));
  const refill = routes.flatMap((pages, route) => {
    const last = pages.at(-1);
    if (shown <= THREADS_PAGE || last === undefined || last.before === null) return [];
    const waiting =
      read.filter((row) => row.route === route).length -
      before.filter((row) => row.route === route).length;
    return waiting < THREADS_PAGE ? [route] : [];
  });
  const drawn = refill.length === 0 ? read.slice(0, shown) : before;
  return {
    left:
      read.length -
      drawn.length +
      routes.reduce((sum, pages) => sum + (pages.at(-1)?.remaining ?? 0), 0),
    refill,
    rows: drawn.map((row) => row.record),
  };
}
