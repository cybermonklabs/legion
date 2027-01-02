import type {
  Comparison,
  ExperimentNumbers,
  ExperimentRow,
  PageOfIssueRow,
  Telemetry,
} from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import {
  type ActivityScope,
  type ActivityWindow,
  windowReadAt,
} from "../activity-shell/activity-address";

const ACTIVITY_ROUTE = "/api/v2/activity";

export const EXPERIMENT_LIST_LIMIT = 200;

export const HALF_COMPARISON_MS = 84 * 3_600_000;

export interface ExperimentSide {
  readonly id: string;
  readonly issues: number;
  readonly label: string;
  readonly numbers: ExperimentNumbers;
}

export interface ExperimentAnswer {
  readonly comparison: Comparison | null;
  readonly cut: string;
  readonly sides: readonly ExperimentSide[];
  readonly telemetry: Telemetry;
  readonly window: ActivityWindow;
}

export function labelOf(id: string): string {
  return `experiment:${id}`;
}

export function changeWindow(window: ActivityWindow, change: string): ActivityWindow | null {
  const at = Date.parse(change);
  if (Number.isNaN(at)) return null;
  const half = Math.min(
    at - Date.parse(window.from),
    Date.parse(window.to) - at,
    HALF_COMPARISON_MS
  );
  if (half < 3_600_000) return null;
  return { from: new Date(at - half).toISOString(), to: new Date(at + half).toISOString() };
}

function keyOf(scope: ActivityScope): readonly string[] {
  return [scope.project, scope.window?.from ?? "recent", scope.window?.to ?? "recent"];
}

function sidesOf(page: PageOfIssueRow): ExperimentSide[] {
  const sides: ExperimentSide[] = [];
  for (const item of page.items) {
    const row: ExperimentRow | undefined = item.experiment;
    if (row?.numbers === undefined) continue;
    sides.push({ id: row.id, issues: row.issues, label: row.label, numbers: row.numbers });
  }
  return sides;
}

export async function readExperimentList(
  scope: ActivityScope,
  signal?: AbortSignal
): Promise<readonly ExperimentRow[]> {
  const window = windowReadAt(scope.window, Date.now());
  const page = await api.get(
    ACTIVITY_ROUTE,
    {},
    {
      by: "experiment",
      from: window.from,
      limit: EXPERIMENT_LIST_LIMIT,
      project: scope.project,
      to: window.to,
    },
    { signal }
  );
  return page.items.flatMap((item) => (item.experiment === undefined ? [] : [item.experiment]));
}

export function experimentListQuery(scope: ActivityScope, enabled = true) {
  return queryOptions({
    enabled: enabled && scope.project !== "",
    queryFn: ({ signal }) => readExperimentList(scope, signal),
    queryKey: ["activity", "experiments", ...keyOf(scope)] as const,
  });
}

export const CHANGE_OUTSIDE =
  "The change time is not at least an hour inside the window, so it has no before and after.";

export async function readExperiment(
  scope: ActivityScope,
  signal?: AbortSignal
): Promise<ExperimentAnswer> {
  const { change, id, vs } = scope.experiment;
  const base = windowReadAt(scope.window, Date.now());
  const window = change === "" ? base : changeWindow(base, change);
  if (window === null) throw new Error(CHANGE_OUTSIDE);
  const labels = vs === "" || change !== "" ? [labelOf(id)] : [labelOf(id), labelOf(vs)];
  const page = await api.get(
    ACTIVITY_ROUTE,
    {},
    {
      by: "experiment",
      ...(change === "" ? {} : { change_at: change }),
      from: window.from,
      include: ["numbers"],
      label: labels,
      project: scope.project,
      to: window.to,
    },
    { signal }
  );
  return experimentAnswerOf(page, labels, window);
}

export function experimentAnswerOf(
  page: PageOfIssueRow,
  labels: readonly string[],
  window: ActivityWindow
): ExperimentAnswer {
  const sides = sidesOf(page);
  const ordered = labels.flatMap((label) => sides.filter((side) => side.label === label));
  return {
    comparison: page.experiment?.comparison ?? null,
    cut: page.experiment?.cut ?? window.to,
    sides: ordered,
    telemetry: page.telemetry,
    window: { from: page.window.from, to: page.window.to },
  };
}

export function experimentQuery(scope: ActivityScope) {
  return queryOptions({
    enabled: scope.project !== "" && scope.experiment.id !== "",
    queryFn: ({ signal }) => readExperiment(scope, signal),
    queryKey: [
      "activity",
      "experiment",
      ...keyOf(scope),
      scope.experiment.id,
      scope.experiment.vs,
      scope.experiment.change,
    ] as const,
  });
}
