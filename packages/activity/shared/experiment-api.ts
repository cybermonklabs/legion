import { z } from "zod";
import { timestampSchema } from "./contract";
import { listSchema } from "./list";

/*
 * The answers of the experiment routes under `/api/v2`, as the API design's section "The
 * experiment routes: the agreed contract" lists them (dispatch://INFRA-9398, artifact
 * activity-api-design-md). Dispatch serves the label routes with the same members, and T5b's parity
 * driver compares the two servers, so a member here changes only with that section.
 * A number that is not known is null with its reason beside it (INFRA-2946 R8), never 0 and never
 * left out.
 */

const count = z.int().nonnegative();
const milliseconds = z.int().nonnegative();
const dollars = z.number().nonnegative();
const reason = z.string().min(1).nullable();
const name = z.string().min(1);
const windowSchema = z.strictObject({ from: timestampSchema, to: timestampSchema });

/** LINUX-3995's rule for an experiment ID; null where a label names no experiment. */
const experimentIdSchema = z
  .string()
  .regex(/^[a-z][a-z0-9-]{1,29}$/)
  .nullable();

/** The parts of the time split, each in milliseconds or null. */
export const experimentParts = [
  "work",
  "model_work",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "refused_model_call",
  "failed_model_request",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
] as const;
export type ExperimentPart = (typeof experimentParts)[number];

const partsSchema = z.strictObject(
  Object.fromEntries(experimentParts.map((part) => [part, milliseconds.nullable()])) as Record<
    ExperimentPart,
    z.ZodNullable<typeof milliseconds>
  >
);
const partsUnknownSchema = z.array(z.strictObject({ part: z.enum(experimentParts), reason: name }));

/**
 * Tool time by the pipeline's class of call. Each number is known: a list that misses some
 * sessions' calls says so as a whole in `tools_unknown`, and a class not listed has 0 ms.
 */
const toolsSchema = z.array(z.strictObject({ class: name, ms: milliseconds, starts: count }));

/** An R6 state's time by its raw name, as the pipeline writes it. */
const statesSchema = z.record(name, milliseconds);

const sessionSchema = z.strictObject({
  host: name,
  session_id: name,
  role: name,
  issue_key: name.nullable(),
  started_at: timestampSchema,
  ended_at: timestampSchema.nullable(),
  hours: count,
  open_ms: milliseconds.nullable(),
  open_ms_unknown: reason,
  parts: partsSchema,
  parts_unknown: partsUnknownSchema,
  states: statesSchema,
  tools: toolsSchema,
  model_calls: count,
  usd: dollars.nullable(),
  usd_unknown: reason,
  unpriced: count,
});

const roleSchema = z.strictObject({
  role: name,
  sessions: count,
  parts: partsSchema,
  parts_unknown: partsUnknownSchema,
  states: statesSchema,
  tools: toolsSchema,
  tools_unknown: reason,
  model_calls: count,
  usd: dollars.nullable(),
  usd_unknown: reason,
  unpriced: count,
  unmeasured: count.nullable(),
  /** The 8 sessions of the role with the most `parts.work`, most first, then by `session_id`. */
  top: z.array(sessionSchema).max(8),
});

const deliveredKind = z.enum(["proof", "proof_change", "other", "unknown"]);
/** The changed files of a change; null where the facts give none, as for an `unknown` kind. */
const changedPaths = z.array(name).nullable();

const gradeSchema = z.strictObject({
  commit: name,
  pushed_at: timestampSchema,
  graded_at: timestampSchema,
  functions: count.nullable(),
  proofs: count.nullable(),
  links: count.nullable(),
  points: count.nullable(),
  reason,
});

/** LINUX-3995's MLflow metrics of an experiment, in the order the run records them. */
export const recordMetrics = [
  "checked.points",
  "total.points",
  "checked.built.functions",
  "checked.built.proofs",
  "checked.built.links",
  "total.functions",
] as const;

const readingValues = z.strictObject(
  Object.fromEntries(recordMetrics.map((key) => [key, z.number().optional()])) as Record<
    (typeof recordMetrics)[number],
    z.ZodOptional<z.ZodNumber>
  >
);

/** When a source was read, the newest publication read for the window, and why it is behind. */
const sourceSchema = z.strictObject({
  observed_at: timestampSchema.nullable(),
  version: z.string().min(1).nullable(),
  reason,
});

const sourcesSchema = z.strictObject({
  sessions: sourceSchema,
  calls: sourceSchema,
  merges: sourceSchema,
  grades: sourceSchema,
  record: sourceSchema,
});

/**
 * `GET /projects/{key}/activity/experiments/{label}` and `GET /activity/experiments/{id}`.
 * `sessions` is present with `include=sessions` only.
 */
export const experimentItemSchema = z.strictObject({
  experiment: experimentIdSchema,
  /** Null on the top-level item, which takes the ID. */
  label: name.nullable(),
  window: windowSchema,
  total: z.strictObject({
    sessions: count,
    hours: count,
    open_ms: milliseconds.nullable(),
    open_ms_unknown: reason,
    parts: partsSchema,
    parts_unknown: partsUnknownSchema,
    unmeasured: count.nullable(),
    tools: toolsSchema,
    tools_unknown: reason,
  }),
  roles: z.array(roleSchema),
  sessions: z.array(sessionSchema).optional(),
  cost: z.strictObject({
    usd: dollars.nullable(),
    usd_unknown: reason,
    model_calls: count,
    unpriced: count,
    uncosted: count,
  }),
  others: z.strictObject({
    hosts: z.array(name),
    sessions: count,
    usd: dollars.nullable(),
    usd_unknown: reason,
    tools: toolsSchema,
    tools_unknown: reason,
  }),
  delivered: z.strictObject({
    repositories: z.array(name),
    merges: count.nullable(),
    proofs: count.nullable(),
    proof_changes: count.nullable(),
    unknown: count.nullable(),
    reason,
    days: z.array(
      z.strictObject({
        day: timestampSchema,
        merges: count.nullable(),
        proofs: count.nullable(),
        proof_changes: count.nullable(),
      })
    ),
    pulls: z.array(
      z.strictObject({
        repo: name,
        /** Null when the facts name two pull requests for the merge commit. */
        number: z.int().positive().nullable(),
        sha: name,
        merged_at: timestampSchema,
        kind: deliveredKind,
        changed_paths: changedPaths,
      })
    ),
    /** Direct pushes that change a proof file; they add nothing to the merges or the proofs. */
    commits: z.array(
      z.strictObject({
        repo: name,
        sha: name,
        committed_at: timestampSchema,
        kind: deliveredKind,
        changed_paths: changedPaths,
      })
    ),
  }),
  /** Each reason names why its number is null, and is null when the number is known. */
  per_proof: z.strictObject({
    work_ms: milliseconds.nullable(),
    work_ms_reason: reason,
    usd: dollars.nullable(),
    usd_reason: reason,
    proofs: count.nullable(),
  }),
  grades: z.strictObject({
    repositories: z.array(
      z.strictObject({
        repo: name,
        before: gradeSchema.nullable(),
        grades: z.array(gradeSchema),
        added: z
          .strictObject({
            functions: z.int().nullable(),
            points: z.int().nullable(),
            from: timestampSchema,
            through: timestampSchema,
            covers_window: z.boolean(),
          })
          .nullable(),
      })
    ),
    functions_added: z.int().nullable(),
    points_added: z.int().nullable(),
    covers_window: z.boolean(),
    reason,
  }),
  /**
   * The experiment's own MLflow record (plan T2b); unknown is `readings: []` with a reason. Null
   * where the server has no MLflow access configured, with the reason in `sources.record`.
   */
  record: z
    .strictObject({
      metrics: z.array(z.enum(recordMetrics)),
      run_id: name.nullable(),
      run_name: name.nullable(),
      repository: name.nullable(),
      readings: z.array(
        z.strictObject({ at: timestampSchema, step: z.int(), values: readingValues })
      ),
      reason,
    })
    .nullable(),
  sources: sourcesSchema,
  notes: z.array(name),
});
export type ExperimentItem = z.infer<typeof experimentItemSchema>;

/** `GET /projects/{key}/activity/experiments`: the project's labels with sessions in the window. */
export const experimentCollectionSchema = listSchema(
  z.strictObject({
    label: name,
    experiment: experimentIdSchema,
    sessions: count.nullable(),
    sessions_unknown: reason,
  })
).safeExtend({ window: windowSchema });
export type ExperimentCollection = z.infer<typeof experimentCollectionSchema>;

const periodSchema = z.strictObject({
  from: timestampSchema,
  to: timestampSchema,
  proofs: count.nullable(),
  work_ms: milliseconds.nullable(),
  usd: dollars.nullable(),
  /** The item route's `total` members of the same names, for the period's window. */
  open_ms: milliseconds.nullable(),
  open_ms_unknown: reason,
  parts: partsSchema,
  tools: toolsSchema,
  tools_unknown: reason,
});

/**
 * A measure's name. Tool classes and roles are as the item route writes them, so the name is a
 * pattern over those, not a closed list.
 */
const measureSchema = z
  .string()
  .regex(
    new RegExp(
      `^(proofs_per_agent_hour|proofs_per_dollar|part_share:(${experimentParts.join("|")})|tool_share:.+|role_share:.+)$`
    )
  );

const measureValues = {
  measure: measureSchema,
  baseline: z.number().nullable(),
  compared: z.number().nullable(),
  /** The compared value minus the baseline value. */
  difference: z.number().nullable(),
  spread: z.number().nullable(),
};

/** `GET /activity/experiment-comparison`; T3 owns the method that computes it. */
export const experimentComparisonSchema = z.strictObject({
  method: z.strictObject({ periods: count, smallest_proofs: count, rule: name }),
  form: z.enum(["before_after", "two_selections"]),
  change_at: timestampSchema.nullable(),
  selections: z
    .array(
      z.strictObject({
        experiment: name,
        from: timestampSchema,
        to: timestampSchema,
        proofs: count.nullable(),
        proofs_reason: reason,
        work_ms: milliseconds.nullable(),
        usd: dollars.nullable(),
        periods: z.array(periodSchema).length(4),
        sources: sourcesSchema,
      })
    )
    .length(2),
  measures: z.array(
    z.union([
      z.strictObject({
        ...measureValues,
        verdict: z.literal("not_verifiable"),
        reason: name,
      }),
      z.strictObject({
        ...measureValues,
        verdict: z.enum(["real", "too_small_to_tell"]),
        reason: z.null(),
      }),
    ])
  ),
});
export type ExperimentComparison = z.infer<typeof experimentComparisonSchema>;
