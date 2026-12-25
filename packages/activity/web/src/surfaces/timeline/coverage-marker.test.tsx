import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  type Receipt,
  type Selection,
  sessionsBeingAddedSource,
} from "../../../../shared/contract";
import type { Timeline } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const { render, waitFor } = await registerDom(
  "http://activity.test/timeline?project=TEST&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z"
);
// React DOM and the page must load after the DOM registration.
const { default: timeline } = await import("./index");

const window = { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" };
const selection: Selection = { scope: { kind: "project", project: "TEST" }, window };
const complete: Receipt["coverage"][number] = {
  source: "read model",
  host: null,
  through: window.to,
  state: "complete",
  detail: null,
};
// The writer's line for the sessions a capped refresh holds back: no host, partial, and its own
// count. See `waitingMembersDetail` in `server/model/index.ts`.
const beingAdded: Receipt["coverage"][number] = {
  source: sessionsBeingAddedSource,
  host: null,
  through: null,
  state: "partial",
  detail:
    "3,000 sessions that got an issue are being added, 3,000 in each refresh; the page counts their work from the refresh that adds them.",
};

function page(coverage: readonly Receipt["coverage"][number][]): Timeline {
  return {
    receipt: {
      scope: selection.scope,
      window,
      label: "TEST",
      generation: "marker-generation",
      publishedAt: "2025-01-02T00:00:00.000Z",
      refreshError: null,
      coverage: [...coverage],
    },
    totals: {
      issues: 0,
      sessions: 0,
      timeByState: {},
      timeByPart: {
        work: 0,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      partialWorkSessions: 0,
      activityThrough: window.to,
    },
    bucketMs: 3_600_000,
    density: [],
    issues: { rows: [], next: null },
  };
}

// Fails if a refresh that holds new members back leaves the page's coverage marker unchanged: the
// page's totals then miss those sessions' work, and no row of the page says so.
test.each([
  { name: "with sessions still being added", coverage: [complete, beingAdded], marker: true },
  { name: "with every source complete", coverage: [complete], marker: false },
])("the Timeline coverage marker $name", async ({ coverage, marker }) => {
  const fetchSpy = spyOn(globalThis, "fetch").mockResolvedValue(Response.json(page(coverage)));
  try {
    const { container } = render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <timeline.Component
          selection={selection}
          setSelection={() => {}}
          onWindowRead={() => {}}
          queryParameters={new URLSearchParams()}
          setQueryParameters={() => {}}
          ask={() => {}}
        />
      </QueryClientProvider>
    );
    await waitFor(() => expect(container.querySelector(".coverage-toggle")).not.toBeNull());
    const toggle = container.querySelector(".coverage-toggle");
    expect(toggle?.textContent).toBe(marker ? "Partial coverage" : "Source coverage");
    expect(toggle?.getAttribute("data-incomplete")).toBe(marker ? "true" : null);
    // The panel names how many sessions are being added, and how many each refresh adds.
    expect(container.querySelector(".coverage-detail")?.textContent).toContain(
      marker ? (beingAdded.detail ?? "") : "read model"
    );
  } finally {
    fetchSpy.mockRestore();
  }
});
