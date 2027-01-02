import { expect, type Mock, spyOn, test } from "bun:test";
import type { LegionIssueResponse } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { refusal } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueQuery } from "../../api/queries";
import { KEY } from "../decision-card/decision-fixture";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { ANSWER_LINES, DASHBOARD_WORDS, STATE_LINES } from "../issue-page/page-words";
import { AppProviders, stubReads } from "../issue-page/slots/stage-fixtures";
import DashboardTab from "./DashboardTab";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";
import planning from "./fixtures/legion-issue/planning.json";

function openDashboard(page: "new" | "today", legion: LegionIssueResponse = configuredFalse) {
  const issue = issueDetails();
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const stubs = [
    ...stubReads(),
    getIssue,
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    }),
  ];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery(KEY, page === "new").queryKey, issue);
  client.setQueryData(legionIssueQuery(KEY).queryKey, {
    ...legion,
    issue: KEY,
    project: issue.project,
  });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <DashboardTab issueKey={KEY} page={page} />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    client,
    getIssue,
    restore: () => {
      view.unmount();
      client.clear();
      for (const stub of stubs) stub.mockRestore();
    },
    view,
  };
}

test.each(["new", "today"] as const)(
  "on the %s issue page, the Dashboard view reads no issue beside the one the page holds",
  async (page) => {
    const { client, getIssue, restore, view } = openDashboard(page);
    try {
      expect((await view.findByTestId("dashboard-waiting-count")).textContent).toBe("0");
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(getIssue.mock.calls).toEqual([]);
    } finally {
      restore();
    }
  }
);

const TILES = DASHBOARD_WORDS.tiles;

test.each([
  {
    gone: [],
    method: "getIssueDecisions",
    queryKey: ["decisions", KEY],
    said: DASHBOARD_WORDS.waiting_unreadable,
  },
  {
    gone: [TILES.questions],
    method: "listIssueAsks",
    queryKey: ["asks", KEY, "open"],
    said: DASHBOARD_WORDS.waiting_unreadable,
  },
  {
    gone: [TILES.met],
    method: "getIssueCoverage",
    queryKey: ["issue", KEY, "coverage"],
    said: DASHBOARD_WORDS.waiting_unreadable,
  },
  {
    gone: [TILES.met, TILES.passed],
    method: "getIssueResults",
    queryKey: ["issue", KEY, "results"],
    said: STATE_LINES.results_unreadable,
  },
  {
    gone: [],
    method: "listHandoffs",
    queryKey: ["handoffs", KEY],
    said: ANSWER_LINES.handoffs_unreadable,
  },
] as const)(
  "a refused $method says so, $said, and takes the tiles that it feeds: $gone",
  async ({ gone, method, queryKey, said }) => {
    const { client, restore, view } = openDashboard("today", planning);
    const waitingCount = () => view.queryByTestId("dashboard-waiting-count");
    const tiles = () =>
      Object.values(TILES).filter((tile) => view.queryByRole("meter", { name: tile }) !== null);
    try {
      await waitFor(() => expect(waitingCount()).not.toBeNull());
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(view.queryByRole("alert")).toBeNull();
      const before = tiles();
      expect(before).toEqual(Object.values(TILES));

      (api[method] as unknown as Mock<() => Promise<unknown>>).mockRejectedValue(refusal());
      await act(() => client.refetchQueries({ queryKey }));
      expect(view.getAllByRole("alert").map((alert) => alert.textContent)).toEqual([said]);
      expect(waitingCount() === null).toBe(said === DASHBOARD_WORDS.waiting_unreadable);
      expect(before.filter((tile) => !tiles().includes(tile))).toEqual([...gone]);
    } finally {
      restore();
    }
  }
);
