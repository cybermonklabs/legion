// The one way a whole list is read from a list route of `/api/v2`, a page at a time: the web
// client (`DispatchApiClient.readWholeList`) and the browser-test driver (`e2e/api.ts`,
// `getWholeList`) both read through it, so that the two cannot drift apart, as they cannot on
// `paths.ts`. Nothing here sends a request: the caller gives it the function that reads one
// page, and what the page answered.
//
// A list is read by offset, and a row that moves or leaves while its pages are read makes the next
// page repeat a row it holds or skip one it does not. Each read says which of four it is
// (`WholeListHow`), and the census of whole-list reads (`web/src/__tests__/client.test.ts`,
// `e2e/__tests__/driver-whole-lists.test.ts`) names the class of every read and why.

import { DISPATCH_AS_OF_NOT_SERVED, DISPATCH_INVALID_AS_OF } from "@legion/contracts";

import type { Json200, LiveDrawing, Op, PathsOf, QueryParams } from "./paths";

/** Every GET route whose answer is a page of a list: `{items, total, limit, offset}`, with what
 *  stands beside them. */
export type ListPattern = {
  [P in PathsOf<"get">]: Json200<Op<P, "get">> extends { items: unknown; limit: number }
    ? P
    : never;
}[PathsOf<"get">];

/** One row of a list route's page. */
export type ItemOf<P extends ListPattern> =
  Json200<Op<P, "get">> extends { items: readonly (infer T)[] | null } ? T : never;

/** Every list route whose query declares `as_of`: the routes a read can stand at one instant on. */
export type ListPatternAtACut = {
  [P in ListPattern]: "as_of" extends keyof QueryParams<Op<P, "get">> ? P : never;
}[ListPattern];

/** One row of a list route's page as the document types it, before `Live` makes present the
 *  members only a read at a past time leaves out. */
type DocumentItemOf<P extends ListPattern> =
  Op<P, "get"> extends {
    responses: { 200: { content: { "application/json": { items: readonly (infer T)[] | null } } } };
  }
    ? T
    : never;

/** One row of a read at an instant of the list route `P`: as `ItemOf` gives it, but of the members
 *  a cut can leave out (`AbsentAtACut`) holding only those that `Drawn` names (`LiveDrawing`). */
export type DrawnRow<P extends ListPattern, Drawn extends string> = LiveDrawing<
  DocumentItemOf<P>,
  Drawn
>;

/** The census entry of a read at an instant (`INSTANT_READS`): the list route it reads and the
 *  members of its rows that a cut can leave out and that the views of the read draw, each as the
 *  path of the member from a row (`question`, `components/ids`), as `LiveDrawing` reads it. */
export interface InstantRead<P extends ListPatternAtACut = ListPatternAtACut> {
  readonly drawn: readonly string[];
  readonly route: P;
}

/** The members of a list route's page that a whole-list read goes by: its rows (`null` where the
 *  route answers none), the limit the page was answered under, and how many rows the route holds
 *  in all (`null` on the one route that counts none). */
export interface WholePage<Row> {
  readonly items: readonly Row[] | null;
  readonly limit: number;
  readonly total: number | null;
}

/** What one page's request asks beyond the route's own query: where the page starts (`offset`,
 *  left out for the first page), the instant of the read's first page (`as_of`), and the last
 *  session id the read holds (`after`). */
export interface PageAt {
  readonly after?: string;
  readonly as_of?: string;
  readonly offset?: number;
}

/** What a read of one page answered: the page, the instant its answer names in `Dispatch-As-Of`
 *  (`null` where it names none) and the members it names in `Dispatch-As-Of-Absent`; or that the
 *  route refused the page's `as_of` (`400 AS_OF_NOT_SERVED` or `400 INVALID_AS_OF`), which a
 *  reader says with `refusesAsOf`. */
export type PageRead<Page> =
  | { readonly asOf: string | null; readonly absent: readonly string[]; readonly page: Page }
  | { readonly refusedAtACut: true };

/** Whether an answer of `status` and error `code` is a route refusing the `as_of` of a request:
 *  the cut cannot be read (`INVALID_AS_OF`), or the route cannot answer that query at a cut
 *  (`AS_OF_NOT_SERVED`). */
export function refusesAsOf(status: number, code: string | undefined): boolean {
  return status === 400 && (code === DISPATCH_AS_OF_NOT_SERVED || code === DISPATCH_INVALID_AS_OF);
}

/**
 * How a whole-list read keeps the rows of a list. Each read names its own, and the census says why:
 *
 * - `fixed`: the list does not change while its pages are read, or one page holds all of it. Pages
 *   go by `offset` alone, and the read ends at `total` rows or a short page.
 * - `by key`: the list can change while it is read, and its route answers no cut that serves the
 *   read. Every page is read at the present and each row is kept once by its `key`.
 * - `instant`: the list can change while it is read, and its route answers `as_of` (`Dispatch-As-Of`
 *   at the present, the instant of its read). The first page reads at the present, and every later
 *   page sends the instant its answer named as `as_of`, so every page shows the list as it stood
 *   then. Each row is kept once by its `key` too: a write whose transaction began before the
 *   instant can still reach a later page. A page at the instant that leaves out a member of the
 *   rows that a view of the read `drawn` (`InstantRead`), or one of the page's own, is no page
 *   of the read, and the read begins again at the present; a page that leaves out only members
 *   no view draws is kept.
 * - `after`: the list is a log on a key that a row never changes (the agents list, on its session
 *   id). Each page after the first sends `after` with the last `id` the read holds, and `offset`
 *   0, until a page comes back short: a row that joins or leaves before the position moves no later
 *   page, so the read keeps no count against `total` and reads nothing again.
 */
export type WholeListHow<Row> =
  | { readonly how: "fixed" }
  | { readonly how: "by key"; readonly key: (row: Row) => string }
  | {
      readonly how: "instant";
      readonly key: (row: Row) => string;
      readonly drawn: readonly string[];
    }
  | { readonly how: "after"; readonly id: (row: Row) => string };

/** How a read of the list route `P` that is not at an instant keeps its rows (`WholeListHow`),
 *  typed on the route so that a class the route cannot serve is not one a caller can write:
 *  `after` only for the agents list, the one log on a key (`/api/v2/agents`, on the session id).
 *  `by key` carries the function that gives a row's key, `after` the one that gives its id. A read
 *  at an instant names its census entry instead (`InstantRead`), which types its rows. */
export type WholeListReadAs<P extends ListPattern> =
  | { readonly how: "fixed" }
  | { readonly how: "by key"; readonly key: (row: ItemOf<P>) => string }
  | (P extends "/api/v2/agents"
      ? { readonly how: "after"; readonly id: (row: ItemOf<P>) => string }
      : never);

/** How many more times a read of `by key` or `instant` reads the whole list from its first page
 *  when it finds the list changed under it: a list that changes in three reads in a row changes
 *  faster than its pages are read, and a fourth would most likely meet the same change. */
export const READS_AGAIN = 3;

/** What every page shows the reader when a list changed under the read `READS_AGAIN` times in a
 *  row: it is the message of `ListChangedError`, which a page draws in its read error beside
 *  Retry. */
export const LIST_CHANGED_MESSAGE =
  "This list changed while it was being loaded, so it may be incomplete. Try again.";

/** A whole-list read that found the list changed under it, and found it changed again in each of
 *  `READS_AGAIN` reads after. No retry of the page's own is worth making at once (the read
 *  already made them), so the shared retry policy leaves it to the reader's Retry
 *  (`isRetryableQueryError`). */
export class ListChangedError extends Error {
  constructor() {
    super(LIST_CHANGED_MESSAGE);
    this.name = "ListChangedError";
  }
}

/** One whole list: the first page, whose members the caller reads beside the rows (its counts),
 *  and every row of every page in the route's own order. */
export interface WholeRead<Page, Row> {
  readonly first: Page;
  readonly items: Row[];
}

/** How one read of the whole list ended: whole, or why it starts again. `unusable cut` is a later
 *  page at a cut that leaves out a member the read's views draw, or that the route refused at a
 *  cut: the next read is at the present, every page. */
type Pass<Page, Row> =
  | { readonly kind: "whole"; readonly whole: WholeRead<Page, Row> }
  | { readonly kind: "changed" }
  | { readonly kind: "unusable cut" };

/** Whether `page` is the last page of a read that holds `kept` rows: a short page, or one that
 *  brings the rows to the total the route counts. */
function lastPage(rows: number, kept: number, page: WholePage<unknown>): boolean {
  const short = rows === 0 || rows < page.limit;
  return short || (typeof page.total === "number" && kept >= page.total);
}

/** The answer of a read of one page that carries a page. */
function pageOf<Page>(read: PageRead<Page>): {
  asOf: string | null;
  absent: readonly string[];
  page: Page;
} {
  if ("refusedAtACut" in read) {
    throw new Error("a page read at no cut was refused as one read at a cut");
  }
  return read;
}

async function readFixed<Row, Page extends WholePage<Row>>(
  readPage: (at: PageAt) => Promise<PageRead<Page>>
): Promise<WholeRead<Page, Row>> {
  const items: Row[] = [];
  let first: Page | undefined;
  for (;;) {
    const { page } = pageOf(await readPage(items.length === 0 ? {} : { offset: items.length }));
    first ??= page;
    const rows = page.items ?? [];
    items.push(...rows);
    if (lastPage(rows.length, items.length, page)) return { first, items };
  }
}

async function readAfter<Row, Page extends WholePage<Row>>(
  readPage: (at: PageAt) => Promise<PageRead<Page>>,
  id: (row: Row) => string
): Promise<WholeRead<Page, Row>> {
  const items: Row[] = [];
  let first: Page | undefined;
  for (;;) {
    const last = items.at(-1);
    const { page } = pageOf(
      await readPage(last === undefined ? {} : { after: id(last), offset: 0 })
    );
    first ??= page;
    const rows = page.items ?? [];
    items.push(...rows);
    if (rows.length === 0 || rows.length < page.limit) return { first, items };
  }
}

/** The segments of a JSON Pointer into a page (`/items/0/question`) or of a path from a row
 *  (`question`): an index names the same members as `*`, which is how the server writes each
 *  array. */
function segmentsOf(path: string): string[] {
  return path
    .split("/")
    .filter((segment) => segment !== "")
    .map((segment) => (/^\d+$/u.test(segment) ? "*" : segment));
}

/** Whether a page at an instant that names `absent` in `Dispatch-As-Of-Absent` leaves out a
 *  member the read's views `drawn` (`InstantRead`). A pointer names a member of a row (below
 *  `/items/<n>`, as `/items/<n>/route_status` names `route_status`), which is drawn when one of
 *  the paths of `drawn` is that member, is inside it or holds it. A pointer that names a whole
 *  row, or a member of the page itself (`/items`, `/total`), leaves out what every read goes by,
 *  and a pointer the page cannot place in a row is read as one of those. */
export function leavesOutDrawn(absent: readonly string[], drawn: readonly string[]): boolean {
  const paths = drawn.map(segmentsOf);
  return absent.some((pointer) => {
    const [page, , ...member] = segmentsOf(pointer);
    if (page !== "items" || member.length === 0) return true;
    return paths.some((path) =>
      path.slice(0, member.length).every((segment, place) => segment === member[place])
    );
  });
}

/** One read of the whole list from its first page, at an instant when `drawn` is given and the
 *  first answer names one, else at the present. */
async function readPass<Row, Page extends WholePage<Row>>(
  readPage: (at: PageAt) => Promise<PageRead<Page>>,
  key: (row: Row) => string,
  drawn: readonly string[] | undefined
): Promise<Pass<Page, Row>> {
  const items: Row[] = [];
  const kept = new Set<string>();
  let first: Page | undefined;
  let instant: string | undefined;
  for (;;) {
    const answered = await readPage({
      ...(items.length === 0 ? {} : { offset: items.length }),
      ...(instant === undefined || first === undefined ? {} : { as_of: instant }),
    });
    if ("refusedAtACut" in answered) return { kind: "unusable cut" };
    const { absent, asOf, page } = answered;
    if (first === undefined) {
      first = page;
      // A route whose first answer names no instant (a release before the header, while one
      // rolls out) is read at the present, by key, for this read.
      if (drawn !== undefined && asOf !== null) instant = asOf;
    } else {
      if (instant !== undefined && drawn !== undefined && leavesOutDrawn(absent, drawn)) {
        return { kind: "unusable cut" };
      }
      if ((page.total ?? null) !== (first.total ?? null)) return { kind: "changed" };
    }
    const rows = page.items ?? [];
    for (const row of rows) {
      const held = key(row);
      if (kept.has(held)) return { kind: "changed" };
      kept.add(held);
      items.push(row);
    }
    if (lastPage(rows.length, items.length, page)) {
      if (typeof page.total === "number" && items.length !== page.total) return { kind: "changed" };
      return { kind: "whole", whole: { first, items } };
    }
  }
}

/**
 * Every row of a list route, read a page at a time through `readPage` as `how` says
 * (`WholeListHow`): each page asks for no `limit`, so it is the route's own default, and the next
 * starts where the rows read so far end (`offset`), until the rows read are the `total` the route
 * counts or a page comes back short of its limit - which is also how a route that counts no total
 * ends. Answers the first page beside the rows, with every page's rows in the route's own order.
 *
 * Under `by key` and `instant` the read starts again from its first page when
 * - a page holds a key an earlier page held,
 * - a later page's `total` differs from the first page's, or
 * - the rows kept differ in number from `total` (a row that leaves before the read's place moves
 *   every later row up one, so a read of a, b, c, d and e at limit 2 keeps a, b, d and e when b
 *   leaves after the first page, and that count equals the last page's total),
 *
 * and, under `instant`, when a later page at the instant leaves out a member the read's views draw
 * (`Dispatch-As-Of-Absent` names it in `drawn`, see `leavesOutDrawn`) or the route refuses its
 * `as_of` (`refusesAsOf`): no page may show a row without a member the reader draws, an ask's
 * question among them, so the read takes the whole list again at the present, every page, with no
 * `as_of`. A page that leaves out only members no view draws is kept. It reads again at most
 * `READS_AGAIN` times, and the read after that which still finds the list changed rejects with
 * `ListChangedError`.
 */
export async function readWhole<Row, Page extends WholePage<Row>>(
  readPage: (at: PageAt) => Promise<PageRead<Page>>,
  how: WholeListHow<Row>
): Promise<WholeRead<Page, Row>> {
  if (how.how === "fixed") return readFixed<Row, Page>(readPage);
  if (how.how === "after") return readAfter<Row, Page>(readPage, how.id);
  let drawn = how.how === "instant" ? how.drawn : undefined;
  for (let again = 0; ; again += 1) {
    const pass = await readPass<Row, Page>(readPage, how.key, drawn);
    if (pass.kind === "whole") return pass.whole;
    if (pass.kind === "unusable cut") drawn = undefined;
    if (again === READS_AGAIN) throw new ListChangedError();
  }
}
