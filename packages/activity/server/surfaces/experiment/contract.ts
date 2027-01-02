import { z } from "zod";
import { receiptSchema, timestampSchema, withheldSchema } from "../../../shared/contract";
import { recordMetrics } from "../../../shared/experiment-record";
import { experimentWindowSchema } from "../../../shared/experiment-window";
import { timePartsSchema } from "../../../shared/timeline";

const count = z.int().nonnegative();
const milliseconds = z.number().nonnegative();
const dollars = z.number().nonnegative();

/** A class of tool call as the pipeline names it, and its time. */
const classTime = z.strictObject({ class: z.string().min(1), ms: milliseconds });

export const toolDaySource = "events.tool_call_days_scoped";
export const toolDayCutLimit = "Tool time may include writes after the cut.";
export const toolCostCoverageSource = "experiment tool time and model cost";

const mergeKinds = ["proof", "proofChange", "other", "unknown"] as const;

/**
 * The result of comparing a revision's Lean or Rocq proof declarations. A merge of kind `proof`
 * adds a proof by completing work on a named declaration or a group of moved declarations.
 * `proofChange` means the revision changes a proof without adding one. `other` means the verified
 * files contain no proof declarations. `unknown` means the declaration comparison or required
 * merge attribution could not be verified.
 */
export type MergeKind = (typeof mergeKinds)[number];

const sourceSchema = z.strictObject({
  observedAt: timestampSchema.nullable(),
  reason: z.string().min(1).nullable(),
});

/**
 * One source of the page's numbers. `observedAt` is the source observation time or null when
 * there is no read. `reason` describes any gap or latest refresh failure. The page checks age
 * from `publishedAt` where the source sends it and `observedAt` otherwise. A null publication
 * time leaves the age unknown.
 */
export type ExperimentSource = z.infer<typeof sourceSchema>;

const versionedSourceSchema = sourceSchema.safeExtend({
  version: z.string().min(1).nullable().optional(),
  publishedAt: timestampSchema.nullable().optional(),
});

/** The cause of a failed scoped grade read, with the provider's numeric facts when available. */
export const gradeFailureSchema = z.strictObject({
  kind: z.enum(["missing_function", "refused", "timeout", "corrupt_answer"]),
  httpStatus: z.int().min(100).max(599).optional(),
  clickHouseCode: z.int().nonnegative().optional(),
});

const gradeSourceSchema = versionedSourceSchema.safeExtend({
  failure: gradeFailureSchema.optional(),
  /** Global grade refresh or publication failure, separately from the individual measure reasons. */
  refreshReason: z.string().min(1).nullable().optional(),
});

/**
 * The source of the experiment's own record: `observedAt` is the time of the read the shown
 * record comes from (a failed read keeps the last good read's time), and the record holds
 * MLflow's readings at or before it; `version` is the time of the newest reading in the window,
 * null while the record is unknown; `reason` says why the record is not from the last refresh.
 */
const recordSourceSchema = z.strictObject({
  observedAt: timestampSchema.nullable(),
  version: timestampSchema.nullable(),
  reason: z.string().min(1).nullable(),
});

/** One reading of the record: its time, its step and the value of each metric recorded there. */
const recordReadingSchema = z.strictObject({
  at: timestampSchema,
  step: z.int(),
  /** A metric with no value at this time and step is absent, which is not a recorded 0. */
  values: z.partialRecord(z.enum(recordMetrics), z.number()),
});

const recordRunSchema = z.strictObject({
  /** The experiment the record is kept under. */
  experiment: z.string().min(1),
  /** The run of that experiment, null where the record names no single run. */
  runId: z.string().min(1).nullable(),
  runName: z.string().nullable(),
  /** The run's own repository tag, for audit: it selects no merge and no grade. */
  repository: z.string().min(1).nullable(),
  /** Each reading in the window, oldest first; empty while the run's readings are unknown. */
  readings: z.array(recordReadingSchema),
  /**
   * Why this run's readings are unknown, or, beside readings, that the window runs past the last
   * read of its record, whose time it names; null when the readings are the record for the whole
   * window.
   */
  reason: z.string().min(1).nullable(),
  /** The time of the newest reading in the window, null while they are unknown. */
  version: timestampSchema.nullable(),
});

/**
 * What the experiment records of itself, as recorded: no number here is computed from another,
 * and a recorded 0 is 0 while an unknown reading is empty with its reason. It is not the CI
 * grade (`graded`), and it classifies no merge.
 */
const recordSchema = z.strictObject({
  /** The metrics the record holds, in the order the page shows them. */
  metrics: z.array(z.enum(recordMetrics)),
  /** One entry for each record the selected experiments keep; two that keep one show it once. */
  runs: z.array(recordRunSchema),
  /** Why the whole record is unknown; null when a run of it has a reading in the window. */
  reason: z.string().min(1).nullable(),
});

export type GradeFailure = z.infer<typeof gradeFailureSchema>;

const reasonSchema = z.string().min(1).nullable().optional();
const workMeasuredThroughSchema = timestampSchema.nullable().optional();
const changedPathSchema = z.strictObject({
  path: z.string().min(1),
  reason: z.string().min(1).nullable(),
});

const changedPathsReasonSchema = z.enum([
  "attribution",
  "comparison_unavailable",
  "count",
  "declarations",
  "files",
  "fit",
  "name",
  "no_proof_paths",
  "saved",
]);

export type ChangedPathsReason = z.infer<typeof changedPathsReasonSchema>;

function revisionListing<Shape extends z.ZodRawShape>(shape: Shape) {
  return z.union([
    z.strictObject({
      ...shape,
      changedPaths: z.array(changedPathSchema).min(1),
      changedPathsReason: z.never().optional(),
    }),
    z.strictObject({
      ...shape,
      changedPaths: z.null(),
      changedPathsReason: changedPathsReasonSchema,
    }),
  ]);
}

const revisionIdentity = {
  /** The repository's full name, as the read gives it, for audit only. */
  repo: z.string().min(1),
  /** The repository's GitHub ID, as the read gives it, for audit only. */
  repositoryId: z.int().positive(),
  /** The run key the read resolved for the experiment, for audit only. */
  runKey: z.string().min(1),
  sha: z.string().min(1),
  kind: z.enum(mergeKinds),
};

/** One session of the selected experiments, with the issue and role that Legion gives it. */
const sessionSchema = z.strictObject({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  role: z.string().min(1),
  /** Null when the session links to no issue, or while it is withheld (see `withheldSessions`). */
  issueKey: z.string().min(1).nullable(),
  /** Null while the session is withheld (see `withheldSessions`). */
  title: z.string().nullable(),
  /**
   * Present, with a count of 1, when the session links to an issue that a recorded hold
   * withdraws: its title, its issue and its transcript are withheld.
   */
  withheldSessions: withheldSchema.optional(),
  /**
   * The session's agent work in the window. Null, with `workMsReason`, if a recovery read failed,
   * its host has no confirmed transcript cutoff, or certification misses part of its possible
   * activity in the window.
   */
  workMs: milliseconds.nullable(),
  workMsReason: reasonSchema,
  /** The confirmed, non-idle host cutoff limiting known work before the window's end. */
  workMeasuredThrough: workMeasuredThroughSchema,
  parts: timePartsSchema.nullable(),
  /**
   * The session's model cost. A missing call read, a call with no price, or a tool call with no
   * model call in the window or the preceding hour leaves the cost null, with `usdReason`. A
   * session with neither a tool call nor a model call costs zero only when the committed
   * transcript read proves that it had no message in the window. A priced call of $0 is known.
   */
  usd: dollars.nullable(),
  usdReason: reasonSchema,
  /** The session's three classes of tool call with the most time. */
  tools: z.array(classTime),
});

const gradeSchema = z.strictObject({
  commit: z.string().min(1),
  /** The commit's push time and, when the run was graded, its grade completion time. */
  pushedAt: timestampSchema,
  gradedAt: timestampSchema.nullable(),
  /**
   * Checked build counts require build evidence and checked points require collector evidence.
   * A run without a standing successful grade supplies no counts.
   */
  functions: count.nullable(),
  proofs: count.nullable(),
  links: count.nullable(),
  points: count.nullable(),
  /** Why the run or any count is unknown. */
  reason: z.string().min(1).nullable(),
});

const gradeChangeSchema = z.strictObject({
  functions: z.int().nullable(),
  points: z.int().nullable(),
  from: timestampSchema,
  through: timestampSchema,
  coversWindow: z.boolean(),
});

const gradeSummarySchema = z.strictObject({
  repositories: z.array(
    z.strictObject({
      repo: z.string().min(1),
      /** The latest standing grade in the preceding seven days for this attempt and measure. */
      before: gradeSchema.nullable(),
      /** Pushes at the start of the window are included. Pushes at the end are excluded. */
      grades: z.array(gradeSchema),
      added: gradeChangeSchema.nullable(),
    })
  ),
  /** The sum across repositories for this measure, or null when a change is unknown. */
  functionsAdded: z.int().nullable(),
  pointsAdded: z.int().nullable(),
  /** True when every repository's change starts before the window. */
  coversWindow: z.boolean(),
  /** Why a read or a change is unknown or incomplete. */
  reason: z.string().min(1).nullable(),
});

const gradeRunSchema = z.strictObject({
  ...gradeSchema.shape,
  repositoryId: z.string().nullable(),
  repo: z.string().nullable(),
  branch: z.string().nullable(),
  commit: z.string().nullable(),
  releaseSlug: z.string().nullable(),
  releaseCommit: z.string().nullable(),
  runId: z.string().nullable(),
  runAttempt: z.int().nullable(),
  pushedAt: timestampSchema.nullable(),
  loadedAt: timestampSchema.nullable(),
  state: z.string().nullable(),
  decisionUrl: z.string().nullable(),
  totals: z.strictObject({
    functions: count.nullable(),
    proofs: count.nullable(),
    links: count.nullable(),
    points: count.nullable(),
  }),
});

const gradeMeasureSchema = z.strictObject({
  measure: z.string().min(1),
  coverage: z.array(
    z.strictObject({
      coveredFrom: timestampSchema.nullable(),
      coveredUntil: timestampSchema.nullable(),
      listedAt: timestampSchema.nullable(),
      state: z.string().nullable(),
      reason: z.string().nullable(),
    })
  ),
  before: gradeRunSchema.nullable(),
  /** Null when the measure's listing is incomplete. An empty array is a known empty window. */
  runs: z.array(gradeRunSchema).nullable(),
  added: gradeChangeSchema.nullable(),
  reason: z.string().min(1).nullable(),
});

/**
 * The Experiment item read. Each figure with a reason member (`workMsReason`, `usdReason`) has
 * that reason beside it: null when the figure is known. An earlier server's answer has no such
 * member outside `perProof`; this server always sends it.
 */
export const experimentSchema = z.strictObject({
  receipt: receiptSchema.safeExtend({ window: experimentWindowSchema }),
  /** CI grades of one saved experiment attempt from `events.experiment_grade_facts_scoped`. */
  graded: gradeSummarySchema.safeExtend({
    /** Present when the scoped source provides a covered listing for at least one measure. */
    scoped: z.literal(true).optional(),
    /**
     * Independent listings and changes, in measure order. The outer repository list and
     * change fields describe a single measure only. Older servers sent only those fields.
     */
    measures: z.array(gradeMeasureSchema).optional(),
  }),
  /** What the experiment itself records, beside the merges and apart from the CI grades. */
  record: recordSchema,
  /**
   * The merged pull requests linked to the selected experiments' launches in the window, from the
   * scoped merge facts read `v-experiment-merge-facts` (the view
   * `events.experiment_merge_facts_scoped`, asked for each experiment's ID) alone, each with its
   * kind by the framework's rule. A merge is one merge commit of one repository, counted once
   * across the read's sources and the scope's experiments. A delivered proof is a merge of kind
   * `proof`, counted once however many files it changes. A count is null while a merge it would
   * hold has kind `unknown`; every count, `unknown` included, is null while the merges are
   * unknown, and then `pulls` and `commits` are empty.
   */
  delivered: z.strictObject({
    /** The framework's rule for a delivered proof, in words. */
    rule: z.string().min(1),
    /**
     * The sources the read names for the experiments over the window, and the source of each
     * listed direct push, for audit only: each repository's full name and positive GitHub ID,
     * and the run key the read resolved for the experiment, as the read gives them. Nothing is
     * chosen by them. A read answer whose rows lack an ID or a run key is kept as an inconsistent
     * read, with none of its coverage or fact rows, so it adds no repository here.
     */
    repositories: z.array(
      z.strictObject({
        repo: z.string().min(1),
        repositoryId: z.int().positive(),
        runKey: z.string().min(1),
      })
    ),
    /**
     * Null while the merges are unknown, as `reason` says: the configuration names no project; an
     * experiment of the scope has no ID the read takes (its sessions carry no launcher label, or
     * its ID does not match the launcher's rule); no merge facts read is kept for the selection;
     * the read names no source for an experiment; the rows of one answer do not agree, or the
     * answers over the window for one experiment name two publications or two run keys; the window
     * is not inside the period the read asked for; the read recorded no coverage for a source of
     * a merge or commit; a source's coverage is not complete over the window ("Merge coverage for
     * this repository and period is not verified." where the read gives no reason of its own); a
     * merge has no merge time, or two, so it could fall in any period; or the facts give two
     * merge commits, two revisions, for one pull request of a repository, so the pull requests
     * merged are not known. A covered window with no merge has 0.
     */
    merges: count.nullable(),
    /**
     * Delivered proofs: merges of kind `proof`. Also null while a commit of the window whose pull
     * request is not resolved touches a proof file, or may.
     */
    proofs: count.nullable(),
    /** Merges of kind `proofChange`. Null whenever `proofs` is. */
    proofChanges: count.nullable(),
    /** Merges whose evidence is not complete, or does not agree with itself. */
    unknown: count.nullable(),
    /** Why counts are unknown, where any is. */
    reason: z.string().min(1).nullable(),
    /** Each UTC day of the window with a merge, by the day it merged. */
    days: z.array(
      z.strictObject({
        day: timestampSchema,
        merges: count,
        proofs: count.nullable(),
        proofChanges: count.nullable(),
      })
    ),
    /**
     * Unread paths and paths where a complete read found a proof declaration. Filename-only
     * evidence and missing declaration comparisons withhold every path of the revision.
     * Compared observations that disagree within one repository name and registration
     * contribute no paths. Other agreeing observations can supply paths for that revision.
     * An agreeing complete read of a listed path gives a null per-file reason. Otherwise the
     * path keeps the smallest nonempty provider reason in UTF-8 byte order, or the fallback.
     * When there are no paths, `changedPaths` is null and `changedPathsReason` identifies why.
     */
    pulls: z.array(
      revisionListing({
        ...revisionIdentity,
        /**
         * The pull request the facts attribute the merge to. Null when they give no positive
         * number or give two pull requests for its merge commit.
         */
        number: count.nullable(),
        mergedAt: timestampSchema,
      })
    ),
    /**
     * Changes outside a pull request: confirmed direct pushes in the window that change or may
     * change a proof, by commit time, each with its kind by the same rule. Earlier facts can list
     * direct pushes with `committedAt` null. Direct pushes add nothing to the merge counts.
     */
    commits: z.array(
      revisionListing({
        ...revisionIdentity,
        committedAt: timestampSchema.nullable(),
      })
    ),
  }),
  /** The agents' time by role, split by the session states of the pipeline's rule (R6). */
  roles: z.array(
    z.strictObject({
      role: z.string().min(1),
      sessions: count,
      /** Of `sessions`, those whose title and transcript are withheld. Absent when none. */
      withheldSessions: withheldSchema.optional(),
      /** Null, with `workMsReason`, as `total.parts` is, for the role's sessions alone. */
      parts: timePartsSchema.nullable(),
      workMsReason: reasonSchema,
      /** The earliest confirmed, non-idle host cutoff limiting this role's known work. */
      workMeasuredThrough: workMeasuredThroughSchema,
      /** Null whenever `parts` is null. `workMsReason` gives the cause. */
      states: z.record(z.string().min(1), milliseconds).nullable(),
      /** The sessions of the role with the most agent work, most first. */
      top: z.array(sessionSchema),
      /** Null, with `usdReason`, when the calls are not read or a session's cost is unknown. */
      usd: dollars.nullable(),
      usdReason: reasonSchema,
      /**
       * The role's sessions whose work is not measured: each has an uncounted-work record and no
       * work coverage, so none of its work is in `parts`. Null while either record is not of
       * this generation.
       */
      unmeasured: count.nullable(),
    })
  ),
  total: z.strictObject({
    sessions: count,
    /** Of `sessions`, those whose title and transcript are withheld. Absent when none. */
    withheldSessions: withheldSchema.optional(),
    /**
     * Null, with `workMsReason`, if no work is recorded or a session has incomplete work under
     * the session rule. The intervals receipt names incomplete coverage for the affected host.
     */
    parts: timePartsSchema.nullable(),
    workMsReason: reasonSchema,
    /**
     * The earliest confirmed, non-idle host cutoff limiting known work before the window's end.
     * Null when work is unknown or no cutoff limits it. Absent in an older answer.
     */
    workMeasuredThrough: workMeasuredThroughSchema,
    /**
     * Sessions whose work is not measured: each has an uncounted-work record and no work
     * coverage, so none of its work is in `parts`. Null while either record is not of this
     * generation.
     */
    unmeasured: count.nullable(),
  }),
  /**
   * Agent work over the window, and the model cost of the window, each divided by the delivered
   * proofs merged in the window (`proofs`, `delivered.proofs`). Each quotient is null when the
   * count is unknown or 0, or its total is unknown. Its reason says why, the count first: the
   * merges' reason while `proofs` is unknown; exactly "no delivered proof in the window" when it
   * is 0; else the reason of the unknown total. A reason is null when its quotient is known.
   */
  perProof: z.strictObject({
    /** `total.parts.work` over `proofs`, rounded down to a whole millisecond. */
    workMs: milliseconds.nullable(),
    workMsReason: z.string().min(1).nullable(),
    usd: dollars.nullable(),
    usdReason: z.string().min(1).nullable(),
    proofs: count.nullable(),
  }),
  /**
   * Tool time by the pipeline's class of tool call and model cost over the exact window.
   * `costed` holds the full window for each host of its sessions. `partial` holds only the period
   * `from` to `through`. `notRead` means the saved calls cannot answer the window or miss a host.
   * `cost` and `others` are null unless the state is `costed`.
   */
  tools: z.discriminatedUnion("state", [
    z.strictObject({
      state: z.literal("notRead"),
      /**
       * The hosts of the window's sessions whose calls the calls read does not hold; empty when
       * the calls were never read, or when they hold a call of every host and none of the window.
       */
      hosts: z.array(z.string().min(1)),
      /** The calls-read cause shown beside tool time and the null model cost. */
      reason: z.string().min(1),
    }),
    z.strictObject({
      state: z.literal("partial"),
      from: timestampSchema,
      through: timestampSchema,
      /** The calls-read cause shown beside tool time and the null model cost. */
      reason: z.string().min(1),
    }),
    z.strictObject({
      state: z.literal("costed"),
      from: timestampSchema,
      through: timestampSchema,
      classes: z.array(
        classTime.safeExtend({ calls: count, byRole: z.record(z.string().min(1), milliseconds) })
      ),
    }),
  ]),
  cost: z
    .strictObject({
      /**
       * The sum of the sessions' costs; null, with `usdReason`, while a session's cost is unknown
       * (see a session's `usd`). The reason names each cause and the number of calls or sessions.
       */
      usd: dollars.nullable(),
      usdReason: reasonSchema,
      /** Model calls with no price; any of them makes the cost unknown. */
      unpriced: count,
      /** Sessions with tool calls in the hours but no model call. */
      uncosted: count,
    })
    .nullable(),
  /**
   * Sessions on the selected experiments' hosts that belong to no experiment, such as a
   * controller and its helpers, over the same hours as `tools`, each found by a tool call or a
   * model call there. Every experiment on those hosts shares them. `usd` is null, with
   * `usdReason`, when one of their calls has no price, or one of them made a tool call in the
   * window and no model call in the window or the hour before.
   */
  others: z
    .strictObject({
      hosts: z.array(z.string().min(1)),
      sessions: count,
      /** Of `sessions`, those whose title and transcript are withheld. Absent when none. */
      withheldSessions: withheldSchema.optional(),
      usd: dollars.nullable(),
      usdReason: reasonSchema,
      tools: z.array(classTime),
    })
    .nullable(),
  /**
   * Where the page's numbers come from, each source with its own age. `sessions` (the store's
   * session records of this data set) feeds the sessions, agent work and waiting, and its
   * `observedAt` is the data set's end (`receipt.dataThrough`), from which the page's data age
   * counts; `calls` (the store's tool and model calls) feeds tool time, model cost and `others`;
   * `merges` (the scoped merge facts read) feeds `delivered`; `grades` feeds `graded`.
   * `perProof.workMs` takes `sessions` and `merges`, `perProof.usd` takes `calls` and `merges`,
   * and `perProof.proofs` takes `merges`. For accepted publications over the window, `merges`
   * sends the newest publication's opaque `version` and the oldest publication's `publishedAt`.
   * Both fields are null when no publication is held and absent in older answers. Its `reason`
   * can name a failed refresh, rejected answers, gaps in coverage or merge times, or the exact
   * times of combined publications.
   * `grades.observedAt` is the observation time of the kept scoped read for the selection.
   * Its `version` and `publishedAt` are the newest applicable coverage listing's `listed_at`.
   * `grades.reason` is `graded.reason`. `grades.failure` describes the latest failed refresh,
   * which can leave a kept publication and its counts available. `record` (the experiment's own
   * MLflow record) feeds `record` and nothing else.
   */
  sources: z.strictObject({
    sessions: sourceSchema,
    calls: sourceSchema,
    merges: versionedSourceSchema,
    grades: gradeSourceSchema,
    record: recordSourceSchema,
  }),
  notes: z.array(z.string().min(1)),
});

export type Experiment = z.infer<typeof experimentSchema>;

/**
 * One offset page of confirmed experiments, most sessions first, then by ID. The total is
 * unknown when membership could not be checked or unverified candidates may change it.
 * A listed experiment's session count can also be unknown while more sessions are being added.
 * `sessions_partial`, when set, says why every count and the total can be too low: the detail of
 * the span membership line, which is partial whenever the refresh read the span view.
 */
export const experimentListSchema = z.strictObject({
  items: z.array(
    z.strictObject({
      label: z.string().min(1),
      experiment: z.string().min(1),
      sessions: z.int().positive().nullable(),
      sessions_unknown: z.string().min(1).nullable(),
      /** Of `sessions`, those whose title and transcript are withheld. Absent when none. */
      sessions_withheld: withheldSchema.optional(),
    })
  ),
  total: count.nullable(),
  limit: z.int().min(1).max(200),
  offset: count,
  window: experimentWindowSchema,
  total_unknown: z
    .strictObject({
      reason: z.enum(["unverified_candidate", "membership_refused"]),
      detail: z.string().min(1),
    })
    .nullable(),
  sessions_partial: z.string().min(1).nullable(),
});

export type ExperimentList = z.infer<typeof experimentListSchema>;
