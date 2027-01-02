import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type ComponentProps, createElement, type ReactElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import {
  type Receipt,
  workComparisonSource,
  workRemeasurementSource,
} from "../../../../shared/contract";
import { Inspector, type Target } from "./inspector";
import {
  ActiveEffort,
  activeEffortLabel,
  cellCount,
  cellHours,
  classifiedWaitingLabel,
  measured,
  measuredThroughLabel,
  roundedHoursTitle,
  rowEffortLabel,
  timelineCoverage,
  workCoverageLabel,
} from "./present";

// The inspector starts its session's transcript read through the page's query client.
const render = (element: ReactElement) =>
  renderToStaticMarkup(createElement(QueryClientProvider, { client: new QueryClient() }, element));

test("active effort uses grouped work rather than summing all measured time", () => {
  const parts = {
    work: 10_800_000,
    waiting: 10_800_000,
    stalled: 3_600_000,
    interrupted: 3_600_000,
    outsideClassifier: 3_600_000,
    residualGap: 0,
    unknown: 0,
  };
  const states = {
    model: 3_600_000,
    tool_work: 7_200_000,
    message_wait: 3_600_000,
    poll_loop: 3_600_000,
    parked: 3_600_000,
    stalled: 3_600_000,
    interrupted: 3_600_000,
    outside_classifier: 3_600_000,
  };
  expect(activeEffortLabel(parts, 0)).toBe("3 h");
  expect(measured(states)).toBe(32_400_000);
});

test("partial work preserves positive effort but does not turn missing time into zero", () => {
  const parts = {
    work: 0,
    waiting: 0,
    stalled: 3_600_000,
    interrupted: 0,
    outsideClassifier: 0,
    residualGap: 0,
    unknown: 0,
  };
  expect(activeEffortLabel({ ...parts, work: 3_600_000 }, 1)).toBe("1 h recorded");
  expect(activeEffortLabel(parts, 1)).toBe("Unknown");
  expect(activeEffortLabel(null, 0)).toBe("Unknown");
  expect(activeEffortLabel(parts, 0)).toBe("0 h");
  expect(activeEffortLabel({ ...parts, unknown: 3_600_000 }, 0)).toBe("Unknown");
  expect(activeEffortLabel({ ...parts, unknown: 3_600_000, work: 3_600_000 }, 0)).toBe(
    "1 h recorded"
  );
  expect(workCoverageLabel(1, 2)).toBe("1 of 2 sessions with incomplete work coverage");
  expect(workCoverageLabel(1, 1)).toBe("1 session with incomplete work coverage");
  expect(workCoverageLabel(0, 2)).toBeNull();
});

test("the import's lag is one fact for the page, stated only when the window ends after it", () => {
  const to = "2026-01-01T03:00:00.000Z";
  expect(measuredThroughLabel("2026-01-01T02:30:00.000Z", to)).toBe(
    "measured through 1 Jan, 02:30 UTC"
  );
  expect(measuredThroughLabel(to, to)).toBeNull();
  expect(measuredThroughLabel(null, to)).toBeNull();
});

test("a row's effort says Unknown, not zero hours, when its work is not fully measured", () => {
  const parts = {
    work: 0,
    waiting: 0,
    stalled: 3_600_000,
    interrupted: 0,
    outsideClassifier: 0,
    residualGap: 0,
    unknown: 0,
  };
  expect(rowEffortLabel(parts, 1)).toBe("Unknown");
  expect(rowEffortLabel({ ...parts, unknown: 3_600_000 }, 0)).toBe("Unknown");
  expect(rowEffortLabel(null, 0)).toBe("Unknown");
  // Zero is shown only when every session's work was measured.
  expect(rowEffortLabel(parts, 0)).toBe("0 h");
  // The row's coverage line already says the time is partial, so the hours stand alone.
  expect(rowEffortLabel({ ...parts, work: 3_600_000 }, 1)).toBe("1 h");
});

test("a narrow cell shows whole hours from 100 h and compact counts from 1,000", () => {
  expect([99.94, 100, 3_584.6, 35_846.3].map((h) => cellHours(h * 3_600_000))).toEqual([
    "99.9 h",
    "100 h",
    "3,585 h",
    "35,846 h",
  ]);
  expect(roundedHoursTitle(3_584.6 * 3_600_000)).toBe("3,584.6 h");
  expect(roundedHoursTitle(15.7 * 3_600_000)).toBeUndefined();
  expect([cellCount(1, 2), cellCount(1, 2_896), cellCount(1_354, 2_896)]).toEqual([
    "1/2",
    "1/2.9K",
    "1.4K/2.9K",
  ]);
});

test("waiting is incomplete for the same sessions as work, not for the import's lag alone", () => {
  const timeByPart = {
    work: 0,
    waiting: 0,
    stalled: 0,
    interrupted: 0,
    outsideClassifier: 0,
    residualGap: 0,
    unknown: 0,
  };
  const empty = {
    issues: 1,
    sessions: 1,
    timeByState: {},
    timeByPart,
    partialWorkSessions: 0,
    activityThrough: "2026-01-01T02:30:00.000Z",
  };
  expect(classifiedWaitingLabel(empty)).toBe("0 h");
  expect(classifiedWaitingLabel({ ...empty, partialWorkSessions: 1 })).toBe("Unknown");
  expect(classifiedWaitingLabel({ ...empty, timeByPart: { ...timeByPart, unknown: 1 } })).toBe(
    "Unknown"
  );
  expect(
    classifiedWaitingLabel({
      ...empty,
      partialWorkSessions: 1,
      timeByPart: { ...timeByPart, waiting: 3_600_000 },
    })
  ).toBe("1 h recorded");
});

test("hours of a selection no receipt proves are recorded above 0 and unknown at 0", () => {
  const timeByPart = {
    work: 0,
    waiting: 0,
    stalled: 0,
    interrupted: 0,
    outsideClassifier: 0,
    residualGap: 0,
    unknown: 0,
  };
  const totals = {
    issues: 1,
    sessions: 2,
    timeByState: {},
    timeByPart,
    partialWorkSessions: 0,
    activityThrough: "2026-01-01T02:30:00.000Z",
  };
  const measured = { ...timeByPart, work: 3 * 3_600_000, waiting: 3_600_000 };
  expect(activeEffortLabel(measured, 0, true)).toBe("3 h recorded");
  expect(activeEffortLabel(timeByPart, 0, true)).toBe("Unknown");
  expect(classifiedWaitingLabel({ ...totals, timeByPart: measured }, true)).toBe("1 h recorded");
  expect(classifiedWaitingLabel(totals, true)).toBe("Unknown");
  // A proved selection keeps its plain hours and its proved 0.
  expect(activeEffortLabel(measured, 0)).toBe("3 h");
  expect(classifiedWaitingLabel({ ...totals, timeByPart: measured })).toBe("1 h");
  expect(classifiedWaitingLabel(totals)).toBe("0 h");
});

test("Timeline keeps detailed work coverage out of the active effort header", () => {
  const window = { from: "2026-01-01T00:00:00.000Z", to: "2026-01-02T00:00:00.000Z" };
  const receipt: Receipt = {
    scope: { kind: "project", project: "TEST" },
    window,
    label: "TEST",
    generation: "test",
    publishedAt: window.to,
    coverage: [
      { source: "intervals", host: "test-host", through: null, state: "complete", detail: null },
    ],
    refreshError: null,
  };
  const totals = {
    issues: 1,
    sessions: 2,
    timeByState: { model: 7_200_000 },
    timeByPart: {
      work: 7_200_000,
      waiting: 0,
      stalled: 0,
      interrupted: 0,
      outsideClassifier: 0,
      residualGap: 0,
      unknown: 0,
    },
    partialWorkSessions: 2,
    activityThrough: "2026-01-01T12:00:00.000Z",
  };
  const warning =
    "Working hours in TEST for 1 January (UTC) fell by 4.5 hours since the last update.";
  const remeasurement =
    "1 session is being measured again. The total includes 1 hour of its previous work.";
  const unmeasured = "2 sessions are not measured yet and not counted.";
  const onOpenCoverage = () => {};
  const previous = render(createElement(ActiveEffort, { receipt, totals, onOpenCoverage }));
  expect(previous).toContain("Active effort: 2 h recorded");
  expect(previous).toContain("measured through 1 Jan, 12:00 UTC");
  expect(previous).not.toContain("<button");
  const updated: Receipt = {
    ...receipt,
    coverage: [
      ...receipt.coverage,
      {
        source: workComparisonSource,
        host: null,
        through: null,
        state: "partial",
        detail: warning,
      },
      {
        source: workRemeasurementSource,
        host: null,
        through: null,
        state: "partial",
        detail: remeasurement,
      },
      {
        source: "work not measured yet",
        host: null,
        through: null,
        state: "partial",
        detail: unmeasured,
      },
    ],
  };
  const compact = render(createElement(ActiveEffort, { receipt: updated, totals, onOpenCoverage }));
  expect(compact).toMatch(/<button[^>]*>2 sessions not counted yet<\/button>/);
  expect(compact).not.toContain("incomplete work coverage");
  expect(compact).not.toContain(warning);
  expect(compact).not.toContain(remeasurement);
  expect(compact).not.toContain(unmeasured);

  const singleDay = timelineCoverage(updated, totals);
  expect(singleDay.alarm).toBe(
    "TEST's hours for 1 January fell by 4.5 h since the last update. The app counts sessions that both updates hold."
  );
  expect(singleDay.notices).toEqual([
    remeasurement,
    "2 sessions with incomplete work coverage",
    unmeasured,
  ]);
  expect(singleDay.receipt.coverage).toEqual(receipt.coverage);

  const withComparison = (detail: string) =>
    timelineCoverage(
      {
        ...updated,
        coverage: updated.coverage.map((row) =>
          row.source === workComparisonSource ? { ...row, detail } : row
        ),
      },
      totals
    );
  const multiDay = withComparison(
    "Working hours in TEST fell by 3,745.62 hours across 7 closed UTC days since the last update. The comparison uses sessions in both updates."
  );
  expect(multiDay.alarm).toBe("TEST's hours fell by 3,745.62 h since the last update.");
  expect(multiDay.notices).toContain(
    "The decrease covers 7 closed UTC days. The app counts sessions that both updates hold."
  );

  const offsetLoss = withComparison(
    "The latest update for TEST is missing 5 hours from 2 sessions for 1 January (UTC). One of those sessions is still waiting for a new measurement. The previous update included 2 hours from that session."
  );
  expect(offsetLoss.alarm).toBe(
    "The latest update for TEST is missing 5 hours from 2 sessions for 1 January (UTC)."
  );
  expect(offsetLoss.notices).toContain(
    "One of those sessions is still waiting for a new measurement. The previous update included 2 hours from that session."
  );
});

function renderIssueInspector(
  initialTab: ComponentProps<typeof Inspector>["initialTab"],
  sessionBeingMeasuredAgain?: boolean
) {
  const receipt: Receipt = {
    scope: { kind: "roots", roots: ["TEST-1"] },
    window: { from: "2026-01-01T00:00:00.000Z", to: "2026-01-01T03:00:00.000Z" },
    label: "TEST-1",
    generation: "test",
    publishedAt: "2026-01-01T03:00:00.000Z",
    coverage: [
      { source: "intervals", host: "test-host", through: null, state: "unknown", detail: null },
    ],
    refreshError: null,
  };
  const group: Target["group"] = {
    kind: "issue",
    key: "TEST-1",
    row: {
      key: "TEST-1",
      title: "Test issue",
      status: "in_progress",
      sessions: 2,
      timeByState: {
        later_model: 7_200_000,
        future_work: 3_600_000,
        residual_gap: 1_800_000,
      },
      timeByPart: {
        work: 7_200_000,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 1_800_000,
        unknown: 3_600_000,
      },
      partialWorkSessions: 1,
      activityThrough: "2026-01-01T02:30:00.000Z",
      buckets: [0],
      marks: [],
    },
  };
  const target: Target =
    sessionBeingMeasuredAgain === undefined
      ? { kind: "group", group }
      : {
          kind: "session",
          group,
          role: { ...group.row, role: "worker" },
          session: {
            ...group.row,
            host: "test-host",
            sessionId: "session-1",
            startedAt: receipt.window.from,
            endedAt: receipt.window.to,
            evidence: ["title"],
            ...(sessionBeingMeasuredAgain && { workBeingMeasuredAgain: true }),
          },
        };
  return render(
    createElement(Inspector, {
      target,
      selection: receipt,
      receipt,
      initialTab,
      headingRef: null,
      backLabel: "Back to Timeline",
      close: () => {},
      reload: () => {},
      ask: () => {},
    })
  );
}

test("T15 session inspector marks remeasurement next to the affected session's hours", () => {
  const reset = renderIssueInspector("summary", true);
  expect(reset).toMatch(/Active effort \(model and tools\).*2 h recorded.*Being measured again/);
  const append = renderIssueInspector("summary", false);
  expect(append).toContain("2 h recorded");
  expect(append).not.toContain("Being measured again");
});

test("the issue inspector shows wire effort, unknown time and incomplete sessions together", () => {
  const html = renderIssueInspector("summary");
  expect(html).toContain("Active effort (model and tools)");
  expect(html).toContain("2 h recorded");
  expect(html).toContain("1 of 2 sessions with incomplete work coverage");
  // The import's lag is stated once for the page, not in the inspector.
  expect(html).not.toContain("measured through");
  expect(html).toContain("1 h with unknown classification");
  expect(html).not.toContain("3 h recorded");
  expect(html).toContain(">Events</");
  expect(html).toContain('href="dispatch://TEST-1"');
});

test("an experiment session has evidence and no issue actions even with an issue selection", () => {
  const window = { from: "2026-01-01T00:00:00.000Z", to: "2026-01-01T03:00:00.000Z" };
  const receipt: Receipt = {
    scope: { kind: "experiments", ids: ["Trial-A"] },
    window,
    label: "Trial-A",
    generation: "test",
    publishedAt: window.to,
    coverage: [],
    refreshError: null,
  };
  const activity = {
    buckets: [1],
    timeByState: { model: 3_600_000, tool_work: 3_600_000, stalled: 3_600_000 },
    timeByPart: {
      work: 7_200_000,
      waiting: 0,
      stalled: 3_600_000,
      interrupted: 0,
      outsideClassifier: 0,
      residualGap: 0,
      unknown: 0,
    },
    partialWorkSessions: 1,
    activityThrough: null,
  };
  const target: Target = {
    kind: "session",
    group: {
      kind: "experiment",
      key: "Trial-A",
      row: { id: "Trial-A", sessions: 2, marks: [], ...activity },
    },
    role: { role: "worker", sessions: 2, ...activity },
    session: {
      host: "experiment-host",
      sessionId: "test-session",
      title: "Test experiment session",
      startedAt: window.from,
      endedAt: window.to,
      evidence: ["trial_folder"],
      ...activity,
    },
  };
  const html = render(
    createElement(Inspector, {
      target,
      selection: { scope: { kind: "roots", roots: ["TEST-1"] }, window },
      receipt,
      initialTab: "summary",
      headingRef: null,
      backLabel: "Back to Timeline",
      close: () => {},
      reload: () => {},
      ask: () => {},
    })
  );
  expect(html).toContain("Transcript");
  expect(html).toContain("Trial folder");
  expect(html).toContain("2 h recorded");
  expect(html).not.toContain("1 session with incomplete work coverage");
  expect(html).not.toContain(">Events</");
  expect(html).not.toContain("dispatch://");
});

test("Time split shows raw state rows, including unknown labels and residual gaps", () => {
  const html = renderIssueInspector("time");
  expect(html).toContain("Total measured time across all states: 3.5 h</p>");
  expect(html).toContain('title="later_model">Later model');
  expect(html).toContain('title="future_work">Future work');
  expect(html).toContain('title="residual_gap">Residual gap</span><strong>0.5 h</strong>');
  expect(html).toContain("1 h with unknown classification");
});
