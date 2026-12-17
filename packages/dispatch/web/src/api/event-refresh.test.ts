import { expect, test } from "bun:test";
import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import { QueryClient } from "@tanstack/react-query";

import { decisionReadinessQuery } from "../features/inbox/decision-readiness";
import { eventRefreshTargets } from "./event-refresh";
import { refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

function event(
  type: DispatchEvent["type"],
  payload: Record<string, unknown>,
  overrides: Partial<DispatchEvent> = {}
): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-10-26T00:00:00Z",
    id: 12,
    issue_key: "CORE-1",
    notify: true,
    payload,
    project: "CORE",
    seq: 4,
    type,
    ...overrides,
  } as DispatchEvent;
}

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
  refreshQueries(client, eventRefreshTargets(incoming, "alice"));
  return Object.entries(reads)
    .filter(([, key]) => client.getQueryState(key)?.isInvalidated === true)
    .map(([name]) => name);
}

const onBlock = { anchor: null, block_artifact: { id: "artifact-3" }, id: "ask-1" };

test.each([
  [
    "a retirement of the document",
    event("document.retired", {
      artifact_id: "artifact-3",
      name: "plan.md",
      reason: "Converted to decision blocks.",
      versions_through: 2,
    }),
  ],
  ["a version of the document", event("artifact.version", { artifact_id: "artifact-3" })],
  [
    "a version of a project document",
    event(
      "artifact.version",
      { artifact_id: "artifact-3" },
      { artifact_id: "artifact-3", issue_key: null }
    ),
  ],
  ["an ask opened on a block of the document", event("ask.opened", onBlock)],
  ["an edit of an ask on a block of the document", event("ask.edited", onBlock)],
  ["an answer of an ask on a block of the document", event("ask.answered", onBlock)],
  ["a resolution of an ask on a block of the document", event("ask.resolved", onBlock)],
])(
  "%s refreshes the readiness of that document's decision blocks and no other's",
  (_, incoming) => {
    expect(staleReadiness(incoming)).toEqual(["named"]);
  }
);

test("an answer of an ask on no block refreshes no decision block's readiness", () => {
  expect(
    staleReadiness(event("ask.answered", { anchor: null, block_artifact: null, id: "ask-1" }))
  ).toEqual([]);
});
