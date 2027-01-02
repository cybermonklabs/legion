import { expect, spyOn, test } from "bun:test";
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
        author: { kind: "person", name: "a.person@example.com" },
      },
      {
        id: "dispatch-2",
        at: "2026-12-31T02:00:00.000Z",
        kind: "ask.opened",
        label: "Which format do we keep?",
        href: null,
        author: { kind: "agent", host: "fixture-host", sessionId: "00a1b2", role: "architect" },
      },
      {
        id: "dispatch-3",
        at: "2026-12-31T03:00:00.000Z",
        kind: "issue.updated",
        label: "in_progress",
        href: null,
        author: null,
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
      {
        issue: issue.key,
        generation: receipt.generation,
        visibilityRevision: "1",
        filter: "all",
      },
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

test("a filter narrows the events at the read, by the words the button shows", async () => {
  const asked: (string | null)[] = [];
  const fetchMock = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://activity.test/");
        const filter = url.searchParams.get("filter");
        asked.push(filter);
        return Response.json({
          receipt,
          markers: {
            rows: events.markers.rows.filter((row) =>
              filter === "comments"
                ? row.kind === "comment.created"
                : filter === "status"
                  ? row.kind.startsWith("issue.")
                  : row.kind.startsWith("ask.")
            ),
            next: null,
          },
        });
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
    const panel = eventsPanel();
    fireEvent.click(panel.getByRole("button", { name: "Asks" }));
    await panel.findByText("Which format do we keep?");
    expect(labels(panel)).toHaveLength(1);
    fireEvent.click(panel.getByRole("button", { name: "Comments by people" }));
    await panel.findByText("The parser drops the last row.");
    expect(labels(panel)).toHaveLength(1);
    // The read holds the first page, so the way back to every event asks for nothing.
    fireEvent.click(panel.getByRole("button", { name: "All" }));
    expect(labels(panel)).toHaveLength(3);
    expect(asked).toEqual(["asks", "comments"]);
  } finally {
    fetchMock.mockRestore();
  }
});
