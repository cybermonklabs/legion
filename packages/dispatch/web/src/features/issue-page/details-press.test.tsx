import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { api } from "../../api/client";
import { issueStepsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { IssueSteps } from "../../api/types";
import { DESKTOP_WIDTH, issue, stubViewport } from "../margin/margin-fixture";
import { buildIssuePath } from "../refs/page-routes";
import { useCatchUp } from "../steps/StepsTab";
import { DetailsDrawerShell, detailsDrawerClient } from "./details-drawer-fixture";
import { useDetailsPress } from "./details-reads";
import { IssueIdentityRow } from "./IssueIdentityRow";
import { useMarginDrawer } from "./margin-slot";
import { briefIssue, spyTreeReads } from "./view-reads-fixtures";

const PAGE_ISSUE = briefIssue(issue);
const NO_STEPS: IssueSteps = { issue: issue.key, tasks: [] };

/** The new page's Details control, starting the reads of Details as `IssueHeader` hands them to
 *  it (`useDetailsPress`). */
function DetailsControl(): ReactNode {
  const onOpenDetails = useDetailsPress(PAGE_ISSUE);
  return (
    <IssueIdentityRow
      actions={[]}
      issueKey={issue.key}
      onOpenDetails={onOpenDetails}
      parent={null}
      project={issue.project}
    />
  );
}

/** The history's read of the issue's runs and its catch-up, which follows Details' open, as
 *  `IssueHistory` holds them: an observer that never fetches, and `useCatchUp`. */
function HistoryRuns(): null {
  useQuery({ ...issueStepsQuery(issue.key), enabled: false, retry: false });
  useCatchUp(issue.key, useMarginDrawer()?.open === true);
  return null;
}

test("Details closed before its history draws reads no runs on a later refresh, and an open after it hands one read to the catch-up", async () => {
  await onFakeClock(async () => {
    const restoreViewport = stubViewport(DESKTOP_WIDTH);
    const fetchedAt: number[] = [];
    const listSteps = spyOn(api, "listSteps").mockImplementation(async () => {
      fetchedAt.push(Date.now());
      return NO_STEPS;
    });
    const reads = spyTreeReads();
    const events = spyOn(api, "getIssueEvents").mockResolvedValue([]);
    const handoffs = spyOn(api, "listHandoffs").mockResolvedValue([]);
    const references = spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({
        id: issue.key,
        issue_key: issue.key,
        kind: "issue",
        ref: `dispatch://${issue.key}`,
      }),
    });
    const client = detailsDrawerClient();
    const page = (history: boolean) => (
      <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
        <QueryClientProvider client={client}>
          <DetailsDrawerShell>
            <DetailsControl />
            {history ? <HistoryRuns /> : null}
          </DetailsDrawerShell>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const view = render(page(false));
    const user = userOnFakeClock();
    try {
      const details = await screen.findByTestId("desktop-margin-shell");
      const control = screen.getByTestId("issue-details-control");
      await user.click(control);
      expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
      expect(listSteps).toHaveBeenCalledTimes(1);
      await user.keyboard("{Escape}");
      expect(details.hasAttribute("hidden"), "Escape left Details open").toBe(true);
      await tick(2_000);
      refreshQueries(client, [{ exact: true, queryKey: issueStepsQuery(issue.key).queryKey }]);
      await tick(5_000, 1_000);
      expect(listSteps, "a refresh after Details closed read the runs").toHaveBeenCalledTimes(1);

      await user.click(control);
      expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
      expect(listSteps).toHaveBeenCalledTimes(2);
      const drawnAt = Date.now();
      view.rerender(page(true));
      await tick(600_000, 1_000);
      expect(fetchedAt.slice(2).map((at) => at - drawnAt)).toEqual([
        2_000, 5_000, 15_000, 45_000, 120_000, 300_000,
      ]);
    } finally {
      view.unmount();
      client.clear();
      reads.restore();
      events.mockRestore();
      handoffs.mockRestore();
      references.mockRestore();
      listSteps.mockRestore();
      restoreViewport();
    }
  });
});
