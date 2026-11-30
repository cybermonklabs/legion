import { expect, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";

import { eventRefreshTargets, unknownEventTargets } from "./event-refresh";
import { type RefreshTarget, refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

// An issue's Referenced by list is read a page at a time on both issue pages
// (`features/refs/referenced-by-pages.ts`): its pages under `["referenced-by", <issue>, <surface>]`
// and, on the new page, its count under `["referenced-by-count", <issue>, <surface>]`, two families
// of their own beside the whole read's panel, `["references", "to", <issue>]`. Each event that
// refreshes that panel refreshes the issue's pages and count too, or the list would draw a page and
// a number its panel no longer holds. The rules that choose a panel by testing what it holds
// (`referencePanels`) choose the pages by the same test, run over the rows the pages hold, and the
// count by its pages; so they run over held pages and a held count, and none of them throws there.

const ISSUES = ["CORE-0", "CORE-1", "CORE-8", "CORE-9"] as const;
type Issue = (typeof ISSUES)[number];

/** An issue whose list the cache holds in the odd shapes a held value can take: pages holding no
 *  page, a page whose rows are null, and a count of none, with no panel. Every rule's check runs
 *  over them as over the others. */
const ODD = "CORE-7";

const referenceOf = (key: string) => `dispatch://${key}`;

/** The reads of one issue's list a refresh can reach. */
const READS = {
  count: (key: string): QueryKey => ["referenced-by-count", referenceOf(key), "details"],
  details: (key: string): QueryKey => ["referenced-by", referenceOf(key), "details"],
  header: (key: string): QueryKey => ["referenced-by", referenceOf(key), "header"],
  panel: (key: string): QueryKey => ["references", "to", referenceOf(key)],
} as const;
type Read = keyof typeof READS;

/** The edge by which CORE-1 points at `key`: CORE-1 is CORE-0's child and waits on CORE-9. */
function edgesInto(key: Issue): readonly object[] {
  const from = { id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: "dispatch://CORE-1" };
  const edge = (kind: string) => ({
    created_at: "2026-11-30T00:00:00Z",
    direction: "in",
    kind,
    node: from,
  });
  switch (key) {
    case "CORE-0":
      return [edge("child_of")];
    case "CORE-9":
      return [edge("blocked_by")];
    default:
      return [];
  }
}

/** The page `GET /api/v1/reference-rows` answers for `key`'s list, holding `items`. */
function pageOf(key: string, items: readonly object[] | null) {
  return {
    items,
    limit: 20,
    more: false,
    node: { id: key, issue_key: key, kind: "issue", project: "CORE", ref: referenceOf(key) },
    offset: 0,
    sources: [],
    total: null,
  };
}

/** What the cache holds of each issue's list: its panel, its pages on each surface and its count,
 *  each holding the same rows; and the odd shapes of `ODD`'s. */
function held(): readonly { readonly data: unknown; readonly key: QueryKey }[] {
  return [
    ...ISSUES.flatMap((key) => {
      const page = pageOf(key, edgesInto(key));
      const pages = { pageParams: [0], pages: [page] };
      return [
        { data: { edges: page.items, node: page.node }, key: READS.panel(key) },
        { data: pages, key: READS.header(key) },
        { data: pages, key: READS.details(key) },
        { data: { count: edgesInto(key).length }, key: READS.count(key) },
      ];
    }),
    { data: { pageParams: [], pages: [] }, key: READS.header(ODD) },
    { data: { pageParams: [0], pages: [pageOf(ODD, null)] }, key: READS.details(ODD) },
    { data: { count: 0 }, key: READS.count(ODD) },
  ];
}

/** Caches every issue's reads, refreshes for `targets`, and answers which issues' reads of each
 *  kind the refresh reached. Each check of a target runs over every held value its key reaches,
 *  `ODD`'s among them. */
function reachedBy(targets: readonly RefreshTarget[]): Record<Read, Issue[]> {
  const client = new QueryClient();
  try {
    for (const read of held()) client.setQueryData(read.key, read.data);
    refreshQueries(client, targets);
    const reached = (read: Read) =>
      ISSUES.filter((key) => client.getQueryState(READS[read](key))?.isInvalidated === true);
    return {
      count: reached("count"),
      details: reached("details"),
      header: reached("header"),
      panel: reached("panel"),
    };
  } finally {
    client.clear();
  }
}

function event(
  type: DispatchEvent["type"],
  payload: Record<string, unknown>,
  owner = "CORE-1"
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

/** An event for each rule that names an issue's panel, by its key, by its node or by an edge it
 *  lists. */
const KNOWN_EVENTS = {
  "a document uploaded to the issue": event("artifact.created", {
    artifact: { id: "artifact-3", slug: "notes-md" },
  }),
  "a document of the issue renamed": event("artifact.renamed", {
    artifact: { id: "artifact-3", name: "Launch notes" },
    previous_name: "Lanuch notes",
  }),
  "a document of the issue removed": event("artifact.removed", {
    artifact: { id: "artifact-3", name: "Launch notes" },
  }),
  "a child added to the issue": event("child.added", { child_key: "CORE-1" }, "CORE-0"),
  "a child removed from the issue": event("child.removed", { child_key: "CORE-1" }, "CORE-0"),
  "an issue that moves to another parent and waits on another issue": issueUpdate(
    ["parent", "blocked_by"],
    { blocked_by: ["CORE-9"], parent: "CORE-8" }
  ),
  "an issue that stops waiting and has no parent": issueUpdate(["blocked_by"], {}),
  "a citation of an issue the server names": event("message.created", {
    id: "message-2",
    references_changed: [{ id: "CORE-9", kind: "issue" }],
  }),
  "a citation past the server's cap of issues": event("message.created", {
    id: "message-2",
    references_changed: [],
    references_changed_truncated_kinds: ["issue"],
  }),
  "a citation cut by an older server that names no kind": event("message.created", {
    id: "message-2",
    references_changed: [],
    references_changed_truncated: true,
  }),
  "a citation cut of a kind this build does not know": event("message.created", {
    id: "message-2",
    references_changed: [],
    references_changed_truncated_kinds: ["widget"],
  }),
} satisfies Record<string, DispatchEvent>;

/** The events `event-compatibility.test.ts` reads as unknown ones, by the scope each names. */
const DOCUMENT = "11111111-1111-4111-8111-111111111111";
const UNKNOWN_EVENTS: Readonly<Record<string, unknown>> = {
  issue: { issue_key: "CORE-1", project: "CORE" },
  "issue in the payload": { payload: { issue_key: "CORE-1" } },
  "issue as the payload's key": { payload: { key: "CORE-1" } },
  document: { artifact_id: DOCUMENT, project: "CORE" },
  "document in the payload": { payload: { artifact_id: DOCUMENT } },
  "document as the payload's artifact": { payload: { artifact: { id: DOCUMENT } } },
  "anchored payload": { payload: { anchor: { artifact_id: DOCUMENT } } },
  "block payload": { payload: { block_artifact: { id: DOCUMENT } } },
  "issue and document": { artifact_id: DOCUMENT, issue_key: "CORE-1" },
  "issue and document in the payload": { payload: { artifact_id: DOCUMENT, issue_key: "CORE-1" } },
  project: { project: "CORE" },
  unscoped: { payload: {} },
};

const ROWS: readonly (readonly [string, readonly RefreshTarget[]])[] = [
  ...Object.entries(KNOWN_EVENTS).map(
    ([name, known]) => [`${name} (${known.type})`, eventRefreshTargets(known, "alice")] as const
  ),
  ...Object.entries(UNKNOWN_EVENTS).map(
    ([name, raw]) => [`an unknown ${name} event`, unknownEventTargets(raw)] as const
  ),
];

for (const [name, targets] of ROWS) {
  test(`${name}: each issue whose panel it refreshes has its Referenced by pages and count refreshed too, and no other`, () => {
    const reached = reachedBy(targets);
    expect({
      count: reached.count,
      details: reached.details,
      header: reached.header,
    }).toEqual({ count: reached.panel, details: reached.panel, header: reached.panel });
  });
}

// The rows above hold the pages and the count to the panel, so a rule that reached no panel would
// hold nothing: the known events reach the panels each rule chooses, by its key, by its node and
// by an edge it lists, and the unknown events of an issue reach its own.
test("the events above reach the panels their rules choose: by key, by node and by a listed edge", () => {
  const panels = (known: DispatchEvent) => reachedBy(eventRefreshTargets(known, "alice")).panel;
  expect({
    byEdge: panels(KNOWN_EVENTS["an issue that stops waiting and has no parent"]),
    byKey: panels(KNOWN_EVENTS["a child added to the issue"]),
    byNode: panels(KNOWN_EVENTS["a citation past the server's cap of issues"]),
    moved: panels(KNOWN_EVENTS["an issue that moves to another parent and waits on another issue"]),
    unknown: reachedBy(unknownEventTargets(UNKNOWN_EVENTS.issue)).panel,
  }).toEqual({
    byEdge: ["CORE-0", "CORE-9"],
    byKey: ["CORE-0"],
    byNode: [...ISSUES],
    moved: ["CORE-0", "CORE-8", "CORE-9"],
    unknown: ["CORE-1"],
  });
});
