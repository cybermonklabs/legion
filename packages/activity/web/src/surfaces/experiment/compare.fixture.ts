import type { z } from "zod";
import { experimentComparisonSchema, proofRateMeasures } from "../../../../shared/experiment-api";
import { fixture } from "./page.fixture";

/*
 * One comparison as the `/api/v2` comparison route answers it, with every name made up. The answer
 * goes through `experimentComparisonSchema`, the schema the server enforces, so a test renders only
 * an answer a server may send.
 */

type Comparison = z.output<typeof experimentComparisonSchema>;

export const comparedExperiment = "WREN/experiment:wren-two";
export const unknownShareReason = "this fixture leaves the work share unmeasured";
export const noGraderMinimum = "There is no measured minimum for grader counts.";

const hourMs = 3_600_000;
const start = Date.parse("2026-12-20T00:00:00.000Z");
const at = (hour: number) => new Date(start + hour * hourMs).toISOString();
const parts = {
  work: 9_000_000,
  model_work: 6_270_000,
  failed_request_in_model: 30_000,
  waiting: 3_600_000,
  stalled: 300_000,
  interrupted: 240_000,
  outside_classifier: 600_000,
  residual_gap: 60_000,
  unknown: 360_000,
  build_wait: 1_200_000,
  ci_wait: 900_000,
  merge_queue_wait: 300_000,
  person_wait: 0,
  refused_model_call: 60_000,
  failed_model_request: 150_000,
  agent_wait: 600_000,
  command_wait: 480_000,
  idle: 540_000,
  interrupted_other: 60_000,
  cause_unknown: 180_000,
};
const toolClass = "build";
const role = "prover";
const sources = fixture().sources;

const numbers = (scale: number) => ({
  points: 9 * scale,
  points_reason: null,
  functions: 45 * scale,
  functions_reason: null,
  merges: 5 * scale,
  merges_reason: null,
  work_ms: 9_000_000 * scale,
  work_ms_reason: null,
  usd: 10 * scale,
  usd_reason: null,
  open_ms: 14_160_000 * scale,
  open_ms_unknown: null,
  open_ms_reason: null,
  parts: Object.fromEntries(Object.entries(parts).map(([part, ms]) => [part, ms * scale])),
  parts_unknown: [],
  parts_reason: null,
  parts_may_include: [],
  tools: [{ class: toolClass, ms: 120_000 * scale, work_ms: 90_000 * scale, starts: 3 * scale }],
  tools_unknown: null,
  tools_work_unknown: null,
  tools_reason: null,
  roles: [{ role, work_ms: 9_000_000 * scale, work_ms_reason: null }],
  sources,
});

const period = (from: number) => ({ from: at(from), to: at(from + 1), ...numbers(1) });
const selection = (experiment: string, from: number) => ({
  experiment,
  from: at(from),
  to: at(from + 4),
  ...numbers(4),
  periods: [period(from), period(from + 1), period(from + 2), period(from + 3)],
});

const scored = (measure: string, values: Partial<Comparison["measures"][number]> = {}) => ({
  measure,
  baseline: 0.5,
  baseline_reason: null,
  compared: 0.7,
  compared_reason: null,
  difference: 0.2,
  spread: 0.1,
  spread_reason: null,
  verdict: "too_small_to_tell",
  reason: null,
  false_alarm_rate: 0.04,
  false_alarm_rate_reason: null,
  detection_rate: 0.8,
  detection_rate_reason: null,
  unjudged_experiments: [],
  issue_difference: 0.2,
  issue_threshold: 0.15,
  spread_threshold: null,
  ...values,
});

/**
 * A whole comparison of two selections, where the merged pull requests per agent hour differ, each
 * proof rate is not verifiable for want of a measured minimum, and the work share is not
 * verifiable with its own reason.
 */
export function comparison({
  baseline = "wren-one",
  compared = comparedExperiment,
  changeAt = null,
}: {
  baseline?: string;
  compared?: string;
  changeAt?: string | null;
} = {}): Comparison {
  return experimentComparisonSchema.parse({
    method: {
      periods: 4,
      margin: 1,
      smallest_open_hours: { "part_share:work": 24 },
      rule: "Each selection is cut into 4 periods, and the spread of those periods decides the verdict",
    },
    form: changeAt === null ? "two_selections" : "before_after",
    change_at: changeAt,
    selections: [selection(baseline, 0), selection(compared, 4)],
    measures: [
      scored("merged_pulls_per_agent_hour", {
        baseline: 1.5,
        compared: 2.4,
        difference: 0.9,
        spread: 0.2,
        spread_threshold: 0.6,
        issue_difference: null,
        issue_threshold: null,
        verdict: "real",
      }),
      ...proofRateMeasures.map((measure) =>
        scored(measure, {
          baseline: 0.25,
          compared: 0.27,
          difference: 0.02,
          issue_difference: null,
          issue_threshold: null,
          verdict: "not_verifiable",
          reason: noGraderMinimum,
        })
      ),
      scored("part_share:work", {
        baseline: null,
        baseline_reason: unknownShareReason,
        difference: null,
        verdict: "not_verifiable",
        reason: "The work share has no baseline, so no verdict is given",
      }),
      ...Object.keys(parts)
        .filter((part) => part !== "work")
        .map((part) => scored(`part_share:${part}`)),
      scored(`tool_share:${toolClass}`),
      scored(`role_share:${role}`),
    ],
  });
}
