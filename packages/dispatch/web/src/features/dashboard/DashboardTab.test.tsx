import { expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { refusal } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueQuery } from "../../api/queries";
import { KEY } from "../decision-card/decision-fixture";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { AppProviders, stubReads } from "../issue-page/slots/stage-fixtures";
import DashboardTab from "./DashboardTab";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";

function openDashboard(page: "new" | "today") {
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
    ...configuredFalse,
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

test.each([
  { counts: "stand", method: "getIssueDecisions", queryKey: ["decisions", KEY] },
  { counts: "go", method: "getIssueCoverage", queryKey: ["issue", KEY, "coverage"] },
] as const)(
  "a refused $method puts an error in the place of what waits on the reader, and the counts $counts",
  async ({ counts, method, queryKey }) => {
    const { client, restore, view } = openDashboard("today");
    try {
      await view.findByTestId("dashboard-waiting-count");
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(view.queryByRole("alert")).toBeNull();
      expect(view.queryByText(DASHBOARD_WORDS.parts.progress)).not.toBeNull();

      (api[method] as unknown as Mock<() => Promise<unknown>>).mockRejectedValue(refusal());
      await act(() => client.refetchQueries({ queryKey }));
      expect(view.getByRole("alert").textContent).toBe(DASHBOARD_WORDS.waiting_unreadable);
      expect(view.queryByTestId("dashboard-waiting-count")).toBeNull();
      expect(view.queryByText(DASHBOARD_WORDS.parts.progress) !== null).toBe(counts === "stand");
    } finally {
      restore();
    }
  }
);
