import { afterEach, expect, spyOn, test } from "bun:test";
import type { Agent, IssueSummary } from "@legion/contracts";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { issueSummary } from "../../__tests__/issue-picks";
import { answerRegistry } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { projectIssuesQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { runningAgent } from "../credentials/agent-fixture";
import { useAgentRegistry } from "../refs/agent-registry";
import { claimHolders } from "./issue-filters";
import { useIssueListClaimRoster } from "./issue-list-claim-roster";
import { issuePageOf } from "./issue-page-fixture";

const stops: (() => void)[] = [];

afterEach(() => {
  for (const stop of stops.splice(0).reverse()) stop();
});

const claimedRow = (number: number, holder: string, state: string): IssueSummary => ({
  ...issueSummary,
  claim: {
    actor: { id: holder, kind: "session" },
    at: "2026-09-09T00:00:00Z",
  } as IssueSummary["claim"],
  claim_liveness: { holder_state: state, last_seen: null, takeable_at: null },
  key: `CORE-${number}`,
});

test("an agent that ends has its claimed rows read again, once, though no issue event came", async () => {
  let agents: Agent[] = [
    runningAgent({ session_id: "planner" }),
    runningAgent({ session_id: "reviewer" }),
  ];
  let server = [
    claimedRow(1, "planner", "live"),
    claimedRow(2, "reviewer", "live"),
    { ...issueSummary, key: "CORE-3" },
  ];
  const registry = answerRegistry(() => agents);
  const listIssues = spyOn(api, "listIssues").mockImplementation(async () => server);
  const listIssuePage = spyOn(api, "listIssuePage").mockImplementation(async (query) =>
    issuePageOf(server, query)
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  stops.push(
    () => registry.listAgents.mockRestore(),
    () => registry.listAgentStates.mockRestore(),
    () => listIssues.mockRestore(),
    () => listIssuePage.mockRestore(),
    () => client.clear()
  );
  const list = projectIssuesQuery("CORE", []);
  const view = renderHook(
    () => {
      const { data = [] } = useQuery(list);
      const registry = useAgentRegistry({ sessions: claimHolders(data) });
      useIssueListClaimRoster(list.queryKey, data, registry);
      return data;
    },
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  stops.push(() => view.unmount());
  await waitFor(() => expect(registry.listAgentStates).toHaveBeenCalled());
  await waitFor(() => expect(view.result.current).toHaveLength(3));
  expect(listIssuePage).not.toHaveBeenCalled();

  agents = agents.filter(({ session_id: session }) => session !== "planner");
  server = server.map((row) => (row.key === "CORE-1" ? claimedRow(1, "planner", "gone") : row));
  const pollAgain = () =>
    act(async () => {
      await client.refetchQueries({ queryKey: ["agent-states"] });
    });
  await pollAgain();
  await waitFor(() => expect(view.result.current[0]?.claim_liveness?.holder_state).toBe("gone"), {
    timeout: 5_000,
  });
  await pollAgain();

  expect(listIssuePage.mock.calls.map(([query]) => query.key)).toEqual([["CORE-1"]]);
  expect(listIssues).toHaveBeenCalledTimes(1);
});
