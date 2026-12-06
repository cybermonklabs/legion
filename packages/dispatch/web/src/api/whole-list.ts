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

import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_INVALID_AS_OF,
  parseAsOfAbsent,
} from "@legion/contracts";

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
type ListPatternAtACut = {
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

/** A list route's answer read whole: the first page's members with every row of every page. */
export type WholeList<P extends ListPattern> = Omit<Json200<Op<P, "get">>, "items"> & {
  readonly items: ItemOf<P>[];
};

/** A list route's answer read whole at one instant (`INSTANT_READS`, `DRIVER_INSTANT_READS`): as
 *  `WholeList` gives it, but each row holds, of the members a read at a past time can leave out,
 *  only those the read's census entry names (`DrawnRow`). */
export type WholeListAt<E extends InstantRead> = Omit<Json200<Op<E["route"], "get">>, "items"> & {
  readonly items: DrawnRow<E["route"], E["drawn"][number]>[];
};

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
 *  route refused a query key the read sent (`PageRefused`), which a reader says with
 *  `refusedPage`. */
export type PageRead<Page> =
  | { readonly asOf: string | null; readonly absent: readonly string[]; readonly page: Page }
  | PageRefused;

/** What a read of one page answered (`PageRead`), from the page's body and the headers of its
 *  answer: the instant they name in `Dispatch-As-Of` (`null` where they name none) and the
 *  members they name in `Dispatch-As-Of-Absent`. */
export function pageReadOf<Page>(headers: Headers, page: Page): PageRead<Page> {
  return {
    absent: parseAsOfAbsent(headers.get(DISPATCH_AS_OF_ABSENT_HEADER)),
    asOf: headers.get(DISPATCH_AS_OF_HEADER),
    page,
  };
}

/** A page refused for the query key the read sent beyond the route's own: its `as_of`, which the
 *  route cannot answer (`as_of`), or its `after`, which the route does not take (`after`). */
export interface PageRefused {
  readonly refused: "as_of" | "after";
}

/** What a refused page's answer says: its status, the `code` of its body and, where the body
 *  names one (`QUERY_KEY_UNKNOWN`), the query `key` it refuses. */
export interface PageRefusal {
  readonly code: string | undefined;
  readonly key: string | undefined;
  readonly status: number;
}

/** What a refused answer says (`PageRefusal`), read from its status and its body: the `code` and
 *  the `key` the body names, each undefined where the body is not an object, names none, or names
 *  one that is no string. The one reader of a refusal that the web client (`ApiError`), the
 *  browser-test driver (`refusalOf`, `e2e/api.ts`) and the outside-agent probe all read it by. */
export function readRefusal(status: number, body: unknown): PageRefusal {
  const member = (name: "code" | "key") => {
    const value = typeof body === "object" && body !== null ? Reflect.get(body, name) : undefined;
    return typeof value === "string" ? value : undefined;
  };
  return { code: member("code"), key: member("key"), status };
}

/** The code of the `400` that refuses a query key the route does not declare. A release before this
 *  change declares neither `as_of` nor `after` on the list routes a whole-list read sends them to,
 *  so one of its pods answers each of them with it. The body names the refused key in `key`
 *  (`queryKeyUnknownBody`, `packages/envoy/internal/dispatch/api/decode_v2.go`), and the message
 *  lists every key the route declares, so a reader goes by `key` and never by the message. */
const QUERY_KEY_UNKNOWN = "QUERY_KEY_UNKNOWN";

/** Whether `refusal` is a route refusing the `as_of` of a request: the cut cannot be read
 *  (`INVALID_AS_OF`), the route cannot answer that query at a cut (`AS_OF_NOT_SERVED`), or the
 *  route declares no `as_of` (`QUERY_KEY_UNKNOWN` naming it). */
function refusesAsOf({ code, key, status }: PageRefusal): boolean {
  return (
    status === 400 &&
    (code === DISPATCH_AS_OF_NOT_SERVED ||
      code === DISPATCH_INVALID_AS_OF ||
      (code === QUERY_KEY_UNKNOWN && key === "as_of"))
  );
}

/** Whether `refusal` is a route refusing the `after` of a request, as a release before this change
 *  refuses it: `QUERY_KEY_UNKNOWN` naming it. */
function refusesAfter({ code, key, status }: PageRefusal): boolean {
  return status === 400 && code === QUERY_KEY_UNKNOWN && key === "after";
}

/** What a page that `refusal` answers is to the read that sent `at`: a page refused for the
 *  query key `at` sent that the route refuses as a reader goes on from (`PageRefused`), or
 *  undefined where the refusal is the read's own error. A refusal of a key the request did not
 *  send, and a `QUERY_KEY_UNKNOWN` that names another key, are the error they are. */
export function refusedPage(at: PageAt, refusal: PageRefusal): PageRefused | undefined {
  if (at.as_of !== undefined && refusesAsOf(refusal)) return { refused: "as_of" };
  if (at.after !== undefined && refusesAfter(refusal)) return { refused: "after" };
  return undefined;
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
 *   page, so the read keeps no count against `total` and reads nothing again. A pod of the release
 *   before this change answers a page that sends no `after` (the first among them) newest heartbeat
 *   first, and refuses an `after` (`400 QUERY_KEY_UNKNOWN`), so each page is checked: its ids
 *   ascend, and the first id of a later page sorts after the `after` that page sent (a first page
 *   shorter than its `limit` holds the whole list and needs no check). A page that fails the check,
 *   or whose `after` is refused, makes the read take the whole list again by offset at the
 *   present, keeping each row once by its `id`, as `by key` does, and that read counts toward the
 *   three.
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

/** A read that keeps each row once by a string member the row carries (`by key`, and the key of an
 *  `instant` read): `keyedBy("login")` keys a row by its `login`. */
export function keyedBy<Name extends string>(member: Name) {
  return { how: "by key", key: (row: { readonly [N in Name]: string }) => row[member] } as const;
}

/** The key most lists have: the `id` each row carries. `byId.key` is the same key for a read at an
 *  instant. */
export const byId = keyedBy("id");

/** The key of a mark that `GET /api/v2/me/marks` lists: its kind and its id, which a read of the
 *  marks of every kind or of one keeps each mark once by. */
export const byMark = {
  how: "by key",
  key: ({ id, kind }: ItemOf<"/api/v2/me/marks">) => `${kind}:${id}`,
} as const;

// The keys of the reads whose rows carry no single member that names them.

/** A priority's act, named by everything it states: the history carries no id of an act. */
export function actKey(act: ItemOf<"/api/v2/priorities/{id}/acts">): string {
  return JSON.stringify([
    act.at,
    act.field,
    act.issue,
    act.value,
    act.asserted,
    act.actor.kind,
    act.actor.id,
  ]);
}

/** A row of a document's question map (`GET /api/v2/asks?source=`): one for each question block,
 *  so an ask that two blocks hold is two rows. */
export function questionKey({ id, question_block_id }: ItemOf<"/api/v2/asks">): string {
  return question_block_id === undefined ? id : `${id}:${question_block_id}`;
}

/** How many more times a read of `by key`, `instant` or `after` reads the whole list from its first
 *  page when it finds the list changed under it, or (`instant`, `after`) cannot go on as it began:
 *  a list that changes in three reads in a row changes faster than its pages are read, and a
 *  fourth would most likely meet the same change. */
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
interface WholeRead<Page, Row> {
  readonly first: Page;
  readonly items: Row[];
}

/** How one read of the whole list ended: whole, or why it starts again. `unusable cut` is a later
 *  page at a cut that leaves out a member the read's views draw, or that the route refused at a
 *  cut: the next read is at the present, every page. `unusable position` is a read by position
 *  that is no log on the key: a page whose ids do not ascend, whose first id does not sort after
 *  the `after` it sent, or whose `after` the route refused. The next read is by offset at the
 *  present, every page, keeping each row once by its key. */
type Pass<Page, Row> =
  | { readonly kind: "whole"; readonly whole: WholeRead<Page, Row> }
  | { readonly kind: "changed" }
  | { readonly kind: "unusable cut" }
  | { readonly kind: "unusable position" };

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
  if ("refused" in read) {
    throw new Error(`a page that sent no \`${read.refused}\` was refused for it`);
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

/** Whether `left` sorts before `right` in byte order, as the agents route sorts the session ids it
 *  answers (Go's `strings.Compare`). The byte order of UTF-8 is the order of code points, which
 *  is not the order of UTF-16 code units that `<` compares for a character outside the BMP. */
function sortsBefore(left: string, right: string): boolean {
  let at = 0;
  while (at < left.length && at < right.length) {
    const leftPoint = left.codePointAt(at) as number;
    const rightPoint = right.codePointAt(at) as number;
    if (leftPoint !== rightPoint) return leftPoint < rightPoint;
    at += leftPoint > 0xffff ? 2 : 1;
  }
  return left.length < right.length;
}

/** Whether `ids` ascend, each sorting after the one before it and the first after `after` where
 *  the page sent one: the order of a log on the id. */
function ascends(ids: readonly string[], after: string | undefined): boolean {
  let before = after;
  for (const id of ids) {
    if (before !== undefined && !sortsBefore(before, id)) return false;
    before = id;
  }
  return true;
}

/** One read of the whole list by position on its `id`: each page after the first sends `after`
 *  with the last id held, and `offset` 0. The read keeps no count against `total` and reads
 *  nothing again while every page is a page of a log on the id: a pod of the release before this
 *  change answers a page that sends no `after`, the first among them, newest heartbeat first, and
 *  refuses an `after`. So each page is checked: its ids ascend, and the first id of a later page
 *  sorts after the `after` that page sent. A first page shorter than `limit` holds the whole
 *  list, in whatever order, and needs no check. */
async function readAfterPass<Row, Page extends WholePage<Row>>(
  readPage: (at: PageAt) => Promise<PageRead<Page>>,
  id: (row: Row) => string
): Promise<Pass<Page, Row>> {
  const items: Row[] = [];
  let first: Page | undefined;
  for (;;) {
    const last = items.at(-1);
    const after = last === undefined ? undefined : id(last);
    const answered = await readPage(after === undefined ? {} : { after, offset: 0 });
    if ("refused" in answered) return { kind: "unusable position" };
    const { page } = answered;
    first ??= page;
    const rows = page.items ?? [];
    const short = rows.length === 0 || rows.length < page.limit;
    if ((after !== undefined || !short) && !ascends(rows.map(id), after)) {
      return { kind: "unusable position" };
    }
    items.push(...rows);
    if (short) return { kind: "whole", whole: { first, items } };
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
  if (absent.length === 0) return false;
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
      ...(instant === undefined ? {} : { as_of: instant }),
    });
    if ("refused" in answered) return { kind: "unusable cut" };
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
 * `as_of` (`refusedPage`: `AS_OF_NOT_SERVED`, `INVALID_AS_OF`, or `QUERY_KEY_UNKNOWN` naming it,
 * as a release before this change answers): no page may show a row without a member the reader
 * draws, an ask's question among them, so the read takes the whole list again at the present,
 * every page, with no `as_of`. A first answer that names no instant, as one of that release does,
 * makes the read at the present too, every page, by key. A page that leaves out only members no
 * view draws is kept.
 *
 * Under `after` the read goes by position until a page proves the route is no log on the key
 * (`readAfterPass`), and then it takes the whole list again by offset at the present by key, as
 * `by key` does.
 *
 * A read again counts toward the `READS_AGAIN` that the read makes at most, whichever pass asked
 * for it, and the read after that which still finds the list changed rejects with
 * `ListChangedError`.
 */
export async function readWhole<Row, Page extends WholePage<Row>>(
  readPage: (at: PageAt) => Promise<PageRead<Page>>,
  how: WholeListHow<Row>
): Promise<WholeRead<Page, Row>> {
  if (how.how === "fixed") return readFixed<Row, Page>(readPage);
  const key = how.how === "after" ? how.id : how.key;
  let position = how.how === "after" ? how.id : undefined;
  let drawn = how.how === "instant" ? how.drawn : undefined;
  for (let again = 0; ; again += 1) {
    const pass =
      position === undefined
        ? await readPass<Row, Page>(readPage, key, drawn)
        : await readAfterPass<Row, Page>(readPage, position);
    if (pass.kind === "whole") return pass.whole;
    if (pass.kind === "unusable cut") drawn = undefined;
    if (pass.kind === "unusable position") position = undefined;
    if (again === READS_AGAIN) throw new ListChangedError();
  }
}
