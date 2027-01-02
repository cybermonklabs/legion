import { expect, spyOn, test } from "bun:test";
import type { IssueDetails, ReferenceTarget } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { api } from "../../api/client";
import issueBody from "./fixtures/issue.json";
import { type DashboardNameSources, useDashboardNames } from "./useDashboardNames";

test("Dashboard publishes each issue it names with the status its batched read answered", async () => {
  const issue = structuredClone(issueBody) as unknown as IssueDetails;
  const cited = "dispatch://ACME-9";
  const sources: DashboardNameSources = { references: [cited], settled: true, texts: [] };
  const read = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map(
      (ref): ReferenceTarget => ({
        gone: false,
        kind: "issue",
        name: "Another issue",
        ref,
        status: "in_progress",
      })
    ),
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook(() => useDashboardNames(issue, sources), { wrapper });
    await waitFor(() =>
      expect([...view.result.current.published.readings.keys()]).toEqual([cited])
    );
    expect([...view.result.current.published.statuses]).toEqual([[cited, "in_progress"]]);
    view.unmount();
  } finally {
    read.mockRestore();
  }
});

test("Dashboard reads the names only of the references its settled texts cite, and keeps them while new texts settle", async () => {
  const issue = structuredClone(issueBody) as unknown as IssueDetails;
  const [first, second] = ["dispatch://ACME-8", "dispatch://ACME-9"];
  const read = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map(
      (ref): ReferenceTarget => ({
        gone: false,
        kind: "issue",
        name: "Another issue",
        ref,
        status: "in_progress",
      })
    ),
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  try {
    const view = renderHook((sources: DashboardNameSources) => useDashboardNames(issue, sources), {
      initialProps: { references: [first], settled: false, texts: [] },
      wrapper,
    });
    expect(read).not.toHaveBeenCalled();
    view.rerender({ references: [first], settled: true, texts: [] });
    await waitFor(() =>
      expect([...view.result.current.published.readings.keys()]).toEqual([first])
    );
    view.rerender({ references: [first, second], settled: false, texts: [] });
    expect([...view.result.current.published.asked]).toEqual([first, second]);
    expect([...view.result.current.published.readings.keys()]).toEqual([first]);
    view.rerender({ references: [first, second], settled: false, texts: [] });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(read.mock.calls).toEqual([[[first]]]);
    view.rerender({ references: [first, second], settled: true, texts: [] });
    await waitFor(() =>
      expect([...view.result.current.published.readings.keys()]).toEqual([first, second])
    );
    expect(read.mock.calls).toEqual([[[first]], [[first, second]]]);
    view.unmount();
  } finally {
    read.mockRestore();
  }
});
