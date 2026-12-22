import { expect, test } from "bun:test";
import { QueryCache, QueryClient } from "@tanstack/react-query";

import { eventRefreshTargets } from "./event-refresh";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

// The priority page and the priorities table draw each reference a description cites as the
// title the priorities read answers for it (`description_references`), and the description's
// editor reads none of them again. So an event that changes the words under a cited address - a
// cited comment deleted, a cited issue renamed - reads the priorities again, or the title keeps
// the words it had when the page loaded; and one that changes nothing a description cites reads
// nothing.

const commentID = "11111111-2222-4333-8444-555555555555";

/** An event of type `type` on CORE-1 with `payload`. */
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
    // The feed's event union is wider than this test needs; this is the shape its reader reads.
  } as unknown as DispatchEvent;
}

/** Whether `event` reads again the priorities read whose one description cites `cited`. */
function refreshesPriorities(event: DispatchEvent, cited: readonly string[]): boolean {
  const client = new QueryClient({ queryCache: new QueryCache() });
  const key = ["priorities", "full"];
  client.setQueryData(key, {
    priorities: [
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
  // Cited under another issue's address, as the server reads a comment by its id alone.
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
