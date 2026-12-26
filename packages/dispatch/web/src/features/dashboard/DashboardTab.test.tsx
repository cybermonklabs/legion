import { describe, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import { legionIssueQuery } from "../../api/legion-issue";
import {
  handoffsQuery,
  issueCoverageQuery,
  issueOpenAsksQuery,
  issueQuery,
  referenceTargetsQuery,
  standingResultsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type {
  IssueCheckResults,
  IssueCoverage,
  IssueDetails,
  MyRepliesResponse,
} from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { decisionsRead } from "../issue-page/decisions-filter/decisions-fixtures";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import DashboardTab from "./DashboardTab";
import coverageBody from "./fixtures/coverage.json";
import issueBody from "./fixtures/issue.json";
import legionBody from "./fixtures/legion-issue/configured-false.json";
import repliesBody from "./fixtures/my-replies.json";
import resultsBody from "./fixtures/results.json";
import { dashboardRepliesQuery } from "./useWaitingItems";
import type { DashboardPage } from "./WaitingList";

const KEY = "ACME-1";

function drawDashboard(page: DashboardPage) {
  const captured = structuredClone(issueBody) as unknown as IssueDetails;
  const issue: IssueDetails = {
    ...captured,
    artifacts: (captured.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval:
        artifact.approval === undefined
          ? undefined
          : { ...artifact.approval, carries_version: null },
    })),
    open_asks: [],
  };
  const requests: string[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}`, ({ request }) => {
      const url = new URL(request.url);
      requests.push(`${request.method} ${url.pathname}${url.search}`);
      return Response.json(issue);
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery(KEY, true).queryKey, issue);
  client.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  client.setQueryData(handoffsQuery(KEY).queryKey, []);
  client.setQueryData(issueOpenAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueDecisionsQuery(KEY, true).queryKey, decisionsRead([]));
  client.setQueryData(issueCoverageQuery(KEY, false).queryKey, {
    ...(coverageBody as unknown as IssueCoverage),
    requirements: [],
  });
  client.setQueryData(standingResultsQuery(KEY, false).queryKey, {
    ...(resultsBody as unknown as IssueCheckResults),
    checks: [],
  });
  client.setQueryData(dashboardRepliesQuery(KEY).queryKey, {
    ...(repliesBody as unknown as MyRepliesResponse),
    rows: [],
    total: 0,
  });
  client.setQueryData(
    referenceTargetsQuery((issue.children ?? []).map((child) => `dispatch://${child.key}`))
      .queryKey,
    { targets: [] }
  );
  client.setQueryData(legionIssueQuery(KEY).queryKey, legionBody);
  const address = `/issues/${KEY}/dashboard${page === "new" ? "?issue_page=new" : ""}`;
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <DashboardTab issueKey={KEY} page={page} />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    client,
    requests,
    unmount: () => {
      view.unmount();
      client.clear();
    },
  };
}

async function expectDashboardDrawn(client: QueryClient): Promise<void> {
  await waitFor(() =>
    expect(screen.getByTestId("dashboard-waiting-count")).toHaveTextContent("1")
  );
  const stale = screen.getByTestId(
    "dashboard-item-stale-cb7db029-25f3-403f-bc93-fceb1c93d52d"
  );
  expect(within(stale).getByRole("button", { name: "Approve v2" })).toBeVisible();
  const children = screen.getByRole("meter", { name: "Children done" });
  expect(children).toHaveAttribute("aria-valuenow", "3");
  expect(children).toHaveAttribute("aria-valuemax", "7");
  await afterFrameAndTasks();
  await waitFor(() => expect(client.isFetching()).toBe(0));
}

describe("Dashboard cache split", () => {
  test("the new page reuses the full issue read for progress and waiting items without another issue request", async () => {
    const drawn = drawDashboard("new");
    try {
      await expectDashboardDrawn(drawn.client);
      expect(
        drawn.requests,
        "opening Dashboard split the full issue cache with another issue read"
      ).toEqual([]);
    } finally {
      drawn.unmount();
    }
  });

  test("today's page still requests the compact issue even when a full issue is cached", async () => {
    const drawn = drawDashboard("today");
    try {
      await expectDashboardDrawn(drawn.client);
      expect(drawn.requests).toEqual([
        "GET /api/v1/issues/ACME-1?artifacts=documents&versions=latest",
      ]);
    } finally {
      drawn.unmount();
    }
  });
});
