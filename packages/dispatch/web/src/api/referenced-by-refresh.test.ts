import { expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import {
  InfiniteQueryObserver,
  QueryClient,
  type QueryKey,
  QueryObserver,
} from "@tanstack/react-query";

import {
  type ReferencedByPage,
  referencedByCountQuery,
  referencedByPagesQuery,
} from "../features/refs/referenced-by-pages";
import { api } from "./client";
import { eventRefreshTargets, unknownEventTargets } from "./event-refresh";
import { type RefreshTarget, refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

// An issue's Referenced by list is read a page at a time on both issue pages
// (`features/refs/referenced-by-pages.ts`): its pages under `["referenced-by", <issue>, <surface>]`
// and, on the new page, its count under `["referenced-by-count", <issue>, <surface>]`, two families
// of their own beside the whole read's panel, `["references", "to", <issue>]`. Each event that
// refreshes that panel refreshes the issue's pages too, or the list would draw rows its panel no
// longer holds. A read of the first page reads the count, so a refresh chooses a count only where
// it chooses no page of its issue and surface: where none is held, and where the rule tests the
// rows the pages hold, finds none of them, and the last page held says rows follow it, among which
// the changed edge can stand.

const ISSUES = ["CORE-0", "CORE-1", "CORE-8", "CORE-9"] as const;
type Issue = (typeof ISSUES)[number];

/** An issue whose list the cache holds in the odd shapes a held value can take: header pages
 *  holding no page, a details page whose rows are null, and a count of none, with no panel. Every
 *  rule's check runs over them as over the others. */
const ODD = "CORE-7";

/** An issue whose count the cache holds while it holds no page of its list: the list was closed
 *  long enough for its pages to leave the cache. */
const UNHELD = "CORE-5";

/** A document of CORE-3, a block of which cites CORE-8. */
const DOCUMENT = "11111111-1111-4111-8111-111111111111";
/** A document of project CORE on no issue, a block of which cites CORE-9. */
const PROJECT_DOCUMENT = "22222222-2222-4222-8222-222222222222";
/** A comment on CORE-2, a block of which cites CORE-1. */
const COMMENT = "33333333-3333-4333-8333-333333333333";
/** A message on CORE-2. */
const MESSAGE = "44444444-4444-4444-8444-444444444444";

const referenceOf = (key: string) => `dispatch://${key}`;

/** The reads of one issue's list a refresh can reach. */
const READS = {
  count: (key: string): QueryKey => ["referenced-by-count", referenceOf(key), "details"],
  details: (key: string): QueryKey => ["referenced-by", referenceOf(key), "details"],
  header: (key: string): QueryKey => ["referenced-by", referenceOf(key), "header"],
  panel: (key: string): QueryKey => ["references", "to", referenceOf(key)],
} as const;
type Read = keyof typeof READS;

const edge = (kind: string, node: object) => ({
  created_at: "2026-11-30T00:00:00Z",
  direction: "in",
  kind,
  node,
  source_seq: 1,
});

/** CORE-1, the issue each issue edge comes from: CORE-0's child, which waits on CORE-9. */
const FROM_ISSUE = { id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: "dispatch://CORE-1" };
/** A block of the document `document` (`slug` of `owner`), with `parent` the document. */
const documentBlock = (document: string, address: string) => ({
  block_id: "b1",
  document: address,
  id: `${document}#b1`,
  kind: "block",
  parent: { id: document, kind: "artifact", ref: address },
  ref: `${address}#b-b1`,
});
const FROM_DOCUMENT_BLOCK = {
  ...documentBlock(DOCUMENT, "dispatch://CORE-3/artifact/notes-md"),
  issue_key: "CORE-3",
};
const FROM_PROJECT_DOCUMENT_BLOCK = documentBlock(PROJECT_DOCUMENT, "dispatch://CORE/notes-md");
const FROM_COMMENT_BLOCK = {
  block_id: "b1",
  id: `comment/${COMMENT}#b1`,
  issue_key: "CORE-2",
  kind: "block",
  parent: { id: COMMENT, kind: "comment", ref: `dispatch://CORE-2/comment/${COMMENT}` },
  ref: `dispatch://CORE-2/comment/${COMMENT}#b-b1`,
};

/** The edges into `key` the whole read holds: one from an issue, one from a block of a document,
 *  or one from a block of a comment. */
function edgesInto(key: Issue): readonly object[] {
  switch (key) {
    case "CORE-0":
      return [edge("child_of", FROM_ISSUE)];
    case "CORE-1":
      return [edge("mentions", FROM_COMMENT_BLOCK)];
    case "CORE-8":
      return [edge("mentions", FROM_DOCUMENT_BLOCK)];
    case "CORE-9":
      return [edge("blocked_by", FROM_ISSUE), edge("mentions", FROM_PROJECT_DOCUMENT_BLOCK)];
  }
}

const nodeOf = (key: string) => ({
  id: key,
  issue_key: key,
  kind: "issue",
  project: "CORE",
  ref: referenceOf(key),
});

/** The page `GET /api/v1/reference-rows` answers for `key`'s list, holding `items`. */
function pageOf(key: string, items: readonly object[] | null, more = false) {
  return { items, limit: 20, more, node: nodeOf(key), offset: 0, sources: [], total: null };
}

/** Where the pages of one issue stop short of the edges its whole read holds: they hold the
 *  first `held` of them, and their last page says whether rows follow it (`more`). */
interface Cut {
  readonly issue: Issue;
  readonly held: number;
  readonly more: boolean;
}

/** What the cache holds of each issue's list: its panel, its pages on each surface and its count,
 *  each holding the same rows unless `cut` says otherwise; the odd shapes of `ODD`'s; and the count
 *  alone of `UNHELD`'s. */
function held(cut?: Cut): readonly { readonly data: unknown; readonly key: QueryKey }[] {
  return [
    ...ISSUES.flatMap((key) => {
      const edges = edgesInto(key);
      const rows = cut?.issue === key ? edges.slice(0, cut.held) : edges;
      const pages = { pageParams: [0], pages: [pageOf(key, rows, cut?.issue === key && cut.more)] };
      return [
        { data: { edges, node: nodeOf(key) }, key: READS.panel(key) },
        { data: pages, key: READS.header(key) },
        { data: pages, key: READS.details(key) },
        { data: { count: edges.length }, key: READS.count(key) },
      ];
    }),
    { data: { pageParams: [], pages: [] }, key: READS.header(ODD) },
    { data: { pageParams: [0], pages: [pageOf(ODD, null)] }, key: READS.details(ODD) },
    { data: { count: 0 }, key: READS.count(ODD) },
    { data: { count: 3 }, key: READS.count(UNHELD) },
  ];
}

interface Reached extends Record<Read, Issue[]> {
  /** Whether the refresh reached the count of `UNHELD`, which holds no page. */
  readonly unheldCount: boolean;
}

/** Caches every issue's reads, refreshes for `targets`, and answers which issues' reads of each
 *  kind the refresh reached. Each check of a target runs over every held value its key reaches,
 *  `ODD`'s among them, and none may throw. */
function reachedBy(targets: readonly RefreshTarget[], cut?: Cut): Reached {
  const client = new QueryClient();
  try {
    for (const read of held(cut)) client.setQueryData(read.key, read.data);
    refreshQueries(client, targets);
    const invalidated = (key: QueryKey) => client.getQueryState(key)?.isInvalidated === true;
    const reached = (read: Read) => ISSUES.filter((key) => invalidated(READS[read](key)));
    return {
      count: reached("count"),
      details: reached("details"),
      header: reached("header"),
      panel: reached("panel"),
      unheldCount: invalidated(READS.count(UNHELD)),
    };
  } finally {
    client.clear();
  }
}

function event(
  type: DispatchEvent["type"],
  payload: Record<string, unknown>,
  owner: string | null = "CORE-1",
  scope: Record<string, unknown> = {}
): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-11-30T00:00:00Z",
    id: 12,
    issue_key: owner,
    notify: true,
    payload,
    project: "CORE",
    seq: 4,
    type,
    ...scope,
  } as unknown as DispatchEvent;
}

/** An `issue.updated` of CORE-1 as the server writes it, naming what it moved. */
function issueUpdate(changed: readonly string[], fields: Record<string, unknown>): DispatchEvent {
  return event("issue.updated", {
    assignee: null,
    blocked_by: [],
    changed,
    closed_at: null,
    key: "CORE-1",
    parent: null,
    priority: 1,
    project: "CORE",
    resolved_priority: 1,
    status: "in_progress",
    title: "Ship the release",
    ...fields,
  });
}

/** A write of the project document, which belongs to no issue. */
function projectDocumentEvent(type: DispatchEvent["type"]): DispatchEvent {
  return event(
    type,
    { artifact: { id: PROJECT_DOCUMENT, name: "Notes", slug: "notes-md" } },
    null,
    { artifact_id: PROJECT_DOCUMENT }
  );
}

/** One event a rule of `api/event-refresh.ts` reads, and whether that rule chooses the reads it
 *  refreshes by testing what a held read holds (`referencePanels`), which it then does for a held
 *  count of no held page too. */
interface Row {
  readonly name: string;
  readonly targets: readonly RefreshTarget[];
  readonly testsHeldReads: boolean;
}

const known = (name: string, raw: DispatchEvent, testsHeldReads: boolean): Row => ({
  name: `${name} (${raw.type})`,
  targets: eventRefreshTargets(raw, "alice"),
  testsHeldReads,
});

const KNOWN_ROWS: readonly Row[] = [
  known(
    "a document uploaded to the issue",
    event("artifact.created", { artifact: { id: DOCUMENT, slug: "notes-md" } }),
    false
  ),
  known(
    "a document of the issue renamed",
    event("artifact.renamed", {
      artifact: { id: DOCUMENT, name: "Launch notes", slug: "notes-md" },
      previous_name: "Lanuch notes",
    }),
    false
  ),
  known(
    "a document of the issue removed",
    event("artifact.removed", { artifact: { id: DOCUMENT, name: "Notes", slug: "notes-md" } }),
    true
  ),
  known(
    "a document of the issue restored",
    event("artifact.restored", { artifact: { id: DOCUMENT, name: "Notes", slug: "notes-md" } }),
    true
  ),
  known("a project document removed", projectDocumentEvent("artifact.removed"), true),
  known("a project document restored", projectDocumentEvent("artifact.restored"), true),
  known(
    "a document of the issue retired",
    event("document.retired", { artifact_id: DOCUMENT }),
    false
  ),
  known(
    "a child added to the issue",
    event("child.added", { child_key: "CORE-1" }, "CORE-0"),
    false
  ),
  known(
    "a child removed from the issue",
    event("child.removed", { child_key: "CORE-1" }, "CORE-0"),
    false
  ),
  known(
    "an issue that moves to another parent and waits on another issue",
    issueUpdate(["parent", "blocked_by"], { blocked_by: ["CORE-9"], parent: "CORE-8" }),
    true
  ),
  known("an issue that stops waiting and has no parent", issueUpdate(["blocked_by"], {}), true),
  known(
    "a comment's edit",
    event("comment.edited", { body: "Edited.", id: COMMENT }, "CORE-2"),
    true
  ),
  known("a comment's delete", event("comment.deleted", { id: COMMENT }, "CORE-2"), true),
  known(
    "a message's edit",
    event("message.edited", { body: "Edited.", id: MESSAGE }, "CORE-2"),
    true
  ),
  known("a message's delete", event("message.deleted", { id: MESSAGE }, "CORE-2"), true),
  known(
    "a reply to a block of a comment",
    event(
      "comment.created",
      { body: "Agreed.", id: "c-2", reply_block: { node: `comment/${COMMENT}#b1` } },
      "CORE-2"
    ),
    true
  ),
  known(
    "a citation of an issue the server names",
    event("message.created", {
      id: "message-2",
      references_changed: [{ id: "CORE-9", kind: "issue" }],
    }),
    false
  ),
  known(
    "a citation past the server's cap of issues",
    event("message.created", {
      id: "message-2",
      references_changed: [],
      references_changed_truncated_kinds: ["issue"],
    }),
    true
  ),
  known(
    "a citation cut by an older server that names no kind",
    event("message.created", {
      id: "message-2",
      references_changed: [],
      references_changed_truncated: true,
    }),
    true
  ),
  known(
    "a citation cut of a kind this build does not know",
    event("message.created", {
      id: "message-2",
      references_changed: [],
      references_changed_truncated_kinds: ["widget"],
    }),
    true
  ),
];

/** The events `event-compatibility.test.ts` reads as unknown ones, by the scope each names. */
const UNKNOWN_EVENTS: Readonly<Record<string, readonly [unknown, boolean]>> = {
  issue: [{ issue_key: "CORE-1", project: "CORE" }, true],
  "issue in the payload": [{ payload: { issue_key: "CORE-1" } }, true],
  "issue as the payload's key": [{ payload: { key: "CORE-1" } }, true],
  document: [{ artifact_id: DOCUMENT, project: "CORE" }, true],
  "document in the payload": [{ payload: { artifact_id: DOCUMENT } }, true],
  "document as the payload's artifact": [{ payload: { artifact: { id: DOCUMENT } } }, true],
  "anchored payload": [{ payload: { anchor: { artifact_id: DOCUMENT } } }, true],
  "block payload": [{ payload: { block_artifact: { id: DOCUMENT } } }, true],
  "issue and document": [{ artifact_id: DOCUMENT, issue_key: "CORE-1" }, true],
  "issue and document in the payload": [
    { payload: { artifact_id: DOCUMENT, issue_key: "CORE-1" } },
    true,
  ],
  project: [{ project: "CORE" }, false],
  unscoped: [{ payload: {} }, false],
};

const ROWS: readonly Row[] = [
  ...KNOWN_ROWS,
  ...Object.entries(UNKNOWN_EVENTS).map(([name, [raw, testsHeldReads]]) => ({
    name: `an unknown ${name} event`,
    targets: unknownEventTargets(raw),
    testsHeldReads,
  })),
];

for (const { name, targets } of ROWS) {
  test(`${name}: each issue whose panel it refreshes has its Referenced by pages refreshed too, and no count beside a page held`, () => {
    const reached = reachedBy(targets);
    expect({
      count: reached.count,
      details: reached.details,
      header: reached.header,
    }).toEqual({ count: [], details: reached.panel, header: reached.panel });
  });
}

for (const { name, targets, testsHeldReads } of ROWS) {
  test(`${name}: a held count of no held page is refreshed where the rule tests what held reads hold`, () => {
    expect(reachedBy(targets).unheldCount).toBe(testsHeldReads);
  });
}

// The rows above hold the pages to the panel, so a rule that reached no panel would hold nothing:
// the known events reach the panels each rule chooses, by its key, by its node and by an edge it
// lists, and the unknown events of an issue reach its own.
test("the events above reach the panels their rules choose: by key, by node and by a listed edge", () => {
  const panels = (name: string) => {
    const row = ROWS.find((each) => each.name.startsWith(name));
    if (row === undefined) throw new Error(`no row is named ${name}`);
    return reachedBy(row.targets).panel;
  };
  expect({
    byBlock: panels("a document of the issue removed"),
    byEdge: panels("an issue that stops waiting and has no parent"),
    byKey: panels("a child added to the issue"),
    byNode: panels("a citation past the server's cap of issues"),
    byProjectBlock: panels("a project document removed"),
    moved: panels("an issue that moves to another parent and waits on another issue"),
    unknown: panels("an unknown issue event"),
  }).toEqual({
    byBlock: ["CORE-1", "CORE-8"],
    byEdge: ["CORE-0", "CORE-9"],
    byKey: ["CORE-0"],
    byNode: [...ISSUES],
    byProjectBlock: ["CORE-9"],
    moved: ["CORE-0", "CORE-8", "CORE-9"],
    unknown: ["CORE-1"],
  });
});

// The changed edge stands past the pages held: the whole read holds it, the pages do not. Where
// the last page held says rows follow it, the edge can be among them, so the count is read again
// while no page held moves; where it says none follow, the pages hold every row and nothing of the
// list moves.
const PAST: readonly { readonly name: string; readonly cut: Omit<Cut, "more"> }[] = [
  { cut: { held: 0, issue: "CORE-8" }, name: "a document of the issue removed" },
  { cut: { held: 1, issue: "CORE-9" }, name: "a project document removed" },
  { cut: { held: 0, issue: "CORE-9" }, name: "an issue that stops waiting and has no parent" },
];

for (const { cut, name } of PAST) {
  for (const more of [true, false]) {
    test(`${name}, with the changed edge past the pages held of ${cut.issue} whose last says ${more ? "rows follow" : "none follow"}: ${more ? "its count is refreshed" : "nothing of its list is"}, and no page held`, () => {
      const row = ROWS.find((each) => each.name.startsWith(name));
      if (row === undefined) throw new Error(`no row is named ${name}`);
      const reached = reachedBy(row.targets, { ...cut, more });
      expect({
        count: reached.count,
        details: reached.details.includes(cut.issue),
        header: reached.header.includes(cut.issue),
        panel: reached.panel.includes(cut.issue),
      }).toEqual({ count: more ? [cut.issue] : [], details: false, header: false, panel: true });
    });
  }
}

/** The row of `ROWS` whose name starts with `name`. */
function rowNamed(name: string): Row {
  const row = ROWS.find((each) => each.name.startsWith(name));
  if (row === undefined) throw new Error(`no row is named ${name}`);
  return row;
}

// A rule that tests a held read's node alone names no edge, so no edge it changed can stand past
// the pages held: where it chooses no page of an issue's list, it chooses no count of it either,
// whatever the last page held says follows it.
const NODE_ONLY = [
  "a comment's edit",
  "a reply to a block of a comment",
  "an unknown issue event",
] as const;

for (const name of NODE_ONLY) {
  test(`${name}, whose rule tests the node alone, with an issue's pages cut short and their last saying rows follow: no count is refreshed`, () => {
    const { targets } = rowNamed(name);
    for (const issue of ISSUES) {
      expect(reachedBy(targets, { held: 0, issue, more: true }).count, issue).toEqual([]);
    }
  });
}

// The list on the new page reads its count with each read of its first page, so a refresh chooses
// the count only where it chooses no page of the same list: an event that chooses the pages
// chooses no count, and an edge that can stand past the pages held, or a list of no page held,
// chooses the count alone.
test("an event that chooses an issue's details pages chooses no count, and an edge past the pages held or a list of no held page chooses the count alone", () => {
  const pages = reachedBy(rowNamed("a child added to the issue").targets);
  const past = reachedBy(rowNamed("a document of the issue removed").targets, {
    held: 0,
    issue: "CORE-8",
    more: true,
  });
  const unheld = reachedBy(rowNamed("a citation past the server's cap of issues").targets);
  expect({
    pastCount: past.count,
    pastPages: past.details.includes("CORE-8"),
    pagesCount: pages.count,
    pagesPages: pages.details,
    unheldCount: unheld.unheldCount,
  }).toEqual({
    pastCount: ["CORE-8"],
    pastPages: false,
    pagesCount: [],
    pagesPages: ["CORE-0"],
    unheldCount: true,
  });
});

/**
 * CORE-0's list as the new page holds it while open: its first page and its count, each read by an
 * observer, both active and fresh. Each read answers as it is sent, but for a count read the case
 * holds (`holdCount`), and `reads` names each in the order it was sent.
 */
function openDetailsList() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reference = referenceOf("CORE-0");
  const reads: string[] = [];
  let held:
    | { promise: Promise<{ count: number }>; resolve: (answer: { count: number }) => void }
    | undefined;
  const page = spyOn(api, "getReferencedByPage").mockImplementation(async (query) => {
    reads.push(`page ${query.offset}`);
    // The page holds only the fields the rules read, as every held value of this file does.
    return pageOf("CORE-0", edgesInto("CORE-0")) as unknown as ReferencedByPage;
  });
  const count = spyOn(api, "getReferencedByCount").mockImplementation(() => {
    reads.push("count");
    const hold = held;
    held = undefined;
    return hold?.promise ?? Promise.resolve({ count: 1 });
  });
  client.setQueryData(READS.details("CORE-0"), {
    pageParams: [0],
    pages: [pageOf("CORE-0", edgesInto("CORE-0"))],
  });
  client.setQueryData(READS.count("CORE-0"), { count: 1 });
  const pages = new InfiniteQueryObserver(client, {
    ...referencedByPagesQuery(reference, "details"),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const counted = new QueryObserver(client, {
    ...referencedByCountQuery(reference, "details"),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const unsubscribe = [pages.subscribe(() => undefined), counted.subscribe(() => undefined)];
  return {
    client,
    close: () => {
      for (const stop of unsubscribe) stop();
      client.clear();
      page.mockRestore();
      count.mockRestore();
    },
    holdCount: () => {
      const hold = Promise.withResolvers<{ count: number }>();
      held = hold;
      return hold;
    },
    reads,
  };
}

test("an event that chooses an issue's details pages sends the first page's read before the count read that read starts, and no other count read", async () => {
  const list = openDetailsList();
  try {
    refreshQueries(list.client, rowNamed("a child added to the issue").targets);
    await until(
      "the refresh's reads have ended",
      () => list.reads.length === 2 && list.client.isFetching() === 0
    );
    expect(list.reads).toEqual(["page 0", "count"]);
  } finally {
    list.close();
  }
});

test("a count read out before the first page's read of an event that chooses the pages is joined, and exactly one more count read follows it", async () => {
  const list = openDetailsList();
  try {
    const early = list.holdCount();
    void list.client.refetchQueries({ exact: true, queryKey: READS.count("CORE-0") });
    refreshQueries(list.client, rowNamed("a child added to the issue").targets);
    await until(
      "the first page has answered while the count read is out",
      () => list.reads.includes("page 0") && list.client.isFetching() === 1
    );
    expect(list.reads).toEqual(["count", "page 0"]);

    early.resolve({ count: 1 });
    await until(
      "one more count read has answered",
      () => list.reads.length === 3 && list.client.isFetching() === 0
    );
    expect(list.reads).toEqual(["count", "page 0", "count"]);
  } finally {
    list.close();
  }
});
