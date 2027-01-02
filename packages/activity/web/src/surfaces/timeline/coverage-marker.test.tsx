import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  type Receipt,
  type Selection,
  sessionsBeingAddedSource,
} from "../../../../shared/contract";
import { sessionMembershipProofSource, type Timeline } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const { render, waitFor, within } = await registerDom(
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

const approximate: Receipt["coverage"][number] = {
  source: "approximate session rows",
  host: null,
  through: null,
  state: "partial",
  detail: "On fixture-host, 1 session uses times clipped to the cut: fixture-session.",
};
const unknown: Receipt["coverage"][number] = {
  source: "sessions unknown at the cut",
  host: null,
  through: null,
  state: "unknown",
  detail: "On fixture-host, the span at the cut is unknown for 1 session: fixture-session.",
};

const unprovedMembership = {
  source: sessionMembershipProofSource,
  host: null,
  through: null,
  state: "unknown",
  detail: "The source could not confirm all session links for this window.",
} satisfies Receipt["coverage"][number];

// A refresh that proves which issues and sessions belong to the selection writes these receipts
// complete. Without them the page cannot tell a recorded 0 sessions from an unverified one
// (`issueCoverageGap`, `sessionMembershipGapReason`).
const selectionProved = ["issue snapshots", "issue links", "memberships"].map(
  (source): Receipt["coverage"][number] => ({ ...complete, source })
);

function page(coverage: readonly Receipt["coverage"][number][]): Timeline {
  const membershipReady = !coverage.includes(unprovedMembership);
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
      sessions: membershipReady ? 0 : null,
      timeByState: membershipReady ? {} : null,
      timeByPart: membershipReady
        ? {
            work: 0,
            waiting: 0,
            stalled: 0,
            interrupted: 0,
            outsideClassifier: 0,
            residualGap: 0,
            unknown: 0,
          }
        : null,
      partialWorkSessions: membershipReady ? 0 : null,
      activityThrough: membershipReady ? window.to : null,
    },
    bucketMs: 3_600_000,
    density: [],
    issues: { rows: [], next: null },
  };
}

// Fails if a refresh that holds new members back leaves the page's coverage marker unchanged: the
// page's totals then miss those sessions' work, and no row of the page says so.
test.each([
  {
    name: "with sessions still being added",
    coverage: [complete, beingAdded],
    marker: true,
    sessionCoverage: false,
  },
  {
    name: "with an approximate session span",
    coverage: [complete, approximate],
    marker: true,
    sessionCoverage: true,
  },
  {
    name: "with an unknown session span",
    coverage: [complete, unknown],
    marker: true,
    sessionCoverage: true,
  },
  {
    name: "with unproved membership",
    coverage: [complete, unprovedMembership],
    marker: true,
    sessionCoverage: false,
  },
  {
    name: "with every source complete",
    coverage: [complete, ...selectionProved],
    marker: false,
    sessionCoverage: false,
  },
])("the Timeline coverage marker $name", async ({ coverage, marker, sessionCoverage }) => {
  const fetchSpy = spyOn(globalThis, "fetch").mockResolvedValue(Response.json(page(coverage)));
  try {
    const { container, queryByRole, getByText } = render(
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
    const link = queryByRole("button", { name: "Session coverage" });
    if (sessionCoverage) {
      expect(link?.closest(".scope-summary")).not.toBeNull();
      link?.click();
      expect(container.querySelector<HTMLDetailsElement>("#timeline-coverage")?.open).toBe(true);
    } else {
      expect(link).toBeNull();
    }
    if (coverage.includes(unknown)) {
      expect(getByText("Session count unknown")).toBeDefined();
      expect(getByText("Active effort: Unknown")).toBeDefined();
      expect(getByText("Classified waiting: Unknown")).toBeDefined();
    }
    if (coverage.includes(unprovedMembership) || !marker) {
      const summary =
        container.querySelector<HTMLElement>(".scope-summary") ?? expect.unreachable();
      const count = within(summary);
      const zeroSessions = /^0\s+.*\bsessions?\b/i;
      if (coverage.includes(unprovedMembership)) {
        // The held count reads as unknown, and the server's reason follows it after " · ".
        const reason = count.getByText(unprovedMembership.detail, { exact: false });
        expect<HTMLElement | null>(count.getByText(/^session count unknown$/i)).toBe(
          reason.parentElement
        );
        expect(count.queryByText(zeroSessions)).toBeNull();
      } else {
        expect(count.queryByText(zeroSessions)).not.toBeNull();
        expect(count.queryByText(unprovedMembership.detail)).toBeNull();
      }
    }
    expect(container.querySelector(".coverage-detail")?.textContent).toContain(
      coverage.at(-1)?.detail ?? "read model"
    );
  } finally {
    fetchSpy.mockRestore();
  }
});
