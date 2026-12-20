import { expect, test } from "bun:test";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts/dispatch-api-constants";

import { eventRefreshTargets } from "./event-refresh";
import { myAsksKey, myRepliesKey } from "./queries";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

/**
 * The one Inbox read and its count live under `["me-inbox"]`. Every event that refreshes one of
 * the Inbox's own reads - its asks (keys under `["inbox"]`), the reader's ask counts (`myAsksKey`)
 * or their threads (`myRepliesKey`) - refreshes that prefix too, so the Inbox number moves with the
 * rows it counts. Each event type is built in each of its owners' shapes (an issue's, a
 * document's, none) with a payload naming the viewer wherever a rule reads a login, so every
 * branch that reaches one of those reads is taken.
 */

const VIEWER = "alice";
const ME_INBOX = ["me-inbox"] as const;
const INBOX_ASKS = ["inbox"] as const;
const DOCUMENT = "11111111-2222-4333-8444-555555555555";

function startsWith(key: readonly unknown[], prefix: readonly unknown[]): boolean {
  return prefix.every((part, index) => JSON.stringify(key[index]) === JSON.stringify(part));
}

/** The payload a rule may read, naming the viewer in every login it may test. */
const PAYLOAD = {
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
  thread_id: "thread-1",
  thread_logins: [VIEWER],
  to: VIEWER,
};

function eventsOf(type: DispatchEvent["type"]): DispatchEvent[] {
  const base = {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-12-20T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: PAYLOAD,
    project: "CORE",
    seq: 1,
    type,
  };
  // Each event type carries a payload of its own; these are the shapes the refresh rules read.
  return [
    base as DispatchEvent,
    { ...base, artifact_id: DOCUMENT, issue_key: null } as DispatchEvent,
    { ...base, issue_key: null } as DispatchEvent,
  ];
}

test("every event that refreshes the Inbox's asks, ask counts or threads refreshes the one read too", () => {
  const holding: string[] = [];
  const missing: string[] = [];
  const unreadable: string[] = [];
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
          unreadable.push(`${type} (${["issue", "document", "no owner"][shape]})`);
          return;
        }
        throw error;
      }
      const refreshesInbox = targets.some(
        ({ queryKey }) =>
          startsWith(queryKey, INBOX_ASKS) ||
          startsWith(queryKey, myAsksKey) ||
          startsWith(queryKey, myRepliesKey)
      );
      if (!refreshesInbox) return;
      const name = `${type} (${["issue", "document", "no owner"][shape]})`;
      holding.push(name);
      if (!targets.some(({ queryKey }) => startsWith(queryKey, ME_INBOX))) missing.push(name);
    });
  }
  // The enumeration reached the rules it is about: an empty set would pass anything.
  expect(holding.length).toBeGreaterThan(20);
  expect(missing).toEqual([]);
});

test("the viewer's own thread and agent state events refresh the one read", () => {
  for (const type of ["user_thread_state.updated", "user_agent_state.updated"] as const) {
    const [event] = eventsOf(type);
    if (event === undefined) throw new Error(`no event built for ${type}`);
    const targets = eventRefreshTargets(event, VIEWER);
    expect({
      type,
      refreshed: targets.some(({ queryKey }) => startsWith(queryKey, ME_INBOX)),
    }).toEqual({ type, refreshed: true });
  }
});
