import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type ComponentProps, createElement, type ReactElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { Receipt } from "../../../../shared/contract";
import { Inspector, type Target } from "./inspector";
import {
  activeEffortLabel,
  cellCount,
  cellHours,
  classifiedWaitingLabel,
  measured,
  measuredThroughLabel,
  roundedHoursTitle,
  rowEffortLabel,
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
  expect(workCoverageLabel(1, 2, "2026-01-01T02:30:00.000Z")).toBe(
    "1 of 2 sessions with incomplete work coverage · measured through 1 Jan, 02:30 UTC"
  );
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
  expect([99.94, 100, 2_169.8, 21_698.3].map((h) => cellHours(h * 3_600_000))).toEqual([
    "99.9 h",
    "100 h",
    "2,170 h",
    "21,698 h",
  ]);
  expect(roundedHoursTitle(2_169.8 * 3_600_000)).toBe("2,169.8 h");
  expect(roundedHoursTitle(12.3 * 3_600_000)).toBeUndefined();
  expect([cellCount(1, 2), cellCount(1, 2_682), cellCount(1_244, 2_682)]).toEqual([
    "1/2",
    "1/2.7K",
    "1.2K/2.7K",
  ]);
});

test("waiting reports zero only when covered and labels partial positive time as recorded", () => {
  const coverage = { source: "intervals", host: "test-host", through: null, detail: null };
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
    activityThrough: null,
  };
  const partial = [{ ...coverage, state: "partial" }] as const;
  const complete = [{ ...coverage, state: "complete" }] as const;
  expect(classifiedWaitingLabel(empty, partial)).toBe("Unknown");
  expect(classifiedWaitingLabel(empty, complete)).toBe("0 h");
  expect(classifiedWaitingLabel({ ...empty, partialWorkSessions: 1 }, complete)).toBe("Unknown");
  expect(
    classifiedWaitingLabel({ ...empty, timeByPart: { ...timeByPart, waiting: 3_600_000 } }, partial)
  ).toBe("1 h recorded");
});

function renderIssueInspector(initialTab: ComponentProps<typeof Inspector>["initialTab"]) {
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
  return render(
    createElement(Inspector, {
      target: {
        kind: "group",
        group: {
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
        },
      },
      selection: receipt,
      receipt,
      initialTab,
      headingRef: null,
      phone: false,
      close: () => {},
      reload: () => {},
    })
  );
}

test("the issue inspector shows wire effort, unknown time and incomplete sessions together", () => {
  const html = renderIssueInspector("summary");
  expect(html).toContain("Active effort (model and tools)");
  expect(html).toContain("2 h recorded");
  expect(html).toContain(
    "1 of 2 sessions with incomplete work coverage · measured through 1 Jan, 02:30 UTC"
  );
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
      phone: false,
      close: () => {},
      reload: () => {},
    })
  );
  expect(html).toContain("Transcript");
  expect(html).toContain("Trial folder");
  expect(html).toContain("2 h recorded");
  expect(html).toContain("1 session with incomplete work coverage");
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
