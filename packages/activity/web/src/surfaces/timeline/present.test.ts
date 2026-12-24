import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type ComponentProps, createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { Coverage, Receipt, Selection } from "../../../../shared/contract";
import { timelineSchema } from "../../../../shared/timeline";
import { activityPageOptions } from "../../pages";
import timeline from "./index";
import { Inspector } from "./inspector";
import { activeEffortLabel, measured, workCoverageLabel } from "./present";

function renderTimeline(
  state: Coverage["state"],
  waiting: number | null,
  {
    partialWorkSessions = 0,
    unknown = 0,
    modelCoverage = "complete",
  }: {
    partialWorkSessions?: number;
    unknown?: number;
    modelCoverage?: Coverage["state"];
  } = {}
) {
  const selection = {
    scope: { kind: "roots", roots: ["TEST-1"] },
    window: { from: "2026-01-01T00:00:00.000Z", to: "2026-01-01T03:00:00.000Z" },
  } satisfies Selection;
  const end = selection.window.to;
  const receipt: Receipt = {
    ...selection,
    label: "TEST-1",
    generation: "test",
    publishedAt: end,
    coverage: [
      {
        source: "intervals",
        host: "test-host",
        through: state === "unknown" ? null : state === "partial" ? selection.window.from : end,
        state,
        detail: null,
      },
      { source: "read model", host: null, through: end, state: modelCoverage, detail: null },
    ],
    refreshError: null,
  };
  const measures = {
    sessions: 1,
    timeByState:
      waiting === null
        ? null
        : {
            model: 3_600_000,
            ...(waiting > 0 && { message_wait: waiting }),
            ...(unknown > 0 && { future_state: unknown }),
          },
    timeByPart:
      waiting === null
        ? null
        : {
            work: 3_600_000,
            waiting,
            stalled: 0,
            interrupted: 0,
            outsideClassifier: 0,
            residualGap: 0,
            unknown,
          },
    partialWorkSessions,
    activityThrough: end,
  };
  const data = timelineSchema.parse({
    receipt,
    totals: { ...measures, issues: 1 },
    bucketMs: 10_800_000,
    density: [1],
    issues: {
      rows: [{ ...measures, key: "TEST-1", title: null, status: null, buckets: [1], marks: [] }],
      next: null,
    },
  });
  const client = new QueryClient();
  const { queryKey } = activityPageOptions(
    "/api/timeline",
    timelineSchema,
    selection,
    {},
    (page) => page.issues
  );
  client.setQueryData(queryKey, { pages: [data], pageParams: [null] });
  return renderToStaticMarkup(
    createElement(
      QueryClientProvider,
      { client },
      createElement(timeline.Component, {
        selection,
        setSelection: () => {},
        onWindowRead: () => {},
        queryParameters: new URLSearchParams(),
        setQueryParameters: () => {},
      })
    )
  );
}

function waitingLabel(html: string) {
  return /<span>Classified waiting: ([^<]+)<\/span>/.exec(html)?.[1];
}

test.each([
  ["partial interval coverage with zero waiting", "partial", 0, "Unknown"],
  ["unknown interval coverage with zero waiting", "unknown", 0, "Unknown"],
  ["partial interval coverage with positive waiting", "partial", 3_600_000, "1 h recorded"],
  ["complete interval coverage with zero waiting", "complete", 0, "0 h"],
  ["complete interval coverage with positive waiting", "complete", 3_600_000, "1 h"],
  ["no measured time", "unknown", null, "Unknown"],
] as const)("classified waiting: %s", (_name, state, waiting, expected) => {
  expect(waitingLabel(renderTimeline(state, waiting))).toBe(expected);
});

test("incomplete session coverage makes zero waiting unknown", () => {
  expect(waitingLabel(renderTimeline("complete", 0, { partialWorkSessions: 1 }))).toBe("Unknown");
});

test("unknown classification makes zero waiting unknown", () => {
  expect(waitingLabel(renderTimeline("complete", 0, { unknown: 3_600_000 }))).toBe("Unknown");
});

test("partial read model coverage does not change waiting within the reported window", () => {
  expect(waitingLabel(renderTimeline("complete", 0, { modelCoverage: "partial" }))).toBe("0 h");
});

test("the coverage receipt distinguishes a source-wide fact from a specific host", () => {
  const html = renderTimeline("complete", 0);
  expect(html).toContain("<strong>read model</strong> · Source-wide · Complete");
  expect(html).toContain("<strong>intervals</strong> · test-host · Complete");
});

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
  return renderToStaticMarkup(
    createElement(Inspector, {
      target: {
        kind: "issue",
        issue: {
          key: "TEST-1",
          title: "Test issue",
          status: "in_progress",
          sessions: 2,
          timeByState: { later_model: 7_200_000, future_work: 3_600_000 },
          timeByPart: {
            work: 7_200_000,
            waiting: 0,
            stalled: 0,
            interrupted: 0,
            outsideClassifier: 0,
            residualGap: 0,
            unknown: 3_600_000,
          },
          partialWorkSessions: 1,
          activityThrough: null,
          buckets: [0],
          marks: [],
        },
      },
      selection: receipt,
      receipt,
      initialTab,
      headingRef: null,
      close: () => {},
      reload: () => {},
    })
  );
}

test("the issue inspector shows wire effort, unknown time and incomplete sessions together", () => {
  const html = renderIssueInspector("summary");
  expect(html).toContain("Active effort (model and tools)");
  expect(html).toContain("2 h recorded");
  expect(html).toContain("1 of 2 sessions with incomplete work coverage");
  expect(html).toContain("1 h with unknown classification");
  expect(html).not.toContain("3 h recorded");
});

test("Time split keeps raw state rows, even for an unrecognized label", () => {
  const html = renderIssueInspector("time");
  expect(html).toContain("Total measured time across all states: 3 h");
  expect(html).toContain('title="later_model">Later model');
  expect(html).toContain('title="future_work">Future work');
  expect(html).toContain("1 h with unknown classification");
});
