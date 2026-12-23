import { expect, spyOn, test } from "bun:test";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts/dispatch-api-constants";
import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { decisionReadinessQuery } from "../features/inbox/decision-readiness";
import { useEventFeed } from "./event-feed";
import { eventRefreshTargets } from "./event-refresh";
import { type EventsHandlers, liveSocketFor } from "./live-socket";
import { myAsksKey, myRepliesKey } from "./queries";
import { type RefreshTarget, refreshQueries } from "./query-refresh";
import type { CommentRead, DispatchEvent } from "./types";

/**
 * The Inbox number reads one count, the one Inbox read's (`["me-inbox", "count"]`). It moves with
 * the reader's ask counts (reads under `myAsksKey`) and thread reads (reads under `myRepliesKey`):
 * an event refreshes it exactly when one of its targets has no test of rows and refreshes every
 * read under one of those keys. So the events that move what the number counts move it (the named
 * table below), and an event that refreshes Inbox rows only by a test of them, or moves neither -
 * a title write, a reply in a stranger's thread, a write naming two other people - reads nothing
 * (`e2e/refetch-budget.e2e.ts`, `e2e/live.e2e.ts`). The Inbox's asks and threads keep their own
 * rules, and each of their reads writes the counts it answers.
 *
 * "Refreshes" is the refresh's own match (`refreshQueries`): a target reaches each cached query its
 * key matches, by prefix unless `exact`, whose data its `when`, if any, accepts. Each event type is
 * built in each of its owners' shapes (an issue's, a document's, none) with a payload naming the
 * viewer wherever a rule reads a login, so every branch that reaches a count is taken.
 */

const VIEWER = "alice";
const OTHERS = ["bob", "carol"];
const DOCUMENT = "11111111-2222-4333-8444-555555555555";
/** A read under each key that no rule names on its own: a target reaches it only by refreshing
 *  every read under the key. */
const ANY_ASK_COUNT = [...myAsksKey, "any"];
const ANY_THREAD_READ = [...myRepliesKey, "any"];
const ONE_READ_COUNT = ["me-inbox", "count"];
const SHAPES = ["issue", "document", "no owner"] as const;

/** The payload a rule may read, naming nobody's thread. */
const PAYLOAD_BASE = {
  ancestors: [],
  artifact: {
    id: DOCUMENT,
    issue_key: "CORE-1",
    kind: "doc",
    name: "Spec",
    project: "CORE",
    slug: "spec",
  },
  artifact_id: DOCUMENT,
  anchor: null,
  asked_of: VIEWER,
  assignee: VIEWER,
  changed: ["assignee", "status", "priority", "closed_at", "title"],
  from: VIEWER,
  id: "ask-1",
  key: "CORE-1",
  kind: "question",
  login: VIEWER,
  project: "CORE",
  thread_id: "thread-1",
  to: VIEWER,
};

/** The payload a rule may read, naming the viewer in every login it may test. */
const PAYLOAD = { ...PAYLOAD_BASE, thread_logins: [VIEWER] };

/** One event of `type` by bob, with `payload`, on `issueKey`'s issue or on none. */
function eventOf(
  type: DispatchEvent["type"],
  payload: Record<string, unknown>,
  owner: { readonly artifact_id?: string; readonly issue_key: string | null } = {
    issue_key: "CORE-1",
  }
): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-12-20T00:00:00Z",
    id: 1,
    notify: true,
    payload,
    project: "CORE",
    seq: 1,
    type,
    ...owner,
  } as DispatchEvent;
}

function eventsOf(type: DispatchEvent["type"]): DispatchEvent[] {
  // Each event type carries a payload of its own; these are the shapes the refresh rules read.
  return [
    eventOf(type, PAYLOAD),
    eventOf(type, PAYLOAD, { artifact_id: DOCUMENT, issue_key: null }),
    eventOf(type, PAYLOAD, { issue_key: null }),
  ];
}

/** A cache holding a read under each of the two keys and the one read's count, each with data. */
function countCache(): QueryClient {
  const client = new QueryClient();
  client.setQueryData(ANY_ASK_COUNT, 3);
  client.setQueryData(ANY_THREAD_READ, 2);
  client.setQueryData(ONE_READ_COUNT, {
    asks_waiting: 3,
    by_type: {},
    needs_you: 5,
    threads_unread: 2,
  });
  return client;
}

/** Whether `targets` refresh the query cached at `key`, as `refreshQueries` matches them. */
function refreshes(
  client: QueryClient,
  targets: readonly RefreshTarget[],
  key: readonly unknown[]
): boolean {
  const cache = client.getQueryCache();
  const [query] = cache.findAll({ exact: true, queryKey: key });
  if (query === undefined) throw new Error(`no query cached at ${JSON.stringify(key)}`);
  return targets.some(
    ({ exact, queryKey, when }) =>
      cache.findAll({ exact, queryKey }).includes(query) &&
      (when === undefined || when(query.state.data, query, client))
  );
}

/** Whether `targets` refresh every read of the reader's ask counts or of their threads. */
function refreshesAskCountsOrThreads(
  client: QueryClient,
  targets: readonly RefreshTarget[]
): boolean {
  return refreshes(client, targets, ANY_ASK_COUNT) || refreshes(client, targets, ANY_THREAD_READ);
}

/** Whether `targets` refresh any of the Inbox's own lists: its asks or its threads. */
function refreshesInboxList(targets: readonly RefreshTarget[]): boolean {
  const lists = [["inbox"], [...myRepliesKey, "inbox"]];
  return targets.some(({ queryKey }) =>
    lists.some((prefix) =>
      prefix.every((part, index) => JSON.stringify(queryKey[index]) === JSON.stringify(part))
    )
  );
}

test("an event refreshes the one read's count exactly when a target with no row test reaches the reader's ask counts or thread reads", () => {
  const client = countCache();
  const moved: string[] = [];
  const listOnly: string[] = [];
  const wrong: string[] = [];
  for (const type of DISPATCH_EVENT_TYPES) {
    eventsOf(type).forEach((event, shape) => {
      let targets: RefreshTarget[];
      try {
        targets = eventRefreshTargets(event, VIEWER);
      } catch (error) {
        // An owned type sent with no owner, or a payload missing a record its type always
        // carries, is no event Dispatch writes: its rules refuse it.
        if (
          error instanceof TypeError ||
          (error instanceof Error && error.message.includes("is missing its"))
        ) {
          return;
        }
        throw error;
      }
      const name = `${type} (${SHAPES[shape]})`;
      const counts = refreshesAskCountsOrThreads(client, targets);
      const oneRead = refreshes(client, targets, ONE_READ_COUNT);
      if (counts) moved.push(name);
      else if (refreshesInboxList(targets)) listOnly.push(name);
      if (counts !== oneRead) {
        wrong.push(`${name}: ask counts or threads ${counts}, the one read's count ${oneRead}`);
      }
    });
  }
  // Both directions were reached: events that refresh the ask counts or the thread reads, and
  // events that refresh the Inbox's lists without them. An empty set would pass anything.
  expect(moved.length).toBeGreaterThan(20);
  expect(listOnly.length).toBeGreaterThan(0);
  expect(wrong).toEqual([]);
});

// The one read stands in the cache as its two list halves - the asks (`["inbox"]` for the reader's
// own, `["inbox", waitingOn]` for another choice) and the threads (`[...myRepliesKey, "inbox",
// "inbox"]`) - and its count (`["me-inbox", "count"]`). Every event that refreshes the Inbox's
// asks, the reader's ask counts or their thread reads reads one of the three again.
test("every event that refreshes the Inbox's asks, the reader's ask counts or their thread reads reads the one read again", () => {
  const client = countCache();
  client.setQueryData(["inbox"], []);
  client.setQueryData([...myRepliesKey, "inbox", "inbox"], { rows: [] });
  const reached: string[] = [];
  const missed: string[] = [];
  for (const type of DISPATCH_EVENT_TYPES) {
    eventsOf(type).forEach((event, shape) => {
      let targets: RefreshTarget[];
      try {
        targets = eventRefreshTargets(event, VIEWER);
      } catch (error) {
        if (
          error instanceof TypeError ||
          (error instanceof Error && error.message.includes("is missing its"))
        ) {
          return;
        }
        throw error;
      }
      const asks = refreshes(client, targets, ["inbox"]);
      if (!asks && !refreshesAskCountsOrThreads(client, targets)) return;
      const name = `${type} (${SHAPES[shape]})`;
      reached.push(name);
      const oneRead =
        asks ||
        refreshes(client, targets, [...myRepliesKey, "inbox", "inbox"]) ||
        refreshes(client, targets, ONE_READ_COUNT);
      if (!oneRead) missed.push(name);
    });
  }
  expect(reached.length).toBeGreaterThan(20);
  expect(missed).toEqual([]);
});

// The events that move what the number counts, by name: an ask that comes to wait on the reader,
// is answered or is handed to them, their own snooze, a reply in their thread, and their own read
// of a thread or of an agent conversation in another tab. Each must read the count again, whatever
// the rules' wiring.
test.each([
  {
    name: "an ask opened waiting on the reader",
    event: eventOf("ask.opened", PAYLOAD),
  },
  {
    name: "an ask answered",
    event: eventOf("ask.answered", PAYLOAD),
  },
  {
    name: "an ask handed to the reader",
    event: eventOf("ask.asked_of", { ...PAYLOAD, from: "bob", to: VIEWER }),
  },
  {
    name: "the reader's snooze in another tab",
    event: eventOf(
      "user_state.updated",
      { ...PAYLOAD_BASE, changed: ["snoozed"] },
      {
        issue_key: null,
      }
    ),
  },
  {
    name: "a reply in a thread the reader wrote in",
    event: eventOf("comment.created", PAYLOAD),
  },
  {
    name: "the reader's read of a thread in another tab",
    event: eventOf("user_thread_state.updated", PAYLOAD),
  },
  {
    name: "the reader's read of an agent conversation in another tab",
    event: eventOf("user_agent_state.updated", PAYLOAD),
  },
])("$name reads the count again", ({ event }) => {
  const targets = eventRefreshTargets(event, VIEWER);
  expect(refreshes(countCache(), targets, ONE_READ_COUNT)).toBe(true);
});

// The writes of the budget rows that must read no count: each names two other people, or nobody.
// None refreshes the ask counts or the thread reads (the first expectation is the rows' control),
// and none moves the one read's count.
test.each([
  {
    name: "a title write",
    event: eventOf("issue.updated", { ...PAYLOAD_BASE, changed: ["title"] }),
  },
  {
    name: "an assignee moved between two other people",
    event: eventOf("issue.updated", {
      ...PAYLOAD_BASE,
      assignee: "carol",
      changed: ["assignee"],
      thread_logins: OTHERS,
    }),
  },
  {
    name: "a project's default moved between two other people",
    event: eventOf(
      "settings.project_default_assignee.updated",
      { ...PAYLOAD_BASE, assignee: "carol", thread_logins: OTHERS },
      { issue_key: null }
    ),
  },
  {
    name: "a reply in a thread the reader never wrote in",
    event: eventOf("comment.created", { ...PAYLOAD_BASE, thread_logins: OTHERS }),
  },
  {
    name: "a message on an issue of somebody else's",
    event: eventOf("message.created", { ...PAYLOAD_BASE, thread_logins: ["bob"] }),
  },
])("$name reads no count", ({ event }) => {
  const client = countCache();
  const targets = eventRefreshTargets(event, VIEWER);
  expect(refreshesAskCountsOrThreads(client, targets)).toBe(false);
  expect(refreshes(client, targets, ONE_READ_COUNT)).toBe(false);
});

/** Which of two documents' decision block readiness reads `incoming` marks stale: the block's in
 *  `artifact-3`, the document each event below names, and the same block id's in `artifact-9`. */
function staleReadiness(incoming: DispatchEvent): string[] {
  const client = new QueryClient();
  const reads = {
    named: decisionReadinessQuery("artifact-3", "ship_it").queryKey,
    other: decisionReadinessQuery("artifact-9", "ship_it").queryKey,
  };
  const answer: BlockReadiness = {
    admission: { state: "writable" },
    ask: null,
    document: `sha256:${"a".repeat(64)}`,
    node: { type: "ask" },
  };
  for (const key of Object.values(reads)) client.setQueryData(key, answer);
  refreshQueries(client, eventRefreshTargets(incoming, VIEWER));
  return Object.entries(reads)
    .filter(([, key]) => client.getQueryState(key)?.isInvalidated === true)
    .map(([name]) => name);
}

const onBlock = { anchor: null, block_artifact: { id: "artifact-3" }, id: "ask-1" };

test.each([
  [
    "a retirement of the document",
    eventOf("document.retired", {
      artifact_id: "artifact-3",
      name: "plan.md",
      reason: "Converted to decision blocks.",
      versions_through: 2,
    }),
  ],
  ["a version of the document", eventOf("artifact.version", { artifact_id: "artifact-3" })],
  [
    "a version of a project document",
    eventOf(
      "artifact.version",
      { artifact_id: "artifact-3" },
      { artifact_id: "artifact-3", issue_key: null }
    ),
  ],
  ["an ask opened on a block of the document", eventOf("ask.opened", onBlock)],
  ["an edit of an ask on a block of the document", eventOf("ask.edited", onBlock)],
  ["an answer of an ask on a block of the document", eventOf("ask.answered", onBlock)],
  ["a resolution of an ask on a block of the document", eventOf("ask.resolved", onBlock)],
])(
  "%s refreshes the readiness of that document's decision blocks and no other's",
  (_, incoming) => {
    expect(staleReadiness(incoming)).toEqual(["named"]);
  }
);

test("an answer of an ask on no block refreshes no decision block's readiness", () => {
  expect(
    staleReadiness(eventOf("ask.answered", { anchor: null, block_artifact: null, id: "ask-1" }))
  ).toEqual([]);
});

/** An `issue.*` payload of CORE-1 as the server writes it: the issue after the write, flat, with
 *  the fields the write moved. */
function issueWrite(fields: Record<string, unknown>): Record<string, unknown> {
  return {
    assignee: "alice@example.com",
    blocked_by: [],
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    key: "CORE-1",
    parent: "CORE-0",
    priority: 1,
    priority_from: null,
    project: "CORE",
    resolved_priority: 1,
    status: "in_progress",
    title: "Ship the release",
    ...fields,
  };
}

// A document's readiness answer is read-only while its issue is closed, and the read holds no
// issue, so a close or a reopen of any issue reaches every decision block's readiness.
test.each([
  [
    "a close of the issue",
    eventOf(
      "issue.closed",
      issueWrite({
        changed: ["status", "closed_at"],
        closed_at: "2026-10-26T00:00:00Z",
        status: "done",
      })
    ),
  ],
  [
    "a reopen of the issue",
    eventOf("issue.updated", issueWrite({ changed: ["status", "closed_at"], status: "todo" })),
  ],
])("%s refreshes the readiness of every decision block", (_, incoming) => {
  expect(staleReadiness(incoming)).toEqual(["named", "other"]);
});

test("a retitle of the issue refreshes no decision block's readiness", () => {
  expect(
    staleReadiness(eventOf("issue.updated", issueWrite({ changed: ["title"], title: "Renamed" })))
  ).toEqual([]);
});

const cases = [
  {
    name: "an edit of a descendant",
    type: "comment.edited",
    selected: "B",
    members: ["C"],
    id: "C",
    reply_to: "A",
    answers: "A",
  },
  {
    name: "a delete of a descendant",
    type: "comment.deleted",
    selected: "B",
    members: ["C"],
    id: "C",
    reply_to: "A",
    answers: "A",
  },
  {
    name: "another reader's reply to a legacy subtree member",
    type: "comment.created",
    selected: "B",
    members: ["C"],
    id: "D",
    reply_to: "A",
    answers: "C",
  },
  {
    name: "a reply to a deeply nested legacy selection",
    type: "comment.created",
    selected: "C",
    members: ["E"],
    id: "D",
    reply_to: "B",
    answers: "C",
  },
  {
    name: "a reply answering a deeply nested legacy member",
    type: "comment.created",
    selected: "C",
    members: ["E"],
    id: "D",
    reply_to: "A",
    answers: "E",
  },
] as const;

for (const row of cases) {
  test(`${row.name} refreshes the focused comment thread and no unrelated thread`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const replies = row.members.map((id) => ({ id, reply_to: row.selected }));
    const before = {
      comment: { id: row.selected, reply_to: row.selected === "B" ? "A" : "B" },
      replies,
    } as CommentRead;
    const after = { ...before, replies: [...replies, { id: "updated" }] } as CommentRead;
    const observer = new QueryObserver(client, {
      queryKey: ["comment", row.selected],
      initialData: before,
      queryFn: async () => after,
      staleTime: Number.POSITIVE_INFINITY,
    });
    client.setQueryData(["comment", "unrelated"], { comment: { id: "unrelated" }, replies: [] });
    const stop = observer.subscribe(() => {});
    try {
      const { answers, id, reply_to } = row;
      const incoming = eventOf(row.type, { answers, id, issue_key: "CORE-1", reply_to });
      refreshQueries(client, eventRefreshTargets(incoming, VIEWER));
      expect(client.getQueryState(["comment", row.selected])?.isInvalidated).toBe(true);
      await waitFor(() => expect(observer.getCurrentResult().data).toEqual(after));
      expect(client.getQueryState(["comment", "unrelated"])?.isInvalidated).toBe(false);
    } finally {
      stop();
      client.clear();
    }
  });
}

/** A reply in the thread of a comment on a project document, as Dispatch publishes it: the
 *  document owns the event, so it names no issue and reaches `documentTargets`. */
const documentReply = {
  actor: { id: "bob", kind: "user" },
  artifact_id: "document-1",
  created_at: "2026-12-01T00:00:00Z",
  id: 2,
  issue_key: null,
  notify: true,
  project: "CORE",
  seq: 2,
  type: "comment.created",
  payload: {
    answers: "root",
    artifact_id: "document-1",
    id: "reply",
    issue_key: null,
    reply_to: "root",
    thread_root_id: "root",
  },
} as unknown as DispatchEvent;

const documentThread = {
  comment: { artifact_id: "document-1", id: "root", issue_key: null },
  replies: [{ id: "earlier", reply_to: "root" }],
} as CommentRead;
const documentThreadAfter = {
  comment: documentThread.comment,
  replies: [
    { id: "earlier", reply_to: "root" },
    { id: "reply", reply_to: "root" },
  ],
} as CommentRead;
const otherDocumentThread = {
  comment: { artifact_id: "document-1", id: "other", issue_key: null },
  replies: [],
};

test("a reply in a project document's thread refetches the open focused read and no other thread's", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const observer = new QueryObserver(client, {
    queryKey: ["comment", "root"],
    initialData: documentThread,
    queryFn: async () => documentThreadAfter,
    staleTime: Number.POSITIVE_INFINITY,
  });
  client.setQueryData(["comment", "other"], otherDocumentThread);
  const stop = observer.subscribe(() => {});
  try {
    refreshQueries(client, eventRefreshTargets(documentReply, VIEWER));
    await waitFor(() => expect(observer.getCurrentResult().data).toEqual(documentThreadAfter));
    expect(client.getQueryState(["comment", "other"])?.isInvalidated).toBe(false);
  } finally {
    stop();
    client.clear();
  }
});

// The Inbox is on another page when the reply comes, so nothing renders the read: the event marks
// it stale, and the thread opened again reads it rather than drawing the answer cached before.
test("a reply in a project document's thread while its focused read is closed has it read again on reopening", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["comment", "root"], documentThread);
  client.setQueryData(["comment", "other"], otherDocumentThread);
  refreshQueries(client, eventRefreshTargets(documentReply, VIEWER));
  const reopened = new QueryObserver(client, {
    queryKey: ["comment", "root"],
    queryFn: async () => documentThreadAfter,
    staleTime: 30_000,
  });
  const stop = reopened.subscribe(() => {});
  try {
    await waitFor(() => expect(reopened.getCurrentResult().data).toEqual(documentThreadAfter));
    expect(client.getQueryState(["comment", "other"])?.isInvalidated).toBe(false);
  } finally {
    stop();
    client.clear();
  }
});

test("an event replayed after reconnect refreshes a legacy focused thread", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: VIEWER });
  let handlers: EventsHandlers | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (next) => {
      handlers = next;
      return () => {};
    }
  );
  const before = { comment: { id: "B" }, replies: [{ id: "C" }] } as CommentRead;
  const after = { ...before, replies: [{ id: "C" }, { id: "D" }] } as CommentRead;
  const { answers, id, reply_to, type } = cases[2];
  const replayed = eventOf(type, { answers, id, issue_key: "CORE-1", reply_to });
  const observer = new QueryObserver(client, {
    queryKey: ["comment", "B"],
    initialData: before,
    queryFn: async () => after,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stop = observer.subscribe(() => {});
  const view = renderHook(() => useEventFeed(), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    expect(handlers).toBeDefined();
    await act(async () => {
      handlers?.onStart("0", false, true);
      handlers?.onStart("1", true, true);
      handlers?.onEvent("1", replayed);
    });
    await waitFor(() => expect(observer.getCurrentResult().data).toEqual(after));
    expect(handlers?.since()).toBe("1");
  } finally {
    view.unmount();
    stop();
    subscription.mockRestore();
    client.clear();
  }
});
