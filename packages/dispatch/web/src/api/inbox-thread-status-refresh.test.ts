import { describe, expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryCache, QueryClient } from "@tanstack/react-query";
import { eventRefreshTargets } from "./event-refresh";
import { inboxQuery, inboxThreadsQuery } from "./queries";
import type { RefreshTarget } from "./query-refresh";

function issueEvent(type: string, changed: readonly string[], key = "CORE-1"): DispatchEvent {
  return {
    actor: { id: "bob", kind: "user" },
    artifact_id: null,
    created_at: "2026-12-29T00:00:00Z",
    id: 1,
    issue_key: key,
    notify: true,
    payload: { ancestors: [], changed, issue_key: key, thread_logins: ["carol"] },
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

function refreshesRows(event: DispatchEvent, key: readonly unknown[], data: unknown): boolean {
  const client = new QueryClient({ queryCache: new QueryCache() });
  client.setQueryData(key, data);
  const query = client.getQueryCache().find({ exact: true, queryKey: key });
  if (query === undefined) throw new Error("the Inbox rows were not cached");
  return eventRefreshTargets(event, "alice").some((target: RefreshTarget) => {
    const prefix =
      target.exact === true
        ? JSON.stringify(target.queryKey) === JSON.stringify(key)
        : target.queryKey.every(
            (part, index) => JSON.stringify(part) === JSON.stringify(key[index])
          );
    return prefix && (target.when === undefined || target.when(query.state.data, query));
  });
}

function refreshesThreadRows(event: DispatchEvent): boolean {
  return refreshesRows(event, inboxThreadsQuery().queryKey, {
    rows: [
      {
        issue: { key: "CORE-1", title: "Ship the card" },
        issue_status: "in_progress",
        kind: "comment",
        thread_id: "11111111-2222-4333-8444-555555555555",
      },
    ],
  });
}

function refreshesAskRows(event: DispatchEvent): boolean {
  return refreshesRows(event, inboxQuery().queryKey, [
    { id: "22222222-2222-4333-8444-555555555555", issue_key: "CORE-1" },
  ]);
}

describe("an Inbox thread row's issue status, for a viewer the event's thread logins leave out", () => {
  test("a rename reads the thread rows again", () => {
    expect(refreshesThreadRows(issueEvent("issue.updated", ["title"]))).toBe(true);
  });

  test("a status change reads the thread rows again", () => {
    expect(refreshesThreadRows(issueEvent("issue.updated", ["status"]))).toBe(true);
  });

  test("a close reads the thread rows again", () => {
    expect(refreshesThreadRows(issueEvent("issue.closed", ["status", "closed_at"]))).toBe(true);
  });

  test("a reopen reads the thread rows again", () => {
    expect(refreshesThreadRows(issueEvent("issue.updated", ["status", "closed_at"]))).toBe(true);
  });

  test("a change to a field the row does not show, or to another issue, reads no thread rows", () => {
    expect(refreshesThreadRows(issueEvent("issue.updated", ["description"]))).toBe(false);
    expect(refreshesThreadRows(issueEvent("issue.updated", ["status"], "CORE-2"))).toBe(false);
  });
});

test("a change of an issue's labels reads the Inbox's ask rows and thread rows of that issue again, and of no other", () => {
  const edit = issueEvent("issue.updated", ["labels"]);
  const elsewhere = issueEvent("issue.updated", ["labels"], "CORE-2");
  expect({ asks: refreshesAskRows(edit), threads: refreshesThreadRows(edit) }).toEqual({
    asks: true,
    threads: true,
  });
  expect({ asks: refreshesAskRows(elsewhere), threads: refreshesThreadRows(elsewhere) }).toEqual({
    asks: false,
    threads: false,
  });
});
