import { expect, spyOn, test } from "bun:test";
import { focusManager, hashKey, QueryClient, QueryObserver } from "@tanstack/react-query";

import { appQueryClient } from "../__tests__/app-query-client";
import { settle } from "../__tests__/fake-clock";
import { api } from "./client";
import { eventRefreshTargets } from "./event-refresh";
import {
  asksWaitingCountQuery,
  myRepliesKey,
  projectAsksWaitingCountQuery,
  sessionAskCountsQuery,
} from "./queries";
import { refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

// When the reader's ask counts are read again (decision 6 of dispatch://INFRA-8052's plan, one row
// here for each row of its table). The counts hold no row, so no rule that tests the Inbox's
// cached rows can decide them: an event that can move one of them refreshes the prefix all three
// sit under, and an event that cannot moves none, since every count read the shell makes on every
// page is a request. The table's row for a write of this tab is held where each write is
// (`useAskSnooze.test.tsx`, `useAskHandOn.test.tsx`, and the answer rows of `Inbox.test.tsx`).
//
// The table's row for an issue event of an unknown type has no row here. `ownerTargets` refreshes
// the counts in its last branch, beside the Inbox, for an issue event no branch above routes, but
// every type this build knows is routed by one, and `eventRefreshTargets` cannot be given a type it
// does not know (`questionMapTargets` has no rule for it); an event of a type the build cannot read
// takes `unknownEventTargets` instead, which refreshes no Inbox read and no count read.

/** The three count reads: the shell's waiting count, the project page's, and the sessions'. */
const COUNT_KEYS = [
  asksWaitingCountQuery().queryKey,
  projectAsksWaitingCountQuery("CORE").queryKey,
  sessionAskCountsQuery().queryKey,
];

const DOCUMENT = "11111111-2222-4333-8444-555555555555";

/** An event of `type` on CORE-1, with `payload`, by bob unless `actor` says otherwise. */
function issueEvent(
  type: string,
  payload: Record<string, unknown> = {},
  actor: { readonly id: string; readonly kind: string } = { id: "bob", kind: "user" }
): DispatchEvent {
  const event = {
    actor,
    created_at: "2026-12-06T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload,
    project: "CORE",
    seq: 1,
    type,
  };
  // The feed's event union is wider than this test needs; this is the shape its reader reads.
  return event as unknown as DispatchEvent;
}

/** An event of `type` on a project document of CORE, which belongs to no issue. */
function documentEvent(type: string, payload: Record<string, unknown> = {}): DispatchEvent {
  return { ...issueEvent(type, payload), artifact_id: DOCUMENT, issue_key: null } as DispatchEvent;
}

/** An event of `type` that belongs to no issue and no document: a person's or a project's. */
function ownerlessEvent(type: string, payload: Record<string, unknown>): DispatchEvent {
  return { ...issueEvent(type, payload), issue_key: null } as DispatchEvent;
}

/** An issue write of CORE-1 that says it moved `changed`. */
function issueWrite(
  type: "issue.closed" | "issue.created" | "issue.updated",
  changed: readonly string[],
  fields: Record<string, unknown> = {},
  actor?: { readonly id: string; readonly kind: string }
): DispatchEvent {
  return issueEvent(type, { ancestors: [], changed, key: "CORE-1", ...fields }, actor);
}

/** Which of the count reads alice's refresh for `event` reaches, each tested as the refresh
 *  tests it: by its key, and by its data where a target tests that. */
function countsRefreshed(event: DispatchEvent): readonly (readonly unknown[])[] {
  const client = new QueryClient();
  for (const key of COUNT_KEYS) {
    client.setQueryData(key, key.at(-1) === "by-session" ? [] : 0);
  }
  const reached = new Set<string>();
  for (const target of eventRefreshTargets(event, "alice")) {
    for (const query of client.getQueryCache().findAll({
      exact: target.exact,
      queryKey: target.queryKey,
    })) {
      if (target.when === undefined || target.when(query.state.data, query, client)) {
        reached.add(query.queryHash);
      }
    }
  }
  return COUNT_KEYS.filter((key) => reached.has(hashKey(key)));
}

const ASK_EVENTS: readonly [string, Record<string, unknown>][] = [
  ["ask.opened", { anchor: null, id: "ask-1" }],
  ["ask.anchor_refreshed", { anchor: null, id: "ask-1" }],
  ["ask.edited", { anchor: null, id: "ask-1" }],
  ["ask.handed_back", { anchor: null, id: "ask-1" }],
  ["ask.asked_of", { anchor: null, asked_of: "bob", id: "ask-1" }],
  ["ask.answered", { anchor: null, id: "ask-1" }],
  ["ask.resolved", { anchor: null, id: "ask-1" }],
  ["ask.follower_added", { ask_id: "ask-1", session_id: "s1" }],
  ["ask.follower_removed", { ask_id: "ask-1", session_id: "s1" }],
];

test("every ask event refreshes the count reads", () => {
  for (const [type, payload] of ASK_EVENTS) {
    expect({ refreshed: countsRefreshed(issueEvent(type, payload)), type }).toEqual({
      refreshed: COUNT_KEYS,
      type,
    });
  }
});

const COMMENT_LIKE_EVENTS = [
  "comment.created",
  "comment.delivery",
  "comment.answered",
  "comment.resolved",
  "comment.reopened",
  "comment.edited",
  "comment.deleted",
  "comment.anchor_refreshed",
  "suggestion.accepted",
  "suggestion.rejected",
];

test("a comment-like event in an ask's thread refreshes the count reads, and one outside every ask's thread does not", () => {
  for (const type of COMMENT_LIKE_EVENTS) {
    const inThread = issueEvent(type, { anchor: null, ask_id: "ask-1", id: "comment-1" });
    expect({ refreshed: countsRefreshed(inThread), type }).toEqual({ refreshed: COUNT_KEYS, type });
  }
  const outside = issueEvent("comment.created", { anchor: null, ask_id: null, id: "comment-1" });
  expect(countsRefreshed(outside)).toEqual([]);
});

test("a review of an approval request refreshes the count reads", () => {
  for (const type of ["artifact.approved", "artifact.changes_requested"]) {
    const review = issueEvent(type, { artifact_id: DOCUMENT, ask_id: "ask-1" });
    expect({ refreshed: countsRefreshed(review), type }).toEqual({ refreshed: COUNT_KEYS, type });
  }
});

test("a decision block's repair or invalidation refreshes the count reads, as the Inbox", () => {
  for (const type of ["block.repaired", "block.invalid"]) {
    const block = issueEvent(type, { block_id: "b-1" });
    expect({ refreshed: countsRefreshed(block), type }).toEqual({ refreshed: COUNT_KEYS, type });
  }
});

test("a project document's event that moves the Inbox's rows refreshes the count reads, and one that moves none does not", () => {
  const moving: readonly [string, Record<string, unknown>][] = [
    ["ask.opened", { anchor: null, id: "ask-1" }],
    ["comment.created", { anchor: null, ask_id: "ask-1", id: "comment-1" }],
    ["artifact.approved", { artifact_id: DOCUMENT, ask_id: "ask-1" }],
    ["block.repaired", { block_id: "b-1" }],
  ];
  for (const [type, payload] of moving) {
    expect({ refreshed: countsRefreshed(documentEvent(type, payload)), type }).toEqual({
      refreshed: COUNT_KEYS,
      type,
    });
  }
  expect(countsRefreshed(documentEvent("artifact.version", { artifact_id: DOCUMENT }))).toEqual([]);
});

test("an issue's close and its reopen refresh the count reads", () => {
  expect(countsRefreshed(issueWrite("issue.closed", ["closed_at", "status"]))).toEqual(COUNT_KEYS);
  expect(countsRefreshed(issueWrite("issue.updated", ["closed_at", "status"]))).toEqual(COUNT_KEYS);
});

test("an assignee move refreshes the count reads where it names the viewer, the viewer wrote it, or it names nobody", () => {
  const naming = issueWrite("issue.updated", ["assignee"], { thread_logins: ["alice", "bob"] });
  const byViewer = issueWrite(
    "issue.updated",
    ["assignee"],
    { thread_logins: ["bob", "carol"] },
    { id: "alice", kind: "user" }
  );
  const olderServer = issueWrite("issue.updated", ["assignee"]);
  const others = issueWrite("issue.updated", ["assignee"], { thread_logins: ["bob", "carol"] });
  expect(countsRefreshed(naming)).toEqual(COUNT_KEYS);
  expect(countsRefreshed(byViewer)).toEqual(COUNT_KEYS);
  expect(countsRefreshed(olderServer)).toEqual(COUNT_KEYS);
  expect(countsRefreshed(others)).toEqual([]);
});

test("a move of the title, the status or the priority alone refreshes no count read", () => {
  for (const field of ["title", "status", "priority"]) {
    const write = issueWrite("issue.updated", [field], { thread_logins: ["alice"] });
    expect({ field, refreshed: countsRefreshed(write) }).toEqual({ field, refreshed: [] });
  }
});

test("a new issue refreshes no count read", () => {
  expect(countsRefreshed(issueWrite("issue.created", ["title", "status"]))).toEqual([]);
});

test("the viewer's own snooze refreshes the count reads, and another person's or another change does not", () => {
  const snooze = ownerlessEvent("user_state.updated", { changed: ["snoozed"], login: "alice" });
  const bobs = ownerlessEvent("user_state.updated", { changed: ["snoozed"], login: "bob" });
  const pin = ownerlessEvent("user_state.updated", { changed: ["pinned"], login: "alice" });
  expect(countsRefreshed(snooze)).toEqual(COUNT_KEYS);
  expect(countsRefreshed(bobs)).toEqual([]);
  expect(countsRefreshed(pin)).toEqual([]);
});

test("a project default moved from or to the viewer refreshes the count reads, and one between two others does not", () => {
  const moved = (thread_logins?: readonly string[]) =>
    ownerlessEvent("settings.project_default_assignee.updated", {
      project: "CORE",
      ...(thread_logins === undefined ? {} : { thread_logins }),
    });
  expect(countsRefreshed(moved(["alice", "bob"]))).toEqual(COUNT_KEYS);
  expect(countsRefreshed(moved())).toEqual(COUNT_KEYS);
  expect(countsRefreshed(moved(["bob", "carol"]))).toEqual([]);
});

test("a write of the viewer's threads moves their Replies and no count read", () => {
  const threadWrites = [
    ownerlessEvent("user_agent_state.updated", { login: "alice" }),
    ownerlessEvent("user_thread_state.updated", { login: "alice" }),
    issueEvent("comment.created", {
      anchor: null,
      ask_id: null,
      id: "comment-1",
      thread_logins: ["alice"],
    }),
    ownerlessEvent("message.created", {
      id: "message-1",
      target: "session:planner",
      thread_logins: ["alice"],
    }),
  ];
  for (const event of threadWrites) {
    const targets = eventRefreshTargets(event, "alice");
    expect({
      refreshed: countsRefreshed(event),
      replies: targets.some((target) => hashKey(target.queryKey) === hashKey(myRepliesKey)),
      type: event.type,
    }).toEqual({ refreshed: [], replies: true, type: event.type });
  }
});

test("a focus after 30 s and the feed's start after a gap read the count reads again", async () => {
  const client = appQueryClient();
  // Mounted, as `QueryClientProvider` mounts the page's: focus reaches only a mounted client.
  client.mount();
  const now = spyOn(Date, "now").mockReturnValue(Date.parse("2026-12-06T12:00:00Z"));
  const waiting = spyOn(api, "getAsksWaitingCount").mockResolvedValue({ count: 1 });
  const project = spyOn(api, "getProjectAsksWaitingCount").mockResolvedValue({ count: 1 });
  const sessions = spyOn(api, "getSessionAskCounts").mockResolvedValue({ sessions: [] });
  const observers = [
    new QueryObserver(client, asksWaitingCountQuery()),
    new QueryObserver(client, projectAsksWaitingCountQuery("CORE")),
    new QueryObserver(client, sessionAskCountsQuery()),
  ];
  const unsubscribes = observers.map((observer) => observer.subscribe(() => {}));
  const reads = () => [waiting, project, sessions].map((read) => read.mock.calls.length);
  try {
    await settle();
    expect(reads()).toEqual([1, 1, 1]);

    // A focus inside the page's 30 s of freshness reads nothing; one after it reads each again.
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await settle();
    expect(reads()).toEqual([1, 1, 1]);
    now.mockReturnValue(Date.parse("2026-12-06T12:00:31Z"));
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await settle();
    expect(reads()).toEqual([2, 2, 2]);

    // The feed's start after a gap Dispatch does not replay in full refreshes the whole cache
    // (`refreshEverything`, `api/event-feed.ts`), the count reads among it.
    now.mockReturnValue(Date.parse("2026-12-06T12:00:40Z"));
    refreshQueries(client);
    await settle();
    expect(reads()).toEqual([3, 3, 3]);
  } finally {
    for (const unsubscribe of unsubscribes) unsubscribe();
    focusManager.setFocused(undefined);
    client.unmount();
    client.clear();
    now.mockRestore();
    waiting.mockRestore();
    project.mockRestore();
    sessions.mockRestore();
  }
});
