import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { seededIssue } from "../../__tests__/fake-answers/dashboard-seed";
import { api } from "../../api/client";
import type { IssueDetails, ReferenceTarget } from "../../api/types";
import { pageOf } from "../refs/reference-fixture";
import { type DashboardNameSources, useDashboardNames } from "./useDashboardNames";

// Dashboard publishes each issue its batched read names with the status the read answered for it,
// by the page's one rule (`targetNaming`), so a `RowText` drawn on Dashboard - its waiting list,
// its row text, its thread items - draws a reference to the issue as the status mark and the key
// rather than as its writer's words.
test("Dashboard publishes each issue it names with the status its batched read answered", async () => {
  const issue = structuredClone(seededIssue()) as IssueDetails;
  const cited = "dispatch://ACME-9";
  // One set of sources for every render, so the read is asked for one set.
  const sources: DashboardNameSources = { references: [cited], settled: true, texts: [] };
  const read = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    pageOf(
      refs.map(
        (ref): ReferenceTarget => ({
          gone: false,
          kind: "issue",
          name: "Another issue",
          ref,
          status: "in_progress",
        })
      )
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook(() => useDashboardNames(issue, sources), { wrapper });
    // The read has answered: the issue is named.
    await waitFor(() =>
      expect([...view.result.current.published.readings.keys()]).toEqual([cited])
    );
    expect([...view.result.current.published.statuses]).toEqual([[cited, "in_progress"]]);
    view.unmount();
  } finally {
    read.mockRestore();
  }
});
