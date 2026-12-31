import type { AskThreadRow, CommentThreadRow, MessageThreadRow } from "@legion/contracts";
import type { QueryKey } from "@tanstack/react-query";

import { compareTimestamps } from "../../../lib/timestamps";
import { isViewer } from "../../refs/actor";
import { THREADS_PAGE } from "./thread-reads";
import { type ListedThreadRecord, threadRecords } from "./thread-records";

export interface ThreadPage {
  readonly threads: readonly (AskThreadRow | CommentThreadRow | MessageThreadRow)[] | null;
  readonly before: string | null;
  readonly remaining: number;
}

export interface MergedRows {
  readonly rows: readonly ListedThreadRecord[];
  readonly left: number;
  readonly refill: readonly number[];
}

interface Row {
  readonly route: number;
  readonly at: string;
  readonly record: ListedThreadRecord;
}

export function mergeThreads({
  mine,
  routes,
  shown,
}: {
  readonly mine?: string;
  readonly routes: readonly {
    readonly pages: readonly ThreadPage[] | undefined;
    readonly queryKey: QueryKey;
  }[];
  readonly shown: number;
}): MergedRows {
  if (routes.some(({ pages }) => pages === undefined)) return { left: 0, refill: [], rows: [] };
  const rows: Row[] = [];
  for (const [route, { pages, queryKey }] of routes.entries()) {
    for (const source of pages?.flatMap((page) => page.threads ?? []) ?? []) {
      for (const record of threadRecords(source)) {
        if (mine === undefined || record.writes.some((write) => isViewer(write.author, mine))) {
          rows.push({ at: source.last_activity_at, record: { ...record, queryKey }, route });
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
  const refill = routes.flatMap(({ pages }, route) => {
    const last = pages?.at(-1);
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
      routes.reduce((sum, { pages }) => sum + (pages?.at(-1)?.remaining ?? 0), 0),
    refill,
    rows: drawn.map(({ record }) => record),
  };
}
