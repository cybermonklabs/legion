import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { type RenderResult, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueQuery, standingResultsQuery } from "../../api/queries";
import { KEY } from "../decision-card/decision-fixture";
import { issueDetails } from "../issue-page/issue-read-fixtures";
import { AppProviders, stubReads } from "../issue-page/slots/stage-fixtures";
import DashboardTab from "./DashboardTab";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";

const PAGES = [
  { full: true, page: "new" },
  { full: false, page: "today" },
] as const;

async function withDashboard(
  { full, page }: (typeof PAGES)[number],
  check: (view: RenderResult, issueReads: readonly unknown[]) => void,
  seed: (client: QueryClient) => void = () => {}
): Promise<void> {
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
  seed(client);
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
    check(view, getIssue.mock.calls);
  } finally {
    view.unmount();
    client.clear();
    for (const stub of stubs) stub.mockRestore();
  }
}

test.each([...PAGES])(
  "on the $page issue page, the Dashboard view reads no issue beside the one the page holds",
  (page) =>
    withDashboard(page, (_view, issueReads) => {
      expect(issueReads).toEqual([]);
    })
);

test.each([...PAGES])(
  "on the $page issue page, Dashboard's root carries the mark of the new page's Dashboard only there",
  (page) =>
    withDashboard(page, (view) => {
      expect(view.container.querySelectorAll("[data-dashboard]")).toHaveLength(
        page.page === "new" ? 1 : 0
      );
    })
);

test.each([
  { ago: 0, reads: 0 },
  { ago: 60_000, reads: 1 },
])(
  "opened $ago ms after the checks' results were read, the Dashboard view reads them $reads times",
  async ({ ago, reads }) => {
    await withDashboard(
      PAGES[0],
      () => {
        expect(api.getIssueResults).toHaveBeenCalledTimes(reads);
      },
      (client) => {
        client.setQueryData(
          standingResultsQuery(KEY, false).queryKey,
          { checks: [], issue: KEY, verification_artifact_id: "" },
          { updatedAt: Date.now() - ago }
        );
      }
    );
  }
);
