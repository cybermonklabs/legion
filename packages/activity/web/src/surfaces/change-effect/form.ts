import {
  type EffectInput,
  type EffectMerge,
  effectInputSchema,
  effectMarkerParameters,
  methodRules,
} from "../../../../server/surfaces/change-effect/contract";

export type EffectDraft = Partial<
  Record<
    | Exclude<keyof EffectInput, "baseline" | "comparison" | "criteria">
    | `${"baseline" | "comparison"}.${"from" | "to"}`
    | `criteria.${keyof EffectInput["criteria"]}`,
    string
  >
>;

export interface EffectRoute {
  draft: EffectDraft;
  caseId: string | null;
}

export const metricLabels = {
  "ci-wait": "Wait for checks",
  "workflow-duration": "Workflow duration",
} satisfies Record<EffectInput["metric"], string>;

// The reader's claim. The result labels the criteria as the change's record only when the
// server finds the link among the selected pull requests or named by one of them.
export const sourceKindLabels = {
  "change-record": "Cited from the change's record",
  reader: "Set by the reader",
} satisfies Record<EffectInput["criteria"]["sourceKind"], string>;

export function readEffectRoute(search: URLSearchParams | string): EffectRoute {
  const params = typeof search === "string" ? new URLSearchParams(search) : search;
  const draft: EffectDraft = {};
  for (const { name } of effectMarkerParameters) {
    if (name === "case") continue;
    const value = params.get(name);
    if (value !== null) draft[name] = value;
  }
  return { draft, caseId: Object.keys(draft).length === 0 ? params.get("case") : null };
}

const minute = 60_000;
const hour = 60 * minute;
const week = 7 * 24 * hour;

// Link values win, except the change time: a found merge record replaces it. The comparison
// ends an hour before `now` so that runs still in progress at the cutoff do not count as
// missing results.
export function markerDraft(draft: EffectDraft, merge: EffectMerge | null, now: number) {
  const changeAt = merge?.mergedAt ?? draft.changeAt;
  const changeMs = Date.parse(changeAt ?? "");
  if (!changeAt || !Number.isFinite(changeMs)) return draft;
  const iso = (ms: number) => new Date(ms).toISOString();
  const firstRun = merge?.workflows[0];
  const arrival = Math.max(changeMs, firstRun ? Date.parse(firstRun.at) : changeMs);
  const baselineTo = Math.floor(changeMs / minute) * minute;
  const comparisonFrom = Math.ceil(arrival / minute) * minute;
  const comparisonTo = Math.min(comparisonFrom + week, Math.floor((now - hour) / minute) * minute);
  const defaults: EffectDraft = {
    "baseline.from": iso(baselineTo - week),
    "baseline.to": iso(baselineTo),
    "criteria.minSamples": String(methodRules.minMeasured),
    "criteria.maxMissingPercent": "10",
  };
  if (comparisonTo > comparisonFrom) {
    defaults["comparison.from"] = iso(comparisonFrom);
    defaults["comparison.to"] = iso(comparisonTo);
    defaults.cutoff = iso(comparisonTo + hour);
  }
  if (merge) {
    defaults.revision = merge.revision;
    defaults.destination = `refs/heads/${merge.base}`;
    defaults.destinationWorkflow = firstRun?.path;
    defaults.metric = "workflow-duration";
    defaults.workflowEvent = "push";
    defaults.workflowBranch = merge.base;
    if (merge.workflows.length === 1) defaults.workflow = firstRun?.path;
  }
  return { ...defaults, ...draft, changeAt };
}

export function parseEffectForm(form: FormData) {
  function text(name: keyof EffectDraft) {
    const value = form.get(name);
    return typeof value === "string" ? value.trim() : "";
  }
  function numeric(name: keyof EffectDraft) {
    const value = text(name);
    return value === "" ? null : Number(value);
  }

  const number = numeric("number");
  const workflow = text("workflow");
  const destinationWorkflow = text("destinationWorkflow");
  const workflowEvent = text("workflowEvent");
  const workflowBranch = text("workflowBranch");
  const p90Percent = numeric("criteria.p90Percent");
  const p90Minutes = numeric("criteria.p90Minutes");
  return effectInputSchema.safeParse({
    repository: text("repository"),
    changeKind: text("changeKind"),
    changeAt: text("changeAt"),
    revision: text("revision"),
    ...(number === null ? {} : { number }),
    destination: text("destination"),
    metric: text("metric"),
    ...(workflow === "" ? {} : { workflow }),
    ...(destinationWorkflow === "" ? {} : { destinationWorkflow }),
    ...(workflowEvent === "" ? {} : { workflowEvent }),
    ...(workflowBranch === "" ? {} : { workflowBranch }),
    baseline: { from: text("baseline.from"), to: text("baseline.to") },
    comparison: { from: text("comparison.from"), to: text("comparison.to") },
    cutoff: text("cutoff"),
    criteria: {
      medianPercent: numeric("criteria.medianPercent"),
      medianMinutes: numeric("criteria.medianMinutes"),
      ...(p90Percent === null ? {} : { p90Percent }),
      ...(p90Minutes === null ? {} : { p90Minutes }),
      minSamples: numeric("criteria.minSamples"),
      maxMissingPercent: numeric("criteria.maxMissingPercent"),
      sourceKind: text("criteria.sourceKind"),
      source: text("criteria.source") || null,
    },
  });
}

export function draftFromInput(input: EffectInput): EffectDraft {
  const { baseline, comparison, criteria, number, ...change } = input;
  return {
    ...change,
    number: String(number ?? ""),
    "baseline.from": baseline.from,
    "baseline.to": baseline.to,
    "comparison.from": comparison.from,
    "comparison.to": comparison.to,
    "criteria.medianPercent": String(criteria.medianPercent ?? ""),
    "criteria.medianMinutes": String(criteria.medianMinutes ?? ""),
    "criteria.p90Percent": String(criteria.p90Percent ?? ""),
    "criteria.p90Minutes": String(criteria.p90Minutes ?? ""),
    "criteria.minSamples": String(criteria.minSamples),
    "criteria.maxMissingPercent": String(criteria.maxMissingPercent),
    "criteria.sourceKind": criteria.sourceKind,
    "criteria.source": criteria.source ?? "",
  };
}
