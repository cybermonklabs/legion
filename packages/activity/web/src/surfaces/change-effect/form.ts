import {
  type EffectInput,
  effectInputSchema,
  effectMarkerParameters,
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

export const sourceKindLabels = {
  "change-record": "From the change record",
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
