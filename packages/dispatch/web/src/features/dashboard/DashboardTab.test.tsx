import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueQuery } from "../../api/queries";
import { KEY } from "../decision-card/decision-fixture";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { AppProviders, stubReads } from "../issue-page/slots/stage-fixtures";
import DashboardTab from "./DashboardTab";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";

test.each([
  { full: true, page: "new" },
  { full: false, page: "today" },
] as const)(
  "on the $page issue page, the Dashboard view reads no issue beside the one the page holds",
  async ({ full, page }) => {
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
    client.setQueryData(issueQuery(KEY, full).queryKey, issue);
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
    try {
      expect((await view.findByTestId("dashboard-waiting-count")).textContent).toBe("0");
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(getIssue.mock.calls).toEqual([]);
    } finally {
      view.unmount();
      client.clear();
      for (const stub of stubs) stub.mockRestore();
    }
  }
);
