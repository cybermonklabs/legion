import { z } from "zod";
import { timestampSchema } from "./contract";
import { experimentIdRule } from "./experiment-label";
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

// JSON Schema states the members, not the refinements between them (`withReasons` and the rules
// below), so the schema that the v2 document publishes says where those live.
const rulesBeyondJsonSchema =
  "A number that is not known is null, and its reason member says why (INFRA-2946 R8). The server checks that rule, and the other rules between members, before it answers; this JSON Schema does not state them.";

/** An experiment ID by LINUX-3995's rule. */
const experimentIdSchema = z.string().regex(experimentIdRule);

/** The parts of the time split, each in milliseconds or null. */
const experimentParts = [
  "work",
  "model_work",
  "failed_request_in_model",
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
type ExperimentPart = (typeof experimentParts)[number];

const partsSchema = z.strictObject(
  Object.fromEntries(experimentParts.map((part) => [part, milliseconds.nullable()])) as Record<
    ExperimentPart,
    z.ZodNullable<typeof milliseconds>
  >
);
const partsUnknownSchema = z.array(z.strictObject({ part: z.enum(experimentParts), reason: name }));
type PartsMembers = {
  parts: z.output<typeof partsSchema>;
  parts_unknown: z.output<typeof partsUnknownSchema>;
};

/**
 * A reason member of an object, and the nullable members of the same object whose cause it names:
 * numbers, or an object or a list that is not known as a whole.
 */
interface Reason<T> {
  reason: keyof T & string;
  numbers: readonly (keyof T & string)[];
  /** The numbers are null together: all of them, or none. */
  together?: true;
  /** The reason is null exactly when the numbers are known. */
  exactly?: true;
}

/**
 * R8 on one object: a null number needs its reason. A reason may also be set beside a known number
 * (a tool list that misses some sessions still lists known numbers), so the converse holds only
 * where the design states it (`exactly`). Where the object has `parts_unknown`, it names each null
 * part once and no known part. The object keeps its members and stays strict.
 */
function withReasons<S extends z.ZodObject>(schema: S, reasons: readonly Reason<z.output<S>>[]): S {
  const namesParts = "parts_unknown" in schema.shape;
  return schema.superRefine((value, ctx) => {
    const refuse = (member: string, message: string) =>
      ctx.addIssue({ code: "custom", path: [member], message });
    for (const { reason, numbers, together, exactly } of reasons) {
      const nulls = numbers.filter((number) => value[number] === null);
      if (nulls.length > 0 && value[reason] === null)
        refuse(reason, `${reason} must give the reason for the null ${nulls.join(", ")}`);
      if (together && nulls.length > 0 && nulls.length < numbers.length)
        refuse(reason, `${numbers.join(", ")} are null together, as ${reason} is their one reason`);
      if (exactly && nulls.length === 0 && value[reason] !== null)
        refuse(reason, `${reason} must be null while ${numbers.join(", ")} is known`);
    }
    if (!namesParts) return;
    const { parts, parts_unknown } = value as unknown as PartsMembers;
    for (const [part, ms] of Object.entries(parts)) {
      const entries = parts_unknown.filter((entry) => entry.part === part).length;
      if (entries !== (ms === null ? 1 : 0))
        refuse(
          "parts_unknown",
          ms === null
            ? `the null part ${part} needs one entry in parts_unknown`
            : `the known part ${part} has no entry in parts_unknown`
        );
    }
  });
}

/**
 * Tool time by the pipeline's class of call. Each number is known: a list that misses some
 * sessions' calls says so as a whole in `tools_unknown`, and a class not listed has 0 ms.
 */
const toolsSchema = z.array(z.strictObject({ class: name, ms: milliseconds, starts: count }));

/** An R6 state's time by its raw name, as the pipeline writes it. */
const statesSchema = z.record(name, milliseconds);

const sessionSchema = withReasons(
  z.strictObject({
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
  }),
  [
    { reason: "open_ms_unknown", numbers: ["open_ms"] },
    { reason: "usd_unknown", numbers: ["usd"] },
  ]
);

const roleSchema = withReasons(
  z.strictObject({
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
    /** Known: a failed read of the sessions gives no roles, so this count has no reason member. */
    unmeasured: count,
    /** The 8 sessions of the role with the most `parts.work`, most first, then by `session_id`. */
    top: z.array(sessionSchema).max(8),
  }),
  [{ reason: "usd_unknown", numbers: ["usd"] }]
);

const deliveredKind = z.enum(["proof", "proof_change", "other", "unknown"]);
/** The changed files of a change; null where the facts give none, as for an `unknown` kind. */
const changedPaths = z.array(name).nullable();

/**
 * One grade row of a measure. Its build counts and points are the run's checked counts, known only
 * when their evidence is `ok`; `totals` are the denominators. A count that is not known is null,
 * with the row's `reason`.
 */
const gradeRunSchema = withReasons(
  z.strictObject({
    /** `repository_id` and `repo` are shown for audit only. */
    repository_id: z.int().positive(),
    repo: name,
    branch: name,
    commit: name,
    release_slug: name,
    release_commit: name,
    /** The workflow run, not the experiment. */
    run_id: z.int().positive(),
    run_attempt: z.int().positive(),
    pushed_at: timestampSchema,
    graded_at: timestampSchema,
    loaded_at: timestampSchema,
    state: name,
    reason,
    decision_url: name,
    build_functions: count.nullable(),
    build_proofs: count.nullable(),
    build_links: count.nullable(),
    points: count.nullable(),
    totals: z.strictObject({
      points: count.nullable(),
      functions: count.nullable(),
      proofs: count.nullable(),
      links: count.nullable(),
    }),
  }),
  [{ reason: "reason", numbers: ["build_functions", "build_proofs", "build_links", "points"] }]
).superRefine((run, ctx) => {
  const nulls = Object.entries(run.totals).filter(([, total]) => total === null);
  if (nulls.length > 0 && run.reason === null)
    ctx.addIssue({
      code: "custom",
      path: ["reason"],
      message: `reason must give the reason for the null totals ${nulls.map(([key]) => key).join(", ")}`,
    });
});

/**
 * One measure of the grades; no number is summed across measures. `runs` is an empty list only
 * when a complete listing covers every source of the window: otherwise it is null, and so is
 * `added`. `before` is the measure's newest `graded` run in the seven days before the window.
 */
const gradeMeasureSchema = withReasons(
  z.strictObject({
    measure: name,
    coverage: z.array(
      z.strictObject({
        covered_from: timestampSchema,
        covered_until: timestampSchema,
        listed_at: timestampSchema,
        state: name,
        reason,
      })
    ),
    before: gradeRunSchema.nullable(),
    runs: z.array(gradeRunSchema).nullable(),
    added: z
      .strictObject({
        build_functions: z.int(),
        points: z.int(),
        from: timestampSchema,
        through: timestampSchema,
        covers_window: z.boolean(),
      })
      .nullable(),
    reason,
  }),
  [{ reason: "reason", numbers: ["before", "runs", "added"] }]
).superRefine((measure, ctx) => {
  if (measure.runs === null && measure.added !== null)
    ctx.addIssue({
      code: "custom",
      path: ["added"],
      message: "added is null while runs is not known",
    });
  if (measure.before !== null && measure.before.state !== "graded")
    ctx.addIssue({
      code: "custom",
      path: ["before", "state"],
      message: "before is a graded run",
    });
});

/** LINUX-3995's MLflow metrics of an experiment, in the order the run records them. */
const recordMetrics = [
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

const itemMembers = z.strictObject({
  experiment: experimentIdSchema,
  /** Null on the top-level item, which takes the ID. */
  label: name.nullable(),
  window: windowSchema,
  total: withReasons(
    z.strictObject({
      sessions: count.nullable(),
      sessions_unknown: reason,
      hours: count.nullable(),
      hours_unknown: reason,
      open_ms: milliseconds.nullable(),
      open_ms_unknown: reason,
      parts: partsSchema,
      parts_unknown: partsUnknownSchema,
      unmeasured: count.nullable(),
      tools: toolsSchema,
      tools_unknown: reason,
    }),
    [
      { reason: "sessions_unknown", numbers: ["sessions", "unmeasured"], together: true },
      { reason: "hours_unknown", numbers: ["hours"] },
      { reason: "open_ms_unknown", numbers: ["open_ms"] },
    ]
  ),
  roles: z.array(roleSchema),
  sessions: z.array(sessionSchema).optional(),
  cost: withReasons(
    z.strictObject({
      usd: dollars.nullable(),
      usd_unknown: reason,
      model_calls: count.nullable(),
      unpriced: count.nullable(),
      uncosted: count.nullable(),
      calls_unknown: reason,
    }),
    [
      { reason: "usd_unknown", numbers: ["usd"] },
      { reason: "calls_unknown", numbers: ["model_calls", "unpriced", "uncosted"], together: true },
    ]
  ),
  others: withReasons(
    z.strictObject({
      hosts: z.array(name),
      sessions: count.nullable(),
      sessions_unknown: reason,
      usd: dollars.nullable(),
      usd_unknown: reason,
      tools: toolsSchema,
      tools_unknown: reason,
    }),
    [
      { reason: "sessions_unknown", numbers: ["sessions"] },
      { reason: "usd_unknown", numbers: ["usd"] },
    ]
  ),
  delivered: withReasons(
    z.strictObject({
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
    [{ reason: "reason", numbers: ["merges", "proofs", "proof_changes", "unknown"] }]
  ).superRefine((delivered, ctx) => {
    // A day's counts have no reason of their own: `reason` names why any of them is not known.
    const unknownDay = delivered.days.findIndex(
      (day) => day.merges === null || day.proofs === null || day.proof_changes === null
    );
    if (unknownDay !== -1 && delivered.reason === null)
      ctx.addIssue({
        code: "custom",
        path: ["reason"],
        message: `reason must give the reason for the null counts of days[${unknownDay}]`,
      });
  }),
  /**
   * Each reason names why its number is null, and is null when the number is known. Each number is
   * null when `proofs` is not known or is 0, and when its total is not known (checked on the item).
   */
  per_proof: withReasons(
    z.strictObject({
      work_ms: milliseconds.nullable(),
      work_ms_reason: reason,
      usd: dollars.nullable(),
      usd_reason: reason,
      proofs: count.nullable(),
    }),
    [
      { reason: "work_ms_reason", numbers: ["work_ms"], exactly: true },
      { reason: "usd_reason", numbers: ["usd"], exactly: true },
    ]
  ).superRefine((perProof, ctx) => {
    if (perProof.proofs !== null && perProof.proofs > 0) return;
    for (const number of ["work_ms", "usd"] as const)
      if (perProof[number] !== null)
        ctx.addIssue({
          code: "custom",
          path: [number],
          message: `${number} is null while proofs is ${perProof.proofs === null ? "not known" : "0"}`,
        });
  }),
  /** From the experiment's scoped grade read; `measures` has one item for each measure. */
  grades: z.strictObject({
    measures: z.array(gradeMeasureSchema).superRefine((measures, ctx) => {
      const names = measures.map(({ measure }) => measure);
      for (const [index, measure] of names.entries())
        if (names.indexOf(measure) !== index)
          ctx.addIssue({
            code: "custom",
            path: [index, "measure"],
            message: `the measure ${measure} has one item`,
          });
    }),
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

/**
 * `GET /projects/{key}/activity/experiments/{label}` and `GET /activity/experiments/{id}`.
 * `sessions` is present with `include=sessions` only.
 */
export const experimentItemSchema = itemMembers
  .superRefine((item, ctx) => {
    const refuse = (path: (string | number)[], message: string) =>
      ctx.addIssue({ code: "custom", path, message });
    // A failed read of the sessions gives no roles.
    if (item.total.sessions === null && item.roles.length > 0)
      refuse(["roles"], "roles is empty while total.sessions is not known");
    if (item.total.parts.work === null && item.per_proof.work_ms !== null)
      refuse(["per_proof", "work_ms"], "per_proof.work_ms is null while total.parts.work is");
    if (item.cost.usd === null && item.per_proof.usd !== null)
      refuse(["per_proof", "usd"], "per_proof.usd is null while cost.usd is");
  })
  .meta({ description: rulesBeyondJsonSchema });

/** `GET /projects/{key}/activity/experiments`: the project's labels with sessions in the window. */
export const experimentCollectionSchema = listSchema(
  withReasons(
    z.strictObject({
      label: name,
      /** Null where the label names no experiment. */
      experiment: experimentIdSchema.nullable(),
      sessions: count.nullable(),
      sessions_unknown: reason,
    }),
    [{ reason: "sessions_unknown", numbers: ["sessions"] }]
  )
)
  .safeExtend({ window: windowSchema })
  .meta({ description: rulesBeyondJsonSchema });

const periodSchema = withReasons(
  z.strictObject({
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
  }),
  [{ reason: "open_ms_unknown", numbers: ["open_ms"] }]
);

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

const comparisonMembers = z.strictObject({
  method: z.strictObject({ periods: count, smallest_proofs: count, rule: name }),
  form: z.enum(["before_after", "two_selections"]),
  change_at: timestampSchema.nullable(),
  selections: z
    .array(
      withReasons(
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
        }),
        [{ reason: "proofs_reason", numbers: ["proofs"] }]
      )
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

/** `GET /activity/experiment-comparison`; T3 owns the method that computes it. */
export const experimentComparisonSchema = comparisonMembers.meta({
  description: rulesBeyondJsonSchema,
});
