import { expect, test } from "bun:test";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts/dispatch-api-constants";
import { QueryClient } from "@tanstack/react-query";

import { eventRefreshTargets } from "./event-refresh";
import { myAsksKey, myRepliesKey } from "./queries";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

/**
 * The Inbox number reads one count, the one Inbox read's (`["me-inbox", "count"]`), in place of
 * `main`'s two: the asks waiting on the reader (`[...myAsksKey, "waiting-count"]`) and their unread
 * threads (`[...myRepliesKey, "count"]`). An event refreshes it exactly when it refreshed one of
 * those two on `main`, so the number moves on every event that moved it, and an event that moved
 * neither - a title write, a reply in a stranger's thread, a write naming two other people - still
 * reads nothing (`e2e/refetch-budget.e2e.ts`, `e2e/live.e2e.ts`). The Inbox's asks and threads keep
 * their own rules, and each of their reads writes the counts it answers.
 *
 * "Refreshes" is the refresh's own match (`refreshQueries`): a target reaches each cached query its
 * key matches, by prefix unless `exact`, whose data its `when`, if any, accepts. Each event type is
 * built in each of its owners' shapes (an issue's, a document's, none) with a payload naming the
 * viewer wherever a rule reads a login, so every branch that reaches a count is taken.
 */

const VIEWER = "alice";
const OTHERS = ["bob", "carol"];
const DOCUMENT = "11111111-2222-4333-8444-555555555555";
const OLD_ASKS_COUNT = [...myAsksKey, "waiting-count"];
const OLD_THREADS_COUNT = [...myRepliesKey, "count"];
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

/** A cache holding `main`'s two count reads and the one read's count, each with its own data. */
function countCache(): QueryClient {
  const client = new QueryClient();
  client.setQueryData(OLD_ASKS_COUNT, 3);
  client.setQueryData(OLD_THREADS_COUNT, 2);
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

/** Whether `targets` refreshed one of `main`'s two count reads. */
function refreshesMainCount(client: QueryClient, targets: readonly RefreshTarget[]): boolean {
  return (
    refreshes(client, targets, OLD_ASKS_COUNT) || refreshes(client, targets, OLD_THREADS_COUNT)
  );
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

test("an event refreshes the one read's count exactly when it refreshed one of main's two count reads", () => {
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
      const onMain = refreshesMainCount(client, targets);
      const oneRead = refreshes(client, targets, ONE_READ_COUNT);
      if (onMain) moved.push(name);
      else if (refreshesInboxList(targets)) listOnly.push(name);
      if (onMain !== oneRead)
        wrong.push(`${name}: main's counts ${onMain}, the one read's ${oneRead}`);
    });
  }
  // Both directions were reached: events that moved a count on `main`, and events that refresh
  // the Inbox's lists without one. An empty set would pass anything.
  expect(moved.length).toBeGreaterThan(20);
  expect(listOnly.length).toBeGreaterThan(0);
  expect(wrong).toEqual([]);
});

// The writes of the budget rows that must read no count: each names two other people, or nobody.
// Each moved no count on `main` (the first expectation is the rows' control), and none moves the
// one read's.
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
  expect(refreshesMainCount(client, targets)).toBe(false);
  expect(refreshes(client, targets, ONE_READ_COUNT)).toBe(false);
});

test("the viewer's own thread and agent state events refresh the one read's count", () => {
  const client = countCache();
  for (const type of ["user_thread_state.updated", "user_agent_state.updated"] as const) {
    const targets = eventRefreshTargets(eventOf(type, PAYLOAD), VIEWER);
    expect({ type, refreshed: refreshes(client, targets, ONE_READ_COUNT) }).toEqual({
      type,
      refreshed: true,
    });
  }
});
