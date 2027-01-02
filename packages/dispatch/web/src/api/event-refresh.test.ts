import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import { openAnswer } from "../features/activity-open/open-fixture";
import { openPageQuery } from "../features/activity-open/open-read";
import { scopeIssuesQuery } from "../features/activity-shell/scope-issues";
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
import { accessChangeReads, eventRefreshTargets, lostConnectionReads } from "./event-refresh";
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

test("an issue's event reads the live Activity issue, record, agents, stuck list and pull requests of that issue again, and no pinned one", () => {
  const client = new QueryClient();
  const pinned = ["INFRA", "2026-12-12T00:00:00Z", "2026-12-19T00:00:00Z", "2026-12-19T00:00:00Z"];
  const live: QueryKey[] = [
    ["activity", "issue", "CORE-1", null],
    ["activity", "record", "CORE-1", null],
    ["activity", "issue-sessions", "CORE-1", "INFRA", null, null, null],
    ["activity", "issue-stuck", "CORE-1", "INFRA", null, null, null],
    ["activity", "issue-pulls", "CORE-1"],
  ];
  const kept: QueryKey[] = [
    ["activity", "issue", "CORE-1", "2026-12-19T00:00:00Z"],
    ["activity", "record", "CORE-1", "2026-12-19T00:00:00Z"],
    ["activity", "issue-sessions", "CORE-1", ...pinned],
    ["activity", "issue-stuck", "CORE-1", ...pinned],
    ["activity", "issue", "CORE-2", null],
    ["activity", "issue-pulls", "CORE-2"],
  ];
  for (const queryKey of [...live, ...kept]) client.setQueryData(queryKey, { held: true });
  refreshQueries(client, eventRefreshTargets(eventOf("comment.created", PAYLOAD), VIEWER));
  expect(
    [...live, ...kept].filter((queryKey) => client.getQueryState(queryKey)?.isInvalidated === true)
  ).toEqual(live);
  client.clear();
});

test("a reconnect gap and an access change drop each Activity read", () => {
  for (const reads of [lostConnectionReads, accessChangeReads]) {
    const client = new QueryClient();
    const activity: readonly QueryKey[] = [
      ["activity", "issue-sessions", "CORE-1"],
      ["activity", "session", "01a2f3c4"],
    ];
    for (const queryKey of activity) client.setQueryData(queryKey, { held: true });
    refreshQueries(client, reads);
    expect(activity.filter((key) => client.getQueryData(key) !== undefined)).toEqual([]);
    client.clear();
  }
});
test.each([
  [
    "a change of project access",
    eventRefreshTargets(eventOf("project.access_changed", PAYLOAD_BASE), VIEWER),
  ],
  [
    "a change of access group",
    eventRefreshTargets(eventOf("access_group.changed", PAYLOAD_BASE), VIEWER),
  ],
  ["a lost connection", lostConnectionReads],
] as const)(
  "%s drops Activity pages and the tree picker's issues, which can hold another project's work",
  (_name, targets) => {
    const client = new QueryClient();
    const window = { from: "2026-12-19T00:00:00Z", to: "2026-12-20T00:00:00Z" };
    const { queryKey } = openPageQuery({ project: "SIDE", root: "SIDE-1", window });
    const picker = scopeIssuesQuery("SIDE", window).queryKey;
    client.setQueryData(queryKey, openAnswer());
    client.setQueryData(picker, []);
    refreshQueries(client, targets);
    expect(client.getQueryData(queryKey)).toBeUndefined();
    expect(client.getQueryData(picker)).toBeUndefined();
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
