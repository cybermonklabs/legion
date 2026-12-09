import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { waitFor } from "@testing-library/react";

import { graphNode } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { issueCheckResultsQuery } from "../../api/queries";
import type { DispatchEvent } from "../../api/types";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { prefetchDetails } from "./details-reads";
import { HISTORY_EXCLUDED_TYPES } from "./history-model";
import { spyTreeReads } from "./view-reads-fixtures";

for (const development of [false, true]) {
  test(`Details starts its exact first-hop reads and chains refused checks with Development ${development ? "open" : "closed"}`, async () => {
    const key = "CORE-1";
    const url = "https://github.com/acme/widgets/pull/7";
    const issue = { ...issueDetails(), external_links: [{ kind: "github_pr" as const, url }] };
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const reads = spyTreeReads();
    const eventsAnswer = Promise.withResolvers<DispatchEvent[]>();
    const events = spyOn(api, "getIssueEvents").mockReturnValue(eventsAnswer.promise);
    const handoffs = spyOn(api, "listHandoffs").mockResolvedValue([]);
    const references = spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: key, issue_key: key, kind: "issue", ref: `dispatch://${key}` }),
    });
    const pullAnswer = Promise.withResolvers<Response>();
    const github = spyOn(api, "githubRest").mockImplementation(async (path) =>
      path.endsWith("/pulls/7")
        ? pullAnswer.promise
        : new Response(JSON.stringify({ check_runs: [], workflow_runs: [] }))
    );
    try {
      prefetchDetails(client, issue, development);
      expect(reads.comments.mock.calls).toEqual([[key]]);
      expect(reads.messages.mock.calls).toEqual([[key]]);
      expect(reads.asks.mock.calls).toEqual([[key, "all"]]);
      expect(handoffs.mock.calls).toEqual([[key]]);
      expect(events.mock.calls).toEqual([
        [key, { exclude_types: HISTORY_EXCLUDED_TYPES, limit: 200, order: "desc" }],
      ]);
      expect(references.mock.calls).toEqual(
        development ? [[`dispatch://${key}`, { kind: "blocked_by" }]] : []
      );
      expect(github.mock.calls).toEqual(development ? [["repos/acme/widgets/pulls/7"]] : []);
      const refused = {
        payload: { block_id: "c-refused", block_type: "check" },
        type: "block.invalid",
      } as DispatchEvent;
      eventsAnswer.resolve([refused, refused]);
      pullAnswer.resolve(
        new Response(JSON.stringify({ head: { sha: "abc123" }, state: "open", title: "Ship" }))
      );
      await waitFor(() => {
        expect(reads.narrowedResults).toHaveBeenCalledTimes(1);
        expect(client.isFetching()).toBe(0);
      });
      expect(reads.narrowedResults.mock.calls).toEqual([
        [key, { check: "c-refused", results: "none" }],
      ]);
      expect(
        client.getQueryData(
          issueCheckResultsQuery(key, { check: "c-refused", results: "none" }).queryKey
        )
      ).toBeDefined();
      expect(github.mock.calls).toEqual(
        development
          ? [
              ["repos/acme/widgets/pulls/7"],
              ["repos/acme/widgets/commits/abc123/check-runs?per_page=100&page=1"],
              ["repos/acme/widgets/actions/runs?head_sha=abc123&per_page=100&page=1"],
            ]
          : []
      );
    } finally {
      eventsAnswer.resolve([]);
      pullAnswer.resolve(new Response("{}"));
      client.clear();
      reads.restore();
      events.mockRestore();
      handoffs.mockRestore();
      references.mockRestore();
      github.mockRestore();
    }
  });
}
