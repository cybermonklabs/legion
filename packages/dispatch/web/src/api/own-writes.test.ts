import { afterEach, expect, spyOn, test } from "bun:test";
import { type QueryClient, useQuery } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { http } from "msw";

import { installFakeLiveSockets } from "../__tests__/live-socket-harness";
import { answerRequests } from "../__tests__/network";
import { pageWrapper } from "../__tests__/query-provider";
import { issueDecisionsQuery } from "../features/doc/spec-marks";
import { KEY } from "../features/issue-page/decisions-filter/decisions-fixtures";
import {
  fixture,
  nodeOf,
  renamed,
  signedIn,
} from "../features/issue-page/graph-edit/graph-edit-fixtures";
import { useNewRows } from "../features/issue-page/graph-edit/new-rows";
import {
  type NodeWrites,
  parentRefOf,
  useNodeWrites,
} from "../features/issue-page/graph-edit/node-writes";
import { waitInAct } from "../features/issue-page/outline-fixtures";
import { outlineQuery, type TreeAnswer, viewKey } from "../features/issue-page/tree-read/tree-read";
import { issueSummaryQuery } from "../features/refs/reference-target";
import { api } from "./client";
import { BATCH_WINDOW_MS, useEventFeed } from "./event-feed";
import { liveSocketFor } from "./live-socket";
import { holdOpenInRoom } from "./own-writes";
import {
  issueAsksQuery,
  issueCoverageQuery,
  issueQuery,
  issueResultsQuery,
  issueTreeKey,
} from "./queries";
import type { Actor, DispatchEvent, IssueDetails } from "./types";

/**
 * The page's own events (the issue page's change writes: R3 and R6 of that issue, its Design's "The
 * page's own events" and "Versions of the room"): `api/own-writes.ts`, which the event feed asks
 * which of an event's reads to leave out.
 *
 * Each case runs the page's own feed (`useEventFeed`) over a socket it opens, hands it the frames
 * of the events of the issue, and reads what the refresh the feed queues marks stale: the page
 * draws none of the reads it holds but the Decisions read, so a refresh marks each read it reaches
 * stale and reads none of them, and reads the Decisions read where it reaches it. The page's own
 * change writes are Graph's own: a move or a delete through Graph's node writes, with Graph's
 * outline of the issue drawn (`useNewRows`, `useNodeWrites`), whose request the server's fixture
 * answers; its key is the one it sent as `Dispatch-Write-Key`. A document open in the room is held
 * open as a row editing it holds it (`holdOpenInRoom`).
 */

/** Graph's read of the converted issue, the server's own (`__fixtures__/graph-edit.json`). */
const read = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;

/** The spec of the converted issue, by its id: the document of its spec query, which the drain of
 *  each move and delete of a case writes a version of, and the document a case holds open in the
 *  room. */
const SPEC = "<spec>";

/** Another document of the issue: its Verification document, the document of its Verification
 *  query. */
const VERIFICATION = "<verification>";

/** The tree document of the converted issue, by its id, as Graph's read names it (`read.tree`):
 *  the text a move or a delete changes, whose version the change route writes in its own
 *  transaction, ahead of the versions its drain writes of the issue's query documents. */
const TREE = "<tree>";

/** The issue read the page holds: the issue, with each of its queries by the document it reads
 *  (`queries`), the plan's and the decisions query's under ids of their own. */
const issueRead = {
  key: KEY,
  queries: [
    { artifact_id: SPEC, query: "spec", subtree: `issue:${KEY}`, takes: null },
    { artifact_id: VERIFICATION, query: "verification", subtree: `issue:${KEY}`, takes: null },
    { artifact_id: "<plan>", query: "plan", subtree: `issue:${KEY}`, takes: null },
    { artifact_id: "<decisions>", query: "decisions", subtree: `issue:${KEY}`, takes: null },
  ],
} satisfies Pick<IssueDetails, "key" | "queries">;

/** The statement each move of a case indents: the third of the criterion, whose moves the fixture
 *  captured. */
const STATEMENT = "<statement-3>";

/** The spec's decision, a `decision` block, and the reading under it. */
const DECISION = "<decision>";
const READING = "<reading>";

/** The issue's parent, whose outline holds the issue's node. */
const PARENT = "CORE-0";

/** The request header a change write names its write by (`WRITE_KEY_HEADER`). */
const WRITE_KEY = "Dispatch-Write-Key";

/** The key of a write of another tab, or of another reader: no write of this page's. */
const OTHER_KEY = "0193f0a2-7c4e-7b1d-8a2f-5e6d7c8b9a01";

/** The signed-in reader, as an event of their own write names them. */
const READER: Actor = { id: "alice", kind: "user" };

/** An agent writing with the reader's own token: the reader, with an `act`. */
const READER_WITH_ACT: Actor = { act: { session: "planner" }, id: "alice", kind: "user" };

/** Another reader. */
const OTHER: Actor = { id: "bob", kind: "user" };

/** The actor a settlement's version names where several editors edited in its window. */
const SETTLEMENT: Actor = { id: "document-settlement", kind: "system" };

/** Graph's read with the spec's decision shaping the statement: the tie the read answers as a
 *  `shaped` tuple from the decision to the node it shaped. */
const shapedRead: TreeAnswer = {
  ...read,
  tuples: [
    ...(read.tuples ?? []),
    { from: { id: DECISION, kind: "block" }, kind: "shaped", to: { id: STATEMENT, kind: "block" } },
  ],
};

/** Graph's read with the spec's decision, and the reading under it, standing under the second
 *  statement, right after its check: the statement's subtree holds the decision. */
const decisionUnderStatement: TreeAnswer = (() => {
  const decision = nodeOf(read, DECISION);
  const reading = nodeOf(read, READING);
  const rest = (read.nodes ?? []).filter((node) => node !== decision && node !== reading);
  const at = rest.indexOf(nodeOf(read, "<check-agent>")) + 1;
  const moved = { ...decision, parent: parentRefOf(nodeOf(read, "<statement-2>")) };
  return { ...read, nodes: [...rest.slice(0, at), moved, reading, ...rest.slice(at)] };
})();

/** The parent's outline: the parent, and the issue's node under it. */
const parentTree = {
  converted: true,
  cursor: null,
  documents: null,
  issue: PARENT,
  nodes: [
    { id: PARENT, kind: "issue", parent: null, supertag: "issue" },
    {
      id: KEY,
      issue: KEY,
      kind: "issue",
      parent: { first_line: "", id: PARENT, kind: "issue", supertag: "issue" },
      supertag: "issue",
    },
  ],
  tree: null,
  tuples: [],
  version: null,
  view: "",
  view_of: null,
} as unknown as TreeAnswer;

/** The issue's tree reads a case reads: Graph's outline, Conversation's and the spec's view. */
const TREE_READS = ["graph", "conversation", "specView"];

/** The two outline reads. */
const OUTLINES = ["graph", "conversation"];

/** The reads the page holds, by name: each under the key its own reader builds, with the answer
 *  it holds, Graph's read being `held`. */
function readsOf(
  held: TreeAnswer
): Record<string, { readonly key: readonly unknown[]; data: unknown }> {
  return {
    graph: { data: held, key: outlineQuery(KEY, "graph").queryKey },
    conversation: { data: held, key: outlineQuery(KEY, "conversation").queryKey },
    specView: { data: held, key: viewKey(KEY, "spec") },
    parentTree: { data: parentTree, key: issueTreeKey(PARENT) },
    issue: { data: issueRead, key: issueQuery(KEY).queryKey },
    log: { data: { pageParams: [null], pages: [[]] }, key: ["events", KEY] },
    coverage: { data: {}, key: issueCoverageQuery(KEY).queryKey },
    results: { data: {}, key: issueResultsQuery(KEY).queryKey },
    comments: { data: [], key: ["comments", KEY] },
    documents: { data: [], key: ["artifacts", KEY] },
    document: { data: {}, key: ["artifact", SPEC] },
    summary: { data: { key: KEY }, key: issueSummaryQuery(KEY).queryKey },
    asks: { data: [], key: issueAsksQuery(KEY).queryKey },
  };
}

/** The Decisions read's answer, which a case reads only by how often it is read. */
const DECISIONS = { decisions: [], entries: [] };

// What a case put up, ended once it is over: the reads it answered, the hooks it drew and the
// socket it opened.
const spies: { mockRestore(): void }[] = [];
const ends: (() => void)[] = [];
afterEach(() => {
  for (const end of ends.splice(0).reverse()) end();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** The page's query client and router, over `client`, as a hook's wrapper. */
function wrapperOf(client: QueryClient) {
  return pageWrapper(client, `/issues/${KEY}/graph`);
}

/** A page whose event feed runs, as `feedPage` gives it. */
interface FeedPage {
  readonly client: QueryClient;
  /** Hands the feed each of `events` as Dispatch sends it, then waits out the feed's batch. */
  readonly hear: (...events: DispatchEvent[]) => Promise<void>;
  /** The names of the reads the page holds that are stale now, in the order `readsOf` names them. */
  readonly stale: () => string[];
  /** How many times the Decisions read was read. */
  readonly decisionsReads: () => number;
  /** Puts back each read's answer, which takes its stale mark off. */
  readonly reseed: () => void;
}

/** The page over a client signed in as alice, holding the reads `readsOf(held)` names and the
 *  Decisions read, which it draws, and running its own event feed over a socket it opens. */
function feedPage(held: TreeAnswer = read): FeedPage {
  const client = signedIn();
  const reads = readsOf(held);
  const reseed = () => {
    for (const { data, key } of Object.values(reads)) client.setQueryData(key, data);
  };
  reseed();
  const decisionsQuery = issueDecisionsQuery(KEY, true);
  client.setQueryData(decisionsQuery.queryKey, DECISIONS);
  let decisions = 0;
  spies.push(
    spyOn(api, "getIssueDecisions").mockImplementation(async () => {
      decisions += 1;
      return DECISIONS as never;
    })
  );
  const sockets = installFakeLiveSockets();
  const view = renderHook(
    () => {
      useEventFeed();
      useQuery({ ...decisionsQuery, staleTime: Number.POSITIVE_INFINITY });
    },
    { wrapper: wrapperOf(client) }
  );
  ends.push(() => {
    liveSocketFor(client).close();
    sockets.restore();
  });
  ends.push(() => view.unmount());
  const socket = sockets.latest();
  act(() => socket.open());
  const { sub } = socket.subscribed("events");
  act(() => socket.receive({ replay_complete: true, since: "0", sub, type: "events_start" }));
  return {
    client,
    decisionsReads: () => decisions,
    hear: async (...events) => {
      act(() => {
        for (const event of events) {
          socket.receive({ event, id: String(event.id), sub, type: "event" });
        }
      });
      await waitInAct(BATCH_WINDOW_MS + 50);
    },
    reseed,
    stale: () =>
      Object.entries(reads).flatMap(([name, { key }]) =>
        client.getQueryState(key)?.isInvalidated === true ? [name] : []
      ),
  };
}

/** Graph's outline of the issue drawn over `client`, as Graph draws it - its new rows, which hold
 *  the issue's records while it is drawn, and its node writes - until `unmount`. */
function drawOutline(client: QueryClient): {
  readonly writes: () => NodeWrites;
  readonly unmount: () => void;
} {
  const view = renderHook(
    () => {
      useNewRows(KEY);
      return useNodeWrites({ closed: false, key: KEY });
    },
    { wrapper: wrapperOf(client) }
  );
  let drawn = true;
  const unmount = () => {
    if (drawn) view.unmount();
    drawn = false;
  };
  ends.push(unmount);
  return { unmount, writes: () => view.result.current };
}

/** Indents the statement through `writes`, the fixture answering its `PATCH`; answers the key the
 *  `PATCH` named its write by, "" for none. */
async function ownMove(writes: () => NodeWrites): Promise<string> {
  const keys: string[] = [];
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, ({ request }) => {
      keys.push(request.headers.get(WRITE_KEY) ?? "");
      return Response.json(renamed(fixture.moved.indent.body));
    })
  );
  await act(async () => {
    await writes().move(STATEMENT, "indent");
  });
  return keys[0] ?? "";
}

/** Deletes the node `node` through `writes`, confirmed for `count` nodes, the server taking that
 *  many; answers the key the `DELETE` named its write by, "" for none. */
async function ownDelete(writes: () => NodeWrites, node: string, count: number): Promise<string> {
  const keys: string[] = [];
  answerRequests(
    http.delete(`/api/v1/issues/${KEY}/nodes/:id`, ({ request }) => {
      keys.push(request.headers.get(WRITE_KEY) ?? "");
      return Response.json({ count }, { status: fixture.deleted.taken.status });
    })
  );
  await act(async () => {
    await writes().remove(node, count);
  });
  return keys[0] ?? "";
}

let eventId = 10;

/** The fields of an event of the issue as the live feed delivers it, by `actor`, carrying `key`
 *  as its `write_key` where one is given. */
function eventOf(actor: Actor, key: string | undefined) {
  eventId += 1;
  return {
    actor,
    created_at: "2026-01-01T00:00:00Z",
    id: eventId,
    issue_key: KEY,
    notify: true,
    project: "CORE",
    seq: eventId,
    ...(key === undefined ? {} : { write_key: key }),
  };
}

/** An `artifact.version` of the document `artifact`, by the reader unless `actor` says otherwise. */
function versionOf(
  artifact: string,
  { actor = READER, key }: { readonly actor?: Actor; readonly key?: string } = {}
): DispatchEvent {
  return {
    ...eventOf(actor, key),
    payload: { artifact_id: artifact, name: "spec", version: eventId },
    type: "artifact.version",
  } as unknown as DispatchEvent;
}

/** The `ask.edited` a change write's drain appends as it moves the spec's open approval request,
 *  by the reader, carrying `key`. */
function askEditedOf(key: string): DispatchEvent {
  return {
    ...eventOf(READER, key),
    payload: { anchor: null, id: "ask-1", question: "Ship it?" },
    type: "ask.edited",
  } as unknown as DispatchEvent;
}

/** The `artifact.indexed` of the block index's tick that names the document `artifact`. */
function indexedOf(artifact: string): DispatchEvent {
  return {
    ...eventOf({ id: "dispatch", kind: "system" }, undefined),
    notify: false,
    payload: { artifact_ids: [artifact] },
    type: "artifact.indexed",
  } as unknown as DispatchEvent;
}

/** The names of the issue's tree reads among `stale`. */
function treeReadsIn(stale: readonly string[]): string[] {
  return TREE_READS.filter((name) => stale.includes(name));
}

/** The names of the outline reads among `stale`. */
function outlinesIn(stale: readonly string[]): string[] {
  return OUTLINES.filter((name) => stale.includes(name));
}

// R3, R6: the version a move of the page's own writes, carrying its key, by the reader with no
// `act`, reads no tree of the issue: no outline and no view.
test("an artifact.version that carries an own key starts no tree read", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(treeReadsIn(page.stale()), "the own version read a tree of the issue").toEqual([]);
});

// The `ask.edited` the move's drain appends as it moves the spec's open approval request carries
// the write's key too, and reads no tree of the issue either.
test("an ask.edited that carries an own key starts no tree read", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(askEditedOf(key));
  const stale = page.stale();
  expect(treeReadsIn(stale), "the own ask.edited read a tree of the issue").toEqual([]);
  expect(stale, "the own ask.edited read none of the issue's asks").toContain("asks");
});

// An event whose key is no write of this page's - another tab's - reads the tree as an event of
// another's write does, though the same event under the page's own key reads none.
test("an event that carries another key starts the tree read", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(treeReadsIn(page.stale()), "the own version read a tree of the issue").toEqual([]);
  page.reseed();
  await page.hear(versionOf(SPEC, { key: OTHER_KEY }));
  expect(treeReadsIn(page.stale()), "the version of another key").toEqual(TREE_READS);
});

// An event that carries no key, of a document no row holds open in the room, reads the tree.
test("an event that carries no key starts the tree read", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(treeReadsIn(page.stale()), "the own version read a tree of the issue").toEqual([]);
  page.reseed();
  await page.hear(versionOf(SPEC));
  expect(treeReadsIn(page.stale()), "the version with no key").toEqual(TREE_READS);
});

// An event that carries the page's own key under another actor is no event of the page's: another
// login that sends a key it saw writes its events under its own actor.
test("an event that carries an own key under another actor starts the tree read", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(treeReadsIn(page.stale()), "the own version read a tree of the issue").toEqual([]);
  page.reseed();
  await page.hear(versionOf(SPEC, { actor: OTHER, key }));
  expect(treeReadsIn(page.stale()), "the own key under another actor").toEqual(TREE_READS);
});

// Nor is one under the reader with an `act`: an agent that wrote with the reader's own token.
test("an event that carries an own key under the reader with an act starts the tree read", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(treeReadsIn(page.stale()), "the own version read a tree of the issue").toEqual([]);
  page.reseed();
  await page.hear(versionOf(SPEC, { actor: READER_WITH_ACT, key }));
  expect(treeReadsIn(page.stale()), "the own key under the reader with an act").toEqual(TREE_READS);
});

// An own event still reads each read it reads that is no tree read: the issue, its log, its
// coverage, its results, its comments, its documents, the document's own read, its summary. The
// same version under another key reads those and the tree reads.
test("an own event keeps its reads that are not tree reads", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key: OTHER_KEY }));
  const another = page.stale();
  expect(another, "the version of another key read no tree of the issue").toEqual(
    expect.arrayContaining(TREE_READS)
  );
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(page.stale(), "the own version").toEqual(
    another.filter((name) => !TREE_READS.includes(name))
  );
  expect(page.stale(), "the own version read none of the issue's reads").toEqual(
    expect.arrayContaining(["issue", "log", "coverage", "results", "comments", "document"])
  );
});

// An own event reads the outline of another issue that holds a node of the issue: the parent's,
// which holds the issue's node.
test("an own event keeps another issue's tree", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  const stale = page.stale();
  expect(treeReadsIn(stale), "the own version read a tree of the issue").toEqual([]);
  expect(stale, "the own version read no tree of the parent").toContain("parentTree");
});

// R3: the events of an own move of a node that no question, decision or reading is, and that no
// decision's `shaped` tie names, read nothing of the Decisions read, nor any tree of the issue:
// neither the route's own version of the tree document nor the drain's events.
test("an own move of a node that the Decisions read neither holds nor ties reads no Decisions read", async () => {
  const page = feedPage();
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(TREE, { key }));
  await page.hear(versionOf(SPEC, { key }), askEditedOf(key));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the own move's events read the Decisions read").toBe(0);
  expect(treeReadsIn(page.stale()), "the own move's events read a tree of the issue").toEqual([]);
});

// The events of an own move of a statement a decision shapes read the Decisions read once, and no
// tree of the issue. They come in two batches, as Dispatch writes them: the version of the tree
// document the route writes, which reads none of it, then, after the route's COMMIT, the versions
// of the issue's query documents the move's drain writes and the `ask.edited` it appends, the first
// version of which reads it. No later event of the move reads it again.
test("an own move of a statement that a decision shapes reads the Decisions read once", async () => {
  const page = feedPage(shapedRead);
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  await page.hear(versionOf(TREE, { key }));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the route's own version read the Decisions read").toBe(0);
  await page.hear(versionOf(SPEC, { key }), versionOf(VERIFICATION, { key }), askEditedOf(key));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the Decisions read, by the drain's events").toBe(1);
  await page.hear(versionOf(VERIFICATION, { key }));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the Decisions read, by a later version of the move").toBe(1);
  expect(treeReadsIn(page.stale()), "the own move's events read a tree of the issue").toEqual([]);
});

// For a delete, any node of the held subtree counts: the delete of the second statement, whose
// subtree holds the spec's decision, reads the Decisions read once, on the version of the spec its
// drain writes and not on the route's own version of the tree document, and no tree of the issue.
test("an own delete whose held subtree holds a decision reads the Decisions read once", async () => {
  const page = feedPage(decisionUnderStatement);
  const key = await ownDelete(drawOutline(page.client).writes, "<statement-2>", 4);
  page.reseed();
  await page.hear(versionOf(TREE, { key }));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the route's own version read the Decisions read").toBe(0);
  await page.hear(versionOf(SPEC, { key }));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the Decisions read, by the drain's version").toBe(1);
  expect(treeReadsIn(page.stale()), "the own delete's events read a tree of the issue").toEqual([]);
});

// Where the page holds no issue read, it cannot tell the drain's version of a query document from
// the route's own version of the tree document: each version of such a write keeps the Decisions
// read, as a stale Decisions read draws a wrong page where an extra read only costs the read.
test("an own move of a statement that a decision shapes, with no issue read held, reads the Decisions read on each version", async () => {
  const page = feedPage(shapedRead);
  const key = await ownMove(drawOutline(page.client).writes);
  page.reseed();
  page.client.removeQueries({ exact: true, queryKey: issueQuery(KEY).queryKey });
  await page.hear(versionOf(TREE, { key }));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the route's own version, with no issue read").toBe(1);
  await page.hear(versionOf(SPEC, { key }), askEditedOf(key));
  await waitInAct(1_100);
  expect(page.decisionsReads(), "the drain's version, with no issue read").toBe(2);
});

// R6: the page keeps its keys of an issue while Graph's outline of it is drawn; once it is no
// more, an event of such a key reads as another's, and reads the tree.
test("the keys of an issue are let go with its outline", async () => {
  const page = feedPage();
  const outline = drawOutline(page.client);
  const key = await ownMove(outline.writes);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(
    treeReadsIn(page.stale()),
    "the own version read a tree while the outline was drawn"
  ).toEqual([]);
  outline.unmount();
  await waitInAct(10);
  page.reseed();
  await page.hear(versionOf(SPEC, { key }));
  expect(treeReadsIn(page.stale()), "the version of a key let go").toEqual(TREE_READS);
});

// R3: a version of a document a row holds open in the room, written by the reader through it - no
// key, the reader with no `act` - reads no page of the outline reads, Graph's or Conversation's.
test("a version of a document open in the room, written by the reader, reads no outline page", async () => {
  const page = feedPage();
  ends.push(holdOpenInRoom(page.client, KEY, SPEC));
  await page.hear(versionOf(SPEC));
  expect(outlinesIn(page.stale()), "the reader's version read an outline").toEqual([]);
});

// It keeps every other read: each view, the Decisions read and the event's other reads, all the
// version reads once the document is no longer open.
test("a version of a document open in the room, written by the reader, keeps the Decisions read and the views", async () => {
  const page = feedPage();
  const open = holdOpenInRoom(page.client, KEY, SPEC);
  await page.hear(versionOf(SPEC));
  const room = page.stale();
  expect(page.decisionsReads(), "the reader's version read no Decisions read").toBe(1);
  open();
  page.reseed();
  await page.hear(versionOf(SPEC));
  const closed = page.stale();
  expect(closed, "a version of a document no longer open").toEqual(
    expect.arrayContaining(OUTLINES)
  );
  expect(room, "the reader's version").toEqual(closed.filter((name) => !OUTLINES.includes(name)));
  expect(room, "the reader's version read no view").toContain("specView");
});

// A version by another reader, or one a settlement names `SettlementActor` in, holds another
// editor's words, which the room may not have given the page: each reads the outline.
test("a version of a document open in the room, written by another actor or by SettlementActor, reads the outline", async () => {
  const page = feedPage();
  ends.push(holdOpenInRoom(page.client, KEY, SPEC));
  await page.hear(versionOf(SPEC));
  expect(outlinesIn(page.stale()), "the reader's version read an outline").toEqual([]);
  for (const [name, actor] of [
    ["another actor", OTHER],
    ["SettlementActor", SETTLEMENT],
  ] as const) {
    page.reseed();
    await page.hear(versionOf(SPEC, { actor }));
    expect(outlinesIn(page.stale()), `the version by ${name}`).toEqual(OUTLINES);
  }
});

// A version by the reader of a document no row holds open in the room did not come through the
// room the page holds, and reads the outline.
test("a version by the reader of a document not open in the room reads the outline", async () => {
  const page = feedPage();
  ends.push(holdOpenInRoom(page.client, KEY, SPEC));
  await page.hear(versionOf(SPEC));
  expect(outlinesIn(page.stale()), "the reader's version read an outline").toEqual([]);
  page.reseed();
  await page.hear(versionOf(VERIFICATION));
  expect(outlinesIn(page.stale()), "the version of a document not open").toEqual(OUTLINES);
});

// A version that carries a key came through the node routes, another tab's change write, and no
// room: it reads the outline.
test("a version of a document open in the room, by the reader, carrying another key, reads the outline", async () => {
  const page = feedPage();
  ends.push(holdOpenInRoom(page.client, KEY, SPEC));
  await page.hear(versionOf(SPEC));
  expect(outlinesIn(page.stale()), "the reader's version read an outline").toEqual([]);
  page.reseed();
  await page.hear(versionOf(SPEC, { key: OTHER_KEY }));
  expect(outlinesIn(page.stale()), "the version of another key").toEqual(OUTLINES);
});

// A version by the reader with an `act` is an agent's, written with the reader's own token: it
// reads the outline.
test("a version of a document open in the room, by the reader with an act, reads the outline", async () => {
  const page = feedPage();
  ends.push(holdOpenInRoom(page.client, KEY, SPEC));
  await page.hear(versionOf(SPEC));
  expect(outlinesIn(page.stale()), "the reader's version read an outline").toEqual([]);
  page.reseed();
  await page.hear(versionOf(SPEC, { actor: READER_WITH_ACT }));
  expect(outlinesIn(page.stale()), "the version by the reader with an act").toEqual(OUTLINES);
});

// An `artifact.indexed` that names a document open in the room names no writer, and reads the
// outline.
test("an artifact.indexed reads the outline", async () => {
  const page = feedPage();
  ends.push(holdOpenInRoom(page.client, KEY, SPEC));
  await page.hear(versionOf(SPEC));
  expect(outlinesIn(page.stale()), "the reader's version read an outline").toEqual([]);
  page.reseed();
  await page.hear(indexedOf(SPEC));
  expect(outlinesIn(page.stale()), "the artifact.indexed").toEqual(OUTLINES);
});
