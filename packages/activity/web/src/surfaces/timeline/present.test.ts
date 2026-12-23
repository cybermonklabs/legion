import { expect, test } from "bun:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { Receipt } from "../../../../shared/contract";
import { Inspector } from "./inspector";
import { activeEffortLabel, measured, workCoverageLabel } from "./present";

test("active effort counts only model and tool time", () => {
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
  expect(activeEffortLabel(states, 0)).toBe("3 h");
  expect(measured(states)).toBe(32_400_000);
});

test("partial work preserves positive effort but does not turn missing time into zero", () => {
  expect(activeEffortLabel({ model: 3_600_000 }, 1)).toBe("1 h recorded");
  expect(activeEffortLabel({ stalled: 3_600_000 }, 1)).toBe("Unknown");
  expect(activeEffortLabel(null, 0)).toBe("Unknown");
  expect(activeEffortLabel({ stalled: 3_600_000 }, 0)).toBe("0 h");
  expect(workCoverageLabel(1, 2)).toBe("1 of 2 sessions with incomplete work coverage");
  expect(workCoverageLabel(1, 1)).toBe("1 session with incomplete work coverage");
  expect(workCoverageLabel(0, 2)).toBeNull();
});

test("the issue inspector shows active effort and incomplete sessions together", () => {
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
  const html = renderToStaticMarkup(
    createElement(Inspector, {
      target: {
        kind: "issue",
        issue: {
          key: "TEST-1",
          title: "Test issue",
          status: "in_progress",
          sessions: 2,
          timeByState: { model: 3_600_000, tool_work: 3_600_000, stalled: 3_600_000 },
          partialWorkSessions: 1,
          activityThrough: null,
          buckets: [0],
          marks: [],
        },
      },
      selection: receipt,
      receipt,
      initialTab: "summary",
      headingRef: null,
      close: () => {},
      reload: () => {},
    })
  );
  expect(html).toContain("Active effort (model and tools)");
  expect(html).toContain("2 h recorded");
  expect(html).toContain("1 of 2 sessions with incomplete work coverage");
  expect(html).not.toContain("3 h recorded");
});
