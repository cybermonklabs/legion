import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { boardCountQuery } from "./board-reads";
import { pageReadRefreshTargets } from "./page-read-refresh";

const ownerEvent = {
  actor: { kind: "user", id: "alice" },
  created_at: "2026-09-13T00:00:00Z",
  id: 1,
  notify: false,
  project: "CORE",
  seq: 1,
} as const;

function refreshed(client: QueryClient, event: DispatchEvent) {
  return pageReadRefreshTargets(event, "alice").flatMap(({ queryKey, when, exact }) =>
    client
      .getQueryCache()
      .findAll({
        queryKey,
        exact,
        predicate: (query) => when?.(query.state.data, query, client) ?? true,
      })
      .map((query) => query.queryKey)
  );
}

test("the viewer's read mark changes only unread counts in the event's project", () => {
  const client = new QueryClient();
  const cell = { status: "todo" } as const;
  const unread = boardCountQuery("CORE", { unread: true }, cell).queryKey;
  const other = boardCountQuery("OTHER", { unread: true }, cell).queryKey;
  const plain = boardCountQuery("CORE", {}, cell).queryKey;
  for (const key of [unread, other, plain]) client.setQueryData(key, { total: 1 });
  const mark: Extract<DispatchEvent, { type: "user_state.updated" }> = {
    ...ownerEvent,
    type: "user_state.updated",
    issue_key: null,
    payload: { login: "alice", state: { last_read_seq: 12, dismissed: [], pinned: false, seq: 1 } },
  };
  expect(
    refreshed(client, { ...mark, payload: { ...mark.payload, changed: ["last_read_seq"] } })
  ).toEqual([unread]);
  expect(refreshed(client, mark)).toEqual([unread]);
  expect(refreshed(client, { ...mark, payload: { ...mark.payload, changed: ["pinned"] } })).toEqual(
    []
  );
  expect(refreshed(client, { ...mark, payload: { ...mark.payload, login: "bob" } })).toEqual([]);
  client.clear();
});

test("a released claim can bring an unseen issue into its takeable column", () => {
  const client = new QueryClient();
  const todo = boardCountQuery("CORE", { claim: "takeable" }, { status: "todo" }).queryKey;
  const done = boardCountQuery("CORE", { claim: "takeable" }, { status: "done" }).queryKey;
  const all = boardCountQuery("CORE", {}, { status: "todo" }).queryKey;
  for (const key of [todo, done, all]) client.setQueryData(key, { total: 1 });
  expect(
    refreshed(client, {
      ...ownerEvent,
      issue_key: "CORE-59",
      type: "issue.released",
      payload: {
        key: "CORE-59",
        status: "todo",
        claim: null,
        previous_claim: { actor: { kind: "user", id: "bob" }, at: ownerEvent.created_at },
        repo: null,
        resolved_repo: null,
        reason: "released",
      },
    })
  ).toEqual([todo]);
  client.clear();
});
