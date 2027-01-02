import { z } from "zod";
import { timestampSchema } from "./contract";
import { experimentIdRule } from "./experiment-label";
import { utcNanos } from "./experiment-window";
import { listSchema } from "./list";

/*
 * The answers of the experiment routes under `/api/v2`, as the API design's section "The
 * experiment routes: the agreed contract" lists them (INFRA-9398, artifact
 * activity-api-design-md). Dispatch serves the label routes with the same members, and T5b's parity
 * driver compares the two servers, so a member here changes only with that section.
 * A number that is not known is null with its reason beside it (INFRA-2946 R8), never 0 and never
 * left out.
 */

const count = z.int().nonnegative();
/**
 * A duration in milliseconds. The server counts in whole nanoseconds and writes that count's exact
 * decimal, so 1 ns is 0.000001 ms and a whole millisecond stays integral; a number with more decimal
 * places names a duration the server cannot have counted. This check, like the page and any client
 * that parses JSON numbers as doubles, sees the double nearest that decimal. Below 2^33 ms (99 days)
 * doubles lie less than a nanosecond apart, so that double rounded to 6 places gives the exact
 * count back; from about 2^29 ms (6 days) they lie more than a tenth of a nanosecond apart, so the
 * check lets some seventh decimal places through. From 2^33 ms two adjacent nanoseconds can read as
 * one double, and only a reader that keeps the number's text gets the exact count.
 */
const milliseconds = z
  .number()
  .nonnegative()
  .refine((ms) => Number(ms.toFixed(6)) === ms, "a duration is exact to the nanosecond");
/** The server rounds each USD value to 6 decimal places, half away from zero, before it sends it. */
const dollars = z
  .number()
  .nonnegative()
  .refine((usd) => Number(usd.toFixed(6)) === usd, "a USD value is rounded to 6 decimal places");
const reason = z.string().min(1).nullable();
const name = z.string().min(1);
const windowSchema = z.strictObject({ from: timestampSchema, to: timestampSchema });

// JSON Schema states the members, not the refinements between them (`withReasons` and the rules
// below), so the schema that the v2 document publishes says where those live.
const rulesBeyondJsonSchema =
  "A number that is not known is null, and its reason member says why (INFRA-2946 R8). The server checks that rule, and the other rules between members, before it answers; this JSON Schema does not state them.";

/** An experiment ID by the launcher's rule. */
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
/**
 * Parts of a split, each with a reason: in `parts_unknown` each null part, and in
 * `parts_may_include` each known part that may hold seconds an unread rule would have taken.
 */
const partReasonsSchema = z.array(z.strictObject({ part: z.enum(experimentParts), reason: name }));

/**
 * Tool time by the pipeline's class of call. `ms` and `starts` are known in each item: a list that
 * misses some sessions' calls says so as a whole in `tools_unknown`, and a class not listed has
 * 0 ms. `work_ms`, the class's share of R6 `tool_work`, is null in every item together, with
 * `tools_work_unknown` as its one reason.
 */
const toolsSchema = z.array(
  z.strictObject({ class: name, ms: milliseconds, work_ms: milliseconds.nullable(), starts: count })
);

type SplitMembers = {
  parts: z.output<typeof partsSchema>;
  parts_unknown: z.output<typeof partReasonsSchema>;
  parts_may_include: z.output<typeof partReasonsSchema>;
};
type ToolMembers = { tools: z.output<typeof toolsSchema>; tools_work_unknown: string | null };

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
 * where the design states it (`exactly`). Where the object has a time split, `parts_unknown` names
 * each null part once and no known part, and `parts_may_include` names only known parts, each at
 * most once. Where the object has `tools_work_unknown`, its tool list's `work_ms` follows that
 * reason. The object keeps its members and stays strict.
 */
function withReasons<S extends z.ZodObject>(schema: S, reasons: readonly Reason<z.output<S>>[]): S {
  const holdsSplit = "parts_unknown" in schema.shape;
  const holdsToolWork = "tools_work_unknown" in schema.shape;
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
    if (holdsToolWork) {
      const { tools, tools_work_unknown } = value as unknown as ToolMembers;
      const nulls = tools.filter((tool) => tool.work_ms === null).length;
      if (nulls > 0 && nulls < tools.length)
        refuse("tools", "work_ms is null in every item of the list together");
      if (nulls > 0 && tools_work_unknown === null)
        refuse(
          "tools_work_unknown",
          "tools_work_unknown must give the reason for the null work_ms"
        );
    }
    if (!holdsSplit) return;
    const { parts, parts_unknown, parts_may_include } = value as unknown as SplitMembers;
    for (const [part, ms] of Object.entries(parts)) {
      const entries = parts_unknown.filter((entry) => entry.part === part).length;
      if (entries !== (ms === null ? 1 : 0))
        refuse(
          "parts_unknown",
          ms === null
            ? `the null part ${part} needs one entry in parts_unknown`
            : `the known part ${part} has no entry in parts_unknown`
        );
      const listed = parts_may_include.filter((entry) => entry.part === part).length;
      if (listed > 1)
        refuse(
          "parts_may_include",
          `the part ${part} is listed once, with one reason that names each unread rule`
        );
      if (listed > 0 && ms === null)
        refuse("parts_may_include", `the null part ${part} is not in parts_may_include`);
    }
  });
}

/** An R6 state's time by its raw name, as the pipeline writes it. */
const statesSchema = z.record(name, milliseconds);

/**
 * For each session and each role, R6's `model` state is the model work and the failed requests
 * that R6 labels `model`: `model_work + failed_request_in_model = states.model` while both parts are
 * known (API design, `parts`). A state that `states` does not list had no time. Each number is the
 * double nearest a whole count of nanoseconds, so the sum can miss by the doubles' rounding: under
 * half a nanosecond, and from about 2^29 ms by a few of the doubles' own steps.
 */
function netModelHolds(
  { parts, states }: { parts: z.output<typeof partsSchema>; states: Record<string, number> },
  ctx: z.RefinementCtx
) {
  const { model_work: net, failed_request_in_model: failed } = parts;
  if (net === null || failed === null) return;
  const model = states.model ?? 0;
  if (Math.abs(net + failed - model) > Math.max(5e-7, 2 ** -50 * model))
    ctx.addIssue({
      code: "custom",
      path: ["parts", "model_work"],
      message: "model_work + failed_request_in_model is states.model while both parts are known",
    });
}

/**
 * A session row. `hours` counts its published session-hour rows that intersect the window; a tied
 * session with no publication has null `hours`, and its call counts are not known.
 */
const sessionSchema = withReasons(
  z.strictObject({
    host: name,
    session_id: name,
    role: name,
    issue_key: name.nullable(),
    started_at: timestampSchema,
    ended_at: timestampSchema.nullable(),
    hours: count.nullable(),
    hours_unknown: reason,
    open_ms: milliseconds.nullable(),
    open_ms_unknown: reason,
    parts: partsSchema,
    parts_unknown: partReasonsSchema,
    parts_may_include: partReasonsSchema,
    states: statesSchema,
    tools: toolsSchema,
    tools_unknown: reason,
    tools_work_unknown: reason,
    model_calls: count.nullable(),
    calls_unknown: reason,
    usd: dollars.nullable(),
    usd_unknown: reason,
    unpriced: count.nullable(),
  }),
  [
    { reason: "hours_unknown", numbers: ["hours"], exactly: true },
    { reason: "open_ms_unknown", numbers: ["open_ms"] },
    {
      reason: "calls_unknown",
      numbers: ["model_calls", "unpriced"],
      together: true,
      exactly: true,
    },
    { reason: "usd_unknown", numbers: ["usd"] },
  ]
).superRefine(netModelHolds);

const roleSchema = withReasons(
  z.strictObject({
    role: name,
    /**
     * Null while the returned evidence cannot establish the count: the role keeps its place in
     * `roles`, and `sessions_unknown` gives a code and the words that explain it.
     */
    sessions: count.nullable(),
    sessions_unknown: z.strictObject({ reason: name, detail: name }).nullable(),
    /** Null when any tied session of the role has no publication (checked on the item). */
    hours: count.nullable(),
    hours_unknown: reason,
    parts: partsSchema,
    parts_unknown: partReasonsSchema,
    parts_may_include: partReasonsSchema,
    states: statesSchema,
    tools: toolsSchema,
    tools_unknown: reason,
    tools_work_unknown: reason,
    model_calls: count.nullable(),
    calls_unknown: reason,
    usd: dollars.nullable(),
    usd_unknown: reason,
    unpriced: count.nullable(),
    /** The read that counts the role's sessions gives this count, so `sessions_unknown` is its reason too. */
    unmeasured: count.nullable(),
    /** The 8 sessions of the role with the most `parts.work`, most first, then by `session_id`. */
    top: z.array(sessionSchema).max(8),
    /**
     * Why the ranking is not known, with `top` empty: a session the read does not hold could rank
     * among the 8. Null when the ranking is known.
     */
    top_unknown: reason,
  }),
  [
    { reason: "sessions_unknown", numbers: ["sessions"], exactly: true },
    { reason: "sessions_unknown", numbers: ["unmeasured"] },
    { reason: "hours_unknown", numbers: ["hours"], exactly: true },
    {
      reason: "calls_unknown",
      numbers: ["model_calls", "unpriced"],
      together: true,
      exactly: true,
    },
    { reason: "usd_unknown", numbers: ["usd"] },
  ]
)
  .superRefine(netModelHolds)
  .superRefine((role, ctx) => {
    if (role.top_unknown !== null && role.top.length > 0)
      ctx.addIssue({
        code: "custom",
        path: ["top"],
        message: "top is empty while top_unknown says the ranking is not known",
      });
  });

/**
 * One count of the experiment's grader over the window, read from the experiment's own MLflow
 * record (the recorder's copy of the grade store), never counted by this tool. Each reading of the
 * record is one push. The count runs between the pushes the CI grade listing takes: `start` is the
 * count at the newest push in the seven days before the window, or, when those days hold none, at
 * the window's oldest graded push while the window holds two or more; `end` is the count at the
 * window's newest push. The record finds each push by its revision and its push time, so a commit
 * pushed twice is two pushes. An endpoint push whose grade does not stand (its grade failed, CI is
 * still grading it, or its grading saved no result), that the record holds no reading of, or whose
 * reading does not hold the count leaves it null, and no other push stands in for it. Where the CI
 * grades cannot name the pushes, the record's own readings do: its newest reading of the seven days
 * before the window, or else the window's oldest reading while the window holds two or more, and
 * the window's newest reading. A reading with the not-graded mark then gives no count, and the
 * reason beside a known count says that failed grades and pushes CI is still grading are not
 * checked. `from` and `through` are the times of known endpoints. `added` is `end` minus `start`,
 * and is negative when the grader counts fewer at the end. `covers_window` is true exactly when
 * `start` comes from before the window. `total` is the release's denominator at `end`, null where
 * the record holds none. A count with no push to start or end from is null with its reason, never
 * 0. A reason beside a known count says what the count may miss, such as grades after the record's
 * last read, a listing that may be incomplete, or two measures the one count cannot both give.
 */
const graderCountMembers = {
  start: count.nullable(),
  end: count.nullable(),
  added: z.int().nullable(),
  from: timestampSchema.nullable(),
  through: timestampSchema.nullable(),
  covers_window: z.boolean().nullable(),
  total: count.nullable(),
};

function graderCountHolds(
  graded: z.output<z.ZodObject<typeof graderCountMembers>>,
  ctx: z.RefinementCtx
) {
  const refuse = (path: string, message: string) =>
    ctx.addIssue({ code: "custom", path: [path], message });
  const known = graded.start !== null && graded.end !== null;
  if ((graded.added === null) === known)
    refuse("added", "added is known exactly when start and end are");
  if (known && graded.added !== (graded.end ?? 0) - (graded.start ?? 0))
    refuse("added", "added is end minus start");
  if ((graded.from === null) !== (graded.start === null))
    refuse("from", "from is the time of start, and null exactly when start is");
  if ((graded.through === null) !== (graded.end === null))
    refuse("through", "through is the time of end, and null exactly when end is");
  if ((graded.covers_window === null) !== (graded.added === null))
    refuse("covers_window", "covers_window is null exactly when added is");
}

/** The grader's point theorems: `checked.points`, over `total.points`. */
const pointCountSchema = withReasons(z.strictObject({ ...graderCountMembers, reason }), [
  { reason: "reason", numbers: ["added"] },
]).superRefine(graderCountHolds);

/**
 * The grader's proved functions: at each graded commit whose function verdicts the record holds
 * (`functions.judged` 1), `functions.proved` plus `functions.linked`, over `total.functions`.
 * `linked` and `unmeasured` are `functions.linked` and `functions.unmeasured` at `end`, beside the
 * count, so the reader sees how many functions the grader could not judge. The verdicts rest on
 * the team's contracts, so CI's checked counts do not include them.
 */
const functionCountSchema = withReasons(
  z.strictObject({
    ...graderCountMembers,
    linked: count.nullable(),
    unmeasured: count.nullable(),
    reason,
  }),
  [{ reason: "reason", numbers: ["added"] }]
).superRefine(graderCountHolds);

/**
 * Agent work and model cost over the window, each divided by one grader count's `added`. Each
 * number is null, with its reason, when `added` is not known or is not positive, and when its
 * total is not known; over a positive `added` a known total gives a known number (both checked on
 * the item). A reason beside a known number is the count's own reason, such as a window past the
 * record's last read, so the number may miss what the count misses (checked on the item).
 */
const perCountSchema = withReasons(
  z.strictObject({
    /** `total.parts.work` over `added`, rounded down to a whole millisecond. */
    work_ms: z.int().nonnegative().nullable(),
    work_ms_reason: reason,
    usd: dollars.nullable(),
    usd_reason: reason,
    added: z.int().nullable(),
  }),
  [
    { reason: "work_ms_reason", numbers: ["work_ms"] },
    { reason: "usd_reason", numbers: ["usd"] },
  ]
).superRefine((perCount, ctx) => {
  if (perCount.added !== null && perCount.added > 0) return;
  for (const number of ["work_ms", "usd"] as const)
    if (perCount[number] !== null)
      ctx.addIssue({
        code: "custom",
        path: [number],
        message: `${number} is null while added is ${perCount.added === null ? "not known" : "not positive"}`,
      });
});

/**
 * One grade row of a measure. Its build counts and points are the run's checked counts, known only
 * when their evidence is `ok`, and a null count needs the run's `reason`. Its other fields,
 * `totals` (the denominators) among them, are as the scoped reader returns them: the producer sends
 * null where a field does not apply, and that null needs no reason.
 */
const gradeRunSchema = withReasons(
  z.strictObject({
    /** `repository_id` and `repo` are shown for audit only. */
    repository_id: z.int().positive().nullable(),
    repo: name.nullable(),
    branch: name.nullable(),
    commit: name.nullable(),
    release_slug: name.nullable(),
    release_commit: name.nullable(),
    /** The workflow run, not the experiment. */
    run_id: z.int().positive().nullable(),
    run_attempt: z.int().positive().nullable(),
    pushed_at: timestampSchema.nullable(),
    graded_at: timestampSchema.nullable(),
    loaded_at: timestampSchema.nullable(),
    state: name.nullable(),
    reason,
    decision_url: name.nullable(),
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
);

/**
 * One measure of the grades; no number is summed across measures. `runs` is an empty list only
 * when a complete listing covers every source of the window: otherwise it is null, and so is
 * `added`. `before` is the current grading attempt of the measure's newest push in the seven days
 * before the window, null with that push's reason when it supplies no counts. `added` runs from
 * `before`, or, when the seven days give no push, from the window's oldest `graded` run, to the
 * current grading attempt of the window's newest push. When either endpoint supplies no counts,
 * `added` is null with its reason, and no older push or attempt stands in (the grade
 * read's plan).
 */
const gradeMeasureSchema = withReasons(
  z.strictObject({
    measure: name,
    /**
     * As the projection sends them, null where a field cannot be verified. A row with no interval
     * or no state leaves `runs` unknown, and the measure's `reason` says why.
     */
    coverage: z.array(
      z.strictObject({
        covered_from: timestampSchema.nullable(),
        covered_until: timestampSchema.nullable(),
        listed_at: timestampSchema.nullable(),
        state: name.nullable(),
        reason,
      })
    ),
    before: gradeRunSchema.nullable(),
    runs: z.array(gradeRunSchema).nullable(),
    added: z
      .strictObject({
        /** Each count is null on its own when it is null at either endpoint. */
        build_functions: z.int().nullable(),
        points: z.int().nullable(),
        from: timestampSchema,
        through: timestampSchema,
        covers_window: z.boolean(),
      })
      .nullable(),
    reason,
  }),
  [{ reason: "reason", numbers: ["before", "runs", "added"] }]
).superRefine((measure, ctx) => {
  const refuse = (path: string[], message: string) =>
    ctx.addIssue({ code: "custom", path, message });
  const { before, runs, added } = measure;
  if (before !== null && before.state !== "graded")
    refuse(["before", "state"], "before is a graded run");
  if (added === null) return;
  const graded = runs?.filter((run) => run.state === "graded").length ?? 0;
  if (runs === null) refuse(["added"], "added is null while runs is not known");
  else if (graded === 0) refuse(["added"], "added is null while the window has no graded run");
  else if (before === null && graded < 2)
    refuse(["added"], "added is null with no before and fewer than two graded runs in the window");
  if (added.covers_window !== (before !== null))
    refuse(["added", "covers_window"], "covers_window is true exactly when before is an endpoint");
  for (const field of ["build_functions", "points"] as const)
    if (
      added[field] === null &&
      !new RegExp(`(^|[^A-Za-z0-9_])${field}($|[^A-Za-z0-9_])`).test(measure.reason ?? "")
    )
      refuse(["reason"], `reason must name ${field}, which added sends as null`);
});

/** The MLflow metrics of an experiment, in the order the run records them. */
const recordMetrics = [
  "checked.points",
  "total.points",
  "checked.built.functions",
  "checked.built.proofs",
  "checked.built.links",
  "total.functions",
  "functions.proved",
  "functions.linked",
  "functions.not_proved",
  "functions.unmeasured",
  "functions.judged",
] as const;

const readingValues = z.strictObject(
  Object.fromEntries(recordMetrics.map((key) => [key, z.number().optional()])) as Record<
    (typeof recordMetrics)[number],
    z.ZodOptional<z.ZodNumber>
  >
);

/**
 * When a source was read, the newest publication read for the window, and that publication's
 * time. A page shows a source's age from `published_at`, so a null one needs the source's reason.
 */
const sourceSchema = withReasons(
  z.strictObject({
    observed_at: timestampSchema.nullable(),
    version: z.string().min(1).nullable(),
    published_at: timestampSchema.nullable(),
    reason,
  }),
  [{ reason: "reason", numbers: ["published_at"] }]
);

/**
 * The instant a time of the answer names, read by `utcNanos`, the routes' one parser, so that two
 * times are the same instant exactly when the routes would read them so; null when it reads none.
 */
function instantOf(time: string): bigint | null {
  const ns = utcNanos(time);
  return typeof ns === "bigint" ? ns : null;
}

/** The seven days before a window in which a grader count's standing reading can be, in ns. */
const standingNs = 7n * 24n * 3_600_000n * 1_000_000n;

/**
 * Each source but the merge facts names its publication by a time, and `published_at` is that
 * instant; the merge facts' version is the store's opaque name, beside the publication's run time.
 */
const sourcesSchema = z
  .strictObject({
    sessions: sourceSchema,
    calls: sourceSchema,
    merges: sourceSchema,
    grades: sourceSchema,
    record: sourceSchema,
  })
  .superRefine((sources, ctx) => {
    for (const source of ["sessions", "calls", "grades", "record"] as const) {
      const { version, published_at } = sources[source];
      const instant = version === null ? null : instantOf(version);
      const same =
        version === null
          ? published_at === null
          : instant !== null && published_at !== null && instant === instantOf(published_at);
      if (!same)
        ctx.addIssue({
          code: "custom",
          path: [source, "published_at"],
          message: `published_at is the instant of ${source}'s version`,
        });
    }
  });

const itemMembers = z.strictObject({
  experiment: experimentIdSchema,
  /** Null on the top-level item, which takes the ID. */
  label: name.nullable(),
  window: windowSchema,
  total: withReasons(
    z.strictObject({
      /**
       * 0 once the membership gate proves that no session of the experiment is in the window: no
       * record of a session is then missing. Before that, a read with no eligible tie gives null,
       * with the reason.
       */
      sessions: count.nullable(),
      sessions_unknown: reason,
      hours: count.nullable(),
      hours_unknown: reason,
      open_ms: milliseconds.nullable(),
      open_ms_unknown: reason,
      parts: partsSchema,
      parts_unknown: partReasonsSchema,
      parts_may_include: partReasonsSchema,
      unmeasured: count.nullable(),
      tools: toolsSchema,
      tools_unknown: reason,
      tools_work_unknown: reason,
    }),
    [
      { reason: "sessions_unknown", numbers: ["sessions", "unmeasured"], together: true },
      { reason: "hours_unknown", numbers: ["hours"], exactly: true },
      { reason: "open_ms_unknown", numbers: ["open_ms"] },
    ]
  ).superRefine((total, ctx) => {
    // A reason beside a known count says what it may miss, and a count of none that may miss a
    // session is not known: shown as 0, it would show an unknown as 0. `exactly` already holds
    // `hours` to the same rule.
    if (total.sessions !== 0) return;
    if (total.sessions_unknown !== null)
      ctx.addIssue({
        code: "custom",
        path: ["sessions_unknown"],
        message: "0 sessions is a proved count, so sessions_unknown is null beside it",
      });
    if (total.unmeasured !== 0)
      ctx.addIssue({
        code: "custom",
        path: ["unmeasured"],
        message: "no session is in the window, so none of them is unmeasured",
      });
  }),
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
      tools_work_unknown: reason,
    }),
    [
      { reason: "sessions_unknown", numbers: ["sessions"] },
      { reason: "usd_unknown", numbers: ["usd"] },
    ]
  ),
  /**
   * The experiment's merged pull requests in the window, from the scoped merge facts read. They are
   * not proofs: the grader's counts are in `proofs`. `merges` is null, with the reason, while the
   * facts do not cover the window; a reason beside a known count says what the facts leave
   * unsettled, such as the pull request of a merge commit. `repositories` names each repository
   * that the facts cover for the window once, in name order. Each `days` item's `day` is the UTC
   * midnight that starts the day.
   */
  merged_pulls: withReasons(
    z.strictObject({
      repositories: z.array(name),
      merges: count.nullable(),
      reason,
      days: z.array(z.strictObject({ day: timestampSchema, merges: count })),
      pulls: z.array(
        z.strictObject({
          repo: name,
          /**
           * Null when the facts do not settle the merge commit's pull request: they name two pull
           * requests for it, or none. The merge still counts in `merges` and `days`.
           */
          number: z.int().positive().nullable(),
          sha: name,
          merged_at: timestampSchema,
        })
      ),
    }),
    [{ reason: "reason", numbers: ["merges"] }]
  ),
  /**
   * The delivered proofs: the grader's counts over the window, as the record holds them. For
   * Verified Linux, `points` is the grader's point theorems (`pointCountSchema`) and `functions`
   * its proved functions (`functionCountSchema`).
   */
  proofs: z.strictObject({ points: pointCountSchema, functions: functionCountSchema }),
  /** Work and cost per point theorem and per proved function: one figure for each count of `proofs`. */
  per_proof: z.strictObject({ points: perCountSchema, functions: perCountSchema }),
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
   * The experiment's own MLflow record (plan T2b): the one run the experiment keeps, as recorded.
   * Unknown is `readings: []` with a reason, and no reading in the window makes it unknown.
   * `readings_unknown` follows `tools_unknown`: readings that may miss some of the window say so
   * as a whole beside the readings they hold, such as a window that runs past the record's last
   * read; it is null while the record is unknown, whose `reason` then says why. A run the record
   * names without a name has a null `run_name`. Null where the server reads no record, with the
   * reason in `sources.record`.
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
      readings_unknown: reason,
    })
    .superRefine((record, ctx) => {
      if ((record.readings.length === 0) !== (record.reason !== null))
        ctx.addIssue({
          code: "custom",
          path: ["reason"],
          message: "the record is unknown, with a reason, exactly when it has no reading",
        });
      if (record.readings.length === 0 && record.readings_unknown !== null)
        ctx.addIssue({
          code: "custom",
          path: ["readings_unknown"],
          message: "readings_unknown stands beside readings; with none, the reason says why",
        });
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
    // A failed read of the sessions, or one with no eligible tie while membership is not proved,
    // gives no hours and no known role. A read whose roles are known keeps their published hours,
    // though a role's session count is unknown (API design, `total`: `total.hours` is null when
    // the read of the sessions fails).
    if (
      item.total.sessions === null &&
      item.total.hours !== null &&
      !item.roles.some(({ sessions_unknown }) => sessions_unknown !== null)
    )
      refuse(
        ["total", "hours"],
        "total.hours is null while total.sessions is, but for a role's unknown count"
      );
    // A role's hours are not known while one of its tied sessions has no published hour.
    for (const [index, role] of item.roles.entries()) {
      const rows = [...role.top, ...(item.sessions ?? []).filter((row) => row.role === role.role)];
      if (role.hours !== null && rows.some((row) => row.hours === null))
        refuse(["roles", index, "hours"], `a session of ${role.role} has no published hour`);
    }
    const windowFrom = instantOf(item.window.from);
    const windowTo = instantOf(item.window.to);
    for (const kind of ["points", "functions"] as const) {
      const perCount = item.per_proof[kind];
      const count = item.proofs[kind];
      if (perCount.added !== count.added)
        refuse(["per_proof", kind, "added"], `per_proof.${kind}.added is proofs.${kind}.added`);
      // The route divides every known total by a positive added, so over one a number is null
      // exactly when its total is.
      const divides = perCount.added !== null && perCount.added > 0;
      for (const [number, total, member] of [
        ["work_ms", item.total.parts.work, "total.parts.work"],
        ["usd", item.cost.usd, "cost.usd"],
      ] as const) {
        if (total === null && perCount[number] !== null)
          refuse(
            ["per_proof", kind, number],
            `per_proof.${kind}.${number} is null while ${member} is`
          );
        if (divides && total !== null && perCount[number] === null)
          refuse(
            ["per_proof", kind, number],
            `per_proof.${kind}.${number} is known while ${member} is and added is positive`
          );
      }
      for (const [number, why] of [
        ["work_ms", "work_ms_reason"],
        ["usd", "usd_reason"],
      ] as const)
        if (perCount[number] !== null && perCount[why] !== count.reason)
          refuse(
            ["per_proof", kind, why],
            `the reason beside a known per_proof.${kind}.${number} is proofs.${kind}.reason`
          );
      // The count's endpoints are readings of the record: `through` in the window, `from` in it or
      // in the seven days before it, and never after `through`.
      const from = count.from === null ? null : instantOf(count.from);
      const through = count.through === null ? null : instantOf(count.through);
      if (windowFrom === null || windowTo === null) continue;
      if (through !== null && (through < windowFrom || through >= windowTo))
        refuse(["proofs", kind, "through"], "through is the time of a reading in the window");
      if (from !== null && from < windowFrom - standingNs)
        refuse(["proofs", kind, "from"], "from is at most seven days before the window");
      if (from !== null && through !== null && from > through)
        refuse(["proofs", kind, "from"], "from is not after through");
      if (
        from !== null &&
        count.covers_window !== null &&
        count.covers_window !== from < windowFrom
      )
        refuse(
          ["proofs", kind, "covers_window"],
          "covers_window is true exactly when from is before the window"
        );
    }
    // The record's version is the time of its newest reading, and null while it is unknown.
    const { record } = item;
    const readings = record !== null && record.reason === null ? record.readings : [];
    let newest: bigint | null = null;
    for (const [index, reading] of readings.entries()) {
      const at = instantOf(reading.at);
      if (at === null)
        refuse(["record", "readings", index, "at"], "a reading's time is not a time");
      else if (newest === null || at > newest) newest = at;
    }
    const { version } = item.sources.record;
    if (newest === null && version !== null)
      refuse(["sources", "record", "version"], "the record's version is null while it is unknown");
    if (newest !== null && (version === null || instantOf(version) !== newest))
      refuse(["sources", "record", "version"], "the record's version is its newest reading's time");
  })
  .meta({ description: rulesBeyondJsonSchema });

/**
 * `GET /projects/{key}/activity/experiments`: the project's confirmed experiment labels, each with
 * its sessions in the window. `total` is null while the list may be incomplete (R8 over R1.4's
 * count), with `total_unknown` saying why; a chooser page has no generation pin.
 */
export const experimentCollectionSchema = withReasons(
  listSchema(
    withReasons(
      z.strictObject({
        label: name,
        /** A listed item is a confirmed experiment, so it always names one. */
        experiment: experimentIdSchema,
        /**
         * 0 once the membership gate proves that no session of the label is in the window, as its
         * item counts it. Before that, a label with no returned tie has a null count, with the
         * reason.
         */
        sessions: count.nullable(),
        sessions_unknown: reason,
      }),
      [{ reason: "sessions_unknown", numbers: ["sessions"] }]
    ).superRefine((item, ctx) => {
      // A reason beside a count says what it may miss, and a count of none that may miss a session
      // is not known: shown as 0, it would show an unknown as 0.
      if (item.sessions === 0 && item.sessions_unknown !== null)
        ctx.addIssue({
          code: "custom",
          path: ["sessions_unknown"],
          message: "0 sessions is a proved count, so sessions_unknown is null beside it",
        });
    })
  ).extend({
    total: count.nullable(),
    total_unknown: z
      .strictObject({
        /**
         * A linked experiment candidate that is not verified, a refused membership read, a window
         * the server's read model does not cover, whose `detail` names the span it does cover, or
         * membership records the store does not show complete, so a label could be missing.
         */
        reason: z.enum([
          "unverified_candidate",
          "membership_refused",
          "window_not_covered",
          "membership_not_proved",
        ]),
        detail: name,
      })
      .nullable(),
    window: windowSchema,
  }),
  [{ reason: "total_unknown", numbers: ["total"], exactly: true }]
).meta({ description: rulesBeyondJsonSchema });

/**
 * A selection's tool classes. Beside the item route's classes, the comparison lists each class
 * that a published session lists while the item's totals by class are not known, so that each
 * class keeps its share measure: such a class's `ms` and `starts` are null, with the reason in
 * `tools_unknown`.
 */
const selectionToolsSchema = z.array(
  z.strictObject({
    class: name,
    ms: milliseconds.nullable(),
    work_ms: milliseconds.nullable(),
    starts: count.nullable(),
  })
);

/** A null `ms` or `starts` of a selection's tool class needs `tools_unknown` as its reason. */
function toolNumbersHaveReason(
  window: { tools: z.output<typeof selectionToolsSchema>; tools_unknown: string | null },
  ctx: z.RefinementCtx
) {
  if (window.tools_unknown !== null) return;
  const index = window.tools.findIndex((tool) => tool.ms === null || tool.starts === null);
  if (index !== -1)
    ctx.addIssue({
      code: "custom",
      path: ["tools_unknown"],
      message: `tools_unknown must give the reason for the null numbers of tools[${index}]`,
    });
}

/**
 * The item route's numbers for one selection or period of its window. A null number keeps its
 * reason in its `*_unknown` member, or for `points`, `functions`, `work_ms` and `usd` in its
 * `*_reason`. A `*_reason` also names a source read only to a time before the window's end, beside
 * the number as read. `points` and `functions` are the item's `proofs.points.added` and
 * `proofs.functions.added`: the grader's counts, which can be negative. `merges` is the item's
 * `merged_pulls.merges`: merged pull requests, which are not proofs.
 */
const selectionNumbers = {
  points: z.int().nullable(),
  points_reason: reason,
  functions: z.int().nullable(),
  functions_reason: reason,
  merges: z.int().nonnegative().nullable(),
  merges_reason: reason,
  work_ms: milliseconds.nullable(),
  work_ms_reason: reason,
  usd: dollars.nullable(),
  usd_reason: reason,
  open_ms: milliseconds.nullable(),
  open_ms_unknown: reason,
  open_ms_reason: reason,
  parts: partsSchema,
  parts_unknown: partReasonsSchema,
  parts_reason: reason,
  parts_may_include: partReasonsSchema,
  tools: selectionToolsSchema,
  tools_unknown: reason,
  tools_work_unknown: reason,
  tools_reason: reason,
  /**
   * Each role's `parts.work`, and that part's reason in the role's `parts_unknown`. Like the
   * window's own `work_ms_reason`, it also names a session read that stops before the window's end,
   * beside the work as read, since that work comes from the same session records.
   */
  roles: z.array(
    withReasons(
      z.strictObject({ role: name, work_ms: milliseconds.nullable(), work_ms_reason: reason }),
      [{ reason: "work_ms_reason", numbers: ["work_ms"] }]
    )
  ),
};
const selectionReasons = [
  { reason: "points_reason", numbers: ["points"] },
  { reason: "functions_reason", numbers: ["functions"] },
  { reason: "merges_reason", numbers: ["merges"] },
  { reason: "work_ms_reason", numbers: ["work_ms"] },
  { reason: "usd_reason", numbers: ["usd"] },
  { reason: "open_ms_unknown", numbers: ["open_ms"] },
] as const;

const periodSchema = withReasons(
  z.strictObject({
    from: timestampSchema,
    to: timestampSchema,
    ...selectionNumbers,
    sources: sourcesSchema,
  }),
  selectionReasons
).superRefine(toolNumbersHaveReason);

/** A measure whose sample is the observed open session hours. */
const timeSplitMeasure = `part_share:(${experimentParts.join("|")})|tool_share:.+|role_share:.+`;

/**
 * The proof rates: each grader count of the item's `proofs` per agent hour and per dollar. No
 * minimum sample is measured for a grader count, so each is "not verifiable" until one is.
 */
export const proofRateMeasures = [
  "points_per_agent_hour",
  "points_per_dollar",
  "functions_per_agent_hour",
  "functions_per_dollar",
] as const;

/**
 * The merge rate: merged pull requests per agent hour. Its verdict compares the difference with
 * `spread_threshold`, a calibrated multiple of the spread.
 */
export const mergeRateMeasure = "merged_pulls_per_agent_hour";

/**
 * A measure's name. Tool classes and roles are as the item route writes them, so the name is a
 * pattern over those, not a closed list.
 */
const measureSchema = z
  .string()
  .regex(new RegExp(`^(${proofRateMeasures.join("|")}|${mergeRateMeasure}|${timeSplitMeasure})$`));

/**
 * A rate is a count of eligible rows over a positive denominator that already counts those rows,
 * so a value outside [0, 1] is not a rate the module can compute. Only a design that replaces the
 * shipped calibration records can give such counts, and the server refuses that answer rather than
 * serve a rate nobody measured (T3Lead6, 29 December).
 */
const rate = z.number().min(0).max(1);

const measureValues = {
  measure: measureSchema,
  baseline: z.number().nullable(),
  baseline_reason: reason,
  compared: z.number().nullable(),
  compared_reason: reason,
  /** The compared value minus the baseline value; null when either is, whose reasons say why. */
  difference: z.number().nullable(),
  spread: z.number().nullable(),
  spread_reason: reason,
  /** A fraction, not a percentage; each verdict carries the rates it was decided under. */
  false_alarm_rate: rate.nullable(),
  false_alarm_rate_reason: reason,
  detection_rate: rate.nullable(),
  detection_rate_reason: reason,
  /**
   * Each held-out experiment of the calibration that could not be judged: too few judged pairs, or
   * too few other experiments with enough of them to fit its multiplier. Empty when the measure has
   * no calibration record or every held-out experiment was judged.
   */
  unjudged_experiments: z.array(
    z.strictObject({ experiment: name, judged_pairs: z.number().int().nonnegative() })
  ),
  /** The difference in issue-assigned shares, and the threshold the verdict judges it against. */
  issue_difference: z.number().nullable(),
  issue_threshold: z.number().nullable(),
  /** The merge rate's threshold: the calibrated multiplier times the spread; null otherwise. */
  spread_threshold: z.number().nullable(),
};
const measureReasons = [
  { reason: "baseline_reason", numbers: ["baseline"], exactly: true },
  { reason: "compared_reason", numbers: ["compared"], exactly: true },
  { reason: "spread_reason", numbers: ["spread"], exactly: true },
  // Unlike `model_calls` and `unpriced`, the two rates are not null together: T3's fitCalibration
  // gives cells with false alarms measured and detection not, and the reverse.
  { reason: "false_alarm_rate_reason", numbers: ["false_alarm_rate"], exactly: true },
  { reason: "detection_rate_reason", numbers: ["detection_rate"], exactly: true },
] as const;

const comparisonMembers = z.strictObject({
  method: z.strictObject({
    periods: z.literal(4),
    /**
     * Deprecated, and still sent so a reader's schema keeps working: no verdict depends on it. Each
     * measure's `issue_threshold` is the active threshold.
     */
    margin: z.number().nonnegative(),
    /**
     * The fewest observed open session hours of each time-split measure. A null or absent entry
     * sets no minimum.
     */
    smallest_open_hours: z.record(
      z.string().regex(new RegExp(`^(${timeSplitMeasure})$`)),
      z.number().nonnegative().nullable()
    ),
    rule: name,
  }),
  form: z.enum(["before_after", "two_selections"]),
  change_at: timestampSchema.nullable(),
  selections: z
    .array(
      withReasons(
        z.strictObject({
          experiment: name,
          from: timestampSchema,
          to: timestampSchema,
          ...selectionNumbers,
          periods: z.array(periodSchema).length(4),
          sources: sourcesSchema,
        }),
        selectionReasons
      ).superRefine(toolNumbersHaveReason)
    )
    .length(2),
  measures: z.array(
    z
      .union([
        withReasons(
          z.strictObject({
            ...measureValues,
            verdict: z.literal("not_verifiable"),
            reason: name,
          }),
          measureReasons
        ),
        withReasons(
          z.strictObject({
            ...measureValues,
            verdict: z.enum(["real", "too_small_to_tell"]),
            reason: z.null(),
          }),
          measureReasons
        ),
      ])
      .superRefine((scored, ctx) => {
        const refuse = (member: string, message: string) =>
          ctx.addIssue({ code: "custom", path: [member], message });
        if ((scored.difference === null) !== (scored.baseline === null || scored.compared === null))
          refuse("difference", "difference is null exactly when baseline or compared is");
        if (scored.verdict === "not_verifiable") return;
        // The framework's order ("The verdict", cases 4 and 5): a needed number that is null, in a
        // selection or in a period that gives the spread, and then a spread of 0, as from four
        // equal periods, each leave the measure not verifiable.
        if (scored.baseline === null || scored.compared === null || scored.spread === null)
          refuse("verdict", "a null baseline, compared value or spread makes it not_verifiable");
        if (scored.spread === 0) refuse("verdict", "a spread of 0 makes it not_verifiable");
        // A verdict carries the rates it was decided under (API design, `measures`). The producer
        // also needs detection of at least half; the contract does not state it, so no check does.
        if (scored.false_alarm_rate === null || scored.false_alarm_rate > 0.05)
          refuse(
            "false_alarm_rate",
            "a verdict is decided under a measured false-alarm rate of at most 0.05"
          );
        if ((proofRateMeasures as readonly string[]).includes(scored.measure))
          refuse(
            "verdict",
            "a proof rate has no verdict while no minimum sample of a grader count is measured"
          );
        if (scored.measure === mergeRateMeasure) {
          const { difference, spread_threshold: threshold } = scored;
          if (
            scored.verdict === "real" &&
            (difference === null || threshold === null || Math.abs(difference) <= threshold)
          )
            refuse(
              "spread_threshold",
              "a real difference in merged pull requests per agent hour has an absolute value above spread_threshold"
            );
          return;
        }
        const { issue_difference: difference, issue_threshold: threshold } = scored;
        if (
          scored.verdict === "real" &&
          (difference === null || threshold === null || Math.abs(difference) <= threshold)
        )
          refuse(
            "issue_difference",
            "a real difference in issue-assigned shares has an absolute value above issue_threshold"
          );
      })
  ),
});

type ComparisonAnswer = z.output<typeof comparisonMembers>;
type ShareWindow = z.output<typeof periodSchema>;

/**
 * The measures are one of each: the proof rates, the merge rate, a share of each of the 20 parts,
 * and a share of each tool class and each role that a selection or a period lists (API design,
 * `measure`).
 */
function holdsEachMeasure(answer: ComparisonAnswer, ctx: z.RefinementCtx) {
  const windows = answer.selections.flatMap((selection) => [selection, ...selection.periods]);
  const expected = new Set([
    ...proofRateMeasures,
    mergeRateMeasure,
    ...experimentParts.map((part) => `part_share:${part}`),
    ...windows.flatMap((window) => window.tools.map((tool) => `tool_share:${tool.class}`)),
    ...windows.flatMap((window) => window.roles.map((role) => `role_share:${role.role}`)),
  ]);
  const seen = new Set<string>();
  answer.measures.forEach(({ measure }, i) => {
    if (seen.has(measure) || !expected.has(measure))
      ctx.addIssue({
        code: "custom",
        path: ["measures", i, "measure"],
        message: seen.has(measure)
          ? `${measure} is given once`
          : `${measure} names a tool class or a role that no selection or period lists`,
      });
    seen.add(measure);
  });
  const missing = [...expected].filter((measure) => !seen.has(measure));
  if (missing.length > 0)
    ctx.addIssue({
      code: "custom",
      path: ["measures"],
      message: `the measures leave out ${missing.join(", ")}`,
    });
}

/**
 * The texts that a part or tool share of `window` gives when the window's own members leave it
 * unknown, its input's reason first and then `open_ms_unknown` (API design, `measure`); null while
 * they let it be a number. A divisor of 0 leaves it unknown with no set text. A role share and a
 * proof rate divide by other numbers, so they give null here.
 */
function unknownShare(window: ShareWindow, measure: string): string[] | null {
  const texts: string[] = [];
  let unknown = false;
  if (measure.startsWith("tool_share:")) {
    const why = window.tools_unknown ?? window.tools_work_unknown;
    if (why !== null) {
      unknown = true;
      texts.push(why);
    }
  } else {
    const part = experimentParts.find((name) => measure === `part_share:${name}`);
    if (part === undefined) return null;
    if (window.parts[part] === null) {
      unknown = true;
      for (const entry of window.parts_unknown) if (entry.part === part) texts.push(entry.reason);
    }
  }
  if (window.open_ms === null) {
    unknown = true;
    if (window.open_ms_unknown !== null) texts.push(window.open_ms_unknown);
  }
  return unknown || window.open_ms === 0 ? texts : null;
}

/** Whether `reason` holds each of `texts` in their order; a text given twice appears once. */
function holdsInOrder(reason: string, texts: readonly string[]) {
  let from = 0;
  for (const text of new Set(texts)) {
    const at = reason.indexOf(text, from);
    if (at < 0) return false;
    from = at + text.length;
  }
  return true;
}

/**
 * A part or tool share is null, never 0, in each selection and each period whose own members leave
 * it unknown, and its reason gives theirs. The spread comes from the baseline's periods in
 * `before_after` and from both selections' periods in `two_selections`, so in `before_after` a null
 * in an after period leaves the spread known.
 */
function sharesFollowTheirInputs(answer: ComparisonAnswer, ctx: z.RefinementCtx) {
  const [baseline, compared] = answer.selections;
  if (baseline === undefined || compared === undefined) return;
  const spreadPeriods =
    answer.form === "before_after" ? baseline.periods : [...baseline.periods, ...compared.periods];
  answer.measures.forEach((scored, i) => {
    for (const [selection, member] of [
      [baseline, "baseline"],
      [compared, "compared"],
    ] as const) {
      const texts = unknownShare(selection, scored.measure);
      if (texts === null) continue;
      if (scored[member] !== null)
        ctx.addIssue({
          code: "custom",
          path: ["measures", i, member],
          message: `${member} is null while that selection leaves ${scored.measure} unknown`,
        });
      else if (!holdsInOrder(scored[`${member}_reason`] ?? "", texts))
        ctx.addIssue({
          code: "custom",
          path: ["measures", i, `${member}_reason`],
          message: `${member}_reason gives, in this order: ${texts.join(" | ")}`,
        });
    }
    if (
      scored.spread !== null &&
      spreadPeriods.some((period) => unknownShare(period, scored.measure) !== null)
    )
      ctx.addIssue({
        code: "custom",
        path: ["measures", i, "spread"],
        message: `spread is null while a period that gives it leaves ${scored.measure} unknown`,
      });
  });
}

/** `GET /activity/experiment-comparison`; T3 owns the method that computes it. */
export const experimentComparisonSchema = comparisonMembers
  .superRefine((answer, ctx) => {
    // A change date asks for one experiment before and after it; without one, two selections.
    if ((answer.change_at !== null) !== (answer.form === "before_after"))
      ctx.addIssue({
        code: "custom",
        path: ["form"],
        message: "the form is before_after exactly when change_at is set",
      });
    holdsEachMeasure(answer, ctx);
    sharesFollowTheirInputs(answer, ctx);
  })
  .meta({ description: rulesBeyondJsonSchema });
