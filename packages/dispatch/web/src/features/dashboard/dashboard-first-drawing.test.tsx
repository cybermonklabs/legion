import { expect, spyOn, test } from "bun:test";
import type { MyRepliesResponse } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueQuery } from "../../api/queries";
import { KEY } from "../decision-card/decision-fixture";
import { issueDetails } from "../issue-page/issue-read-fixtures";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { AppProviders, stubReads } from "../issue-page/slots/stage-fixtures";
import DashboardTab from "./DashboardTab";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";

const NO_REPLIES: MyRepliesResponse = {
  as_of: "2026-10-12T00:00:00Z",
  limit: 0,
  offset: 0,
  rows: [],
  total: 0,
};

test("Dashboard draws Progress with the waiting list, not before it, so the list never pushes Progress down", async () => {
  const issue = issueDetails();
  const replies = Promise.withResolvers<MyRepliesResponse>();
  const stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockReturnValue(replies.promise),
  ];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery(KEY, true).queryKey, issue);
  client.setQueryData(legionIssueQuery(KEY).queryKey, {
    ...configuredFalse,
    issue: KEY,
    project: issue.project,
  });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <DashboardTab issueKey={KEY} page="new" />
      </AppProviders>
    </MemoryRouter>
  );
  const progress = () =>
    view.container.querySelector(`section[aria-label="${DASHBOARD_WORDS.parts.progress}"]`);
  try {
    await waitFor(() => expect(client.isFetching()).toBe(1));
    expect(view.queryByTestId("dashboard-waiting-count")).toBeNull();
    expect(progress()).toBeNull();

    await act(async () => replies.resolve(NO_REPLIES));
    expect((await view.findByTestId("dashboard-waiting-count")).textContent).toBe("0");
    expect(progress()).not.toBeNull();
  } finally {
    view.unmount();
    client.clear();
    for (const stub of stubs) stub.mockRestore();
  }
});
