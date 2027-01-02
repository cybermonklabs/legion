import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { eventRefreshTargets } from "./event-refresh";
import { checkHistoryQuery, issueResultsQuery, standingResultsQuery } from "./queries";
import { refreshQueries } from "./query-refresh";

test("a result.recorded event refreshes the standing and per-check reads", () => {
  const client = new QueryClient();
  const key = "CORE-1";
  const other = "CORE-2";
  const live = [
    issueResultsQuery(key).queryKey,
    standingResultsQuery(key, true).queryKey,
    standingResultsQuery(key, false).queryKey,
    checkHistoryQuery(key, "c1").queryKey,
  ];
  const unaffected = checkHistoryQuery(other, "c1").queryKey;
  for (const queryKey of [...live, unaffected]) {
    client.setQueryData(queryKey, { checks: [], issue: key, verification_artifact_id: "" });
  }
  const recorded = {
    actor: { id: "tester", kind: "session" },
    created_at: "2026-11-15T10:00:00Z",
    id: 12,
    issue_key: key,
    notify: true,
    payload: {
      check_block_id: "c1",
      check_issue: key,
      commit_sha: "1".repeat(40),
      issue: key,
      role: "tester",
      verdict: "pass",
    },
    project: "CORE",
    seq: 4,
    type: "result.recorded",
  } as DispatchEvent;
  refreshQueries(client, eventRefreshTargets(recorded, "alice"));
  for (const queryKey of live) expect(client.getQueryState(queryKey)?.isInvalidated).toBe(true);
  expect(client.getQueryState(unaffected)?.isInvalidated).toBe(false);
  client.clear();
});
