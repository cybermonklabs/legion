import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import {
  questionsQuery,
  referenceNodeQuery,
  referencesOfKindQuery,
  referencesQuery,
} from "../features/refs/reference-queries";
import {
  referencedByCountQuery,
  referencedByPagesQuery,
} from "../features/refs/referenced-by-pages";
import {
  accessChangeReads,
  eventRefreshTargets,
  lostConnectionReads,
  unknownEventTargets,
} from "./event-refresh";
import { issuesAcrossKey, issuesAcrossRowsKey } from "./issue-query";
import { myAsksKey, myRepliesKey } from "./queries";
import { type RefreshTarget, refreshQueries } from "./query-refresh";
import { issueReferenceCountsQuery, issueReferencesPageQuery } from "./reference-reads";

const VIEWER = "alice";
const OTHERS = ["bob", "carol"];
const DOCUMENT = "11111111-2222-4333-8444-555555555555";
const ANY_ASK_COUNT = [...myAsksKey, "any"];
const ANY_THREAD_READ = [...myRepliesKey, "any"];
const ONE_READ_COUNT = ["me-inbox", "count"];
const SHAPES = ["issue", "document", "no owner"] as const;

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

const PAYLOAD = { ...PAYLOAD_BASE, thread_logins: [VIEWER] };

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
  return [
    eventOf(type, PAYLOAD),
    eventOf(type, PAYLOAD, { artifact_id: DOCUMENT, issue_key: null }),
    eventOf(type, PAYLOAD, { issue_key: null }),
  ];
}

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

function refreshesAskCountsOrThreads(
  client: QueryClient,
  targets: readonly RefreshTarget[]
): boolean {
  return refreshes(client, targets, ANY_ASK_COUNT) || refreshes(client, targets, ANY_THREAD_READ);
}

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
  expect(moved.length).toBeGreaterThan(20);
  expect(listOnly.length).toBeGreaterThan(0);
  expect(wrong).toEqual([]);
});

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

test.each(["access_group.changed", "project.access_changed"] as const)(
  "%s drops each answer about what links to an item, and keeps a node's own read and the question maps",
  (type) => {
    const client = new QueryClient();
    const item = "dispatch://CORE-1/comment/11111111-2222-4333-8444-666666666666";
    const dropped: readonly QueryKey[] = [
      referencedByPagesQuery("dispatch://CORE-1", "details").queryKey,
      referencedByPagesQuery("dispatch://CORE-1", "header").queryKey,
      referencedByCountQuery("dispatch://CORE-1", "details").queryKey,
      referencesQuery(item).queryKey,
      referencesOfKindQuery("dispatch://CORE-1", "blocked_by").queryKey,
      referencesOfKindQuery("dispatch://CORE-1/spec", "part_of").queryKey,
      issueReferenceCountsQuery("CORE-1").queryKey,
      issueReferencesPageQuery("CORE-1", "out").queryKey,
    ];
    const kept: readonly QueryKey[] = [
      referenceNodeQuery(item).queryKey,
      questionsQuery({ id: "comment-1", kind: "comment" }).queryKey,
    ];
    for (const queryKey of [...dropped, ...kept]) client.setQueryData(queryKey, { held: true });
    refreshQueries(client, eventRefreshTargets(eventOf(type, PAYLOAD_BASE), VIEWER));
    expect(dropped.filter((key) => client.getQueryData(key) !== undefined)).toEqual([]);
    expect(kept.filter((key) => client.getQueryData(key) === undefined)).toEqual([]);
    client.clear();
  }
);

test("a reconnect gap and an access change drop each issue's milestones with its steps and timeline", () => {
  for (const reads of [lostConnectionReads, accessChangeReads]) {
    const client = new QueryClient();
    client.setQueryData(["issue", "CORE-1", "milestones"], [{ id: "m1" }]);
    client.setQueryData(["issue", "CORE-1", "timeline"], { tasks: [] });
    refreshQueries(client, reads);
    expect(client.getQueryData(["issue", "CORE-1", "timeline"])).toBeUndefined();
    expect(client.getQueryData(["issue", "CORE-1", "milestones"])).toBeUndefined();
    client.clear();
  }
});

test.each([
  ["issue.claimed", {}],
  ["issue.released", {}],
  ["issue.updated", { changed: ["parent"], parent: "CORE-2" }],
  ["child.added", { child_key: "CORE-2" }],
  ["child.removed", { child_key: "CORE-2" }],
  ["child.status", { child_key: "CORE-2" }],
  ["ask.opened", { kind: "question" }],
  ["ask.resolved", { kind: "question" }],
] as const)("%s refreshes visible issue row details", (type, payload) => {
  const client = new QueryClient();
  const visible = [...issuesAcrossRowsKey, "CORE-1", VIEWER];
  client.setQueryData(visible, null);
  expect(
    refreshes(
      client,
      eventRefreshTargets(eventOf(type, { ...PAYLOAD_BASE, ...payload }), VIEWER),
      visible
    )
  ).toBe(true);
  client.clear();
});

test.each(["route", "title", "labels", "assignee", "parent", "claim", "status"])(
  "a %s change refreshes a loaded ranked row only",
  (change) => {
    const client = new QueryClient();
    const queryKey = [...issuesAcrossKey, VIEWER, "open-rank"];
    const targets = eventRefreshTargets(
      eventOf("issue.updated", { ...PAYLOAD_BASE, changed: [change] }),
      VIEWER
    );
    const changedRow = [...issuesAcrossRowsKey, "CORE-1", VIEWER];
    const otherRow = [...issuesAcrossRowsKey, "CORE-2", VIEWER];
    client.setQueryData(queryKey, { pages: [{ items: [{ key: "CORE-1" }, { key: "CORE-2" }] }] });
    client.setQueryData(changedRow, null);
    client.setQueryData(otherRow, null);
    expect(refreshes(client, targets, queryKey)).toBe(false);
    expect(refreshes(client, targets, otherRow)).toBe(false);
    expect(refreshes(client, targets, changedRow)).toBe(true);
    client.clear();
  }
);

test.each(["rank", "closed_at", "status,closed_at"])(
  "a %s change can reorder the list beyond loaded rows",
  (change) => {
    const client = new QueryClient();
    const queryKey = [...issuesAcrossKey, VIEWER, "open-rank"];
    client.setQueryData(queryKey, { pages: [{ items: [{ key: "CORE-2" }] }] });
    const targets = eventRefreshTargets(
      eventOf("issue.updated", { ...PAYLOAD_BASE, changed: change.split(",") }),
      VIEWER
    );
    expect(refreshes(client, targets, queryKey)).toBe(true);
    client.clear();
  }
);

test("a rank move of a closed issue leaves the open list alone", () => {
  const client = new QueryClient();
  const queryKey = [...issuesAcrossKey, VIEWER, "open-rank"];
  client.setQueryData(queryKey, { pages: [{ items: [{ key: "CORE-2" }] }] });
  const closed = eventRefreshTargets(
    eventOf("issue.updated", {
      ...PAYLOAD_BASE,
      changed: ["rank"],
      closed_at: "2027-01-02T09:00:00Z",
      status: "done",
    }),
    VIEWER
  );
  expect(refreshes(client, closed, queryKey)).toBe(false);
  const open = eventRefreshTargets(
    eventOf("issue.updated", { ...PAYLOAD_BASE, changed: ["rank"], closed_at: null }),
    VIEWER
  );
  expect(refreshes(client, open, queryKey)).toBe(true);
  const reopened = eventRefreshTargets(
    eventOf("issue.updated", {
      ...PAYLOAD_BASE,
      changed: ["rank", "closed_at"],
      closed_at: null,
    }),
    VIEWER
  );
  expect(refreshes(client, reopened, queryKey)).toBe(true);
  client.clear();
});

test("an issue deletion event invalidates the ranked list even for a row that is not loaded", () => {
  const client = new QueryClient();
  const queryKey = [...issuesAcrossKey, VIEWER, "open-rank"];
  client.setQueryData(queryKey, { pages: [{ items: [{ key: "CORE-2" }] }] });
  expect(
    refreshes(client, unknownEventTargets({ type: "issue.deleted", issue_key: "CORE-1" }), queryKey)
  ).toBe(true);
  client.clear();
});
