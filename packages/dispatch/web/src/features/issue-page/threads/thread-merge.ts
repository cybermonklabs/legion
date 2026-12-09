/**
 * R3's and R4's merge (dispatch://INFRA-5704/spec#b-r-all, #b-r-mine): the pages of the routes a
 * choice reads, `comments`, `messages` and `asks` in one order, merged into the rows of All or of
 * Mine, 20 at a time. This is a k-way merge of sorted runs (the spec's Design): each route keeps
 * its own position, its `before`, and before each next 20 rows the merge names each route that
 * holds fewer rows than the page needs, whose next page the view reads first. The order is the
 * list's sort (dispatch://INFRA-6935, content SF-9): each thread's last activity or the time its
 * first entry was written, newest or oldest first, as the routes page them.
 *
 * It makes no request and holds no state: the view hands in the pages its reads hold and how
 * many rows the reader has asked for, and draws what it answers.
 */
import type { AskThreadRow, CommentThreadRow, MessageThreadRow } from "@legion/contracts";

import { compareTimestamps } from "../../../lib/timestamps";
import { isViewer } from "../../refs/actor";
import type { ThreadSort, ThreadSortOrder } from "../../refs/page-routes";
import { THREADS_PAGE } from "./thread-reads";
import { type ThreadRecord, threadRecords } from "./thread-records";

/** One page of a route, as INFRA-5703's page reads answer it. */
export interface ThreadPage {
  readonly threads: readonly (AskThreadRow | CommentThreadRow | MessageThreadRow)[] | null;
  readonly before: string | null;
  readonly remaining: number;
}

/** What a choice that merges routes draws. */
export interface MergedRows {
  /** The rows drawn, in the list's order: by default the newest `last_activity_at` of a thread
   *  first, the larger id first on the same time, and a thread's records together at its place,
   *  the newest first. */
  readonly rows: readonly ThreadRecord[];
  /** The rows read and not drawn, and the threads each route's `remaining` counts, each of which
   *  gives at least one row. */
  readonly left: number;
  /** Every row the choice holds: the rows read, and the threads each route's `remaining` counts
   *  (content PG-2's count). */
  readonly count: number;
  /** The routes, by their place in `routes`, whose next page is read before the rows that
   *  `shown` asks for past the pages drawn are drawn. While one is named, those rows wait. */
  readonly refill: readonly number[];
}

/** One record read, with the route it came from and its thread's time in the list's sort. */
interface Row {
  readonly route: number;
  readonly at: string;
  readonly record: ThreadRecord;
}

/**
 * The rows a choice draws from `routes`, each the pages of one route read so far, first to last,
 * once the reader has asked for `shown` rows (20 on the first page, 20 more for each page after
 * it). With `mine` the reader's login, only the records that hold a write of the reader's are
 * rows (R4), and with `person` only those that hold a write of that login or session (content
 * SF-7, which Mine reads here, since its pages take the reader's login as their `author`); the
 * others are left out before any row is taken. `sort` and `order` are the order the routes page
 * in (content SF-9): last activity and newest first by default.
 *
 * The first 20 rows are the first 20 of the first pages' order. Before each next 20, the routes
 * whose rows read and not drawn are fewer than 20 and whose `before` names a next page are named
 * in `refill`, and until the view has read them the rows drawn are the pages drawn before, so
 * while no write lands each page draws the next 20 rows in the list's order and no row is on two
 * pages (R3). A route whose first page has not answered draws no row of the choice at all.
 */
export function mergeThreads({
  mine,
  order = "newest",
  person,
  routes,
  shown,
  sort = "activity",
}: {
  readonly mine?: string;
  readonly order?: ThreadSortOrder;
  readonly person?: string;
  readonly routes: readonly (readonly ThreadPage[])[];
  readonly shown: number;
  readonly sort?: ThreadSort;
}): MergedRows {
  if (routes.some((pages) => pages.length === 0)) {
    return { count: 0, left: 0, refill: [], rows: [] };
  }
  // A record is kept by its authors, every author of its thread where a page row in its rows'
  // form names them (dispatch://INFRA-6935, S9), so a thread the reader wrote in long ago is kept
  // though the row holds its newest replies alone.
  const kept = (record: ThreadRecord) =>
    (mine === undefined || record.authors.some((author) => isViewer(author, mine))) &&
    (person === undefined ||
      record.authors.some((author) => author.id.toLowerCase() === person.toLowerCase()));
  // A thread that a write moved while its route was paged can stand on two pages: it is drawn
  // once, as its newest activity stands, at that place in the list's order.
  const newest = new Map<string, Row>();
  for (const [route, pages] of routes.entries()) {
    for (const source of pages.flatMap((page) => page.threads ?? [])) {
      const records = threadRecords(source);
      // A thread starts at the oldest write of its records (the routes' `order=started`).
      const at =
        sort === "started"
          ? records
              .map((record) => record.writes[0]?.at ?? source.last_activity_at)
              .reduce((oldest, one) => (compareTimestamps(one, oldest) < 0 ? one : oldest))
          : source.last_activity_at;
      for (const record of records) {
        const held = newest.get(record.id);
        if (!kept(record) || (held !== undefined && compareTimestamps(held.at, at) >= 0)) continue;
        newest.set(record.id, { at, record, route });
      }
    }
  }
  // A stable sort keeps each thread's records in the newest-first order `threadRecords` gives.
  // Oldest first turns the time and the id around alike, as the routes' `dir=asc` does.
  const way = order === "oldest" ? -1 : 1;
  const read = [...newest.values()].sort(
    (one, two) =>
      way *
      (compareTimestamps(two.at, one.at) ||
        (two.record.thread === one.record.thread
          ? 0
          : two.record.thread > one.record.thread
            ? 1
            : -1))
  );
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
  const left =
    read.length -
    drawn.length +
    routes.reduce((sum, pages) => sum + (pages.at(-1)?.remaining ?? 0), 0);
  return { count: drawn.length + left, left, refill, rows: drawn.map((row) => row.record) };
}
