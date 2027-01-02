import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryCache, QueryClient } from "@tanstack/react-query";
import { eventRefreshTargets } from "./event-refresh";
import type { RefreshTarget } from "./query-refresh";

const commentID = "11111111-2222-4333-8444-555555555555";

function event(type: string, payload: Record<string, unknown>): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: null,
    created_at: "2026-12-18T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: { issue_key: "CORE-1", ...payload },
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

function refreshesPriorities(event: DispatchEvent, cited: readonly string[]): boolean {
  const client = new QueryClient({ queryCache: new QueryCache() });
  const key = ["priorities", "full"];
  client.setQueryData(key, {
    items: [
      {
        description: "cites",
        description_references: cited.map((ref) => ({
          gone: false,
          kind: "issue",
          name: "",
          ref,
        })),
        id: "p1",
      },
    ],
  });
  const query = client.getQueryCache().find({ exact: true, queryKey: key });
  if (query === undefined) throw new Error("the priorities read was not cached");
  return eventRefreshTargets(event, "bob").some((target: RefreshTarget) => {
    const matches = target.queryKey.every(
      (part, index) => JSON.stringify(part) === JSON.stringify(key[index])
    );
    return matches && (target.when === undefined || target.when(query.state.data, query));
  });
}

test("a cited comment's delete reads the priorities again", () => {
  const deleted = event("comment.deleted", { id: commentID });
  expect(refreshesPriorities(deleted, [`dispatch://CORE-1/comment/${commentID}`])).toBe(true);
  expect(refreshesPriorities(deleted, [`dispatch://CORE-2/comment/${commentID}`])).toBe(true);
});

test("a cited issue's rename reads the priorities again, and its assignee's move does not", () => {
  expect(
    refreshesPriorities(event("issue.updated", { changed: ["title"] }), ["dispatch://CORE-1"])
  ).toBe(true);
  expect(
    refreshesPriorities(event("issue.updated", { changed: ["assignee"] }), ["dispatch://CORE-1"])
  ).toBe(false);
});

test("an event that changes nothing a description cites reads no priorities", () => {
  expect(
    refreshesPriorities(event("comment.deleted", { id: commentID }), ["dispatch://OPS-4"])
  ).toBe(false);
  expect(refreshesPriorities(event("issue.updated", { changed: ["title"] }), [])).toBe(false);
});
