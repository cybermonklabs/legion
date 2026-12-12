/** The seed, the page hooks and the reference order the browser rows of the Issues list
 *  (`/issues`) share: c-list (`issues-list.e2e.ts`), c-controls (`issues-list-controls.e2e.ts`),
 *  c-quiet (`issues-list-events.e2e.ts`), c-move (`issues-list-move.e2e.ts`), c-hierarchy
 *  (`issues-list-hierarchy.e2e.ts`) and c-server (`issues-list-server.e2e.ts`). This module
 *  holds no row.
 *
 *  **The seed** is the Verification document's: projects A and B, public, and C, made private
 *  through the server's test hook, all made by alice; a reader R, bob, who may see A and B and may
 *  not see C; issues assigned to bob and others to carol by an explicit write (a create assigns the
 *  creating person, `api/issue_assignee.go`), some left in `triage` (where a create puts every
 *  issue), some pinned by bob, the label L on 300 issues of A and B, a1 of A and b1, b2 of B at one
 *  priority with b1 directly before b2 in the one board order, and session claims on shown issues,
 *  so the holder column draws a session. C holds issues of each kind R must not be shown: assigned
 *  to bob, pinned by bob before C went private, labelled L, in triage and not. Every write goes
 *  through the server's own routes (the server-route write requirement R7), at most `WRITES_IN_FLIGHT` at once.
 *
 *  **The page hooks** are the contract the list is built to (plan v15, "Decisions of this plan";
 *  the control labels are `web/src/features/issues-list/list-declaration.ts`'s):
 *  - each issue is a table row (role `row`) carrying `data-issue-key="<KEY>"`, and each group row
 *    carries `data-list-group="<value>"`: the project key, the status word, or the priority digit
 *    `0` to `3` or `none`, the values the server groups by;
 *  - the four view chips are pressed-state buttons named Mine, Triage, Pinned and All;
 *  - every other control is a trigger (`aria-haspopup`) whose accessible name starts with its label
 *    and that opens a list of options (`listTrigger`, `listOf`) or a dialog of radios named as the
 *    declaration names them; one the control row folds into its filter panel or its display menu
 *    is reached through that panel or menu;
 *  - the loading state is a `status` named `Loading issues`, the error state an `alert` holding a
 *    button named `Retry…`, and the empty state a text starting `No issues`;
 *  - a row's age is a `<time>` whose `datetime` is the issue's `created_at`
 *    (`features/refs/Timestamp.tsx`).
 *
 *  **The reference order** (`expectedEntries`) is the client's own copy of the server's order and
 *  filters, computed from `GET /api/v1/issues` with no page bound as alice, who sees every
 *  project, and each issue's `last_event_id` as `GET /api/v2/issues` answers it to her: group
 *  first (project key in byte order, status in the lifecycle order, priority 0 to 3 then none),
 *  then the sort (`rank` in byte order, then `created_at` as a time, then key; the priority order
 *  is the resolved priority, none last, then the board order; `-created` is the exact reverse of
 *  the creation time, then the key, and `-updated` the exact reverse of the issue's newest event
 *  id, 0 for an issue with none, then the key in byte order).
 */

import { sessionLabel } from "@legion/contracts/actor-label";
import { ISSUE_STATUSES, type IssueStatus } from "@legion/contracts/dispatch-tools-constants";
import {
  type APIRequestContext,
  expect,
  type Locator,
  type Page,
  type Request,
} from "@playwright/test";

import type { IssueSummary, UpdateIssueInput } from "../web/src/api/types";
import { CONTROL } from "../web/src/components/control-names";
import {
  type ListAddress,
  type ListGrouping,
  type ListSort,
  type ListView,
  listPageParameters,
} from "../web/src/features/issues-list/list-declaration";
import { listPosition } from "../web/src/features/issues-list/list-order";
import { statusLabel } from "../web/src/features/project/board-model";
import { compareTimestamps } from "../web/src/lib/timestamps";
import {
  claimIssue,
  createIssue,
  createProject,
  getMyState,
  type IssueListV2Item,
  type IssueListV2Page,
  type IssueListV2Query,
  listIssues,
  listIssuesV2,
  patchIssue,
  putIssueState,
  setProjectVisibility,
} from "./api";
import { control, controlRow, listOf, listTrigger, openFilterPanel } from "./filters";
import { expandedState, settledState, settledValue } from "./settled";

/** The seed's projects: A and B public, C private. Keys sort A, B, C in byte order. */
export const LIST_PROJECTS = { a: "ALPHA", b: "BRAVO", c: "CHARLIE" } as const;

/** The projects R may see, in byte order: what every answer's `visible_projects` names. */
export const SHOWN_PROJECTS: readonly string[] = [LIST_PROJECTS.a, LIST_PROJECTS.b];

/** Each project's name, which no issue key or title holds, so a row's project cell is read by it
 *  or by its key standing alone. */
export const PROJECT_NAMES: Readonly<Record<string, string>> = {
  [LIST_PROJECTS.a]: "Alpine",
  [LIST_PROJECTS.b]: "Bramble",
  [LIST_PROJECTS.c]: "Cellar",
};

/** R, the reader every row signs in as. */
export const LIST_READER = "bob";

/** The person every create, every write "from another session" and every reference read is
 *  made as: she made every project, so she owns C and still sees it once it is private. */
export const LIST_WRITER = "alice";

/** The other person issues are assigned to. */
export const LIST_OTHER = "carol";

/** L, the label 300 issues of A and B carry. */
export const LIST_LABEL = "lantern";

/** The list's page bound: one read is one page of this many rows. */
export const LIST_PAGE = 100;

/** How many of the seed's writes are out at once; the list model's capture driver writes as
 *  many at once. */
export const WRITES_IN_FLIGHT = 8;

/** The status of the shown issue `i`, by `i % 10`: one in ten stays in triage. */
const STATUS_CYCLE: readonly IssueStatus[] = [
  "todo",
  "backlog",
  "in_progress",
  "triage",
  "todo",
  "icebox",
  "backlog",
  "testing",
  "todo",
  "in_progress",
];

/** The person the shown issue `i` is assigned to, by `i % 3`. */
const ASSIGNEE_CYCLE: readonly string[] = [LIST_READER, LIST_OTHER, LIST_WRITER];

/** The priority of an issue, by its index `% 5`. */
const PRIORITY_CYCLE: readonly (number | null)[] = [0, 1, 2, 3, null];

/** What the seed writes for one issue. */
interface PlannedIssue {
  readonly assignee: string;
  /** The session holding a claim on it, with the title the claim stamps. */
  readonly holder?: { readonly sessionId: string; readonly title: string };
  readonly labels: readonly string[];
  /** Whether bob pinned it. */
  readonly pinned: boolean;
  readonly priority: number | null;
  readonly project: string;
  readonly status: IssueStatus;
  readonly title: string;
}

/** One issue as the seed wrote it. */
export interface SeededIssue extends PlannedIssue {
  readonly createdAt: string;
  readonly key: string;
}

/** What `seedIssuesList` wrote. */
export interface IssuesListSeed {
  /** a1 of A, b1 and b2 of B: created first, one after another, so the one board order starts
   *  a1, b1, b2 (each project's first rank, the same string in both, then creation time). */
  readonly a1: string;
  readonly b1: string;
  readonly b2: string;
  /** Every issue, in the order the seed planned them: a1, b1, b2, then A and B, then C. */
  readonly issues: readonly SeededIssue[];
}

/** What a row asks of the seed. */
export interface IssuesListSeedOptions {
  /** Issues of A and B beside a1, b1 and b2, alternating A and B. Default 330. */
  readonly shown?: number;
  /** Issues of C. Default 20. */
  readonly hidden?: number;
  /** How many of the `shown` issues carry L, spread evenly over them. Default 300. */
  readonly labelled?: number;
  /** Whether bob pins one in seven issues. Default true. */
  readonly pins?: boolean;
  /** Whether sessions claim one in forty shown issues, the first of them among the first rows.
   *  Default true. */
  readonly claims?: boolean;
}

/** The shown issue `i` of `shown`, `labelled` of which carry L. */
function shownIssue(
  i: number,
  shown: number,
  labelled: number,
  { claims, pins }: { claims: boolean; pins: boolean }
): PlannedIssue {
  const labelledHere =
    Math.floor(((i + 1) * labelled) / shown) > Math.floor((i * labelled) / shown);
  return {
    assignee: ASSIGNEE_CYCLE[i % ASSIGNEE_CYCLE.length] as string,
    ...(claims && i % 40 === 5
      ? { holder: { sessionId: `list-holder-${i}`, title: `Lamplighter ${i}` } }
      : {}),
    labels: labelledHere ? [LIST_LABEL] : [],
    pinned: pins && i % 7 === 2,
    priority: PRIORITY_CYCLE[i % PRIORITY_CYCLE.length] ?? null,
    project: i % 2 === 0 ? LIST_PROJECTS.a : LIST_PROJECTS.b,
    status: STATUS_CYCLE[i % STATUS_CYCLE.length] as IssueStatus,
    title: `Row ${String(i).padStart(4, "0")}`,
  };
}

/** The issue `j` of C: every kind of issue R's lists hold, so each list has one to leave out. */
function hiddenIssue(j: number, pins: boolean): PlannedIssue {
  return {
    assignee: j % 2 === 0 ? LIST_READER : LIST_WRITER,
    labels: j % 2 === 0 ? [LIST_LABEL] : [],
    pinned: pins && j % 4 === 0,
    priority: PRIORITY_CYCLE[j % PRIORITY_CYCLE.length] ?? null,
    project: LIST_PROJECTS.c,
    status: j % 3 === 0 ? "triage" : "todo",
    title: `Cellar row ${String(j).padStart(4, "0")}`,
  };
}

/** a1, b1 and b2, at one priority. */
function namedIssue(project: string, title: string): PlannedIssue {
  return {
    assignee: LIST_WRITER,
    labels: [],
    pinned: false,
    priority: 1,
    project,
    status: "todo",
    title,
  };
}

/** Writes one planned issue: its create as alice, then one write of its status and assignee where
 *  either is not the create's, bob's pin, and a session's claim, in that order. */
async function seedIssue(plan: PlannedIssue): Promise<SeededIssue> {
  const created = await createIssue({
    labels: [...plan.labels],
    priority: plan.priority,
    project: plan.project,
    title: plan.title,
  });
  const change: UpdateIssueInput = {};
  if (plan.status !== "triage") change.status = plan.status;
  if (plan.assignee !== LIST_WRITER) change.assignee = plan.assignee;
  if (Object.keys(change).length > 0) await patchIssue(created.key, change);
  if (plan.pinned) await putIssueState(created.key, { pinned: true }, { login: LIST_READER });
  if (plan.holder !== undefined) {
    await claimIssue(created.key, {
      actor: {
        id: plan.holder.sessionId,
        kind: "session",
        origin: { session_title: plan.holder.title },
      },
      as: "agent",
    });
  }
  return { ...plan, createdAt: created.created_at, key: created.key };
}

/** Runs `work` over `items` with at most `limit` running at once, answering in `items`' order. */
export async function eachLimited<T, R>(
  items: readonly T[],
  limit: number,
  work: (item: T) => Promise<R>
): Promise<R[]> {
  const results: R[] = [];
  let next = 0;
  const worker = async () => {
    while (next < items.length) {
      const index = next;
      next += 1;
      results[index] = await work(items[index] as T);
    }
  };
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker));
  return results;
}

/** Writes the seed (the module's header) and answers what it wrote. */
export async function seedIssuesList(options: IssuesListSeedOptions = {}): Promise<IssuesListSeed> {
  const shown = options.shown ?? 330;
  const hidden = options.hidden ?? 20;
  const labelled = Math.min(options.labelled ?? 300, shown);
  const pins = options.pins ?? true;
  const claims = options.claims ?? true;

  await Promise.all(
    Object.values(LIST_PROJECTS).map((key) =>
      createProject({ key, name: PROJECT_NAMES[key] as string })
    )
  );
  // carol signs in once, which makes her a person an assignee may name.
  await getMyState(LIST_OTHER);
  // One after another: the one board order of these three is their creation order.
  const named: SeededIssue[] = [];
  for (const plan of [
    namedIssue(LIST_PROJECTS.a, "a1 crosses projects"),
    namedIssue(LIST_PROJECTS.b, "b1 opens the gap"),
    namedIssue(LIST_PROJECTS.b, "b2 closes the gap"),
  ]) {
    named.push(await seedIssue(plan));
  }
  const plans = [
    ...Array.from({ length: shown }, (_, i) => shownIssue(i, shown, labelled, { claims, pins })),
    ...Array.from({ length: hidden }, (_, j) => hiddenIssue(j, pins)),
  ];
  const rest = await eachLimited(plans, WRITES_IN_FLIGHT, seedIssue);
  // Last, so every write of C above was a write to a public project.
  await setProjectVisibility(LIST_PROJECTS.c, "private");

  const [a1, b1, b2] = named;
  if (a1 === undefined || b1 === undefined || b2 === undefined) {
    throw new Error("the seed wrote fewer than a1, b1 and b2");
  }
  return { a1: a1.key, b1: b1.key, b2: b2.key, issues: [...named, ...rest] };
}

/** The cross-project tree used by the hierarchy browser rows. M is the writer, who owns C. */
export interface IssuesListHierarchySeed {
  readonly base: IssuesListSeed;
  readonly p: string;
  readonly c1: string;
  readonly c2: string;
  readonly c3: string;
  readonly g1: string;
  readonly g2: string;
  readonly k: string;
  readonly q: string;
  readonly children: readonly string[];
}

/** Writes the hierarchy through the API, then interleaves its own board positions with the
 *  seed's roots. No issue takes its parent's rank, and the root has no epic label. */
export async function seedIssuesListHierarchy(): Promise<IssuesListHierarchySeed> {
  const base = await seedIssuesList();
  const make = async (
    project: string,
    title: string,
    parent?: string,
    labels: string[] = [],
    priority?: number
  ) => (await createIssue({ project, title, parent, labels, priority })).key;
  const p = await make(LIST_PROJECTS.a, "Hierarchy root");
  const c1 = await make(LIST_PROJECTS.a, "First child", p);
  const c2 = await make(LIST_PROJECTS.b, "Cross-project child", p);
  const c3 = await make(LIST_PROJECTS.c, "Private child", p);
  const g1 = await make(LIST_PROJECTS.b, "Labelled grandchild", c1, [LIST_LABEL]);
  const g2 = await make(LIST_PROJECTS.a, "Child below a private parent", c3);
  const k = await make(LIST_PROJECTS.a, "Deep child with its own priority", g1, [], 2);
  const q = await make(LIST_PROJECTS.a, "Other root");
  const children = await eachLimited(
    Array.from({ length: 300 }, (_, index) => index),
    WRITES_IN_FLIGHT,
    (index) =>
      make(index % 2 === 0 ? LIST_PROJECTS.a : LIST_PROJECTS.b, `Branch child ${index}`, c2)
  );
  const separators = base.issues.filter((issue) => issue.project !== LIST_PROJECTS.c);
  const ordered = [k, c2, ...children, g1, p, c1];
  let after: string | undefined;
  for (const [index, key] of ordered.entries()) {
    await patchIssue(key, { rank: after === undefined ? { before: base.a1 } : { after } });
    const separator = separators[index]!;
    await patchIssue(separator.key, { rank: { after: key } });
    after = separator.key;
  }
  return { base, p, c1, c2, c3, g1, g2, k, q, children };
}

/** The project an issue key belongs to: the key up to its last `-`. */
export function projectOf(key: string): string {
  return key.slice(0, key.lastIndexOf("-"));
}

/** One issue of the reference read, `GET /api/v1/issues`, with the id of its newest event, which
 *  that route does not answer, as `GET /api/v2/issues` answers it: `last_event_id`, null for an
 *  issue with no event. */
export type ReferenceIssue = IssueSummary & Pick<IssueListV2Item, "last_event_id">;

/** The reference read: `GET /api/v1/issues` with no page bound and no project, as alice, who
 *  sees every project, C included (step 3 of c-server), and each issue's `last_event_id` from
 *  every page of `GET /api/v2/issues` as alice, read by offset with no filter. It fails unless it
 *  holds C's issues, so a reference that leaves C out cannot pass for one that read it, and unless
 *  the pages answer an id, or null, for every issue it holds. */
export async function referenceIssues(seed: IssuesListSeed): Promise<ReferenceIssue[]> {
  const reference = await listIssues(undefined, { login: LIST_WRITER });
  const hidden = seed.issues.filter((issue) => issue.project === LIST_PROJECTS.c);
  const read = new Set(reference.map((issue) => issue.key));
  expect(
    hidden.filter((issue) => !read.has(issue.key)).map((issue) => issue.key),
    "the reference read holds every issue of C"
  ).toEqual([]);
  const lastEvents = new Map<string, IssueListV2Item["last_event_id"]>();
  for (let offset = 0; ; ) {
    const page = await listIssuesV2(
      { limit: LIST_PAGE, offset, sort: "rank" },
      { login: LIST_WRITER }
    );
    const items = page.items ?? [];
    for (const item of items) lastEvents.set(item.key, item.last_event_id);
    offset += items.length;
    if (items.length === 0 || offset >= page.total) break;
  }
  expect(
    reference.filter((issue) => !lastEvents.has(issue.key)).map((issue) => issue.key),
    "the reference's newest event ids answer every issue it read"
  ).toEqual([]);
  return reference.map((issue) => ({ ...issue, last_event_id: lastEvents.get(issue.key) ?? null }));
}

/** One list, in the address's words: what a row opens, and what the reference computes. */
export interface ListShape {
  readonly view?: ListView;
  readonly project?: readonly string[];
  readonly status?: readonly string[];
  /** `0` to `3`, or `none`. */
  readonly priority?: readonly string[];
  readonly label?: readonly string[];
  readonly nolabel?: readonly string[];
  /** `me`, a login, or `none`. */
  readonly assignee?: string;
  readonly roots?: boolean;
  readonly parent?: string;
  readonly ancestor?: string;
  readonly group?: ListGrouping;
  readonly sort?: ListSort;
}

/** The server's query for `shape`'s first page, in the route's own names (plan v15, "Server
 *  parts"): the view `mine` sends `assignee=me`, `triage` sends `status=triage`, `pinned` sends
 *  `pinned=true`; the label exclusion is `without_label`; the order is always sent and the
 *  grouping only where it is not `none`. */
export function listQuery(shape: ListShape): IssueListV2Query {
  const assignee = shape.view === "mine" ? ["me"] : shape.assignee ? [shape.assignee] : [];
  const status = shape.view === "triage" ? ["triage"] : [...(shape.status ?? [])];
  return {
    ...(shape.project?.length ? { project: [...shape.project] } : {}),
    ...(status.length ? { status } : {}),
    ...(shape.priority?.length ? { priority: [...shape.priority] } : {}),
    ...(shape.label?.length ? { label: [...shape.label] } : {}),
    ...(shape.nolabel?.length ? { without_label: [...shape.nolabel] } : {}),
    ...(assignee.length ? { assignee } : {}),
    ...(shape.view === "pinned" ? { pinned: true } : {}),
    ...(shape.roots ? { roots: true } : {}),
    ...(shape.parent ? { parent: shape.parent } : {}),
    ...(shape.ancestor ? { ancestor: shape.ancestor } : {}),
    ...(shape.group && shape.group !== "none" ? { group: shape.group } : {}),
    limit: LIST_PAGE,
    sort: shape.sort ?? "rank",
  };
}

/** Every page of `query`, read through `via` (a signed-in context's request client) by offset from
 *  0, until the pages reach the answer's `total` or hold `rows` rows: the joined items, and each
 *  page as it answered. The server still answers a read by offset, so this is an oracle apart from
 *  the list's own reads, which read each later page after a position (`readListPages`); its page p
 *  holds the rows from offset p * `LIST_PAGE`, the rows the list's page at place p holds after its
 *  overlap row. */
export async function readAllPages(
  query: IssueListV2Query,
  via: APIRequestContext,
  rows = Number.POSITIVE_INFINITY
): Promise<{ items: IssueListV2Item[]; pages: IssueListV2Page[] }> {
  const pages: IssueListV2Page[] = [];
  for (let offset = 0; ; ) {
    const page = await listIssuesV2({ ...query, offset }, { via });
    pages.push(page);
    const items = page.items ?? [];
    offset += items.length;
    if (items.length === 0 || offset >= page.total || offset >= rows) break;
  }
  return { items: pages.flatMap((page) => page.items ?? []), pages };
}

/** The keys of the page at `place` of `shape`, read through `via` by offset (page p holds the rows
 *  from offset p * `LIST_PAGE`): the server's own read of a page, made outside the list, which
 *  holds the same rows as the list's page at that place without the row it overlaps. */
export async function freshKeys(
  via: APIRequestContext,
  shape: ListShape,
  place: number
): Promise<string[]> {
  const page = await listIssuesV2({ ...listQuery(shape), offset: place * LIST_PAGE }, { via });
  return (page.items ?? []).map((issue) => issue.key);
}

/** Every page of `shape` as the list reads them (`listPageParameters`), through `via`: the first
 *  from the start, and each later one a row more than a page holds, after the position of the
 *  next-to-last row read before it, until the rows reach the answers' `total`. Each later answer
 *  must begin with the last row read before it, in its complete position, as the list checks it
 *  (`list-pages.ts`). Answers the rows joined, each page's own after the row it overlaps, and each
 *  page as it answered, its overlap row first. */
export async function readListPages(
  shape: ListShape,
  via: APIRequestContext
): Promise<{ items: IssueListV2Item[]; pages: IssueListV2Page[] }> {
  const order: Pick<ListAddress, "group" | "sort"> = {
    group: shape.group ?? "none",
    sort: shape.sort ?? "rank",
  };
  const items: IssueListV2Item[] = [];
  const pages: IssueListV2Page[] = [];
  for (;;) {
    const later = pages.length > 0;
    // With fewer than two rows read before it, a later page reads from the start, as the list's.
    const position = items.at(-2);
    const page = await listIssuesV2(
      {
        ...listQuery(shape),
        ...(later ? { limit: LIST_PAGE + 1 } : {}),
        ...(later && position !== undefined ? { after: listPosition(position, order) } : {}),
      },
      { via }
    );
    pages.push(page);
    const [overlap, ...rest] = page.items ?? [];
    const last = items.at(-1);
    if (later && last !== undefined) {
      expect(
        overlap === undefined ? undefined : listPosition(overlap, order),
        `page ${pages.length - 1} begins with the last row read before it`
      ).toBe(listPosition(last, order));
    }
    const own = later ? rest : (page.items ?? []);
    items.push(...own);
    if (own.length === 0 || items.length >= page.total) break;
  }
  return { items, pages };
}

/** What the reference order reads of an issue: the fields the server orders and groups by. */
type Ordered = Pick<
  ReferenceIssue,
  "created_at" | "key" | "last_event_id" | "rank" | "resolved_priority" | "status"
>;

/** Strings in byte order: the keys and ranks here are ASCII, where UTF-16 order is byte order. */
function byteOrder(left: string, right: string): number {
  return left < right ? -1 : left > right ? 1 : 0;
}

/** A resolved priority's place: 0 to 3, then none. */
function priorityPlace(issue: Ordered): number {
  return issue.resolved_priority ?? PRIORITY_CYCLE.length;
}

/** The one board order: `rank` in byte order, then `created_at` as a time, then key. */
function boardOrder(left: Ordered, right: Ordered): number {
  return (
    byteOrder(left.rank, right.rank) ||
    compareTimestamps(left.created_at, right.created_at) ||
    byteOrder(left.key, right.key)
  );
}

const SORTS: Readonly<Record<ListSort, (left: Ordered, right: Ordered) => number>> = {
  "-created": (left, right) =>
    -(compareTimestamps(left.created_at, right.created_at) || byteOrder(left.key, right.key)),
  // An issue with no event sorts as 0, which no event id is, so after every issue that has one.
  "-updated": (left, right) =>
    -((left.last_event_id ?? 0) - (right.last_event_id ?? 0) || byteOrder(left.key, right.key)),
  priority: (left, right) => priorityPlace(left) - priorityPlace(right) || boardOrder(left, right),
  rank: boardOrder,
};

/** An issue's group value under `group`, as `data-list-group` carries it. */
export function groupValue(issue: Ordered, group: ListGrouping): string | undefined {
  if (group === "project") return projectOf(issue.key);
  if (group === "status") return issue.status;
  if (group === "priority") {
    return issue.resolved_priority === null ? "none" : String(issue.resolved_priority);
  }
  return undefined;
}

/** The order of the groups themselves: project key in byte order, status in the lifecycle
 *  order, priority 0 to 3 then none. */
function groupOrder(left: Ordered, right: Ordered, group: ListGrouping): number {
  if (group === "project") return byteOrder(projectOf(left.key), projectOf(right.key));
  if (group === "status") {
    return (
      ISSUE_STATUSES.indexOf(left.status as IssueStatus) -
      ISSUE_STATUSES.indexOf(right.status as IssueStatus)
    );
  }
  if (group === "priority") return priorityPlace(left) - priorityPlace(right);
  return 0;
}

/** Issues in `group` and `sort`'s order, as the list draws them (`withGroups`). */
export function entriesOf(
  issues: readonly Ordered[],
  group: ListGrouping = "none",
  sort: ListSort = "rank"
): string[] {
  return withGroups(
    [...issues].sort((left, right) => groupOrder(left, right, group) || SORTS[sort](left, right)),
    group
  );
}

/** Issues already in their list's order as the list draws them: a `group:<value>` entry where
 *  the group value changes, and a `row:<KEY>` entry for each issue. */
export function withGroups(issues: readonly Ordered[], group: ListGrouping = "none"): string[] {
  const entries: string[] = [];
  let shownGroup: string | undefined;
  for (const issue of issues) {
    const value = groupValue(issue, group);
    if (value !== undefined && value !== shownGroup) {
      entries.push(`group:${value}`);
      shownGroup = value;
    }
    entries.push(`row:${issue.key}`);
  }
  return entries;
}

/** Whether `labels` holds `label`, folded as the server folds a label filter. */
function holdsLabel(labels: readonly string[] | null, label: string): boolean {
  return (labels ?? []).some((held) => held.toLowerCase() === label.toLowerCase());
}

/** The reference's issues `shape` lists for R: of the projects R sees, through every filter.
 *  `seen` names other projects in their place, for a row that asks what the list would hold were
 *  R to see C. */
export function expectedIssues(
  reference: readonly ReferenceIssue[],
  shape: ListShape,
  seed: IssuesListSeed,
  seen: readonly string[] = SHOWN_PROJECTS
): ReferenceIssue[] {
  const pinned = new Set(seed.issues.filter((issue) => issue.pinned).map((issue) => issue.key));
  const assignee = shape.view === "mine" ? "me" : shape.assignee;
  const status = shape.view === "triage" ? ["triage"] : shape.status;
  const byKey = new Map(reference.map((issue) => [issue.key, issue]));
  const visibleParent = (issue: ReferenceIssue) =>
    issue.parent !== null && seen.includes(projectOf(issue.parent)) ? issue.parent : null;
  const hierarchyMatches = (issue: ReferenceIssue) => {
    if (shape.roots) return visibleParent(issue) === null;
    if (shape.parent) return visibleParent(issue) === shape.parent;
    if (!shape.ancestor || issue.key === shape.ancestor) return !shape.ancestor;
    const visited = new Set<string>([issue.key]);
    let parent = visibleParent(issue);
    while (parent !== null && !visited.has(parent)) {
      if (parent === shape.ancestor) return true;
      visited.add(parent);
      const next = byKey.get(parent);
      parent = next === undefined ? null : visibleParent(next);
    }
    return false;
  };
  return reference.filter(
    (issue) =>
      seen.includes(projectOf(issue.key)) &&
      hierarchyMatches(issue) &&
      (shape.project === undefined ||
        shape.project.length === 0 ||
        shape.project.includes(projectOf(issue.key))) &&
      (status === undefined || status.length === 0 || status.includes(issue.status)) &&
      (shape.priority === undefined ||
        shape.priority.length === 0 ||
        shape.priority.includes(
          issue.resolved_priority === null ? "none" : String(issue.resolved_priority)
        )) &&
      (shape.label ?? []).every((label) => holdsLabel(issue.labels, label)) &&
      !(shape.nolabel ?? []).some((label) => holdsLabel(issue.labels, label)) &&
      (assignee === undefined ||
        (assignee === "none"
          ? issue.assignee === null
          : issue.assignee === (assignee === "me" ? LIST_READER : assignee))) &&
      (shape.view !== "pinned" || pinned.has(issue.key))
  );
}

/** The entries R's list `shape` draws, by the reference order. */
export function expectedEntries(
  reference: readonly ReferenceIssue[],
  shape: ListShape,
  seed: IssuesListSeed
): string[] {
  return entriesOf(expectedIssues(reference, shape, seed), shape.group, shape.sort);
}

/** The keys of the `row:` entries, in order. */
export function rowKeys(entries: readonly string[]): string[] {
  return entries.filter((entry) => entry.startsWith("row:")).map((entry) => entry.slice(4));
}

/** The list's rows: each a table row carrying `data-issue-key`. */
export function listRows(page: Page): Locator {
  return page.locator("[data-issue-key]");
}

/** The list's row of `key`. */
export function listRow(page: Page, key: string): Locator {
  return page.locator(`[data-issue-key="${key}"]`);
}

/** One of the four view chips. */
export function viewChip(page: Page, name: "Mine" | "Triage" | "Pinned" | "All"): Locator {
  return page.getByRole("button", { exact: true, name }).and(page.locator("[aria-pressed]"));
}

/** The list's own loading state, by its exact name: the shell's `Loading navigation` and
 *  `Loading Dispatch` are statuses too. */
export function listLoading(page: Page): Locator {
  return page.getByRole("status", { exact: true, name: "Loading issues" });
}

/** The list's error state: an alert that offers the retry. */
export function listError(page: Page): Locator {
  return page.getByRole("alert").filter({ has: page.getByRole("button", { name: /^Retry/ }) });
}

/** The error state's retry. */
export function listRetry(page: Page): Locator {
  return listError(page).getByRole("button", { name: /^Retry/ });
}

/** The list's empty state. */
export function listEmpty(page: Page): Locator {
  return page.getByText(/^No issues\b/);
}

/** `text` as a pattern that matches it literally. */
export function literally(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** Holds that `row` shows `issue`'s status, key, title, labels, project, holder and age: its
 *  accessible name, which a row takes from its cells' text and their marks' names, names each,
 *  and its age is a `<time>` of the issue's `created_at`. The project is read by its name, or by
 *  its key standing alone (not as the head of the issue's key). */
export async function expectRowShows(row: Locator, issue: SeededIssue): Promise<void> {
  const words = [statusLabel(issue.status), issue.key, issue.title, ...issue.labels];
  if (issue.holder !== undefined) {
    words.push(sessionLabel(issue.holder.sessionId, issue.holder.title));
  }
  for (const word of words) {
    await expect(row).toHaveAccessibleName(new RegExp(literally(word)));
  }
  await expect(row).toHaveAccessibleName(
    new RegExp(
      `${literally(PROJECT_NAMES[issue.project] ?? issue.project)}|\\b${literally(issue.project)}\\b(?!-)`
    )
  );
  await expect(row.locator(`time[datetime="${issue.createdAt}"]`)).toHaveCount(1);
}

/** A page as the list holds it (`ListPage`, `list-pages.ts`): the answer, its `items` the page's
 *  own rows, and `overlap` the row a later page's answer begins with, the last row the list held
 *  before the page; null for a read from the start. */
export type HeldListPage = IssueListV2Page & { readonly overlap: IssueListV2Item | null };

/** One read of the list, `GET /api/v2/issues`, as the page sent it. */
export interface ListRead {
  readonly url: URL;
  /** Which list it reads (`listIdentity`), so the reads of one list's pages name one list whatever
   *  their place and whatever order the page wrote its parameters in. */
  readonly list: string;
  /** The position it reads after, the next-to-last row the list held before the page
   *  (`listPageParameters`); none for a read from the start. */
  readonly after: string | undefined;
  /** Its place in the list's chain of pages, the place `issuesListQueryKey` keys it by
   *  (`placeOf`); undefined while no answered read leads to the position it reads after. */
  readonly place: number | undefined;
  /** The position the list reads the page after this one after, once this read has answered
   *  (`nextPosition`). */
  next?: string;
  readonly sentAt: number;
  answeredAt?: number;
  status?: number;
  /** The page it answered, where it answered 200, as the list holds it. */
  page?: HeldListPage;
}

/** Which list a read of `GET /api/v2/issues` reads (`ListRead.list`): its parameters, sorted, as
 *  the list's own identity names them (`listParameters`), with the page bound in place of the one
 *  row more a read after a position asks for, and without that position. */
export function listIdentity(url: URL): string {
  const later = url.searchParams.has("after");
  return [...url.searchParams]
    .filter(([name]) => name !== "after")
    .map(([name, value]) =>
      name === "limit" && later ? `${name}=${Number(value) - 1}` : `${name}=${value}`
    )
    .sort()
    .join("&");
}

/** Whether a request is a read of the list. */
export function isListRead(url: URL, method: string): boolean {
  return method === "GET" && url.pathname === "/api/v2/issues";
}

/** Whether `url` is exactly a page read the list at `address` sends (`listPageParameters`): its
 *  first page's, from the start, or a later page's, a row more than a page holds after the one
 *  position it names. No page read sends an offset. */
export function isPageReadOf(url: URL, address: ListAddress): boolean {
  const after = url.searchParams.getAll("after");
  if (after.length > 1) return false;
  const expected = listPageParameters(address, after.length === 0 ? 0 : 1, after[0]);
  const sorted = (pairs: readonly (readonly [string, string])[]) =>
    JSON.stringify(pairs.map(([name, value]) => `${name}=${value}`).sort());
  return sorted([...url.searchParams]) === sorted(expected);
}

/** The position the list reads the page after the one `items` answered after, once it holds that
 *  page: the next-to-last row of the list through it, which is the answer's own next-to-last row,
 *  since a later page's answer begins with the last row the list held before it. Undefined for an
 *  answer of fewer than two rows. A position is written in the read's own grouping and sort, as
 *  `listPosition` writes it. */
export function nextPosition(url: URL, items: readonly IssueListV2Item[]): string | undefined {
  const row = items.at(-2);
  if (row === undefined) return undefined;
  return listPosition(row, {
    group: (url.searchParams.get("group") ?? "none") as ListGrouping,
    sort: (url.searchParams.get("sort") ?? "rank") as ListSort,
  });
}

/** What placing a read of the list takes: which list it reads, the position it reads after, and
 *  the position the read of the page after it is sent after, once it has answered. */
export interface PageLink {
  readonly list: string;
  readonly after: string | undefined;
  readonly next?: string;
}

/** The place of `links[at]` in its list's chain of pages, `links` being the list's reads in the
 *  order the page sent them: 0 for a read from the start; for a read after a position, one more
 *  than the place of the newest read of the same list before it whose answer leads to that
 *  position (`nextPosition`), since the list reads a page only once it holds the page before it.
 *  Undefined while no read before it that has answered leads there. */
export function placeOf(links: readonly PageLink[], at: number): number | undefined {
  const read = links[at];
  if (read === undefined) return undefined;
  if (read.after === undefined) return 0;
  for (let before = at - 1; before >= 0; before -= 1) {
    const link = links[before] as PageLink;
    if (link.list !== read.list || link.next !== read.after) continue;
    const place = placeOf(links, before);
    return place === undefined ? undefined : place + 1;
  }
  return undefined;
}

/** Every read of the list a page sends, with its answer. */
export interface ListReads {
  readonly all: readonly ListRead[];
  /** The reads sent at or after `at` (`Date.now()`). */
  since(at: number): ListRead[];
  /** The newest answered read of the page at `place` of `list`: the page as the list holds it. */
  newest(list: string, place: number): ListRead | undefined;
  /** Whether no read is out and none has ended for `ms`. */
  quietFor(ms: number): boolean;
  /** Waits until `quietFor(300)`: the list has read what the last scroll or event asked. */
  settled(): Promise<void>;
}

/** Starts recording every read of the list `page` sends, with what each answered. */
export function watchListReads(page: Page): ListReads {
  const all: ListRead[] = [];
  const out = new Map<Request, ListRead>();
  let lastEndedAt = Date.now();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!isListRead(url, request.method())) return;
    const at = all.length;
    const read: ListRead = {
      after: url.searchParams.get("after") ?? undefined,
      list: listIdentity(url),
      get place() {
        return placeOf(all, at);
      },
      sentAt: Date.now(),
      url,
    };
    all.push(read);
    out.set(request, read);
  });
  const end = async (request: Request, answered: boolean) => {
    const read = out.get(request);
    if (read === undefined) return;
    try {
      const response = answered ? await request.response() : null;
      read.status = response?.status() ?? 0;
      if (response?.ok()) {
        const answer = (await response.json()) as IssueListV2Page;
        const items = answer.items ?? [];
        read.next = nextPosition(read.url, items);
        read.page =
          read.after === undefined
            ? { ...answer, overlap: null }
            : { ...answer, items: items.slice(1), overlap: items[0] ?? null };
      }
    } catch {
      // The document that sent it is gone, and its body with it.
    } finally {
      read.answeredAt = Date.now();
      out.delete(request);
      lastEndedAt = Date.now();
    }
  };
  page.on("requestfinished", (request) => void end(request, true));
  page.on("requestfailed", (request) => void end(request, false));
  const quietFor = (ms: number) => out.size === 0 && Date.now() - lastEndedAt >= ms;
  return {
    all,
    newest: (list, place) =>
      [...all]
        .reverse()
        .find((read) => read.list === list && read.place === place && read.page !== undefined),
    quietFor,
    settled: () =>
      expect
        .poll(() => quietFor(300), {
          intervals: [50],
          message: "the list's reads never settled",
          timeout: 30_000,
        })
        .toBe(true),
    since: (at) => all.filter((read) => read.sentAt >= at),
  };
}

/** One PATCH of an issue the page sent, with the server's answer once it came. */
export interface IssueWrite {
  readonly path: string;
  readonly body: unknown;
  /** The answer's status, `0` for a request that failed; unset while the answer is out. */
  status?: number;
  /** The answer's body, as the server sent it. */
  answer?: string;
}

/** Records every PATCH of an issue the page sends, in the order it sends them, each with the
 *  server's status and answer once the answer has come. */
export function recordIssueWrites(page: Page): IssueWrite[] {
  const writes: IssueWrite[] = [];
  const out = new Map<Request, IssueWrite>();
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() !== "PATCH" || !path.startsWith("/api/v1/issues/")) return;
    const write: IssueWrite = { body: request.postDataJSON(), path };
    writes.push(write);
    out.set(request, write);
  });
  const end = async (request: Request, answered: boolean) => {
    const write = out.get(request);
    if (write === undefined) return;
    out.delete(request);
    let status = 0;
    try {
      const response = answered ? await request.response() : null;
      status = response?.status() ?? 0;
      write.answer = await response?.text();
    } catch {
      // The document that sent it is gone, and the answer's body with it.
    } finally {
      write.status = status;
    }
  };
  page.on("requestfinished", (request) => void end(request, true));
  page.on("requestfailed", (request) => void end(request, false));
  return writes;
}

/** One element the list draws now, with what says where the page put it:
 *  its place among the sampled elements in document order (`domOrder`),
 *  its list and table indexes, its box, its transform and position,
 *  the label of the table holding it,
 *  and the scroll of the nearest box around it a reader scrolls,
 *  or of the document where none is. */
interface DrawnElement {
  readonly ariaRowIndex: string | null;
  readonly bottom: number;
  readonly dataIndex: string | null;
  readonly domOrder: number;
  readonly entry: string;
  readonly position: string;
  readonly scrollHeight: number | null;
  readonly scrollTop: number | null;
  readonly table: string | null;
  readonly top: number;
  readonly transform: string;
}

/** The rows and group rows the list draws now, top to bottom,
 *  each as a `DrawnElement` whose `entry` is `row:<KEY>` or `group:<value>`.
 *  An element carrying `data-issue-key` that is not a row fails it. */
// Query inside the evaluation: a locator's query and evaluation are two round trips, and a virtualized list can unmount rows between them.
function drawnSample(page: Page): Promise<DrawnElement[]> {
  return page.evaluate(() => {
    const elements = document.querySelectorAll("[data-issue-key], [data-list-group]");
    return [...elements]
      .map((element, domOrder) => {
        const key = element.getAttribute("data-issue-key");
        if (key !== null && element.tagName !== "TR" && element.getAttribute("role") !== "row") {
          throw new Error(`data-issue-key="${key}" is on a ${element.tagName}, not on a row`);
        }
        let scroller = element.parentElement;
        while (
          scroller !== null &&
          !/^(auto|scroll|overlay)$/.test(getComputedStyle(scroller).overflowY)
        ) {
          scroller = scroller.parentElement;
        }
        const scrolls = scroller ?? document.scrollingElement;
        const rect = element.getBoundingClientRect();
        const style = getComputedStyle(element);
        return {
          ariaRowIndex: element.getAttribute("aria-rowindex"),
          bottom: rect.bottom,
          dataIndex: element.getAttribute("data-index"),
          domOrder,
          entry: key === null ? `group:${element.getAttribute("data-list-group")}` : `row:${key}`,
          position: style.position,
          scrollHeight: scrolls?.scrollHeight ?? null,
          scrollTop: scrolls?.scrollTop ?? null,
          table: element.closest("table")?.getAttribute("aria-label") ?? null,
          top: rect.top,
          transform: style.transform,
        };
      })
      .sort((left, right) => left.top - right.top);
  });
}

/** The rows and group rows the list draws now, top to bottom, as `row:<KEY>` and
 *  `group:<value>`. An element carrying `data-issue-key` that is not a row fails it. */
export async function drawnEntries(page: Page): Promise<string[]> {
  return (await drawnSample(page)).map(({ entry }) => entry);
}

/** The keys of the first `count` rows the list draws now, for a poll that waits on them. */
export async function drawnTop(page: Page, count: number): Promise<string[]> {
  return rowKeys(await drawnEntries(page)).slice(0, count);
}

/** Scrolls every scroller around the list's first drawn entry, and the window, to its top: a
 *  scroll up reads nothing, since every page above was read on the way down. */
export async function scrollListToTop(page: Page): Promise<void> {
  await page.evaluate(() => {
    const entry = document.querySelectorAll("[data-issue-key], [data-list-group]")[0];
    if (entry === undefined) return;
    for (let node = entry.parentElement; node !== null; node = node.parentElement) {
      if (node.scrollHeight > node.clientHeight) node.scrollTop = 0;
    }
    window.scrollTo(0, 0);
  });
}

/** Scrolls the lowest entry the list draws to the top of the view, as a reader reads on. */
async function scrollPastDrawn(page: Page): Promise<void> {
  await page.evaluate(() => {
    const elements = document.querySelectorAll("[data-issue-key], [data-list-group]");
    let lowest: Element | undefined;
    for (const element of elements) {
      if (
        lowest === undefined ||
        element.getBoundingClientRect().top > lowest.getBoundingClientRect().top
      ) {
        lowest = element;
      }
    }
    lowest?.scrollIntoView({ block: "start" });
  });
}

/** A window `mergeDrawn` refuses.
 *  `named` is how many of the window's first entries its message names. */
class WindowRefused extends Error {
  readonly named: number;

  constructor(message: string, named: number) {
    super(message);
    this.named = named;
  }
}

/** Adds to `entries` what `drawn`, a window of the list read after `entries`, holds past them,
 *  and answers how many it added. The window starts at or above the last entry read, since each
 *  scroll puts the lowest drawn entry at the top; a window that shares no entry with what was
 *  read, or whose overlap reads in another order, fails the read rather than leave a gap. */
function mergeDrawn(entries: string[], drawn: readonly string[]): number {
  if (drawn.length === 0) return 0;
  const last = entries.length - 1;
  if (last < 0) {
    entries.push(...drawn);
    return drawn.length;
  }
  const at = drawn.lastIndexOf(entries[last] as string);
  if (at === -1) {
    if (drawn.every((entry) => entries.includes(entry))) return 0;
    throw new WindowRefused(
      `the list drew ${drawn.slice(0, 3).join(", ")}… sharing no entry with the rows read before (last ${entries[last]})`,
      3
    );
  }
  for (let back = 1; back <= at && last - back >= 0; back += 1) {
    if (entries[last - back] !== drawn[at - back]) {
      throw new WindowRefused(
        `the list's order changed while it was read: ${drawn.slice(0, at + 1).join(", ")} after ${entries.slice(last - at).join(", ")}`,
        at + 1
      );
    }
  }
  const fresh = drawn.slice(at + 1);
  entries.push(...fresh);
  return fresh.length;
}

/**
 * Reads the list from its top as a reader scrolls it: each turn waits until the list's reads have
 * settled and merges every sampled drawn window in chronological order until two reads a poll
 * apart agree. It then scrolls the lowest drawn entry to the top, so the list reads each next page
 * as the view nears it. It ends when `until` drawn rows have been read, or, without `until`, when
 * two turns in a row add nothing across all their samples: the list's end.
 * The list must show at least one row.
 * A window that fails the read fails it with a line for each drawn entry its failure names,
 * as the page drew it (`DrawnElement`).
 */
export async function readList(page: Page, reads: ListReads, until?: number): Promise<string[]> {
  await expect(listRows(page).first()).toBeVisible();
  await scrollListToTop(page);
  const entries: string[] = [];
  for (let unchanged = 0; unchanged < 2; ) {
    await reads.settled();
    const before = entries.length;
    await settledValue("the list's drawn rows", async () => {
      const sample = await drawnSample(page);
      const drawn = sample.map(({ entry }) => entry);
      try {
        mergeDrawn(entries, drawn);
      } catch (error) {
        if (!(error instanceof WindowRefused)) throw error;
        const named = sample.slice(0, error.named).map((element) => JSON.stringify(element));
        throw new Error([error.message, "as drawn, top to bottom:", ...named].join("\n"));
      }
      return drawn;
    });
    const added = entries.length - before;
    if (until !== undefined && rowKeys(entries).length >= until) return entries;
    unchanged = added === 0 ? unchanged + 1 : 0;
    await scrollPastDrawn(page);
  }
  if (until !== undefined) {
    throw new Error(`the list ended after ${rowKeys(entries).length} rows, short of ${until}`);
  }
  return entries;
}

/** The labels of the list's filters, as its declaration names them. */
export type FilterLabel =
  | "Project"
  | "Status"
  | "Priority"
  | "Has label"
  | "Does not have label"
  | "Assignee";

/** The labels of the list's grouping and order. */
export type DisplayLabel = "Group by" | "Sort by";

/** Any dialog the page holds open but the phone's navigation sheet. */
function openPanels(page: Page): Locator {
  return page.getByRole("dialog", { name: /^(?!Navigation$)/ });
}

/**
 * Picks `option` in the control `label` names, as a reader does, and shuts what it opened. The
 * control is its trigger (`listTrigger`, holding `aria-haspopup`) where the page draws it, else it
 * is reached through the control row's filter panel (a filter) or display menu (the grouping and
 * the order), which are opened first; in a display menu the control may also be a group of radios
 * named by its label.
 */
export async function pickListControl(
  page: Page,
  label: FilterLabel | DisplayLabel,
  option: string
): Promise<void> {
  const controls = page
    .getByRole("region", { exact: true, name: "Issues" })
    .getByRole("group", { exact: true, name: "View" })
    .locator("..");
  const triggerIn = (scope: Locator | Page) =>
    listTrigger(scope, label).and(page.locator("[aria-haspopup]"));
  const display = label === "Group by" || label === "Sort by";
  const folded = control(controlRow(page), display ? CONTROL.displayMenu : CONTROL.panelTrigger);
  const where = await settledState(`the ${label} control`, [
    ["drawn", triggerIn(controls)],
    ["folded", folded],
  ]);
  let scope: Locator | Page = controls;
  if (where === "folded" && display) {
    if ((await expandedState("the display menu", folded)) === "shut") await folded.click();
    scope = openPanels(page);
    const radios = scope.getByRole("group", { exact: true, name: label });
    const shape = await settledState(`the ${label} control`, [
      ["radios", radios],
      ["trigger", triggerIn(scope)],
    ]);
    if (shape === "radios") {
      await radios.getByRole("radio", { exact: true, name: option }).click();
      await shutListControls(page);
      return;
    }
  } else if (where === "folded") {
    scope = await openFilterPanel(page);
  }
  const trigger = triggerIn(scope);
  if ((await expandedState(`the ${label} control`, trigger)) === "shut") await trigger.click();
  // The visible trigger's popup role is fixed, not a loading state.
  if ((await trigger.getAttribute("aria-haspopup")) === "dialog") {
    await page
      .getByRole("dialog", { exact: true, name: label })
      .getByRole("radio", { exact: true, name: option })
      .click();
  } else {
    await listOf(trigger).getByRole("option", { exact: true, name: option }).click();
  }
  await shutListControls(page);
}

/** Shuts every list and panel a pick left open, by Escape, as a reader does. */
async function shutListControls(page: Page): Promise<void> {
  for (const open of [page.getByRole("listbox"), openPanels(page)]) {
    const state = await settledState("the list's controls", [
      ["open", open.first()],
      ["shut", page.locator("body").filter({ hasNot: open })],
    ]);
    if (state === "open") await page.keyboard.press("Escape");
    await expect(open).toHaveCount(0);
  }
}

/** The list's address now: its search parameters. */
export function addressOf(page: Page): URLSearchParams {
  return new URL(page.url()).searchParams;
}
