import { z } from "zod";
import { receiptSchema, timestampSchema } from "../../../shared/contract";
import { timePartsSchema } from "../../../shared/timeline";

const count = z.int().nonnegative();
const milliseconds = z.number().nonnegative();
const dollars = z.number().nonnegative();

/** A class of tool call as the pipeline names it, and its time. */
const classTime = z.strictObject({ class: z.string().min(1), ms: milliseconds });

const mergeKinds = ["proof", "proofChange", "other", "unknown"] as const;

/**
 * What a merged pull request did, by the framework's rule: `proof` when it raises the number of
 * proved functions (a delivered proof), `proofChange` when it changes a function's proof file
 * and proves no new function, `other` for any other change, and `unknown` when the store holds
 * no changed files of it.
 */
export type MergeKind = (typeof mergeKinds)[number];

const sourceSchema = z.strictObject({
  observedAt: timestampSchema.nullable(),
  reason: z.string().min(1).nullable(),
});

/**
 * One source of the page's numbers. `observedAt` is when the store was read for the data shown
 * (null when it was never read); `reason` says why the last refresh did not update it, when its
 * data is older than the rest of this data set or was never read. A reader compares `observedAt`
 * with the receipt's `ageLimitSeconds` to tell old data.
 */
export type ExperimentSource = z.infer<typeof sourceSchema>;

/** One session of the selected experiments, with the issue and role that Legion gives it. */
const sessionSchema = z.strictObject({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  role: z.string().min(1),
  issueKey: z.string().min(1).nullable(),
  title: z.string().nullable(),
  workMs: milliseconds,
  parts: timePartsSchema.nullable(),
  /** Null when the session's model cost was not read. */
  usd: dollars.nullable(),
  /** The session's three classes of tool call with the most time. */
  tools: z.array(classTime),
});

const gradeSchema = z.strictObject({
  commit: z.string().min(1),
  /** When the graded commit reached `main`, and when its grade ended. */
  pushedAt: timestampSchema,
  gradedAt: timestampSchema,
  /**
   * The functions whose proof and link both built, each of the two counts alone, and the boot
   * points proved; null where the grader checked none.
   */
  functions: count.nullable(),
  proofs: count.nullable(),
  links: count.nullable(),
  points: count.nullable(),
});

export const experimentSchema = z.strictObject({
  receipt: receiptSchema,
  /**
   * The experiment's CI grades of `main`, shown beside the merges, as the telemetry pipeline
   * loads them, by push time. `added` is the change from `from`, the last grade pushed
   * before the window or else the first in it, to `through`, the newest grade pushed in it; null
   * when the window holds no grade. `coversWindow` is true when `from` is before the window.
   */
  graded: z.strictObject({
    repositories: z.array(
      z.strictObject({
        repo: z.string().min(1),
        before: gradeSchema.nullable(),
        grades: z.array(gradeSchema),
        added: z
          .strictObject({
            functions: z.int().nullable(),
            points: z.int().nullable(),
            from: timestampSchema,
            through: timestampSchema,
            coversWindow: z.boolean(),
          })
          .nullable(),
      })
    ),
    /** Over every repository; null where any repository's count is unknown. */
    functionsAdded: z.int().nullable(),
    pointsAdded: z.int().nullable(),
    /** True when every repository's change starts before the window. */
    coversWindow: z.boolean(),
    /** Why the grades are unknown, where they are. */
    reason: z.string().min(1).nullable(),
  }),
  /**
   * The merged pull requests of the experiments' repositories in the window, each with its kind
   * by the framework's rule. A delivered proof is a merge of kind `proof`, counted once however
   * many functions it proves. A count is null while a merge it would hold has kind `unknown`, and
   * every count is null while the merges are.
   */
  delivered: z.strictObject({
    /** The framework's rule for a delivered proof, in words. */
    rule: z.string().min(1),
    /** The experiments' repositories; with none, the merges are unknown. */
    repositories: z.array(z.string().min(1)),
    /** Null when the merges were not read for the whole window, as `reason` says. */
    merges: count.nullable(),
    /** Delivered proofs: merges of kind `proof`. */
    proofs: count.nullable(),
    /** Merges of kind `proofChange`. */
    proofChanges: count.nullable(),
    /** Merges whose changed files the store does not hold. */
    unknown: count,
    /**
     * Why counts are unknown, where any is: the merges were not read for the whole window, or
     * some merges' kinds are unknown.
     */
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
    pulls: z.array(
      z.strictObject({
        repo: z.string().min(1),
        number: count,
        title: z.string().nullable(),
        mergedAt: timestampSchema,
        kind: z.enum(mergeKinds),
        /** The paths the merge changed; null when the store does not hold them. */
        changedPaths: z.array(z.string().min(1)).nullable(),
      })
    ),
  }),
  /** The agents' time by role, split by the session states of the pipeline's rule (R6). */
  roles: z.array(
    z.strictObject({
      role: z.string().min(1),
      sessions: count,
      parts: timePartsSchema.nullable(),
      states: z.record(z.string().min(1), milliseconds),
      /** The sessions of the role with the most agent work, most first. */
      top: z.array(sessionSchema),
      /** Null when model cost was not read. */
      usd: dollars.nullable(),
      /** The role's sessions whose work is not measured; their work is not in `parts`. */
      unmeasured: count,
    })
  ),
  total: z.strictObject({
    sessions: count,
    parts: timePartsSchema.nullable(),
    /** Sessions whose work is not measured; their work is not in `parts`. */
    unmeasured: count,
  }),
  /**
   * Agent work for each delivered proof: agent work over the window divided by
   * `delivered.proofs`. Model cost for each delivered proof: the cost of the hours `tools.from`
   * to `tools.through` divided by the delivered proofs merged in those hours. Each is null when
   * its total or its proofs are unknown, also when the pull requests were last read inside its
   * span, or when there is no such delivered proof.
   */
  perProof: z.strictObject({ workMs: milliseconds.nullable(), usd: dollars.nullable() }),
  /**
   * Tool time by the pipeline's class of tool call, and model cost, over whole UTC hours from
   * `from` to `through`. Null when they were not read yet.
   */
  tools: z
    .strictObject({
      from: timestampSchema,
      through: timestampSchema,
      classes: z.array(
        classTime.safeExtend({ calls: count, byRole: z.record(z.string().min(1), milliseconds) })
      ),
    })
    .nullable(),
  cost: z
    .strictObject({
      /** Null when a session that made tool calls has no model call in the store. */
      usd: dollars.nullable(),
      /** Model calls with no price; any of them makes the cost unknown. */
      unpriced: count,
      /** Sessions with tool calls in the hours but no model call. */
      uncosted: count,
    })
    .nullable(),
  /**
   * Sessions on the selected experiments' hosts that belong to no experiment, such as a
   * controller and its helpers, over the same hours as `tools`. Every experiment on those hosts
   * shares them. Null when tool time and cost were not read.
   */
  others: z
    .strictObject({
      hosts: z.array(z.string().min(1)),
      sessions: count,
      usd: dollars,
      tools: z.array(classTime),
    })
    .nullable(),
  /**
   * Where the page's numbers come from, each source with its own age. `sessions` (the store's
   * session records of this data set) feeds the sessions, agent work and waiting; `calls` (the
   * store's tool and model calls) feeds tool time, model cost and `others`; `merges` feeds
   * `delivered`; `grades` feeds `graded`. `perProof.workMs` takes `sessions` and `merges`, and
   * `perProof.usd` takes `calls` and `merges`.
   */
  sources: z.strictObject({
    sessions: sourceSchema,
    calls: sourceSchema,
    merges: sourceSchema,
    grades: sourceSchema,
  }),
  notes: z.array(z.string().min(1)),
});

export type Experiment = z.infer<typeof experimentSchema>;

/** The experiments with sessions in the window, most sessions first. */
export const experimentListSchema = z.strictObject({
  receipt: receiptSchema,
  experiments: z.array(
    z.strictObject({ id: z.string().min(1), sessions: count, repository: z.boolean() })
  ),
});

export type ExperimentList = z.infer<typeof experimentListSchema>;
