import { expect, spyOn, test } from "bun:test";
import type { DecisionEntry, IssueDetails, ReferenceTarget } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import { useStatementExcerpts } from "../decision-card/useStatementExcerpts";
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

const target = (ref: string): ReferenceTarget => ({
  gone: false,
  kind: "issue",
  name: `Name of ${ref}`,
  ref,
  status: "in_progress",
});

const first = "dispatch://ACME-9";
const added = "dispatch://ACME-10";
const shapedBy = (...refs: readonly string[]) =>
  [
    { shaped: refs.map((ref) => ({ kind: "shapes", to: { block_id: "r1", ref } })) },
  ] as unknown as readonly Pick<DecisionEntry, "shaped">[];

for (const { keeps, later, name } of [
  { keeps: true, later: noAnswer, name: "gets no answer" },
  { keeps: false, later: refusal, name: "is refused" },
]) {
  test(`names that were read ${keeps ? "stay" : "go"} when a reference joins them and the read of the longer list ${name}`, async () => {
    const issue = structuredClone(issueBody) as unknown as IssueDetails;
    const read = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
      targets: refs.map(target),
    }));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const view = renderHook(
      ({ references, shaped }) => ({
        dashboard: useDashboardNames(issue, { references, settled: true, texts: [] }),
        statements: useStatementExcerpts(shaped),
      }),
      { initialProps: { references: [first], shaped: shapedBy(first) }, wrapper }
    );
    const named = () => ({
      dashboard: [...view.result.current.dashboard.published.readings.keys()],
      statement: view.result.current.statements.statementOf(first).text,
    });
    try {
      await waitFor(() =>
        expect(named()).toEqual({ dashboard: [first], statement: `Name of ${first}` })
      );
      read.mockRejectedValue(later());
      view.rerender({ references: [first, added], shaped: shapedBy(first, added) });
      await waitFor(() => expect(view.result.current.statements.failure).toBeDefined());
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(named()).toEqual(
        keeps
          ? { dashboard: [first], statement: `Name of ${first}` }
          : { dashboard: [], statement: undefined }
      );
    } finally {
      view.unmount();
      read.mockRestore();
    }
  });
}
