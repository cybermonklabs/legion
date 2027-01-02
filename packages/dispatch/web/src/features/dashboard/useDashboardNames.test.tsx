import { expect, spyOn, test } from "bun:test";
import type { IssueDetails, ReferenceTarget } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { api } from "../../api/client";
import type { IssueDecisions } from "../../api/node-list";
import { ReferenceNamesProvider, useKnownReferences } from "../refs/reference-names";
import decisionsBody from "./fixtures/decisions.json";
import issueBody from "./fixtures/issue.json";
import { type DashboardNameSources, useDashboardNames } from "./useDashboardNames";

test("Dashboard publishes each issue it names with the status its batched read answered", async () => {
  const issue = structuredClone(issueBody) as unknown as IssueDetails;
  const cited = "dispatch://ACME-9";
  const sources: DashboardNameSources = {
    decisions: undefined,
    references: [cited],
    settled: true,
    texts: [],
  };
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

test("an answered question that Dashboard names is pointed to by its words past the first line", async () => {
  const issue = structuredClone(issueBody) as unknown as IssueDetails;
  const answered = (decisionsBody as IssueDecisions).entries.find(
    (entry) => entry.answer_state === "answered"
  );
  if (answered === undefined) throw new Error("the captured decisions hold no answered question");
  const cited = answered.ref;
  const sources: DashboardNameSources = {
    decisions: {
      entries: [{ ...answered, question: "Which store?\n\nThe **cold** rows need one." }],
    },
    references: [cited],
    settled: true,
    texts: [],
  };
  const read = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map(
      (ref): ReferenceTarget => ({ gone: false, kind: "ask", name: "Which store?", ref })
    ),
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    const view = renderHook(
      () => {
        useDashboardNames(issue, sources);
        return useKnownReferences().pointers.get(cited);
      },
      { wrapper }
    );
    await waitFor(() => expect(view.result.current).toBe("Which store? The cold rows need one."));
    view.unmount();
  } finally {
    read.mockRestore();
  }
});
