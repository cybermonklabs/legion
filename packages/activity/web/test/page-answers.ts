import type { Experiment, ExperimentList } from "../../server/surfaces/experiment/contract";
import type { Receipt, Selection, Window } from "../../shared/contract";
import type { Timeline } from "../../shared/timeline";

const end = Date.parse("2026-12-23T21:00:00.000Z");
const hour = 3_600_000;

/** Fixture receipt with an optional cut that clips a requested rolling window. */
export function pageReceipt(selection: Selection, clippedHours?: number): Receipt {
  const requested = selection.window;
  const window: Window =
    "hours" in requested
      ? {
          from: new Date(end - (clippedHours ?? requested.hours) * hour).toISOString(),
          to: new Date(end).toISOString(),
        }
      : requested;
  return {
    scope: selection.scope,
    window,
    label: "Demo",
    generation: "page-fixture",
    publishedAt: window.to,
    refreshError: null,
    coverage: [
      { source: "read model", host: null, through: window.to, state: "complete", detail: null },
    ],
  };
}

/** The chosen experiment, with a distinct fixture value for the selection's window. */
export function experimentAnswer(receipt: Receipt, count: number): Experiment {
  return {
    receipt,
    graded: {
      repositories: [],
      functionsAdded: count,
      pointsAdded: null,
      coversWindow: true,
      reason: null,
    },
    delivered: {
      rule: "By title.",
      repositories: [],
      counts: { proof: 0, link: 0, other: 0 },
      days: [],
      pulls: [],
    },
    roles: [{ role: "builder", sessions: count, parts: null, states: {}, top: [], usd: null }],
    total: { sessions: count, parts: null },
    workPerFunctionMs: null,
    tools: null,
    cost: null,
    others: null,
    notes: [`Window sample ${count}`],
  };
}

/** The experiment chooser with one fixture experiment. */
export function experimentListAnswer(receipt: Receipt, count: number): ExperimentList {
  return { receipt, experiments: [{ id: `sample-${count}`, sessions: count, repository: true }] };
}

/** A complete Timeline first page with an optional group for expand and inspect actions. */
export function timelineAnswer(receipt: Receipt, count: number, includeGroup: boolean): Timeline {
  const experiments = receipt.scope.kind === "experiments";
  const row = {
    sessions: count,
    buckets: [],
    timeByState: null,
    timeByPart: null,
    partialWorkSessions: 0,
    activityThrough: null,
    marks: [],
  };
  return {
    receipt,
    totals: {
      issues: Number(includeGroup && !experiments),
      ...(experiments ? { experiments: Number(includeGroup) } : {}),
      sessions: count,
      activityThrough: receipt.window.to,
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
    },
    bucketMs: hour,
    density: [],
    issues: {
      rows:
        includeGroup && !experiments
          ? [{ key: "DEMO-1", title: "Sample issue", status: null, ...row }]
          : [],
      next: null,
    },
    ...(experiments
      ? { experiments: { rows: includeGroup ? [{ id: "sample", ...row }] : [], next: null } }
      : {}),
  };
}
