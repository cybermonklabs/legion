import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { BoundFunctions, queries } from "@testing-library/react";
import type { Receipt, Selection } from "../../../shared/contract";
import type { IssueRow, Markers } from "../../../shared/timeline";
import { registerDom } from "../../test/dom";

const { fireEvent, render, within } = await registerDom("http://activity.test/timeline");
const { Inspector } = await import("../surfaces/timeline/inspector");

const window = { from: "2026-12-31T00:00:00.000Z", to: "2027-01-01T00:00:00.000Z" };
const selection: Selection = { scope: { kind: "roots", roots: ["DEMO-5"] }, window };
const receipt: Receipt = {
  scope: selection.scope,
  window,
  label: "DEMO-5",
  generation: "events-generation",
  publishedAt: window.to,
  refreshError: null,
  coverage: [
    { source: "read model", host: null, through: window.to, state: "complete", detail: null },
  ],
};
const issue: IssueRow = {
  key: "DEMO-5",
  title: "Fix the parser",
  status: "in_progress",
  sessions: 1,
  buckets: [0],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
  marks: [],
};

const events: Markers = {
  receipt,
  markers: {
    rows: [
      {
        id: "dispatch-1",
        at: "2026-12-31T01:00:00.000Z",
        kind: "comment.created",
        label: "The parser drops the last row.",
        href: null,
      },
      {
        id: "dispatch-2",
        at: "2026-12-31T02:00:00.000Z",
        kind: "ask.opened",
        label: "Which format do we keep?",
        href: null,
      },
      {
        id: "dispatch-3",
        at: "2026-12-31T03:00:00.000Z",
        kind: "issue.updated",
        label: "in_progress",
        href: null,
      },
    ],
    next: null,
  },
};

function eventsPanel(pages: Markers[] = [events]): BoundFunctions<typeof queries> {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  });
  client.setQueryData(
    [
      "/api/timeline/markers",
      selection,
      { issue: issue.key, generation: receipt.generation, visibilityRevision: "1" },
    ],
    { pages, pageParams: pages.map(() => null) }
  );
  render(
    <QueryClientProvider client={client}>
      <Inspector
        target={{ kind: "group", group: { kind: "issue", key: issue.key, row: issue } }}
        selection={selection}
        receipt={receipt}
        initialTab="events"
        backLabel="Back to Timeline"
        close={() => undefined}
        headingRef={null}
        reload={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  const page = within(document.body);
  return within(page.getByRole("tabpanel", { name: "Events" }));
}

function labels(panel: BoundFunctions<typeof queries>) {
  return panel
    .getAllByRole("listitem")
    .map((item) => item.textContent?.replace(/\s+/g, " ").trim() ?? "");
}

test("the events of a detail read newest first", () => {
  const panel = eventsPanel();
  const order = labels(panel);
  expect(order[0]).toContain("in_progress");
  expect(order[1]).toContain("Which format do we keep?");
  expect(order[2]).toContain("The parser drops the last row.");
});

test("the events panel says what the read gives and what it does not record", () => {
  const panel = eventsPanel();
  expect(panel.getByText(/oldest events of this window first/i)).toBeDefined();
  expect(panel.getByText(/does not record who/i)).toBeDefined();
});

test.each([
  ["Comments", ["The parser drops the last row."], ["Which format do we keep?", "in_progress"]],
  ["Status changes", ["in_progress"], ["The parser drops the last row."]],
  ["Asks", ["Which format do we keep?"], ["in_progress"]],
] as const)("the %s filter keeps only those events", (name, kept, hidden) => {
  const panel = eventsPanel();
  fireEvent.click(panel.getByRole("button", { name }));
  const shown = labels(panel).join(" | ");
  for (const text of kept) expect(shown).toContain(text);
  for (const text of hidden) expect(shown).not.toContain(text);
  expect(panel.getByText(/3 events read/i)).toBeDefined();
});

test("the filters can be cleared again", () => {
  const panel = eventsPanel();
  fireEvent.click(panel.getByRole("button", { name: "Asks" }));
  expect(labels(panel)).toHaveLength(1);
  fireEvent.click(panel.getByRole("button", { name: "Asks" }));
  expect(labels(panel)).toHaveLength(3);
});
