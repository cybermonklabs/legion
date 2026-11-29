import { expect, jest, spyOn, test } from "bun:test";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { realClock, settle, tick } from "../__tests__/fake-clock";
import { installFakeLiveSockets } from "../__tests__/live-socket-harness";
import {
  INDEX_REFRESH_QUIET_MS,
  INDEX_REFRESH_SPACING_MS,
} from "../features/issue-page/tree-read/indexed-refresh";
import {
  type TreeNodeExtra,
  treeAnswer,
  treeNode,
} from "../features/issue-page/tree-read/tree-fixtures";
import {
  outlineQuery,
  subscribeTreeFreshness,
  type TreeAnswer,
  viewKey,
} from "../features/issue-page/tree-read/tree-read";
import { plainWrite, writesOf } from "../features/writes/write-store";
import { eventRefreshTargets } from "./event-refresh";
import { liveFeedUp, liveSocketFor } from "./live-socket";
import { conversationTreeKey, issueTreeKey } from "./queries";
import { refreshQueries, trackQueryFetches } from "./query-refresh";
import type { DispatchEvent, IssueTreeParent } from "./types";

/**
 * The issue page's tree read is told of every event of its issue but those `event-refresh.ts`'
 * `ownerTargets` lists at its guard: each one names the tree's key (`issueTreeKey`), by prefix,
 * so the views under it (`["issue-tree", key, view]`) are reached too. An event of another issue
 * reaches a tree or a view where its answer holds a node of that issue, or a node standing under
 * one, of a kind the event can move - for an ask's event, one the ask is on - and an issue write
 * that may have moved its issue's parent each ancestor's tree it names, every tree where the issue
 * is not new; an event of no issue reaches none, but a change of who may see a project reaches
 * every tree.
 */

/** An event of `type`, with the payload its reader reads; the feed's union is wider than this
 *  test needs. */
function eventOf(
  type: string,
  payload: Record<string, unknown>,
  issueKey: string | null
): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: typeof payload.artifact_id === "string" ? payload.artifact_id : null,
    created_at: "2026-11-05T00:00:00Z",
    id: 1,
    issue_key: issueKey,
    notify: true,
    payload,
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

const ISSUE_EVENTS: readonly DispatchEvent[] = [
  eventOf("comment.created", { body: "A reply.", id: "comment-1", kind: "comment" }, "CORE-1"),
  eventOf("decision.kept", { block_id: "block-1" }, "CORE-1"),
  eventOf("issue.updated", { changed: ["status"] }, "CORE-1"),
  eventOf("artifact.version", { artifact_id: "artifact-1", number: 2 }, "CORE-1"),
  eventOf("ask.opened", { id: "ask-1" }, "CORE-1"),
  eventOf("issue.claimed", {}, "CORE-1"),
  eventOf("handoff.recorded", {}, "CORE-1"),
  eventOf("child.status", {}, "CORE-1"),
];

test("every event of an issue that `ISSUE_EVENTS` lists names its tree read, by prefix", () => {
  for (const event of ISSUE_EVENTS) {
    expect(eventRefreshTargets(event, "alice"), event.type).toContainEqual({
      queryKey: issueTreeKey("CORE-1"),
    });
  }
});

test("an event of an issue marks its tree and each view stale, and no other issue's", () => {
  const client = new QueryClient();
  const tree = issueTreeKey("CORE-1");
  const view = [...tree, "spec"];
  const other = issueTreeKey("CORE-2");
  for (const queryKey of [tree, view, other]) client.setQueryData(queryKey, { nodes: [] });
  refreshQueries(client, eventRefreshTargets(ISSUE_EVENTS[0] as DispatchEvent, "alice"));
  expect(client.getQueryState(tree)?.isInvalidated, "the tree").toBe(true);
  expect(client.getQueryState(view)?.isInvalidated, "a view under it").toBe(true);
  expect(client.getQueryState(other)?.isInvalidated, "another issue's tree").toBe(false);
  const issueless = eventOf("project.updated", {}, null);
  expect(
    eventRefreshTargets(issueless, "alice").some((target) => target.queryKey[0] === "issue-tree"),
    "an event of no issue"
  ).toBe(false);
});

// A person's edit notice comes once the document has been quiet after the edits it tells of,
// each of which sent its own version: it moves nothing the issue's tree or a view of it draws,
// so it reads neither, while the issue's detail and log take its line as before.
test("a person's edit notice marks no tree or view of its issue, and marks its detail and its log", () => {
  const client = new QueryClient();
  const tree = issueTreeKey("CORE-1");
  const plan = viewKey("CORE-1", "plan");
  for (const queryKey of [tree, plan]) {
    client.setQueryData(queryKey, treeAnswer([treeNode("CORE-1", "issue", null)]));
  }
  client.setQueryData(["issue", "CORE-1"], { key: "CORE-1" });
  client.setQueryData(["events", "CORE-1"], { pageParams: [null], pages: [[]] });
  const notice = eventOf(
    "artifact.human_edited",
    { artifact_id: "artifact-1", from_version: 4, to_version: 7 },
    "CORE-1"
  );
  refreshQueries(client, eventRefreshTargets(notice, "alice"));
  expect({
    detail: client.getQueryState(["issue", "CORE-1"])?.isInvalidated,
    log: client.getQueryState(["events", "CORE-1"])?.isInvalidated,
    plan: client.getQueryState(plan)?.isInvalidated,
    tree: client.getQueryState(tree)?.isInvalidated,
  }).toEqual({ detail: true, log: true, plan: false, tree: false });
});

/** Dispatch's record digest of version 2 of `artifact`, a query document of `issue`, with its
 *  verdict that the document's newest approval stands there. */
function digestOf(artifact: string, issue: string): DispatchEvent {
  return eventOf(
    "artifact.digest",
    {
      approval_current: true,
      artifact_id: artifact,
      content_sha256: "0".repeat(64),
      name: "spec.md",
      version: 2,
    },
    issue
  );
}

// Dispatch's record digest of a query document's version moves the document's approval alone,
// which the document's own read and the issue's document list draw, and no node of a tree read:
// it reads no tree, no Conversation read and no view of its issue.
test("a record digest marks no tree, Conversation read or view of its issue, and marks the document's own read and the issue's document list", () => {
  const client = new QueryClient();
  const tree = issueTreeKey("CORE-1");
  const conversation = conversationTreeKey("CORE-1");
  const spec = viewKey("CORE-1", "spec");
  for (const queryKey of [tree, conversation, spec]) {
    client.setQueryData(queryKey, treeAnswer([treeNode("CORE-1", "issue", null)]));
  }
  client.setQueryData(["artifact", "artifact-1"], { id: "artifact-1" });
  client.setQueryData(["artifacts", "CORE-1"], [{ id: "artifact-1" }]);
  refreshQueries(client, eventRefreshTargets(digestOf("artifact-1", "CORE-1"), "alice"));
  expect({
    conversation: client.getQueryState(conversation)?.isInvalidated,
    document: client.getQueryState(["artifact", "artifact-1"])?.isInvalidated,
    documents: client.getQueryState(["artifacts", "CORE-1"])?.isInvalidated,
    spec: client.getQueryState(spec)?.isInvalidated,
    tree: client.getQueryState(tree)?.isInvalidated,
  }).toEqual({ conversation: false, document: true, documents: true, spec: false, tree: false });
});

/** The child CORE-2's Verification view, which carries its parent CORE-1's requirement as
 *  context, read-only, as the route answers it. */
function viewHoldingParent(client: QueryClient): readonly unknown[] {
  const childView = viewKey("CORE-2", "verification");
  const requirement = treeNode("r1", "requirement", null, {
    in: "spec",
    issue: "CORE-1",
    read_only: true,
    role: "context",
    text: "The outline draws every child.",
  });
  client.setQueryData(
    childView,
    treeAnswer([treeNode("CORE-2", "issue", null), requirement], [], {
      issue: "CORE-2",
      view: "verification",
    })
  );
  return childView;
}

test("an event of a parent's spec marks stale a child's view that holds a node of the parent, and no tree that holds none", () => {
  const client = new QueryClient();
  const childView = viewHoldingParent(client);
  // The child's whole tree and another issue's tree, each holding nodes of its own issue alone.
  const childTree = issueTreeKey("CORE-2");
  client.setQueryData(
    childTree,
    treeAnswer([treeNode("CORE-2", "issue", null)], [], { issue: "CORE-2" })
  );
  const other = issueTreeKey("CORE-3");
  client.setQueryData(
    other,
    treeAnswer(
      [treeNode("CORE-3", "issue", null), treeNode("comment-3", "comment", "CORE-3")],
      [],
      { issue: "CORE-3" }
    )
  );
  const specVersion = eventOf(
    "artifact.version",
    { artifact_id: "artifact-spec", number: 2 },
    "CORE-1"
  );
  refreshQueries(client, eventRefreshTargets(specVersion, "alice"));
  expect(
    client.getQueryState(childView)?.isInvalidated,
    "the child's view that holds the parent's requirement"
  ).toBe(true);
  expect(
    client.getQueryState(childTree)?.isInvalidated,
    "the child's tree, which holds no node of the parent"
  ).toBe(false);
  expect(client.getQueryState(other)?.isInvalidated, "another issue's tree").toBe(false);
});

// An issue write with no `ancestors` - one an older server wrote mid-rollout, or one written
// before the field existed and replayed with the feed's gap - falls back to what any ancestor
// could be, as the issue's detail does (every loaded detail refreshes). A new child's create is
// the one event that reaches its parent: the parent's tree holds no node of the child yet.
test("an issue write that names no ancestors marks every held tree stale, as it marks every issue's detail", () => {
  const client = new QueryClient();
  const parent = issueTreeKey("CORE-1");
  client.setQueryData(
    parent,
    treeAnswer([treeNode("CORE-1", "issue", null)], [], { issue: "CORE-1" })
  );
  client.setQueryData(["issue", "CORE-1"], { key: "CORE-1" });
  const created = eventOf("issue.created", { parent: "CORE-1" }, "CORE-2");
  refreshQueries(client, eventRefreshTargets(created, "alice"));
  expect(
    {
      detail: client.getQueryState(["issue", "CORE-1"])?.isInvalidated,
      tree: client.getQueryState(parent)?.isInvalidated,
    },
    "the parent's detail and its tree, after a child's create that names no ancestors"
  ).toEqual({ detail: true, tree: true });
});

/** What the route marks each node of the child CORE-2 with in an answer of another issue. */
const CHILD: TreeNodeExtra = { issue: "CORE-2", read_only: true };

/** The parent CORE-1's requirement, as its outline and its Verification view hold it. */
const REQUIREMENT = treeNode("r1", "requirement", "CORE-1", {
  in: "spec",
  text: "Every child is drawn.",
});

/** The parent CORE-1's outline, holding its child CORE-2's node and no other node of the child. */
const OUTLINE_WITH_CHILD = treeAnswer([
  treeNode("CORE-1", "issue", null),
  REQUIREMENT,
  treeNode("CORE-2", "issue", "CORE-1", { ...CHILD, text: "Draw each child" }),
]);

/** The parent CORE-1's Verification view, holding its requirement alone: no node of an issue, so
 *  only its outline can say it holds a node an event of another issue moves. */
const VERIFICATION_WITH_REQUIREMENT = treeAnswer([REQUIREMENT], [], { view: "verification" });

/** The parent CORE-1's answers that hold nodes of its child CORE-2, as the route answers them:
 *  its outline, which holds the child's node, a check of the child's that serves the parent's
 *  requirement under that node, and a result under the check; and its Verification view, which
 *  holds the requirement, the check and the result, the check under the child's node, which
 *  that view does not hold. */
function holdingChild(client: QueryClient): {
  readonly outline: readonly unknown[];
  readonly verification: readonly unknown[];
} {
  const check = (parent: string | IssueTreeParent) =>
    treeNode("k1", "check", parent, { ...CHILD, in: "verification", text: "Draw CORE-2." });
  const result = treeNode("result-1", "result", "k1", CHILD);
  const outline = issueTreeKey("CORE-1");
  client.setQueryData(
    outline,
    treeAnswer([
      treeNode("CORE-1", "issue", null),
      REQUIREMENT,
      treeNode("CORE-2", "issue", "CORE-1", { ...CHILD, text: "Draw each child" }),
      check("CORE-2"),
      result,
    ])
  );
  const verification = viewKey("CORE-1", "verification");
  const childNode: IssueTreeParent = {
    first_line: "Draw each child",
    id: "CORE-2",
    issue: "CORE-2",
    kind: "issue",
    supertag: "issue",
  };
  client.setQueryData(
    verification,
    treeAnswer([treeNode("CORE-1", "issue", null), REQUIREMENT, check(childNode), result], [], {
      view: "verification",
    })
  );
  return { outline, verification };
}

// A child's comment, message or follower moves nothing of the child's that its parent's answers
// hold - its node, its check, the result under the check - and no answer holds a comment of
// another issue, so neither answer is told of it. A version of the child's documents writes its
// checks, and a result stands under its check: both reach each answer that holds the check.
test("a child's comment or message marks stale no tree of its parent that holds the child's nodes, and its document version or result does", () => {
  const cases: readonly (readonly [DispatchEvent, boolean])[] = [
    [
      eventOf("comment.created", { body: "A reply.", id: "comment-2", kind: "comment" }, "CORE-2"),
      false,
    ],
    [eventOf("comment.edited", { body: "A reply, reworded.", id: "comment-2" }, "CORE-2"), false],
    [
      eventOf("message.created", { body: "Look at the outline.", id: "message-2" }, "CORE-2"),
      false,
    ],
    [eventOf("ask.follower_added", { ask_id: "ask-2", follower: "bob" }, "CORE-2"), false],
    [eventOf("artifact.version", { artifact_id: "artifact-2", number: 2 }, "CORE-2"), true],
    [
      eventOf(
        "result.recorded",
        { check_block_id: "k1", check_issue: "CORE-2", issue: "CORE-2", verdict: "pass" },
        "CORE-2"
      ),
      true,
    ],
  ];
  for (const [event, marks] of cases) {
    const client = new QueryClient();
    const { outline, verification } = holdingChild(client);
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    expect(
      {
        outline: client.getQueryState(outline)?.isInvalidated,
        verification: client.getQueryState(verification)?.isInvalidated,
      },
      event.type
    ).toEqual({ outline: marks, verification: marks });
  }
});

// A descendant's view carries its ancestor's requirement as context, and a version of the
// ancestor's documents, which can move the requirement, marks the view stale (the case of a
// parent's spec above). The ancestor's comment or message moves no node of the ancestor's that
// the view holds, and the view holds no comment of another issue, so neither marks it stale.
test("an ancestor's comment or message marks stale no descendant's view that holds the ancestor's requirement", () => {
  const events: readonly DispatchEvent[] = [
    eventOf("comment.created", { body: "A reply.", id: "comment-1", kind: "comment" }, "CORE-1"),
    eventOf("comment.edited", { body: "A reply, reworded.", id: "comment-1" }, "CORE-1"),
    eventOf("message.created", { body: "Look at the spec.", id: "message-1" }, "CORE-1"),
  ];
  for (const event of events) {
    const client = new QueryClient();
    const childView = viewHoldingParent(client);
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    expect(client.getQueryState(childView)?.isInvalidated, event.type).toBe(false);
  }
});

// A write of a child or a grandchild that moves nothing the parent's answers hold of it - its
// status, assignee, priority, labels, or nothing at all - leaves the parent's tree and views
// alone: the tree's issue node carries none of those fields, and the child row draws its status
// and holder from the parent's issue detail, which the write refreshes by its `ancestors`. The
// event names each ancestor, as the server writes it; only a create or a parent move can put the
// issue under a tree whose answer does not hold it yet.
test("a write of a child that moves nothing its parent's answers hold of it marks no tree or view of the parent stale", () => {
  const cases: readonly (readonly [string, Record<string, unknown>, string])[] = [
    ["status", { ancestors: ["CORE-1"], changed: ["status"] }, "CORE-2"],
    ["assignee", { ancestors: ["CORE-1"], changed: ["assignee"] }, "CORE-2"],
    ["priority", { ancestors: ["CORE-1"], changed: ["priority"] }, "CORE-2"],
    ["labels", { ancestors: ["CORE-1"], changed: ["labels"] }, "CORE-2"],
    ["nothing", { ancestors: ["CORE-1"], changed: [] }, "CORE-2"],
    ["a grandchild's status", { ancestors: ["CORE-2", "CORE-1"], changed: ["status"] }, "CORE-3"],
  ];
  for (const [moved, payload, key] of cases) {
    const client = new QueryClient();
    const { outline, verification } = holdingChild(client);
    client.setQueryData(["issue", "CORE-1"], { key: "CORE-1" });
    refreshQueries(client, eventRefreshTargets(eventOf("issue.updated", payload, key), "alice"));
    expect(
      {
        detail: client.getQueryState(["issue", "CORE-1"])?.isInvalidated,
        outline: client.getQueryState(outline)?.isInvalidated,
        verification: client.getQueryState(verification)?.isInvalidated,
      },
      `a write of ${key} that moves ${moved}`
    ).toEqual({ detail: true, outline: false, verification: false });
  }
});

// A write of a child reads each ancestor's tree it names, and every view of it, where it may have
// moved the child's parent: a create under the ancestor and a parent move put the child's nodes in
// an answer that holds none of them yet, and a write that does not say what it moved may have
// moved the parent. A write that moved no field reads none of them.
test("an issue write marks stale each ancestor's tree it names only where it may have moved the issue's parent", () => {
  const cases: readonly (readonly [string, string, Record<string, unknown>, boolean])[] = [
    [
      "a create under the parent",
      "issue.created",
      { ancestors: ["CORE-1"], changed: ["title", "status", "parent"] },
      true,
    ],
    ["a parent move", "issue.updated", { ancestors: ["CORE-1"], changed: ["parent"] }, true],
    ["a write that does not say what it moved", "issue.updated", { ancestors: ["CORE-1"] }, true],
    ["a write that moved no field", "issue.updated", { ancestors: ["CORE-1"], changed: [] }, false],
  ];
  for (const [name, type, payload, marks] of cases) {
    const client = new QueryClient();
    const parent = issueTreeKey("CORE-1");
    const spec = viewKey("CORE-1", "spec");
    client.setQueryData(
      parent,
      treeAnswer([treeNode("CORE-1", "issue", null)], [], { issue: "CORE-1" })
    );
    client.setQueryData(
      spec,
      treeAnswer([treeNode("r1", "requirement", null, { in: "spec" })], [], { view: "spec" })
    );
    refreshQueries(client, eventRefreshTargets(eventOf(type, payload, "CORE-2"), "alice"));
    expect(
      {
        spec: client.getQueryState(spec)?.isInvalidated,
        tree: client.getQueryState(parent)?.isInvalidated,
      },
      name
    ).toEqual({ spec: marks, tree: marks });
  }
});

// A parent move takes every issue under the moved one out from under its old ancestors, and no
// event names those issues: a grandchild's Spec view carries the statement of an issue above it
// that its check serves (the route's `viewContext`), which leaves the view once that issue is no
// longer above it. The old parent's `child.removed` moves only that parent's issue node, which the
// view does not hold. A create puts no issue under the new one, so it reads no other tree.
test("a parent move marks stale a view of an issue under the moved one that carries a statement of an issue the move takes from above it, and a create under a parent marks none", () => {
  const cases: Record<string, readonly DispatchEvent[]> = {
    "a create": [
      eventOf(
        "issue.created",
        { ancestors: ["CORE-2", "CORE-1"], changed: ["title", "status", "parent"] },
        "CORE-9"
      ),
    ],
    "a parent move": [
      eventOf("issue.updated", { ancestors: [], changed: ["parent"] }, "CORE-3"),
      eventOf("child.removed", { child_key: "CORE-3" }, "CORE-2"),
    ],
  };
  const seen: Record<string, boolean | undefined> = {};
  for (const [name, events] of Object.entries(cases)) {
    const client = new QueryClient();
    const view = viewKey("CORE-4", "spec");
    client.setQueryData(
      view,
      treeAnswer(
        [
          treeNode("CORE-4", "issue", null),
          treeNode("r1", "requirement", null, {
            in: "spec",
            issue: "CORE-1",
            read_only: true,
            role: "context",
            text: "The outline draws every child.",
          }),
        ],
        [],
        { issue: "CORE-4", view: "spec" }
      )
    );
    for (const event of events) refreshQueries(client, eventRefreshTargets(event, "alice"));
    seen[name] = client.getQueryState(view)?.isInvalidated;
  }
  expect(seen).toEqual({ "a create": false, "a parent move": true });
});

// A tree read answers only the nodes its reader may see - an issue of another project under the
// issue among them (`refs.IssueDescendants`) - so a change of who may see a project tells every
// held tree and view; a change of the project's Slack channels moves no one's sight.
test("a change of who may see a project marks every held tree and view stale, and a change of its Slack channels marks none", () => {
  const seen: Record<string, unknown> = {};
  for (const change of ["person_added", "slack_channels"]) {
    const client = new QueryClient();
    const tree = issueTreeKey("CORE-1");
    const view = viewKey("CORE-1", "verification");
    client.setQueryData(tree, OUTLINE_WITH_CHILD);
    client.setQueryData(view, VERIFICATION_WITH_REQUIREMENT);
    const changed = eventOf("project.access_changed", { change, project: "PRIV" }, null);
    refreshQueries(client, eventRefreshTargets(changed, "alice"));
    seen[change] = {
      tree: client.getQueryState(tree)?.isInvalidated,
      view: client.getQueryState(view)?.isInvalidated,
    };
  }
  expect(seen).toEqual({
    person_added: { tree: true, view: true },
    slack_channels: { tree: false, view: false },
  });
});

// A child's title is a member of the node its parent's outline holds of it, so the outline reads
// it again through that node. A grandparent's answer holds no node of the child - it lists its own
// children alone - so neither its outline nor a view of it reads the title again, though the
// write names the grandparent among the child's ancestors.
test("a child's title change marks its parent's outline that holds its node, and no grandparent's outline or view that holds none", () => {
  const client = new QueryClient();
  const { outline } = holdingChild(client);
  const grandparent = issueTreeKey("CORE-0");
  const grandparentSpec = viewKey("CORE-0", "spec");
  client.setQueryData(
    grandparent,
    treeAnswer(
      [
        treeNode("CORE-0", "issue", null),
        treeNode("CORE-1", "issue", "CORE-0", { issue: "CORE-1", read_only: true }),
      ],
      [],
      { issue: "CORE-0" }
    )
  );
  client.setQueryData(
    grandparentSpec,
    treeAnswer([treeNode("r0", "requirement", null, { in: "spec" })], [], {
      issue: "CORE-0",
      view: "spec",
    })
  );
  const retitled = eventOf(
    "issue.updated",
    { ancestors: ["CORE-1", "CORE-0"], changed: ["title"], title: "Draw each child, once" },
    "CORE-2"
  );
  refreshQueries(client, eventRefreshTargets(retitled, "alice"));
  expect({
    grandparent: client.getQueryState(grandparent)?.isInvalidated,
    grandparentSpec: client.getQueryState(grandparentSpec)?.isInvalidated,
    parent: client.getQueryState(outline)?.isInvalidated,
  }).toEqual({ grandparent: false, grandparentSpec: false, parent: true });
});

// An ask's event moves only what the ask is on - the block it is written as, or the block its
// anchor's mark is in, each matched by its document and its block id together, and every node of
// a document it is anchored in with no block - and a block found invalid or repaired only that
// block. So a tree of the parent reads a child's ask event again where its answer holds one of
// those. A plain ask of the child, with no block and no anchor, is on none of them, and neither
// is a block ask on another block of the document of the child's check, nor an ask anchored on a
// block of the check's id in another document of the child.
test("a child's ask event marks stale a tree of its parent only where its answer holds what the ask is on", () => {
  const plain = { anchor: null, id: "ask-2", question: "Which outline?", state: "open" };
  const anchoredIn = (artifact: string, slug: string, block: string | null) => ({
    anchor: {
      artifact_id: artifact,
      block_id: block,
      mark_id: "mark-1",
      orphaned: false,
      quote: "Draw",
      version: 2,
    },
    anchor_artifact: { name: `${slug}.md`, primary: false, project: "CORE", slug },
  });
  const cases: readonly (readonly [string, DispatchEvent, boolean])[] = [
    ["a plain ask opened", eventOf("ask.opened", plain, "CORE-2"), false],
    [
      "a plain ask answered",
      eventOf("ask.answered", { ...plain, state: "answered" }, "CORE-2"),
      false,
    ],
    [
      "a block ask written on another block of the document of the child's check",
      eventOf(
        "ask.opened",
        {
          ...plain,
          block_artifact: { id: "artifact-2", primary: false, slug: "verification" },
          block_id: "q1",
        },
        "CORE-2"
      ),
      false,
    ],
    [
      "an ask anchored in the child's check",
      eventOf(
        "ask.edited",
        { ...plain, ...anchoredIn("artifact-2", "verification", "k1") },
        "CORE-2"
      ),
      true,
    ],
    [
      "an ask anchored on a block of the check's id in another document of the child",
      eventOf("ask.edited", { ...plain, ...anchoredIn("artifact-9", "spec", "k1") }, "CORE-2"),
      false,
    ],
    [
      "an ask anchored in the document of the child's check, in no block of it",
      eventOf(
        "ask.opened",
        { ...plain, ...anchoredIn("artifact-2", "verification", null) },
        "CORE-2"
      ),
      true,
    ],
    [
      "the child's check found invalid",
      eventOf(
        "block.invalid",
        { block_id: "k1", block_type: "check", reason: "no such job", version: 3 },
        "CORE-2"
      ),
      true,
    ],
    [
      "another block of the child repaired",
      eventOf("block.repaired", { block_id: "q9", version: 3 }, "CORE-2"),
      false,
    ],
  ];
  for (const [name, event, marks] of cases) {
    const client = new QueryClient();
    const { outline, verification } = holdingChild(client);
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    expect(
      {
        outline: client.getQueryState(outline)?.isInvalidated,
        verification: client.getQueryState(verification)?.isInvalidated,
      },
      name
    ).toEqual({ outline: marks, verification: marks });
  }
});

/** The child CORE-2's ask block q7 in its Decisions document, as a node standing under it names
 *  it. */
const ASK_BLOCK: IssueTreeParent = {
  first_line: "Which outline?",
  id: "CORE-2/decisions#q7",
  issue: "CORE-2",
  kind: "block",
  supertag: "ask",
};

/** An event of `type` of the child CORE-2's block ask q7, in `state`, written in the document
 *  `document` names: its Decisions document unless the case says otherwise, or none, as an event
 *  settlement writes names none. */
function blockAsk(
  type: string,
  state: string,
  document: Record<string, unknown> = {
    block_artifact: { id: "artifact-decisions", primary: false, slug: "decisions" },
  }
): DispatchEvent {
  return eventOf(
    type,
    { anchor: null, block_id: "q7", id: "ask-7", question: "Which outline?", state, ...document },
    "CORE-2"
  );
}

// A block ask is on its block and on a node standing under it, which names the block by its
// address (`<KEY>/<slug>#<id>`): a block id is the block's id within its document alone, so a
// node standing under a block of that id in another document of the child is under no ask. An
// event settlement writes names no document, and is on each block of the child of that id.
test("a child's block ask marks stale a tree of its parent that holds a node standing under the ask's block, and none whose node stands under a block of that id in another document", () => {
  const seen: Record<string, boolean> = {};
  for (const [name, event] of [
    ["the ask's block", blockAsk("ask.opened", "open")],
    [
      "a block of its id in another document",
      blockAsk("ask.opened", "open", {
        block_artifact: { id: "artifact-notes", primary: false, slug: "notes" },
      }),
    ],
    [
      "the ask's block, from settlement, which names no document",
      blockAsk("ask.opened", "open", {}),
    ],
  ] as const) {
    const client = new QueryClient();
    const outline = issueTreeKey("CORE-1");
    client.setQueryData(
      outline,
      treeAnswer([
        ...(OUTLINE_WITH_CHILD.nodes ?? []),
        treeNode("c1", "criterion", ASK_BLOCK, { ...CHILD, in: "decisions", text: "One outline." }),
      ])
    );
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    seen[name] = client.getQueryState(outline)?.isInvalidated === true;
  }
  expect(seen).toEqual({
    "a block of its id in another document": false,
    "the ask's block": true,
    "the ask's block, from settlement, which names no document": true,
  });
});

// A child's view carries as context an ask of its parent's that a person answered and that
// shaped a node of the view - the parent's requirement it carries - and the ask's event, which
// can reword it or take its answer back, reaches the view by the ask's own node, wherever the
// ask's typed block is written.
test("an ancestor's ask event marks stale a descendant's view that carries the answered ask", () => {
  const client = new QueryClient();
  const childView = viewKey("CORE-2", "spec");
  client.setQueryData(
    childView,
    treeAnswer(
      [
        treeNode("CORE-2", "issue", null),
        treeNode("r1", "requirement", null, {
          in: "spec",
          issue: "CORE-1",
          read_only: true,
          role: "context",
        }),
        treeNode("ask-1", "ask", null, { decision: {}, role: "context", text: "Which outline?" }),
      ],
      [],
      { issue: "CORE-2", view: "spec" }
    )
  );
  const reworded = eventOf(
    "ask.edited",
    {
      anchor: null,
      block_artifact: { id: "artifact-decisions", primary: false, slug: "decisions" },
      block_id: "q1",
      id: "ask-1",
    },
    "CORE-1"
  );
  refreshQueries(client, eventRefreshTargets(reworded, "alice"));
  expect(client.getQueryState(childView)?.isInvalidated, "the child's view").toBe(true);
});

// A person's answer to a block ask brings the ask into a view as the tie of a block of the view
// it shaped, and `shaped` names blocks of the ask's own issue alone: so the answer marks a view of
// another issue that holds a block of the ask's issue, though the view holds no node of the ask
// yet. A plain ask's answer, which no `shaped` comes with, marks none of it.
test("an ancestor's block ask answered marks stale a descendant's view that holds a block of the ancestor, and a plain ask answered does not", () => {
  const answered = (payload: Record<string, unknown>) =>
    eventOf(
      "ask.answered",
      { anchor: null, id: "ask-1", question: "Which outline?", state: "answered", ...payload },
      "CORE-1"
    );
  const cases = [
    [
      "a block ask",
      answered({
        block_artifact: { id: "artifact-decisions", primary: false, slug: "decisions" },
        block_id: "q1",
      }),
      true,
    ],
    ["a plain ask", answered({}), false],
  ] as const;
  for (const [name, event, marks] of cases) {
    const client = new QueryClient();
    const childView = viewKey("CORE-2", "spec");
    client.setQueryData(
      childView,
      treeAnswer(
        [
          treeNode("CORE-2", "issue", null),
          treeNode("r1", "requirement", null, {
            in: "spec",
            issue: "CORE-1",
            read_only: true,
            role: "context",
          }),
        ],
        [],
        { issue: "CORE-2", view: "spec" }
      )
    );
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    expect(client.getQueryState(childView)?.isInvalidated, name).toBe(marks);
  }
});

// The tie a block ask's answer brings is carried by the views that read ties alone - the Spec
// and the Verification views (`readTies`) - so the answer marks such a view that holds a block of
// the ask's issue, the parent's Verification view holding the child's check here, and no Plan
// view, whatever block of the child it holds. The outline carries no tie: it is marked only where
// it holds a node the ask is on, and every view follows it then.
test("a child's block ask answered marks the parent's views that carry ties and hold a block of the child, and its outline and every view only where the outline holds what the ask is on", () => {
  const answered = blockAsk("ask.answered", "answered");
  const check = treeNode("k1", "check", "CORE-2", { ...CHILD, in: "verification" });
  const cases = [
    ["an outline holding no node the ask is on", []],
    [
      "an outline holding a node under the ask's block",
      [treeNode("c1", "criterion", ASK_BLOCK, { ...CHILD, in: "decisions" })],
    ],
  ] as const;
  const seen: Record<string, unknown> = {};
  for (const [name, underAsk] of cases) {
    const client = new QueryClient();
    const { marks } = parentBeforeTheCheck(
      client,
      treeAnswer([...(OUTLINE_WITH_CHILD.nodes ?? []), check, ...underAsk])
    );
    client.setQueryData(
      viewKey("CORE-1", "verification"),
      treeAnswer(
        [
          { ...PARENT_REQUIREMENT, role: "context" },
          { ...check, role: "context" },
        ],
        [],
        {
          view: "verification",
        }
      )
    );
    client.setQueryData(
      viewKey("CORE-1", "plan"),
      treeAnswer(
        [treeNode("t2", "plan_task", "CORE-2", { ...CHILD, in: "plan", role: "query" })],
        [],
        {
          view: "plan",
        }
      )
    );
    refreshQueries(client, eventRefreshTargets(answered, "alice"));
    seen[name] = marks();
  }
  expect(seen).toEqual({
    "an outline holding a node under the ask's block": EVERY_ANSWER,
    "an outline holding no node the ask is on": { ...NO_ANSWER, verification: true },
  });
});

/** The parent CORE-1's outline, which holds its child CORE-2's node, and its Verification view,
 *  which holds its requirement alone, the child's documents holding no check serving the
 *  requirement yet, so the view is judged by its outline; the view's query made first where
 *  `viewFirst` says so. */
function holdingChildNode(
  client: QueryClient,
  viewFirst = false
): { readonly outline: readonly unknown[]; readonly verification: readonly unknown[] } {
  const outline = issueTreeKey("CORE-1");
  const verification = viewKey("CORE-1", "verification");
  const reads = [
    [outline, OUTLINE_WITH_CHILD],
    [verification, VERIFICATION_WITH_REQUIREMENT],
  ] as const;
  for (const [queryKey, answer] of viewFirst ? [...reads].reverse() : reads) {
    client.setQueryData(queryKey, answer);
  }
  return { outline, verification };
}

/** A version of the child CORE-2's Verification document, which can add its first check serving
 *  the parent's requirement. */
const CHILD_VERSION = eventOf(
  "artifact.version",
  { artifact_id: "artifact-2", number: 2 },
  "CORE-2"
);

// A view holds only the nodes its view takes, so a child's version that adds the child's first
// check serving the parent's requirement moves the parent's Verification view, which holds no
// node of the child yet, as it moves the parent's outline, which holds the child's node: whatever
// marks an issue's outline stale marks every view of that issue the page holds.
test("a child's document version marks stale the parent's Verification view that holds no node of the child, where the parent's outline holds the child's node", () => {
  const client = new QueryClient();
  const { outline, verification } = holdingChildNode(client);
  refreshQueries(client, eventRefreshTargets(CHILD_VERSION, "alice"));
  expect({
    outline: client.getQueryState(outline)?.isInvalidated,
    verification: client.getQueryState(verification)?.isInvalidated,
  }).toEqual({ outline: true, verification: true });
});

// The scheduler judges each query of a refresh once, on its own answer: one that is idle at
// once, in the order the cache made them, and one with a fetch out on the response that lands.
// A view is judged by the answer its outline holds when the view is judged, so it is marked
// whether its query was made before the outline's, and when the view's own read, out as the
// event lands, answers, since the client is handed to its check then too. While the outline is
// out for a read the event lands during, the view is judged by its own answer alone, and is
// marked once the outline's answer lands holding the child's node.
test("a parent's view is marked with its outline where the view's query was made first, once the outline's read out answers, and where the view is", async () => {
  const made = new QueryClient();
  const viewFirst = holdingChildNode(made, true);
  refreshQueries(made, eventRefreshTargets(CHILD_VERSION, "alice"));
  expect(
    made.getQueryState(viewFirst.verification)?.isInvalidated,
    "the view whose query was made before the outline's"
  ).toBe(true);

  const reading = new QueryClient();
  const out = holdingChildNode(reading);
  const response = Promise.withResolvers<unknown>();
  const read = reading.fetchQuery({ queryFn: () => response.promise, queryKey: out.outline });
  expect(reading.getQueryState(out.outline)?.fetchStatus, "the outline's read").toBe("fetching");
  refreshQueries(reading, eventRefreshTargets(CHILD_VERSION, "alice"));
  expect(
    reading.getQueryState(out.verification)?.isInvalidated,
    "the view, while the outline is being read"
  ).toBe(false);
  response.resolve(reading.getQueryData(out.outline));
  await read;
  expect(
    reading.getQueryState(out.verification)?.isInvalidated,
    "the view, once the outline's read answers with the child's node"
  ).toBe(true);

  const viewing = new QueryClient();
  const { verification } = holdingChildNode(viewing);
  const viewResponse = Promise.withResolvers<unknown>();
  const viewRead = viewing.fetchQuery({
    queryFn: () => viewResponse.promise,
    queryKey: verification,
  });
  refreshQueries(viewing, eventRefreshTargets(CHILD_VERSION, "alice"));
  viewResponse.resolve(viewing.getQueryData(verification));
  await viewRead;
  expect(
    viewing.getQueryState(verification)?.isInvalidated,
    "the view, once the read it was out for as the event landed answers"
  ).toBe(true);
});

/** No answer of the parent CORE-1's marked: its outline, nor any of its views. */
const NO_ANSWER = { outline: false, plan: false, spec: false, verification: false };

/** How many listeners the refresh checks keep on `client`'s cache, past the scheduler's own, which
 *  starts here: each one counted from its subscribe to its unsubscribe. */
function checkListeners(client: QueryClient): () => number {
  trackQueryFetches(client);
  const cache = client.getQueryCache();
  const subscribe = cache.subscribe.bind(cache);
  let listening = 0;
  spyOn(cache, "subscribe").mockImplementation((listener) => {
    listening += 1;
    const stop = subscribe(listener);
    return () => {
      listening -= 1;
      stop();
    };
  });
  return () => listening;
}

// An outline whose first read is out holds no answer yet, so the page does not guess: each view
// of its issue is judged by its own answer alone, and the views it leaves unmarked wait for the
// outline's, with one listener on the cache for the outline whatever the number of its views.
// Once the outline answers holding the node the event moves, the views are marked with it, and
// the listener goes. An event that moves no node, such as a child's comment, marks none and waits
// for nothing.
test("a parent's views are judged by their own answers while the outline's first read is out, and marked once its answer lands holding what the event moves", async () => {
  const comment = eventOf(
    "comment.created",
    { body: "A reply.", id: "comment-2", kind: "comment" },
    "CORE-2"
  );
  const cases = [
    ["a child's comment", comment, 0, NO_ANSWER],
    ["a child's document version", CHILD_VERSION, 1, EVERY_ANSWER],
  ] as const;
  for (const [name, event, waiting, landed] of cases) {
    const client = new QueryClient();
    const listeners = checkListeners(client);
    const { marks } = parentBeforeTheCheck(client, undefined);
    const response = Promise.withResolvers<unknown>();
    const read = client.fetchQuery({
      queryFn: () => response.promise,
      queryKey: issueTreeKey("CORE-1"),
    });
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    expect(
      { listeners: listeners(), marks: marks() },
      `${name}, while the outline's first read is out`
    ).toEqual({ listeners: waiting, marks: NO_ANSWER });
    response.resolve(OUTLINE_WITH_CHILD);
    await read;
    expect(
      { listeners: listeners(), marks: marks() },
      `${name}, once the outline's answer lands`
    ).toEqual({ listeners: 0, marks: landed });
  }
});

// A read of the outline that is refused leaves the answer the outline held, and the views that
// wait for it are judged by that answer, as the scheduler judges the outline itself: a refused
// refetch leaves the answer that holds the child's node, and the views are marked; a refused first
// read leaves no answer, and none is. An outline removed while its read is out marks no view. The
// listener goes with each. (A refused read marks the outline stale itself, whatever it held.)
test("a parent's views waiting on the outline's read are judged by the answer a refused read leaves, and by none once the outline is removed", async () => {
  const seen: Record<string, unknown> = {};
  for (const ending of ["a refetch refused", "a first read refused", "the outline removed"]) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const listeners = checkListeners(client);
    const { marks } = parentBeforeTheCheck(
      client,
      ending === "a refetch refused" ? OUTLINE_WITH_CHILD : undefined
    );
    const response = Promise.withResolvers<unknown>();
    const read = client
      .fetchQuery({
        queryFn: () => response.promise,
        queryKey: issueTreeKey("CORE-1"),
        staleTime: 0,
      })
      .catch(() => undefined);
    refreshQueries(client, eventRefreshTargets(CHILD_VERSION, "alice"));
    const waiting = listeners();
    if (ending === "the outline removed") {
      client.removeQueries({ exact: true, queryKey: issueTreeKey("CORE-1") });
      response.resolve(OUTLINE_WITH_CHILD);
    } else {
      response.reject(new Error("refused"));
    }
    await read;
    const { plan, spec, verification } = marks();
    seen[ending] = { listeners: [waiting, listeners()], views: { plan, spec, verification } };
  }
  const none = { plan: false, spec: false, verification: false };
  expect(seen).toEqual({
    "a first read refused": { listeners: [1, 0], views: none },
    "a refetch refused": {
      listeners: [1, 0],
      views: { plan: true, spec: true, verification: true },
    },
    "the outline removed": { listeners: [1, 0], views: none },
  });
});

/** The parent CORE-1's outline and Verification view (`holdingChildNode`), each observed as the
 *  page observes the open filter's, the outline's query made first unless `viewFirst` says
 *  otherwise: each read of the outline answers `outlineRead`, and each read of the view is
 *  counted. */
function observedParent(
  client: QueryClient,
  outlineRead: Promise<unknown>,
  viewFirst = false
): { readonly stop: () => void; readonly viewReads: () => number } {
  trackQueryFetches(client);
  const { outline, verification } = holdingChildNode(client, viewFirst);
  let viewReads = 0;
  const observers = [
    new QueryObserver(client, {
      queryFn: () => outlineRead,
      queryKey: outline,
      staleTime: Number.POSITIVE_INFINITY,
    }),
    new QueryObserver(client, {
      queryFn: async () => {
        viewReads += 1;
        return VERIFICATION_WITH_REQUIREMENT;
      },
      queryKey: verification,
      staleTime: Number.POSITIVE_INFINITY,
    }),
  ];
  const stops = observers.map((observer) => observer.subscribe(() => undefined));
  return {
    stop: () => {
      for (const stop of stops) stop();
      client.clear();
    },
    viewReads: () => viewReads,
  };
}

// On the page the outline and the open view are both observed. The event's refresh judges the
// outline's answer, which holds the child's node, and the view by that answer, before it starts
// any read: it then starts the outline's read, which answers nothing the view waits for, so the
// view is read at once, beside the outline, whichever query was made first.
test("a parent's observed view is read at once where the event's own refresh starts its outline's read, whichever query was made first", async () => {
  const seen: Record<string, unknown> = {};
  for (const viewFirst of [false, true]) {
    const client = new QueryClient();
    const response = Promise.withResolvers<unknown>();
    const parent = observedParent(client, response.promise, viewFirst);
    refreshQueries(client, eventRefreshTargets(CHILD_VERSION, "alice"));
    await settle();
    seen[viewFirst ? "view first" : "outline first"] = {
      outline: client.getQueryState(issueTreeKey("CORE-1"))?.fetchStatus,
      viewReads: parent.viewReads(),
    };
    response.resolve(OUTLINE_WITH_CHILD);
    await settle();
    parent.stop();
  }
  const atOnce = { outline: "fetching", viewReads: 1 };
  expect(seen, "before the outline's read answers").toEqual({
    "outline first": atOnce,
    "view first": atOnce,
  });
});

// Two events of one batch each wait on the outline's read that was out before them, and each
// marks the open view once that read answers: the view is read once, by the first, and the
// second finds it read and reads it no more.
test("a parent's observed view that two events of one batch wait on is read once the outline's read answers, and once only", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  const response = Promise.withResolvers<unknown>();
  const parent = observedParent(client, response.promise);
  try {
    const read = client.fetchQuery({
      queryFn: () => response.promise,
      queryKey: issueTreeKey("CORE-1"),
      staleTime: 0,
    });
    const versions = ["artifact-2", "artifact-3"].map((artifact) =>
      eventOf("artifact.version", { artifact_id: artifact, number: 2 }, "CORE-2")
    );
    refreshQueries(
      client,
      versions.flatMap((version) => eventRefreshTargets(version, "alice"))
    );
    await settle();
    const waiting = parent.viewReads();
    response.resolve(OUTLINE_WITH_CHILD);
    await read;
    await tick(3_000, 100);
    expect({ answered: parent.viewReads(), waiting }).toEqual({ answered: 1, waiting: 0 });
  } finally {
    parent.stop();
    realClock();
  }
});

/** The grandparent CORE-1's outline, which holds its child CORE-2's node and no node of the
 *  grandchild CORE-3, and its Verification view, which holds its requirement and no node of
 *  either; and what else the page holds that places CORE-3 under CORE-2: CORE-3's detail, CORE-2's
 *  outline holding CORE-3's node, or nothing. */
function grandparentHolding(
  client: QueryClient,
  placing: "detail" | "parent's outline" | "nothing"
): { readonly outline: readonly unknown[]; readonly verification: readonly unknown[] } {
  const outline = issueTreeKey("CORE-1");
  client.setQueryData(outline, OUTLINE_WITH_CHILD);
  const verification = viewKey("CORE-1", "verification");
  client.setQueryData(verification, VERIFICATION_WITH_REQUIREMENT);
  if (placing === "detail") {
    client.setQueryData(["issue", "CORE-3"], { key: "CORE-3", parent: "CORE-2" });
  }
  if (placing === "parent's outline") {
    client.setQueryData(
      issueTreeKey("CORE-2"),
      treeAnswer(
        [
          treeNode("CORE-2", "issue", null),
          treeNode("CORE-3", "issue", "CORE-2", { issue: "CORE-3", read_only: true }),
        ],
        [],
        { issue: "CORE-2" }
      )
    );
  }
  return { outline, verification };
}

/** A version of the grandchild CORE-3's Verification document, which can add its first check
 *  serving the grandparent's requirement. */
const GRANDCHILD_VERSION = eventOf(
  "artifact.version",
  { artifact_id: "artifact-3", number: 2 },
  "CORE-3"
);

// A document event names no ancestors, so the page places the grandchild from what it holds: its
// detail names its parent, whose node the grandparent's outline holds, and the grandparent's
// outline is read again, with the views of it the page holds.
test("a grandchild's document version marks its grandparent's outline and view where the grandchild's detail names its parent", () => {
  const client = new QueryClient();
  const { outline, verification } = grandparentHolding(client, "detail");
  refreshQueries(client, eventRefreshTargets(GRANDCHILD_VERSION, "alice"));
  expect({
    outline: client.getQueryState(outline)?.isInvalidated,
    verification: client.getQueryState(verification)?.isInvalidated,
  }).toEqual({ outline: true, verification: true });
});

// A version whose write left even its typed blocks to the block index - its two renders of the
// tree disagreed - makes its checks nodes only in the index's pass, whose one event is
// `artifact.indexed` on the grandchild alone, with no ancestors: the page places the grandchild
// from what it holds, as for a version. The pass marks nothing at once: the grandparent's outline
// and view are marked at the end of the pass's burst, `INDEX_REFRESH_QUIET_MS` after it, as the
// grandchild's own tree would be (`indexed-refresh.ts`' `indexedMarksNow`).
test("a grandchild's block index catching up marks its grandparent's outline and view at the end of the index's quiet time, not at once, where the grandchild's detail names its parent", () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  try {
    const { outline, verification } = grandparentHolding(client, "detail");
    const marks = () => ({
      outline: client.getQueryState(outline)?.isInvalidated,
      verification: client.getQueryState(verification)?.isInvalidated,
    });
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-3"] }, "CORE-3");
    refreshQueries(client, eventRefreshTargets(indexed, "alice"));
    const atOnce = marks();
    jest.advanceTimersByTime(INDEX_REFRESH_QUIET_MS - 1);
    const before = marks();
    jest.advanceTimersByTime(1);
    const none = { outline: false, verification: false };
    expect({ atOnce, before, ended: marks() }).toEqual({
      atOnce: none,
      before: none,
      ended: { outline: true, verification: true },
    });
  } finally {
    client.clear();
    realClock();
  }
});

// While the grandchild's block index catches up it sends one `artifact.indexed` for each pass, and
// each read of the grandparent's outline reads all of it again. Five passes a second apart, each
// inside the quiet time after the one before it, are one burst: they read the open outline once,
// `INDEX_REFRESH_QUIET_MS` after the last pass, as they would the grandchild's own tree, where the
// scheduler alone would read it on each pass. The parent CORE-2's held outline places the
// grandchild under CORE-2 on every pass; a held detail of the grandchild would place it on the
// first alone, whose refresh marks that detail stale.
test("a burst of a grandchild's block index passes reads its grandparent's open outline once, at the end of the burst, not once for each pass", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const { outline } = grandparentHolding(client, "parent's outline");
  // When each read of the grandparent's outline began.
  const begun: number[] = [];
  const stop = new QueryObserver(client, {
    queryFn: async () => {
      begun.push(Date.now());
      return OUTLINE_WITH_CHILD;
    },
    queryKey: outline,
    staleTime: Number.POSITIVE_INFINITY,
  }).subscribe(() => undefined);
  // Moves the clock `ms` on and lets a read begun then answer.
  const step = async (ms: number) => {
    jest.advanceTimersByTime(ms);
    await settle();
  };
  try {
    for (let pass = 1; pass <= 5; pass += 1) {
      if (pass > 1) await step(1_000);
      const indexed = eventOf("artifact.indexed", { artifact_ids: [`artifact-${pass}`] }, "CORE-3");
      refreshQueries(client, eventRefreshTargets(indexed, "alice"));
      await settle();
    }
    // The last pass came at this instant.
    const last = Date.now();
    await step(INDEX_REFRESH_QUIET_MS - 1);
    const before = begun.length;
    await step(1);
    expect({ before, reads: begun.map((at) => at - last) }).toEqual({
      before: 0,
      reads: [INDEX_REFRESH_QUIET_MS],
    });
  } finally {
    stop();
    client.clear();
    realClock();
  }
});

/** What a reader on the child CORE-2 with the Verification filter on holds: the child's view,
 *  which carries its parent CORE-1's requirement as context (`viewHoldingParent`), and the child's
 *  Conversation read beside it (`tree-read.ts`' `outlineOf`), which holds nothing of the parent,
 *  each observed, with when each of its reads began; and the child's Spec view, idle, which holds
 *  nothing of the parent either. */
function childWithVerificationOn(client: QueryClient): {
  readonly begun: { readonly conversation: readonly number[]; readonly view: readonly number[] };
  readonly spec: readonly unknown[];
  readonly stop: () => void;
} {
  const view = viewHoldingParent(client);
  const conversation = conversationTreeKey("CORE-2");
  client.setQueryData(
    conversation,
    treeAnswer(
      [
        treeNode("CORE-2", "issue", null),
        treeNode("comment-2", "comment", "CORE-2", { issue: "CORE-2" }),
      ],
      [],
      { issue: "CORE-2" }
    )
  );
  const spec = viewKey("CORE-2", "spec");
  client.setQueryData(
    spec,
    treeAnswer([treeNode("CORE-2", "issue", null)], [], { issue: "CORE-2", view: "spec" })
  );
  // When each read of the child's view and of its Conversation read began.
  const begun = { conversation: [] as number[], view: [] as number[] };
  const observe = (queryKey: readonly unknown[], reads: number[]) => {
    const answer = client.getQueryData(queryKey);
    return new QueryObserver(client, {
      queryFn: async () => {
        reads.push(Date.now());
        return answer;
      },
      queryKey,
      staleTime: Number.POSITIVE_INFINITY,
    }).subscribe(() => undefined);
  };
  const stops = [observe(view, begun.view), observe(conversation, begun.conversation)];
  return {
    begun,
    spec,
    stop: () => {
      for (const stop of stops) stop();
    },
  };
}

// A parent's block index pass reaches its child's Verification view, which carries the parent's
// requirement as context (`viewHoldingParent`), and holds that view alone, by its key exactly, for
// the child's index read. A reader on the child with the Verification filter on holds the child's
// Conversation read beside the view (`tree-read.ts`' `outlineOf`), which holds nothing of the
// parent, and the child's Spec view, idle, holds nothing of it either: the burst's end reads the
// view once and neither of the others, where a read of every query under the child's key would
// read the Conversation read again and mark the Spec view stale.
test("a burst of a parent's block index passes reads its child's view that holds the parent's node once, at the end of the burst, and neither the child's Conversation read nor a view of the child that holds nothing of the parent", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const { begun, spec, stop } = childWithVerificationOn(client);
  // Moves the clock `ms` on and lets a read begun then answer.
  const step = async (ms: number) => {
    jest.advanceTimersByTime(ms);
    await settle();
  };
  try {
    for (let pass = 1; pass <= 3; pass += 1) {
      if (pass > 1) await step(1_000);
      const indexed = eventOf("artifact.indexed", { artifact_ids: [`artifact-${pass}`] }, "CORE-1");
      refreshQueries(client, eventRefreshTargets(indexed, "alice"));
      await settle();
    }
    // The last pass came at this instant.
    const last = Date.now();
    await step(INDEX_REFRESH_QUIET_MS - 1);
    const before = begun.view.length;
    await step(1);
    expect({
      before,
      conversation: begun.conversation.map((at) => at - last),
      spec: client.getQueryState(spec)?.isInvalidated,
      view: begun.view.map((at) => at - last),
    }).toEqual({ before: 0, conversation: [], spec: false, view: [INDEX_REFRESH_QUIET_MS] });
  } finally {
    stop();
    client.clear();
    realClock();
  }
});

// The server sends the `artifact.digest` of a version a block index pass states first right after
// the pass's `artifact.indexed` (`version_render.go`'s `commitPass`), and the feed refreshes the
// two in one refresh. The digest names no tree, so the pass's burst alone decides when the issue's
// outline is read: three passes a second apart, each with its digest, read the open outline once,
// `INDEX_REFRESH_QUIET_MS` after the last pass, where a digest that named the tree would read it
// at each pass.
test("a catch-up of an issue's block index passes, each with its record digest in one refresh, reads the issue's open outline once, at the end of the burst, not once for each pass", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const outline = issueTreeKey("CORE-1");
  const answer = treeAnswer([treeNode("CORE-1", "issue", null)]);
  client.setQueryData(outline, answer);
  // When each read of the issue's outline began.
  const begun: number[] = [];
  const stop = new QueryObserver(client, {
    queryFn: async () => {
      begun.push(Date.now());
      return answer;
    },
    queryKey: outline,
    staleTime: Number.POSITIVE_INFINITY,
  }).subscribe(() => undefined);
  // Moves the clock `ms` on and lets a read begun then answer.
  const step = async (ms: number) => {
    jest.advanceTimersByTime(ms);
    await settle();
  };
  try {
    for (let pass = 1; pass <= 3; pass += 1) {
      if (pass > 1) await step(1_000);
      const artifact = `artifact-${pass}`;
      const indexed = eventOf("artifact.indexed", { artifact_ids: [artifact] }, "CORE-1");
      // The pass's two events in one refresh, as the feed's batch hands them (`event-feed.ts`).
      refreshQueries(client, [
        ...eventRefreshTargets(indexed, "alice"),
        ...eventRefreshTargets(digestOf(artifact, "CORE-1"), "alice"),
      ]);
      await settle();
    }
    // The last pass came at this instant.
    const last = Date.now();
    await step(INDEX_REFRESH_QUIET_MS - 1);
    const before = begun.length;
    await step(1);
    expect({ before, reads: begun.map((at) => at - last) }).toEqual({
      before: 0,
      reads: [INDEX_REFRESH_QUIET_MS],
    });
  } finally {
    stop();
    client.clear();
    realClock();
  }
});

/** Observes the read `queryKey` names, which holds `data`, as the page observes a read it draws:
 *  when each read of it began, and the observer's end. */
function observedReads(
  client: QueryClient,
  queryKey: readonly unknown[],
  data: unknown
): { readonly begun: readonly number[]; readonly stop: () => void } {
  client.setQueryData(queryKey, data);
  const begun: number[] = [];
  const stop = new QueryObserver(client, {
    queryFn: async () => {
      begun.push(Date.now());
      return data;
    },
    queryKey,
    staleTime: Number.POSITIVE_INFINITY,
  }).subscribe(() => undefined);
  return { begun, stop };
}

/** The issue CORE-1's decisions read (`issueDecisionsQuery`), holding no entry. */
const DECISIONS_KEY = ["decisions", "CORE-1"] as const;
const NO_DECISIONS = { decisions: [], document: null, entries: [], open_questions: [] };

/** Moves the fake clock `ms` on and lets a read begun then answer. */
async function advance(ms: number): Promise<void> {
  jest.advanceTimersByTime(ms);
  await settle();
}

// The Decisions read walks every page of its view, and a block index pass moves it as it moves
// the outline the page draws beside it. Where the page watches the issue's tree, a pass's read of
// the Decisions read waits for the pass's burst as the tree's does (`indexed-refresh.ts`'
// `indexedDecisionsTarget`): three passes a second apart read it once, `INDEX_REFRESH_QUIET_MS`
// after the last pass, with the outline, where a read at each pass would walk its pages three
// times.
test("with the issue's tree held, a catch-up of its block index passes reads the decisions read once, at the end of the burst, with the outline", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const outline = observedReads(
    client,
    issueTreeKey("CORE-1"),
    treeAnswer([treeNode("CORE-1", "issue", null)])
  );
  const decisions = observedReads(client, DECISIONS_KEY, NO_DECISIONS);
  try {
    for (let pass = 1; pass <= 3; pass += 1) {
      if (pass > 1) await advance(1_000);
      const indexed = eventOf("artifact.indexed", { artifact_ids: [`artifact-${pass}`] }, "CORE-1");
      refreshQueries(client, eventRefreshTargets(indexed, "alice"));
      await settle();
    }
    // The last pass came at this instant.
    const last = Date.now();
    await advance(INDEX_REFRESH_QUIET_MS - 1);
    const before = decisions.begun.length + outline.begun.length;
    await advance(1);
    expect({
      before,
      decisions: decisions.begun.map((at) => at - last),
      outline: outline.begun.map((at) => at - last),
    }).toEqual({
      before: 0,
      decisions: [INDEX_REFRESH_QUIET_MS],
      outline: [INDEX_REFRESH_QUIET_MS],
    });
  } finally {
    outline.stop();
    decisions.stop();
    client.clear();
    realClock();
  }
});

// Today's issue page reads no tree, and reads the Decisions read where it draws decisions: where
// the cache holds no query under the issue's tree key - another issue's tree says nothing of it -
// a block index pass reads the Decisions read at once, as it did before the burst.
test("with no tree of the issue held, a block index pass reads the decisions read at once", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  client.setQueryData(
    issueTreeKey("CORE-2"),
    treeAnswer([treeNode("CORE-2", "issue", null)], [], { issue: "CORE-2" })
  );
  const decisions = observedReads(client, DECISIONS_KEY, NO_DECISIONS);
  try {
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-1"] }, "CORE-1");
    refreshQueries(client, eventRefreshTargets(indexed, "alice"));
    await settle();
    expect(
      decisions.begun.map((begun) => begun - at),
      "the decisions read began other than at once"
    ).toEqual([0]);
  } finally {
    decisions.stop();
    client.clear();
    realClock();
  }
});

// The new issue page leaves its tree's queries in the cache after it unmounts, watched by
// nothing, for TanStack's `gcTime`, and the same client may draw today's page next
// (`features/issue/IssuePage.tsx`), which reads no tree. A tree query of the issue that nothing
// watches holds back no decisions read (`indexed-refresh.ts`' `indexedDecisionsTarget`): a block
// index pass reads it at once, and not again at the end of the burst the pass opens for the
// cached tree.
test("with a tree of the issue cached that nothing watches, a block index pass reads the decisions read at once, and not again at the end of the burst", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  client.setQueryData(issueTreeKey("CORE-1"), treeAnswer([treeNode("CORE-1", "issue", null)]));
  const decisions = observedReads(client, DECISIONS_KEY, NO_DECISIONS);
  try {
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-1"] }, "CORE-1");
    refreshQueries(client, eventRefreshTargets(indexed, "alice"));
    await settle();
    // Past the longest any burst waits, so the burst the pass opened has read what it held.
    await advance(INDEX_REFRESH_SPACING_MS);
    expect(
      decisions.begun.map((begun) => begun - at),
      "the decisions read began other than once, at once"
    ).toEqual([0]);
  } finally {
    decisions.stop();
    client.clear();
    realClock();
  }
});

/** Holds `client`'s live feed up over a fake socket, as the shell's event feed holds it once
 *  Dispatch has started it on the open socket (`liveFeedUp`); answers the feed's end, which puts
 *  the real WebSocket back. */
function liveFeedUpOver(client: QueryClient): () => void {
  const sockets = installFakeLiveSockets();
  const live = liveSocketFor(client);
  const stop = live.subscribeEvents({
    onEvent: () => undefined,
    onStart: () => undefined,
    since: () => null,
  });
  const socket = sockets.latest();
  socket.open();
  const { sub } = socket.subscribed("events");
  socket.receive({ type: "events_start", sub, since: "30", replay_complete: false });
  return () => {
    stop();
    live.close();
    sockets.restore();
  };
}

/** A write of CORE-1 out over its watched outline (`outlineHeldByAWrite`): when each read of the
 *  outline and of the decisions read began, the write's landing, the page's leaving, and the end
 *  of it all. */
interface HeldOutline {
  readonly decisions: readonly number[];
  /** Lands the write with `answer`, and lets the hold's end, a microtask after, run. */
  readonly land: (answer: unknown) => Promise<void>;
  /** The page goes: its outline's observer and its stage's hold of the subscription let go, and
   *  the outline leaves the cache, as TanStack's collection would take it. */
  readonly leave: () => void;
  readonly outline: readonly number[];
  /** Ends each observer, the subscription and the feed, and lands the write where it is out. */
  readonly stop: () => Promise<void>;
}

/** CORE-1's Conversation outline, holding its answer, observed with the options the page reads it
 *  by (`outlineQuery`) but a read that notes when it began in place of the route's; the
 *  subscription that holds it while a write of the issue is out (`subscribeTreeFreshness`); the
 *  issue's decisions read, observed; and a write of the issue gone out, whose answer waits for
 *  `land`; over the live feed up (`liveFeedUpOver`) or down. */
function outlineHeldByAWrite(client: QueryClient, feed: "up" | "down"): HeldOutline {
  const endFeed = feed === "up" ? liveFeedUpOver(client) : () => undefined;
  const read = outlineQuery("CORE-1", "conversation");
  const answer = treeAnswer([treeNode("CORE-1", "issue", null)]);
  client.setQueryData(read.queryKey, answer);
  const unsubscribe = subscribeTreeFreshness(client, "CORE-1");
  const outline: number[] = [];
  const unobserve = new QueryObserver(client, {
    ...read,
    queryFn: async () => {
      outline.push(Date.now());
      return answer;
    },
  }).subscribe(() => undefined);
  const decisions = observedReads(client, DECISIONS_KEY, NO_DECISIONS);
  const landing = Promise.withResolvers<unknown>();
  const write = writesOf(client).run({
    detail: null,
    inline: true,
    issue: "CORE-1",
    kind: plainWrite,
    label: "A write of the issue",
    method: "POST",
    presentation: "indicator",
    write: () => landing.promise,
  });
  return {
    decisions: decisions.begun,
    land: async (landed) => {
      landing.resolve(landed);
      await write;
      await settle();
    },
    outline,
    leave: () => {
      unobserve();
      unsubscribe();
      client.removeQueries({ exact: true, queryKey: read.queryKey });
    },
    stop: async () => {
      unobserve();
      decisions.stop();
      unsubscribe();
      // The cache cleared ends the subscription, so a landing after it reads nothing.
      client.clear();
      landing.resolve({ id: "write" });
      await write;
      endFeed();
    },
  };
}

// A write of the issue holds the new page's outline and open view from going out to settling and
// leaves their observers: each stays watched with its reads disabled (`tree-read.ts`'
// `mayReadNow`), so TanStack counts it no active query. A tree query the page watches holds back
// the decisions read all the same (`indexed-refresh.ts`' `indexedDecisionsTarget`): a block index
// pass during the write reads it at the end of the burst the pass opens, `INDEX_REFRESH_QUIET_MS`
// after it, beside the outline, and not at once, which would draw the held tree's words with the
// newer read's author, time, chips and Keep state. Here the write settles a second after the pass,
// over the live feed up, whose settle reads nothing the pass held, so the burst ends with no write
// out; a burst that ends during the write is the next case's.
test("with the issue's outline watched and held by a write of the issue, a block index pass reads the decisions read at the end of the burst, not at once", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const held = outlineHeldByAWrite(client, "up");
  try {
    const outline = client
      .getQueryCache()
      .find({ exact: true, queryKey: outlineQuery("CORE-1", "conversation").queryKey });
    expect(
      {
        active: outline?.isActive(),
        feedUp: liveFeedUp(client),
        observers: outline?.getObserversCount(),
      },
      "the outline not watched with its reads held, over the live feed up"
    ).toEqual({ active: false, feedUp: true, observers: 1 });
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-1"] }, "CORE-1");
    refreshQueries(client, eventRefreshTargets(indexed, "alice"));
    await settle();
    await advance(1_000);
    await held.land({ id: "write" });
    await advance(INDEX_REFRESH_QUIET_MS - 1_000 - 1);
    const before = held.decisions.length;
    await advance(1);
    expect({
      before,
      decisions: held.decisions.map((begun) => begun - at),
      outline: held.outline.map((begun) => begun - at),
    }).toEqual({
      before: 0,
      decisions: [INDEX_REFRESH_QUIET_MS],
      outline: [INDEX_REFRESH_QUIET_MS],
    });
  } finally {
    await held.stop();
    realClock();
  }
});

/** How the write of the case below settles: over the live feed up or down, with an answer a
 *  surface awaits, or with none, on which the write store reads every query again as it lands. */
interface WriteSettle {
  readonly answer: unknown;
  readonly feed: "up" | "down";
  readonly name: string;
}

const WRITE_SETTLES: readonly WriteSettle[] = [
  { answer: { id: "write" }, feed: "up", name: "over the live feed up" },
  { answer: { id: "write" }, feed: "down", name: "over the live feed down" },
  { answer: null, feed: "up", name: "landing with no answer, which reads every query again" },
];

// A block index burst that ends while a write of the issue still holds the outline asks for the
// outline, which the hold sends nothing of and owes a read as the write settles, and leaves the
// decisions read to the hold (`indexed-refresh.ts`' `holdIndexedDecisions`): read at the burst's
// end, the page's decision rows would draw the held outline's words with the newer read's author,
// time, chips and Keep state until the write settled. So the burst's end reads no decisions read,
// and the write's settle reads it once, beside the outline: over the live feed up, whose settle
// reads only what the hold owes, the decisions read among it; over the feed down, whose settle
// reads the tree, every view and the decisions read besides; and where the write lands with no
// answer, on which the write store reads every query again, the decisions read among them, a
// microtask before the hold's end reads the outline.
test.each(
  WRITE_SETTLES.map((row) => [row.name, row] as const)
)("with the issue's outline watched and held by a write of the issue, a block index burst that ends during the write reads the decisions read as the write settles, beside the outline, not at the burst's end, %s", async (_name, row) => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const held = outlineHeldByAWrite(client, row.feed);
  try {
    expect(liveFeedUp(client), "the live feed up").toBe(row.feed === "up");
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-1"] }, "CORE-1");
    refreshQueries(client, eventRefreshTargets(indexed, "alice"));
    await settle();
    // The burst ends with the write out, and the write lands a second after.
    await advance(INDEX_REFRESH_QUIET_MS);
    await advance(1_000);
    const settled = INDEX_REFRESH_QUIET_MS + 1_000;
    await held.land(row.answer);
    // Past the scheduler's interval, so a read asked for once more would have begun.
    await advance(INDEX_REFRESH_SPACING_MS);
    expect({
      decisions: held.decisions.map((begun) => begun - at),
      outline: held.outline.map((begun) => begun - at),
    }).toEqual({ decisions: [settled], outline: [settled] });
  } finally {
    await held.stop();
    realClock();
  }
});

// A hold whose subscription ends with the write still out - the page gone, and its outline taken
// from the cache - ends with no settle to come and no outline left to draw beside the decisions
// read a burst left to it, so it reads that read as it ends (`tree-read.ts`'
// `subscribeTreeFreshness`), and no pass's decisions read is lost to the hold.
test("with the issue's outline watched and held by a write of the issue, a block index burst that ends during the write leaves the decisions read to the hold, which reads it as the page and its outline go, the write still out", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const held = outlineHeldByAWrite(client, "up");
  try {
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-1"] }, "CORE-1");
    refreshQueries(client, eventRefreshTargets(indexed, "alice"));
    await settle();
    // The burst ends with the write out, and the page goes a second after.
    await advance(INDEX_REFRESH_QUIET_MS);
    await advance(1_000);
    held.leave();
    await settle();
    expect(held.decisions.map((begun) => begun - at)).toEqual([INDEX_REFRESH_QUIET_MS + 1_000]);
  } finally {
    await held.stop();
    realClock();
  }
});

// The first pass over an approved deferred version sends the version's `artifact.approved` right
// after its `artifact.indexed` (`docs/approval_carry.go`, `version_render.go`), and the feed
// refreshes the two in one refresh. No tree read carries an approval, so the approval names no
// tree, its own issue's or another's (`event-refresh.ts`' `ownerTargets` guard and
// `TREE_NODES_MOVED`), and the pass's bursts alone decide when each tree is read: a child's pass
// reads the child's open outline once, `INDEX_REFRESH_QUIET_MS` after it, and its parent's open
// outline, which holds the child's node, once, at the end of the parent's burst then too. An
// approval that named the child's tree would read it at once, and one that reached the parent's
// outline would read it at once as well as at its burst's end.
test("a child's block index pass and the approval it carries, in one refresh, read the child's open outline and its parent's once each, at the end of each one's burst", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const child = observedReads(
    client,
    issueTreeKey("CORE-2"),
    treeAnswer([treeNode("CORE-2", "issue", null)], [], { issue: "CORE-2" })
  );
  const parent = observedReads(client, issueTreeKey("CORE-1"), OUTLINE_WITH_CHILD);
  try {
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-2"] }, "CORE-2");
    const approved = eventOf(
      "artifact.approved",
      { artifact_id: "artifact-2", ask_id: null, name: "spec.md", version: 2 },
      "CORE-2"
    );
    // The pass's two events in one refresh, as the feed's batch hands them (`event-feed.ts`).
    refreshQueries(client, [
      ...eventRefreshTargets(indexed, "alice"),
      ...eventRefreshTargets(approved, "alice"),
    ]);
    await settle();
    await advance(INDEX_REFRESH_QUIET_MS - 1);
    const before = child.begun.length + parent.begun.length;
    await advance(1);
    expect({
      before,
      child: child.begun.map((begun) => begun - at),
      parent: parent.begun.map((begun) => begun - at),
    }).toEqual({
      before: 0,
      child: [INDEX_REFRESH_QUIET_MS],
      parent: [INDEX_REFRESH_QUIET_MS],
    });
  } finally {
    child.stop();
    parent.stop();
    client.clear();
    realClock();
  }
});

// No tree read carries an approval or a review: a review writes its own row and its event alone
// (`approval_review.go`), and the approval request it answers moves through its own
// `ask.answered`. A person's approval or request for changes, which answers the approval request
// `ask-2`, therefore marks no tree, Conversation read, view or decisions read of the child CORE-2,
// and none of its parent's, whose outline and Verification view hold the child's node, its check
// and the result under it: not at once, and not at the end of a burst either. It marks what draws
// the review, as it did: the issue's detail, whose open asks the header's chip reads, the
// document's own read, the issue's document list and its asks, and the request it answers.
test("an approval or a request for changes alone marks no tree, view or decisions read of its issue or of its parent, and marks the issue's detail, the document's read, the issue's documents and asks, and the request it answers", async () => {
  const seen: Record<string, unknown> = {};
  for (const type of ["artifact.approved", "artifact.changes_requested"]) {
    jest.useFakeTimers();
    const client = new QueryClient();
    try {
      const parent = holdingChild(client);
      const own = {
        conversation: conversationTreeKey("CORE-2"),
        outline: issueTreeKey("CORE-2"),
        spec: viewKey("CORE-2", "spec"),
      };
      for (const queryKey of Object.values(own)) {
        client.setQueryData(
          queryKey,
          treeAnswer([treeNode("CORE-2", "issue", null)], [], { issue: "CORE-2" })
        );
      }
      const decisions = { own: ["decisions", "CORE-2"], parent: ["decisions", "CORE-1"] };
      const reads = {
        ask: ["ask", "ask-2"],
        asks: ["asks", "CORE-2"],
        detail: ["issue", "CORE-2"],
        document: ["artifact", "artifact-2"],
        documents: ["artifacts", "CORE-2"],
        thread: ["ask-thread", "ask-2"],
      };
      for (const queryKey of Object.values(decisions)) client.setQueryData(queryKey, NO_DECISIONS);
      for (const queryKey of Object.values(reads)) client.setQueryData(queryKey, {});
      const review = eventOf(
        type,
        { artifact_id: "artifact-2", ask_id: "ask-2", name: "spec.md", version: 2 },
        "CORE-2"
      );
      refreshQueries(client, eventRefreshTargets(review, "alice"));
      // Past the longest any burst waits, so a burst the review opened has read what it held.
      jest.advanceTimersByTime(INDEX_REFRESH_SPACING_MS);
      await settle();
      const marked = (queryKey: readonly unknown[]) =>
        client.getQueryState(queryKey)?.isInvalidated;
      seen[type] = {
        conversation: marked(own.conversation),
        decisions: marked(decisions.own),
        outline: marked(own.outline),
        parentDecisions: marked(decisions.parent),
        parentOutline: marked(parent.outline),
        parentVerification: marked(parent.verification),
        reads: Object.fromEntries(
          Object.entries(reads).map(([name, queryKey]) => [name, marked(queryKey)])
        ),
        spec: marked(own.spec),
      };
    } finally {
      client.clear();
      realClock();
    }
  }
  const expected = {
    conversation: false,
    decisions: false,
    outline: false,
    parentDecisions: false,
    parentOutline: false,
    parentVerification: false,
    reads: { ask: true, asks: true, detail: true, document: true, documents: true, thread: true },
    spec: false,
  };
  expect(seen).toEqual({
    "artifact.approved": expected,
    "artifact.changes_requested": expected,
  });
});

/** The answer of an ask of CORE-1 asked in no document: of the approval request `ask-1`, or of a
 *  question. */
function answerOf(kind: "approval" | "question"): DispatchEvent {
  return eventOf("ask.answered", { anchor: null, id: "ask-1", kind, state: "answered" }, "CORE-1");
}

// Where the approval a block index pass carries completes an open approval request, the pass
// sends the request's `ask.answered` right after its `artifact.indexed` (`docs/approval_carry.go`'s
// `answerApprovalAsk`, `version_render.go`'s `commitPass`), and the feed refreshes the two in one
// refresh. The answer names the issue's tree through the pass's burst as the pass does
// (`indexedTreeTarget`), so the pass reads the open outline once, `INDEX_REFRESH_QUIET_MS` after
// it, where an answer that named the tree by prefix alone would read it at once.
test("a block index pass and the answer of an approval request it carries, in one refresh, read the issue's open outline once, at the end of the burst", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const outline = observedReads(
    client,
    issueTreeKey("CORE-1"),
    treeAnswer([treeNode("CORE-1", "issue", null)])
  );
  try {
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-1"] }, "CORE-1");
    // The pass's two events in one refresh, as the feed's batch hands them (`event-feed.ts`).
    refreshQueries(client, [
      ...eventRefreshTargets(indexed, "alice"),
      ...eventRefreshTargets(answerOf("approval"), "alice"),
    ]);
    await settle();
    await advance(INDEX_REFRESH_QUIET_MS - 1);
    const before = outline.begun.length;
    await advance(1);
    expect({ before, reads: outline.begun.map((begun) => begun - at) }).toEqual({
      before: 0,
      reads: [INDEX_REFRESH_QUIET_MS],
    });
  } finally {
    outline.stop();
    client.clear();
    realClock();
  }
});

// The decisions read holds no approval request, an ask of another kind and no entry (the server's
// `decisionsTakes` takes none), so the request's answer names no decisions read
// (`event-refresh.ts`' ask branch). In one refresh with the pass that carries it, the decisions
// read is the pass's alone: read once, at the end of the burst, with the outline, where a
// decisions read the answer named by its key alone would be read at once, past the burst.
test("a block index pass and the answer of an approval request it carries, in one refresh, read the issue's decisions read once, at the end of the burst, with the outline", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const outline = observedReads(
    client,
    issueTreeKey("CORE-1"),
    treeAnswer([treeNode("CORE-1", "issue", null)])
  );
  const decisions = observedReads(client, DECISIONS_KEY, NO_DECISIONS);
  try {
    const at = Date.now();
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-1"] }, "CORE-1");
    // The pass's two events in one refresh, as the feed's batch hands them (`event-feed.ts`).
    refreshQueries(client, [
      ...eventRefreshTargets(indexed, "alice"),
      ...eventRefreshTargets(answerOf("approval"), "alice"),
    ]);
    await settle();
    await advance(INDEX_REFRESH_SPACING_MS);
    expect({
      decisions: decisions.begun.map((begun) => begun - at),
      outline: outline.begun.map((begun) => begun - at),
    }).toEqual({ decisions: [INDEX_REFRESH_QUIET_MS], outline: [INDEX_REFRESH_QUIET_MS] });
  } finally {
    outline.stop();
    decisions.stop();
    client.clear();
    realClock();
  }
});

// A person's answer of an approval request opens a burst of its own, whose end reads the issue's
// outline (`indexedTreeTarget`); it names no decisions read, and the burst it alone opened reads
// none at its end either (`indexed-refresh.ts`' `indexedMarksNow`), since the decisions read holds
// nothing such an answer moves.
test("a person's answer of an approval request reads the issue's open outline at the end of the burst it opens, and its decisions read neither then nor at once", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const outline = observedReads(
    client,
    issueTreeKey("CORE-1"),
    treeAnswer([treeNode("CORE-1", "issue", null)])
  );
  const decisions = observedReads(client, DECISIONS_KEY, NO_DECISIONS);
  try {
    const at = Date.now();
    refreshQueries(client, eventRefreshTargets(answerOf("approval"), "alice"));
    await settle();
    await advance(INDEX_REFRESH_SPACING_MS);
    expect({
      decisions: decisions.begun.map((begun) => begun - at),
      outline: outline.begun.map((begun) => begun - at),
    }).toEqual({ decisions: [], outline: [INDEX_REFRESH_QUIET_MS] });
  } finally {
    outline.stop();
    decisions.stop();
    client.clear();
    realClock();
  }
});

// A question's answer comes in no block index pass: it reads the issue's open outline at once,
// as every event of the issue does but those `ownerTargets`' guard lists, and opens no burst.
test("a question's answer reads the issue's open outline at once, and not again at the end of a burst", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const outline = observedReads(
    client,
    issueTreeKey("CORE-1"),
    treeAnswer([treeNode("CORE-1", "issue", null)])
  );
  try {
    const at = Date.now();
    refreshQueries(client, eventRefreshTargets(answerOf("question"), "alice"));
    await settle();
    await advance(INDEX_REFRESH_SPACING_MS);
    expect(outline.begun.map((begun) => begun - at)).toEqual([0]);
  } finally {
    outline.stop();
    client.clear();
    realClock();
  }
});

// A burst of the child's index read that the child's own pass reached reads the child's tree and
// every view under its key, by prefix (`indexedTreeTarget`), which covers each query a pass of
// another issue held by its key exactly. The parent's passes on either side of the child's own
// reach the child's Verification view alone: the burst's end reads that view once and the child's
// Conversation read beside it, which only the child's own pass reached, and marks the child's idle
// Spec view stale, where a read of the exact keys alone would leave both.
test("a burst that both a child's own block index pass and its parent's passes reached reads every query under the child's tree key once, at the end of the burst, the child's Conversation read among them", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const { begun, spec, stop } = childWithVerificationOn(client);
  // Moves the clock `ms` on and lets a read begun then answer.
  const step = async (ms: number) => {
    jest.advanceTimersByTime(ms);
    await settle();
  };
  try {
    // The parent's pass, the child's own and the parent's again, a second apart: one burst.
    for (const [index, issue] of ["CORE-1", "CORE-2", "CORE-1"].entries()) {
      if (index > 0) await step(1_000);
      const indexed = eventOf("artifact.indexed", { artifact_ids: [`artifact-${index}`] }, issue);
      refreshQueries(client, eventRefreshTargets(indexed, "alice"));
      await settle();
    }
    // The last pass came at this instant.
    const last = Date.now();
    await step(INDEX_REFRESH_QUIET_MS - 1);
    const before = begun.view.length + begun.conversation.length;
    await step(1);
    expect({
      before,
      conversation: begun.conversation.map((at) => at - last),
      spec: client.getQueryState(spec)?.isInvalidated,
      view: begun.view.map((at) => at - last),
    }).toEqual({
      before: 0,
      conversation: [INDEX_REFRESH_QUIET_MS],
      spec: true,
      view: [INDEX_REFRESH_QUIET_MS],
    });
  } finally {
    stop();
    client.clear();
    realClock();
  }
});

// The feed refreshes every event of one window in one refresh, so an earlier event of the
// grandchild - a comment, a claim - names its detail before its version's checks run. No mark of
// a refresh decides a check of the same refresh: the grandchild's fresh detail places it under
// its parent all the same, and the grandparent's outline and view are read again.
test("a grandchild's comment or claim and then its document version, in one refresh, mark its grandparent's outline and view where the grandchild's fresh detail names its parent", () => {
  const comment = eventOf(
    "comment.created",
    { body: "A reply.", id: "comment-3", kind: "comment" },
    "CORE-3"
  );
  const claim = eventOf("issue.claimed", {}, "CORE-3");
  for (const [name, first] of [
    ["a comment", comment],
    ["a claim", claim],
  ] as const) {
    const client = new QueryClient();
    const { outline, verification } = grandparentHolding(client, "detail");
    refreshQueries(
      client,
      [first, GRANDCHILD_VERSION].flatMap((event) => eventRefreshTargets(event, "alice"))
    );
    expect(
      {
        outline: client.getQueryState(outline)?.isInvalidated,
        verification: client.getQueryState(verification)?.isInvalidated,
      },
      `${name}, then the version`
    ).toEqual({ outline: true, verification: true });
  }
});

// A detail marked stale - its issue may have moved since it was read - places nothing until it
// is read again, and the page places the issue from the trees it holds alone: no tree holds a
// node of the grandchild, so its document version reads nothing of the grandparent's, though
// its detail names the parent whose node the grandparent's outline holds.
test("a grandchild's document version marks nothing of its grandparent's where the grandchild's detail that names its parent is marked stale", () => {
  const client = new QueryClient();
  const { outline, verification } = grandparentHolding(client, "detail");
  void client.invalidateQueries({ exact: true, queryKey: ["issue", "CORE-3"] });
  refreshQueries(client, eventRefreshTargets(GRANDCHILD_VERSION, "alice"));
  expect({
    outline: client.getQueryState(outline)?.isInvalidated,
    verification: client.getQueryState(verification)?.isInvalidated,
  }).toEqual({ outline: false, verification: false });
});

// The parent's held outline places the grandchild too: it holds the grandchild's node under the
// parent's.
test("a grandchild's document version marks its grandparent's outline and view where its parent's held outline holds its node", () => {
  const client = new QueryClient();
  const { outline, verification } = grandparentHolding(client, "parent's outline");
  refreshQueries(client, eventRefreshTargets(GRANDCHILD_VERSION, "alice"));
  expect({
    outline: client.getQueryState(outline)?.isInvalidated,
    parent: client.getQueryState(issueTreeKey("CORE-2"))?.isInvalidated,
    verification: client.getQueryState(verification)?.isInvalidated,
  }).toEqual({ outline: true, parent: true, verification: true });
});

// Where nothing the page holds places the grandchild, its document version reads nothing of the
// grandparent's; and a grandchild's comment moves no node, so it reads nothing of the
// grandparent's wherever the page places it.
test("a grandchild's document version marks nothing of its grandparent's that nothing places it under, and its comment marks nothing of the grandparent's", () => {
  const comment = eventOf(
    "comment.created",
    { body: "A reply.", id: "comment-3", kind: "comment" },
    "CORE-3"
  );
  const cases = [
    ["a version, nothing placing the grandchild", "nothing", GRANDCHILD_VERSION],
    ["a comment, the grandchild's detail placing it", "detail", comment],
    ["a comment, its parent's outline placing it", "parent's outline", comment],
  ] as const;
  for (const [name, placing, event] of cases) {
    const client = new QueryClient();
    const { outline, verification } = grandparentHolding(client, placing);
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    expect(
      {
        outline: client.getQueryState(outline)?.isInvalidated,
        verification: client.getQueryState(verification)?.isInvalidated,
      },
      name
    ).toEqual({ outline: false, verification: false });
  }
});

// A tree places a child under the node of its parent its `part_of` names, and that node is of the
// issue it names: a held view of another issue - the great-grandparent's Plan view, which holds
// every issue under it - that holds the grandchild's node under a plan task of its parent places
// the grandchild under that parent, not under the view's own issue, and the grandparent's outline
// holds the parent's node.
test("a grandchild's document version marks its grandparent's outline and view where a held view of another issue holds its node under a block that names its parent", () => {
  const client = new QueryClient();
  const { outline, verification } = grandparentHolding(client, "nothing");
  const parentsTask: IssueTreeParent = {
    first_line: "Draw the grandchild.",
    id: "CORE-2/plan#t2",
    issue: "CORE-2",
    kind: "block",
    supertag: "plan_task",
  };
  client.setQueryData(
    viewKey("CORE-0", "plan"),
    treeAnswer(
      [
        treeNode("CORE-3", "issue", parentsTask, {
          issue: "CORE-3",
          read_only: true,
          role: "query",
        }),
      ],
      [],
      { issue: "CORE-0", view: "plan" }
    )
  );
  refreshQueries(client, eventRefreshTargets(GRANDCHILD_VERSION, "alice"));
  expect({
    outline: client.getQueryState(outline)?.isInvalidated,
    verification: client.getQueryState(verification)?.isInvalidated,
  }).toEqual({ outline: true, verification: true });
});

// The Plan view answers every issue under its issue, and stands one whose `part_of` names no node
// it holds under the view's own issue node (the route's `keep`). Read first, it would place the
// grandchild under the great-grandparent, though the parent's held outline places it under the
// parent, and the grandparent's outline, which holds the parent's node, would miss the
// grandchild's new check.
test("a grandchild's document version marks its grandparent's outline and view where a held Plan view answers it under that view's own issue and its parent's outline holds it", () => {
  const client = new QueryClient();
  const underIt = (key: string) =>
    treeNode(key, "issue", "CORE-0", { issue: key, read_only: true, role: "query" });
  client.setQueryData(
    viewKey("CORE-0", "plan"),
    treeAnswer(
      [treeNode("CORE-0", "issue", null), underIt("CORE-1"), underIt("CORE-2"), underIt("CORE-3")],
      [],
      { issue: "CORE-0", view: "plan" }
    )
  );
  const { outline, verification } = grandparentHolding(client, "parent's outline");
  refreshQueries(client, eventRefreshTargets(GRANDCHILD_VERSION, "alice"));
  expect({
    outline: client.getQueryState(outline)?.isInvalidated,
    verification: client.getQueryState(verification)?.isInvalidated,
  }).toEqual({ outline: true, verification: true });
});

// A check handed no client - one called apart from a refresh - reads no cache to place the
// event's issue, and keeps nothing of that for the checks of the same event a refresh hands its
// client: they place the grandchild under its parent from the grandchild's held detail.
test("a check called first with no client keeps no placement for the checks of its event that are handed one", () => {
  const client = new QueryClient();
  const { outline, verification } = grandparentHolding(client, "detail");
  const targets = eventRefreshTargets(GRANDCHILD_VERSION, "alice");
  const check = targets.find(
    (target) =>
      target.queryKey.length === 1 &&
      target.queryKey[0] === "issue-tree" &&
      target.when !== undefined
  )?.when;
  const query = client.getQueryCache().find({ exact: true, queryKey: outline });
  expect(
    query === undefined ? undefined : check?.(query.state.data, query),
    "the grandparent's outline, judged with no client"
  ).toBe(false);
  refreshQueries(client, targets);
  expect({
    outline: client.getQueryState(outline)?.isInvalidated,
    verification: client.getQueryState(verification)?.isInvalidated,
  }).toEqual({ outline: true, verification: true });
});

/** The parent CORE-1's requirement, which a check of its child serves once the child writes one. */
const PARENT_REQUIREMENT = treeNode("r1", "requirement", "CORE-1", {
  in: "spec",
  text: "Every child is drawn.",
});

/** The parent CORE-1's answers before its child CORE-2 holds a check serving its requirement: its
 *  outline with the child's node, as given, and its Spec, Verification and Plan views, which hold
 *  no node of the child. */
function parentBeforeTheCheck(client: QueryClient, outline: TreeAnswer | undefined) {
  const requirement = PARENT_REQUIREMENT;
  if (outline !== undefined) client.setQueryData(issueTreeKey("CORE-1"), outline);
  const views = {
    plan: treeAnswer([treeNode("t1", "plan_task", "CORE-1", { in: "plan", role: "query" })], [], {
      view: "plan",
    }),
    spec: treeAnswer([{ ...requirement, role: "query" }], [], { view: "spec" }),
    verification: treeAnswer([{ ...requirement, role: "context" }], [], { view: "verification" }),
  };
  for (const [view, answer] of Object.entries(views)) {
    client.setQueryData(viewKey("CORE-1", view as keyof typeof views), answer);
  }
  const marks = () => ({
    outline: client.getQueryState(issueTreeKey("CORE-1"))?.isInvalidated === true,
    plan: client.getQueryState(viewKey("CORE-1", "plan"))?.isInvalidated === true,
    spec: client.getQueryState(viewKey("CORE-1", "spec"))?.isInvalidated === true,
    verification: client.getQueryState(viewKey("CORE-1", "verification"))?.isInvalidated === true,
  });
  return { marks };
}

const EVERY_ANSWER = { outline: true, plan: true, spec: true, verification: true };

// The outline's refetch is out - the child was just moved under the parent - when the child's
// document version lands. The outline is judged on its response, which holds the child's node,
// and is read again; its views must be marked with it, whatever the outline held before the
// refetch, or the Verification view leaves out the child's new check while its filter is on.
test("a view is marked with its outline where the outline's refetch is out and its response holds what the event moves", async () => {
  const client = new QueryClient();
  const requirement = PARENT_REQUIREMENT;
  const { marks } = parentBeforeTheCheck(
    client,
    treeAnswer([treeNode("CORE-1", "issue", null), requirement])
  );
  const response = Promise.withResolvers<unknown>();
  const read = client.fetchQuery({
    queryFn: () => response.promise,
    queryKey: issueTreeKey("CORE-1"),
    staleTime: 0,
  });
  const version = eventOf("artifact.version", { artifact_id: "artifact-2", number: 2 }, "CORE-2");
  refreshQueries(client, eventRefreshTargets(version, "alice"));
  response.resolve(
    treeAnswer([
      treeNode("CORE-1", "issue", null),
      requirement,
      treeNode("CORE-2", "issue", "CORE-1", { ...CHILD, text: "Draw each child" }),
    ])
  );
  await read;
  expect(marks(), "the parent's outline and every view, after the outline's response").toEqual(
    EVERY_ANSWER
  );
});

// The same refetch of the parent's outline is out when its child's block index pass lands, and its
// response holds the child's node. The outline is judged on that response and held for the
// parent's index read, and each view that waits for the response is held with it, by its key
// exactly, rather than marked as the response lands: none is marked when the outline answers, and
// the outline and every view are marked at the end of the burst, `INDEX_REFRESH_QUIET_MS` after it.
test("a view that waits for its outline's refetch is marked with the outline at the end of the index's quiet time, not when the outline answers, where a child's block index pass lands while the refetch is out", async () => {
  jest.useFakeTimers();
  const client = new QueryClient();
  try {
    const { marks } = parentBeforeTheCheck(
      client,
      treeAnswer([treeNode("CORE-1", "issue", null), PARENT_REQUIREMENT])
    );
    const response = Promise.withResolvers<unknown>();
    const read = client.fetchQuery({
      queryFn: () => response.promise,
      queryKey: issueTreeKey("CORE-1"),
      staleTime: 0,
    });
    const indexed = eventOf("artifact.indexed", { artifact_ids: ["artifact-2"] }, "CORE-2");
    refreshQueries(client, eventRefreshTargets(indexed, "alice"));
    response.resolve(
      treeAnswer([
        treeNode("CORE-1", "issue", null),
        PARENT_REQUIREMENT,
        treeNode("CORE-2", "issue", "CORE-1", { ...CHILD, text: "Draw each child" }),
      ])
    );
    await read;
    await settle();
    const answered = marks();
    jest.advanceTimersByTime(INDEX_REFRESH_QUIET_MS - 1);
    const before = marks();
    jest.advanceTimersByTime(1);
    const none = { outline: false, plan: false, spec: false, verification: false };
    expect({ answered, before, ended: marks() }).toEqual({
      answered: none,
      before: none,
      ended: EVERY_ANSWER,
    });
  } finally {
    client.clear();
    realClock();
  }
});

// A child stands where its part_of names a node of its parent - a requirement here - so the
// parent's held outline holds the grandchild's node under the parent's block, not under the
// parent's issue node. The page places the grandchild under that tree's issue all the same, so
// the grandchild's document version reaches the grandparent's outline and views.
test("a grandchild's document version marks its grandparent's outline and views where its parent's held outline holds its node under the parent's block", () => {
  const client = new QueryClient();
  const { marks } = parentBeforeTheCheck(
    client,
    treeAnswer([
      treeNode("CORE-1", "issue", null),
      treeNode("CORE-2", "issue", "CORE-1", { ...CHILD, text: "Draw each child" }),
    ])
  );
  const statement: IssueTreeParent = {
    first_line: "Each grandchild is drawn.",
    id: "CORE-2/spec#cr1",
    kind: "block",
    supertag: "requirement",
  };
  client.setQueryData(
    issueTreeKey("CORE-2"),
    treeAnswer([
      treeNode("CORE-2", "issue", null),
      treeNode("cr1", "requirement", "CORE-2", { in: "spec" }),
      treeNode("CORE-3", "issue", statement, {
        issue: "CORE-3",
        read_only: true,
        text: "Draw each grandchild",
      }),
    ])
  );
  const version = eventOf("artifact.version", { artifact_id: "artifact-3", number: 2 }, "CORE-3");
  refreshQueries(client, eventRefreshTargets(version, "alice"));
  expect(marks(), "the grandparent's outline and every view").toEqual(EVERY_ANSWER);
});

// The parent's held outline still holds the child's node - the child was moved away - when its
// refetch goes out and the child's document version lands. The page places the child under the
// parent from that answer, and the parent's outline holds its own node, as every outline does.
// The refetch answers with no node of the child: nothing the event moves is in the parent's
// answer, so neither the outline nor any view of it is read again for the event.
test("an outline whose refetch answers no node of the issue it was placed above is not read again, nor any view of it", async () => {
  const client = new QueryClient();
  const { marks } = parentBeforeTheCheck(
    client,
    treeAnswer([
      treeNode("CORE-1", "issue", null),
      PARENT_REQUIREMENT,
      treeNode("CORE-2", "issue", "CORE-1", { ...CHILD, text: "Draw each child" }),
    ])
  );
  const response = Promise.withResolvers<unknown>();
  const read = client.fetchQuery({
    queryFn: () => response.promise,
    queryKey: issueTreeKey("CORE-1"),
    staleTime: 0,
  });
  const version = eventOf("artifact.version", { artifact_id: "artifact-2", number: 2 }, "CORE-2");
  refreshQueries(client, eventRefreshTargets(version, "alice"));
  response.resolve(treeAnswer([treeNode("CORE-1", "issue", null), PARENT_REQUIREMENT]));
  await read;
  await Promise.resolve();
  expect(
    marks(),
    "the parent's outline and every view, after a response with no node of the child"
  ).toEqual({
    outline: false,
    plan: false,
    spec: false,
    verification: false,
  });
});

/** When one read the event table watches begins after an event: at once, at the end of the burst
 *  of index reads the event is one of (`INDEX_REFRESH_QUIET_MS` after it), or not at all. */
type TableRead = "now" | "burst" | "none";

/** What a row of the event table reads: the outline of the event's issue CORE-2 (`issueTreeKey`),
 *  its Verification view, its decisions read (`["decisions", key]`), and the outline of its parent
 *  CORE-1 (`TABLE_PARENT`), each watched as the new issue page watches it. */
interface TableReads {
  readonly decisions: TableRead;
  readonly outline: TableRead;
  readonly parent: TableRead;
  readonly view: TableRead;
}

/** One row of the event table: its name - the event's type, then the payload's variant where the
 *  reads differ by it - the event as the server writes it, and what it reads. A row `unwatched`
 *  holds CORE-2's outline and view cached and watched by nothing, as the new page leaves them once
 *  it unmounts and today's page finds them. */
interface TableRow {
  readonly event: DispatchEvent;
  readonly name: string;
  readonly reads: TableReads;
  readonly unwatched?: true;
}

/** CORE-2's Verification document, as a node of CORE-2's standing under it names it in an answer
 *  that does not hold the document. */
const CHILD_VERIFICATION: IssueTreeParent = {
  first_line: "verification.md",
  id: "CORE-2/verification",
  issue: "CORE-2",
  kind: "artifact",
  supertag: "artifact",
};

/** A comment on CORE-2, as a node standing under it names it. */
const CHILD_COMMENT: IssueTreeParent = {
  first_line: "Draw the outline once.",
  id: "comment-2",
  issue: "CORE-2",
  kind: "comment",
  supertag: "comment",
};

/** The parent CORE-1's outline as the table holds it: CORE-2's node, and a node of each kind of
 *  CORE-2's an event of CORE-2 can move in another issue's tree (`TREE_NODES_MOVED`) - a check
 *  serving CORE-1's requirement with a result under it, a criterion under the ask block q7
 *  (`ASK_BLOCK`), a check standing under CORE-2's Verification document, and CORE-1's requirement
 *  standing under a comment on CORE-2. */
const TABLE_PARENT = treeAnswer([
  treeNode("CORE-1", "issue", null),
  REQUIREMENT,
  treeNode("CORE-2", "issue", "CORE-1", { ...CHILD, text: "Draw each child" }),
  treeNode("k1", "check", "CORE-2", { ...CHILD, in: "verification", text: "Draw CORE-2." }),
  treeNode("result-1", "result", "k1", CHILD),
  treeNode("c1", "criterion", ASK_BLOCK, { ...CHILD, in: "decisions", text: "One outline." }),
  treeNode("k2", "check", CHILD_VERIFICATION, {
    ...CHILD,
    in: "verification",
    text: "Draw CORE-2 once.",
  }),
  treeNode("r2", "requirement", CHILD_COMMENT, { in: "spec", text: "Draw the outline once." }),
]);

/** CORE-2's own outline and its Verification view, which carries CORE-1's requirement as context,
 *  as the route answers them. */
const TABLE_OUTLINE = treeAnswer([treeNode("CORE-2", "issue", null)], [], { issue: "CORE-2" });
const TABLE_VIEW = treeAnswer(
  [
    treeNode("CORE-2", "issue", null),
    treeNode("r1", "requirement", null, {
      in: "spec",
      issue: "CORE-1",
      read_only: true,
      role: "context",
      text: "Every child is drawn.",
    }),
  ],
  [],
  { issue: "CORE-2", view: "verification" }
);

/** A write of CORE-2, a child of CORE-1, as the server writes it: the issue's row after the write,
 *  flat, with what the write moved (`changed`) and the chain above the issue (`ancestors`), as
 *  `fields` gives them; a field `fields` gives as undefined is one the event carries none of. */
function issueWrite(type: string, fields: Record<string, unknown>): DispatchEvent {
  return eventOf(
    type,
    {
      ancestors: ["CORE-1"],
      assignee: "alice@example.com",
      blocked_by: [],
      closed_at: null,
      key: "CORE-2",
      parent: "CORE-1",
      priority: 1,
      project: "CORE",
      status: "in_progress",
      title: "Draw each child",
      ...fields,
    },
    "CORE-2"
  );
}

/** An event of `type` of CORE-2's question ask-7, written as the block q7 of its Decisions
 *  document (`blockAsk`), in `state`. */
function questionAsk(type: string, state: string): DispatchEvent {
  return blockAsk(type, state, {
    block_artifact: { id: "artifact-decisions", primary: false, slug: "decisions" },
    kind: "question",
  });
}

/** An event of `type` of CORE-2's question ask-2, asked in no document, in `state`. */
function plainQuestion(type: string, state: string): DispatchEvent {
  return eventOf(
    type,
    { anchor: null, id: "ask-2", kind: "question", question: "Which outline?", state },
    "CORE-2"
  );
}

/** An event of `type` of CORE-2's approval request ask-8, which asks approval of version 3 of its
 *  spec and sits on no block and no anchor, in `state`. */
function approvalRequest(type: string, state: string): DispatchEvent {
  return eventOf(
    type,
    {
      anchor: null,
      approval: { artifact_id: "artifact-spec", name: "spec.md", requested_version: 3, version: 3 },
      approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
      id: "ask-8",
      kind: "approval",
      question: "Approve the spec at version 3?",
      state,
    },
    "CORE-2"
  );
}

/** The reads of a row that reads nothing. */
const READS_NOTHING: TableReads = {
  decisions: "none",
  outline: "none",
  parent: "none",
  view: "none",
};

// The event table: a row for each event type of the contract, and for each payload whose reads
// differ by it, each driven through `eventRefreshTargets` and `refreshQueries` as the feed drives
// it, on a client that watches four reads as the new issue page does - the outline of the event's
// issue CORE-2, its Verification view, its decisions read, and the outline of its parent CORE-1,
// which holds CORE-2's node and a node of each kind of CORE-2's an event can move - and asserting
// when each one begins: at once, at the end of the burst of index reads the event is one of, or
// not at all. A row the code no longer does fails by its name.
const EVENT_TABLE: readonly TableRow[] = [
  {
    event: issueWrite("issue.created", {
      changed: ["title", "status", "parent", "assignee", "priority"],
    }),
    name: "issue.created, under CORE-1",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: issueWrite("issue.updated", { changed: ["title"], title: "Draw each child, once" }),
    name: "issue.updated, naming the title",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: issueWrite("issue.updated", { changed: ["parent"] }),
    name: "issue.updated, naming the parent",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: issueWrite("issue.updated", { changed: ["status"], status: "testing" }),
    name: "issue.updated, naming a status alone",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: issueWrite("issue.updated", { changed: ["assignee"], assignee: "bob@example.com" }),
    name: "issue.updated, naming an assignee alone",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: issueWrite("issue.updated", { status: "testing" }),
    name: "issue.updated, with no `changed`",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: issueWrite("issue.updated", {
      ancestors: undefined,
      changed: ["status"],
      status: "testing",
    }),
    name: "issue.updated, with no `ancestors`",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: issueWrite("issue.closed", {
      changed: ["status", "closed_at"],
      closed_at: "2026-11-05T01:00:00Z",
      status: "done",
    }),
    name: "issue.closed, naming what it moved",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: issueWrite("issue.closed", { closed_at: "2026-11-05T01:00:00Z", status: "done" }),
    name: "issue.closed, with no `changed`",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "issue.claimed",
      {
        claim: { actor: { id: "s1", kind: "session" }, at: "2026-11-05T01:00:00Z" },
        key: "CORE-2",
        reason: "claimed",
        repo: null,
        resolved_repo: "acme/widgets",
        status: "in_progress",
      },
      "CORE-2"
    ),
    name: "issue.claimed",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "issue.released",
      {
        claim: null,
        key: "CORE-2",
        previous_claim: { actor: { id: "s1", kind: "session" }, at: "2026-11-05T01:00:00Z" },
        reason: "released",
        repo: null,
        resolved_repo: "acme/widgets",
        status: "in_progress",
      },
      "CORE-2"
    ),
    name: "issue.released",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "issue.deployed",
      { completed_at: "2026-11-05T01:00:00Z", number: 42, repo: "acme/widgets", run_id: 7 },
      "CORE-2"
    ),
    name: "issue.deployed",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "deploy.recorded",
      {
        commit: "c".repeat(40),
        deployed_at: "2026-11-05T01:00:00Z",
        program: "worker",
        repo: "acme/widgets",
        source: "route",
      },
      "CORE-2"
    ),
    name: "deploy.recorded",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "issue.pull_request_attribution_changed",
      {
        from: "CORE-3",
        number: 42,
        repo: "acme/widgets",
        source: "branch",
        to: "CORE-2",
        url: "https://github.com/acme/widgets/pull/42",
      },
      "CORE-2"
    ),
    name: "issue.pull_request_attribution_changed",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "handoff.recorded",
      { handoff_id: "handoff-1", phase: "implement", version: 2 },
      "CORE-2"
    ),
    name: "handoff.recorded",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "subscription.removed",
      { by: { id: "alice", kind: "user" }, pending: false, session_id: "s1", topics: ["CORE-2"] },
      "CORE-2"
    ),
    name: "subscription.removed",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "subscription.remove_requested",
      { by: { id: "alice", kind: "user" }, pending: true, session_id: "s1", topics: ["CORE-2"] },
      "CORE-2"
    ),
    name: "subscription.remove_requested",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "role.undelivered",
      {
        dropped_at: "2026-11-05T03:00:00Z",
        event_id: 11,
        event_type: "comment.created",
        keeps: 3,
        kept_at: "2026-11-05T02:00:00Z",
        reason: "expired",
        role: "reviewer",
      },
      "CORE-2"
    ),
    name: "role.undelivered, on CORE-2",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "role.undelivered",
      {
        dropped_at: "2026-11-05T03:00:00Z",
        event_id: 12,
        event_type: "project.updated",
        keeps: 3,
        kept_at: "2026-11-05T02:00:00Z",
        reason: "expired",
        role: "reviewer",
      },
      null
    ),
    name: "role.undelivered, on its project",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("child.added", { child_key: "CORE-3" }, "CORE-2"),
    name: "child.added",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf("child.removed", { child_key: "CORE-3" }, "CORE-2"),
    name: "child.removed",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf("child.status", { child_key: "CORE-3", from: "todo", to: "done" }, "CORE-2"),
    name: "child.status",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "artifact.created",
      {
        artifact: {
          id: "artifact-3",
          kind: "doc",
          name: "notes.md",
          primary: false,
          slug: "notes",
        },
      },
      "CORE-2"
    ),
    name: "artifact.created",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "artifact.version",
      { artifact_id: "artifact-2", name: "verification.md", number: 3 },
      "CORE-2"
    ),
    name: "artifact.version",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "artifact.removed",
      { artifact: { id: "artifact-3", name: "notes.md", slug: "notes" } },
      "CORE-2"
    ),
    name: "artifact.removed",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "artifact.renamed",
      {
        artifact: { id: "artifact-2", name: "checks.md", slug: "verification" },
        previous_name: "verification.md",
      },
      "CORE-2"
    ),
    name: "artifact.renamed",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "artifact.human_edited",
      { artifact_id: "artifact-spec", from_version: 4, to_version: 7 },
      "CORE-2"
    ),
    name: "artifact.human_edited",
    reads: READS_NOTHING,
  },
  {
    event: digestOf("artifact-spec", "CORE-2"),
    name: "artifact.digest",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("artifact.indexed", { artifact_ids: ["artifact-2"] }, "CORE-2"),
    name: "artifact.indexed, with CORE-2's outline and view watched",
    reads: { decisions: "burst", outline: "burst", parent: "burst", view: "burst" },
  },
  {
    event: eventOf("artifact.indexed", { artifact_ids: ["artifact-2"] }, "CORE-2"),
    name: "artifact.indexed, with CORE-2's outline and view watched by nothing",
    reads: { decisions: "now", outline: "none", parent: "burst", view: "none" },
    unwatched: true,
  },
  {
    event: eventOf(
      "artifact.approved",
      { artifact_id: "artifact-spec", ask_id: "ask-8", name: "spec.md", version: 3 },
      "CORE-2"
    ),
    name: "artifact.approved",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "artifact.changes_requested",
      { artifact_id: "artifact-spec", ask_id: "ask-8", name: "spec.md", version: 3 },
      "CORE-2"
    ),
    name: "artifact.changes_requested",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "document.retired",
      {
        artifact_id: "artifact-decisions",
        name: "decisions.md",
        reason: "Converted to decision blocks.",
        ref_key: "CORE-2/decisions-md",
        role: "decisions",
        superseded_approval: null,
      },
      "CORE-2"
    ),
    name: "document.retired",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "result.recorded",
      {
        check_artifact_id: "artifact-2",
        check_block_id: "k1",
        check_issue: "CORE-2",
        check_version: 3,
        commit_sha: "1".repeat(40),
        issue: "CORE-2",
        result_id: "result-2",
        role: "tester",
        verdict: "pass",
      },
      "CORE-2"
    ),
    name: "result.recorded",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "result.retracted",
      {
        check_block_id: "k1",
        check_issue: "CORE-2",
        commit_sha: "1".repeat(40),
        issue: "CORE-2",
        reason: "The run was against the wrong commit.",
        result_id: "result-1",
      },
      "CORE-2"
    ),
    name: "result.retracted",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "decision.kept",
      { artifact_id: "artifact-decisions", block_id: "d1", changed_version: 2 },
      "CORE-2"
    ),
    name: "decision.kept",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "comment.created",
      { anchor: null, body: "Draw the outline once.", id: "comment-2", kind: "comment" },
      "CORE-2"
    ),
    name: "comment.created",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "comment.answered",
      { anchor: null, body: "Done.", id: "comment-3", kind: "comment", reply_to: "comment-2" },
      "CORE-2"
    ),
    name: "comment.answered",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "comment.edited",
      { anchor: null, body: "Draw the outline once, at the top.", id: "comment-2" },
      "CORE-2"
    ),
    name: "comment.edited",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "comment.deleted",
      {
        anchor: null,
        deleted_at: "2026-11-05T01:00:00Z",
        deleted_by: { id: "alice", kind: "user" },
        id: "comment-2",
      },
      "CORE-2"
    ),
    name: "comment.deleted",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf("comment.resolved", { anchor: null, id: "comment-2" }, "CORE-2"),
    name: "comment.resolved",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf("comment.reopened", { anchor: null, id: "comment-2" }, "CORE-2"),
    name: "comment.reopened",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "comment.anchor_refreshed",
      {
        anchor: {
          artifact_id: "artifact-2",
          block_id: "k1",
          mark_id: "mark-2",
          orphaned: false,
          quote: "Draw",
          version: 3,
        },
        id: "comment-2",
      },
      "CORE-2"
    ),
    name: "comment.anchor_refreshed",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "comment.delivery",
      { comment_id: "comment-2", session_id: "s1", state: "delivered" },
      "CORE-2"
    ),
    name: "comment.delivery",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "suggestion.accepted",
      { anchor: null, id: "comment-4", kind: "suggestion" },
      "CORE-2"
    ),
    name: "suggestion.accepted",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "suggestion.rejected",
      { anchor: null, id: "comment-4", kind: "suggestion" },
      "CORE-2"
    ),
    name: "suggestion.rejected",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf("message.created", { body: "Look at the outline.", id: "message-2" }, "CORE-2"),
    name: "message.created, on CORE-2",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "message.created",
      { body: "Look at the outline.", id: "message-3", target: "session:s1" },
      null
    ),
    name: "message.created, to a session, on no issue",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "message.answered",
      { body: "Looking.", id: "message-4", in_reply_to: "message-2" },
      "CORE-2"
    ),
    name: "message.answered, on CORE-2",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "message.answered",
      { body: "Looking.", id: "message-5", in_reply_to: "message-3", target: "session:s1" },
      null
    ),
    name: "message.answered, to a session, on no issue",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "message.edited",
      { body: "Look at the outline's top.", id: "message-2" },
      "CORE-2"
    ),
    name: "message.edited",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "message.deleted",
      {
        deleted_at: "2026-11-05T01:00:00Z",
        deleted_by: { id: "alice", kind: "user" },
        id: "message-2",
      },
      "CORE-2"
    ),
    name: "message.deleted",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "message.delivery",
      { message_id: "message-2", state: "delivered", target: "session:s1" },
      "CORE-2"
    ),
    name: "message.delivery, on CORE-2",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "message.delivery",
      { message_id: "message-3", state: "delivered", target: "session:s1" },
      null
    ),
    name: "message.delivery, to a session, on no issue",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("message.accepted", { message_id: "message-2", target: "session:s1" }, "CORE-2"),
    name: "message.accepted, on CORE-2",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf("message.accepted", { message_id: "message-3", target: "session:s1" }, null),
    name: "message.accepted, to a session, on no issue",
    reads: READS_NOTHING,
  },
  {
    event: questionAsk("ask.opened", "open"),
    name: "ask.opened, a question written as the block q7",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: plainQuestion("ask.opened", "open"),
    name: "ask.opened, a question asked in no document",
    reads: { decisions: "now", outline: "now", parent: "none", view: "now" },
  },
  {
    event: approvalRequest("ask.opened", "open"),
    name: "ask.opened, an approval request",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: questionAsk("ask.edited", "open"),
    name: "ask.edited, a question written as the block q7",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: approvalRequest("ask.edited", "open"),
    name: "ask.edited, an approval request moved to a new version",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: approvalRequest("ask.handed_back", "open"),
    name: "ask.handed_back, an approval request",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: questionAsk("ask.asked_of", "open"),
    name: "ask.asked_of, a question written as the block q7",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: approvalRequest("ask.asked_of", "open"),
    name: "ask.asked_of, an approval request",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: questionAsk("ask.answered", "answered"),
    name: "ask.answered, a question written as the block q7",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: plainQuestion("ask.answered", "answered"),
    name: "ask.answered, a question asked in no document",
    reads: { decisions: "now", outline: "now", parent: "none", view: "now" },
  },
  {
    event: approvalRequest("ask.answered", "answered"),
    name: "ask.answered, an approval request",
    reads: { decisions: "none", outline: "burst", parent: "none", view: "burst" },
  },
  {
    event: questionAsk("ask.resolved", "resolved"),
    name: "ask.resolved, a question written as the block q7",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: approvalRequest("ask.resolved", "resolved"),
    name: "ask.resolved, an approval request",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "ask.anchor_refreshed",
      {
        anchor: {
          artifact_id: "artifact-2",
          block_id: "k1",
          mark_id: "mark-1",
          orphaned: false,
          quote: "Draw",
          version: 3,
        },
        anchor_artifact: {
          name: "verification.md",
          primary: false,
          project: "CORE",
          slug: "verification",
        },
        id: "ask-9",
        kind: "question",
        question: "Which outline?",
        state: "open",
      },
      "CORE-2"
    ),
    name: "ask.anchor_refreshed, a question anchored in the check k1",
    reads: { decisions: "now", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf(
      "ask.follower_added",
      { ask_id: "ask-7", by: { id: "alice", kind: "user" }, session_id: "s1" },
      "CORE-2"
    ),
    name: "ask.follower_added",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "ask.follower_removed",
      { ask_id: "ask-7", by: { id: "alice", kind: "user" }, session_id: "s1" },
      "CORE-2"
    ),
    name: "ask.follower_removed",
    reads: { decisions: "none", outline: "now", parent: "none", view: "now" },
  },
  {
    event: eventOf(
      "block.invalid",
      { block_id: "q7", block_type: "ask", reason: "no such option", version: 3 },
      "CORE-2"
    ),
    name: "block.invalid, the block q7",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf("block.repaired", { block_id: "q7", version: 4 }, "CORE-2"),
    name: "block.repaired, the block q7",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf("project.created", { key: "CORE", name: "Core" }, null),
    name: "project.created",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("project.updated", { key: "CORE", name: "Core" }, null),
    name: "project.updated",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("project.access_changed", { change: "person_added", project: "CORE" }, null),
    name: "project.access_changed, of who may see it",
    reads: { decisions: "none", outline: "now", parent: "now", view: "now" },
  },
  {
    event: eventOf("project.access_changed", { change: "slack_channels", project: "CORE" }, null),
    name: "project.access_changed, of its Slack channels",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "settings.repo_project.updated",
      { project: "CORE", repo: "acme/widgets" },
      null
    ),
    name: "settings.repo_project.updated",
    reads: READS_NOTHING,
  },
  {
    event: eventOf(
      "settings.project_default_assignee.updated",
      {
        assignee: "bob@example.com",
        project: "CORE",
        thread_logins: ["alice@example.com", "bob@example.com"],
      },
      null
    ),
    name: "settings.project_default_assignee.updated",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("settings.architecture_source.updated", { project: "CORE" }, null),
    name: "settings.architecture_source.updated",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("architecture.synced", { project: "CORE" }, null),
    name: "architecture.synced",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("architecture.sync_failed", { error: "no such path", project: "CORE" }, null),
    name: "architecture.sync_failed",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("user_state.updated", { changed: ["pinned"], login: "alice" }, null),
    name: "user_state.updated",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("user_agent_state.updated", { login: "alice" }, null),
    name: "user_agent_state.updated",
    reads: READS_NOTHING,
  },
  {
    event: eventOf("user_thread_state.updated", { login: "alice", thread_id: "comment-2" }, null),
    name: "user_thread_state.updated",
    reads: READS_NOTHING,
  },
  {
    // A priority's write names no owner: no issue, and no project.
    event: {
      ...eventOf("priority.updated", { change: "updated", id: "ship-it" }, null),
      project: undefined,
    },
    name: "priority.updated",
    reads: READS_NOTHING,
  },
];

test("the event table holds a row for every event type of the contract, each named by its type", () => {
  expect({
    misnamed: EVENT_TABLE.filter((row) => !row.name.startsWith(row.event.type)).map(
      (row) => row.name
    ),
    types: [...new Set(EVENT_TABLE.map((row) => row.event.type))].sort(),
  }).toEqual({ misnamed: [], types: [...DISPATCH_EVENT_TYPES] });
});

/** A read the event table watches, or holds watched by nothing: when each of its reads began. */
interface TableQuery {
  readonly begun: readonly number[];
  readonly stop: () => void;
}

/** The reads `row` watches on `client`, each holding the answer the page holds; CORE-2's outline
 *  and view are cached and watched by nothing where the row says so (`unwatched`). */
function tableQueries(client: QueryClient, row: TableRow): Record<keyof TableReads, TableQuery> {
  const held = (queryKey: readonly unknown[], data: unknown): TableQuery => {
    if (row.unwatched !== true) return observedReads(client, queryKey, data);
    client.setQueryData(queryKey, data);
    return { begun: [], stop: () => undefined };
  };
  return {
    decisions: observedReads(client, ["decisions", "CORE-2"], NO_DECISIONS),
    outline: held(issueTreeKey("CORE-2"), TABLE_OUTLINE),
    parent: observedReads(client, issueTreeKey("CORE-1"), TABLE_PARENT),
    view: held(viewKey("CORE-2", "verification"), TABLE_VIEW),
  };
}

/** When a read began after an event at `at`, as a row of the table names it, or the times of its
 *  reads where they are none of those. */
function tableRead(begun: readonly number[], at: number): string {
  const times = begun.map((each) => each - at);
  if (times.length === 0) return "none";
  if (times.length === 1 && times[0] === 0) return "now";
  if (times.length === 1 && times[0] === INDEX_REFRESH_QUIET_MS) return "burst";
  return `read at ${times.join(" and ")} ms`;
}

test.each(
  EVENT_TABLE.map((row) => [row.name, row] as const)
)("the event table's row %s reads what it lists", async (_name, row) => {
  jest.useFakeTimers();
  const client = new QueryClient();
  trackQueryFetches(client);
  const queries = tableQueries(client, row);
  try {
    const at = Date.now();
    refreshQueries(client, eventRefreshTargets(row.event, "alice"));
    await settle();
    // Past the longest any burst waits, so a burst the event opened has read what it held.
    await advance(INDEX_REFRESH_SPACING_MS);
    const reads: Record<keyof TableReads, string> = {
      decisions: tableRead(queries.decisions.begun, at),
      outline: tableRead(queries.outline.begun, at),
      parent: tableRead(queries.parent.begun, at),
      view: tableRead(queries.view.begun, at),
    };
    expect(reads, row.name).toEqual(row.reads);
  } finally {
    for (const query of Object.values(queries)) query.stop();
    client.clear();
    realClock();
  }
});
