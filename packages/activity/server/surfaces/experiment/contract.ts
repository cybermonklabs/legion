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
 * What a merged pull request did, by the framework's rule, judging each side of a changed file by
 * its own path (a proof side is a `Proof.lean` not under `LinuxProof/`): `proof` when some proof
 * file's count falls from its old side to its new side, across a rename too, or a new proof side
 * has none (a delivered proof); `proofChange` when it touches a proof side in any other way, such
 * as a removal, a rename away from a proof path, a new proof file with placeholders or a rising
 * count; `other` when no side is a proof side; and `unknown` when the store does not hold its
 * evidence in full, holds two merge commits for it, or lacks a count on a proof side.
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
   * points proved; each null where the grade holds no such count, and all null when the grade
   * registry does not admit the grade's run or its admission is not known (`reason`). A grade
   * counts what was proved; it says nothing of a function it does not count.
   */
  functions: count.nullable(),
  proofs: count.nullable(),
  links: count.nullable(),
  points: count.nullable(),
  /** Why every count of the grade is unknown, where it is: its run's admission by the registry. */
  reason: z.string().min(1).nullable(),
});

export const experimentSchema = z.strictObject({
  receipt: receiptSchema,
  /**
   * The experiment's CI grades of `main`, shown beside the merges, as LINUX-2194's scoped grade
   * read gives them, by push time; unknown, with `reason`, until that read exists. `added` is the
   * change from `from`, the last grade pushed before the window or else the first in it, to
   * `through`, the newest grade pushed in it; null when the window holds no grade. `coversWindow`
   * is true when `from` is before the window.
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
    /**
     * Over every repository; null where any repository's count is unknown, while an experiment
     * of the scope names no repository, or while the registry names no grade of a repository.
     */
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
   * many files it changes. A count is null while a merge it would hold has kind `unknown`; every
   * count, `unknown` and `pending` included, is null while the merges are unknown.
   */
  delivered: z.strictObject({
    /** The framework's rule for a delivered proof, in words. */
    rule: z.string().min(1),
    /** The repositories the experiments name. */
    repositories: z.array(z.string().min(1)),
    /**
     * Null while the merges are unknown, as `reason` says: an experiment of the scope names no
     * repository, or the pull requests were never read or were last read at or before the
     * window's start. A pull request read that ended inside the window counts the merges up to
     * that read. `sources.merges` gives the older of that read and the changed-files read.
     */
    merges: count.nullable(),
    /** Delivered proofs: merges of kind `proof`. */
    proofs: count.nullable(),
    /** Merges of kind `proofChange`. */
    proofChanges: count.nullable(),
    /** Merges whose evidence the store does not hold in full, or holds in conflict. */
    unknown: count.nullable(),
    /**
     * Credited pull requests of the repositories whose merge could fall in the window but is not
     * known, because the Pulls surface has not loaded them yet or they are behind, so a merge of
     * theirs is in no count here. A pull request whose census shows it closed or merged at a time
     * outside the window is left out. The read model keeps no creation time, so a pull request
     * not loaded yet counts even when it was created after the window; once Pulls loads it, its
     * known times decide.
     */
    pending: count.nullable(),
    /** Why counts are unknown, where any is: the merges are unknown, or some merges' kinds are. */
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
    parts: timePartsSchema.nullable(),
    /**
     * Sessions whose work is not measured: each has an uncounted-work record and no work
     * coverage, so none of its work is in `parts`. Null while either record is not of this
     * generation.
     */
    unmeasured: count.nullable(),
  }),
  /**
   * Agent work for each delivered proof: agent work over the window divided by `proofs`. Model
   * cost for each delivered proof: the cost of the hours `tools.from` to `tools.through` divided
   * by `costedProofs`. Each quotient is null when its total or its count is unknown, or when its
   * count is 0.
   */
  perProof: z.strictObject({
    workMs: milliseconds.nullable(),
    usd: dollars.nullable(),
    /**
     * The delivered proofs merged in the window: `delivered.proofs` while the merges are complete
     * through the window's end and no credited pull request that may have merged in the window is
     * pending. Null otherwise, as `proofsReason` says.
     */
    proofs: count.nullable(),
    /**
     * The delivered proofs merged in the hours `tools.from` to `tools.through`, by the same rule
     * over those hours, as `costedProofsReason` says when it is null. Null while there are no
     * such hours (`tools.state`), with no reason.
     */
    costedProofs: count.nullable(),
    /** Why `proofs` is unknown, where it is. */
    proofsReason: z.string().min(1).nullable(),
    /** Why `costedProofs` is unknown, where there are costed hours and it is. */
    costedProofsReason: z.string().min(1).nullable(),
  }),
  /**
   * Tool time by the pipeline's class of tool call, and model cost, over the costed hours `from`
   * to `through`, with the state of those hours: `costed`; `noWholeHour` when the calls were read
   * past the window's end and the window holds no whole UTC hour; `notRead` while the calls of
   * the window's hours were not read. `cost` and `others` are null unless the state is `costed`.
   */
  tools: z.discriminatedUnion("state", [
    z.strictObject({ state: z.literal("notRead") }),
    z.strictObject({ state: z.literal("noWholeHour") }),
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
   * shares them.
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
   * session records of this data set) feeds the sessions, agent work and waiting, and its
   * `observedAt` is the data set's end (`receipt.dataThrough`), from which the page's data age
   * counts; `calls` (the store's tool and model calls) feeds tool time, model cost and `others`;
   * `merges` feeds `delivered`; `grades` feeds `graded`. `perProof.workMs` takes `sessions` and
   * `merges`, `perProof.usd` takes `calls` and `merges`, `perProof.proofs` takes `merges`, and
   * `perProof.costedProofs` takes `merges` over the hours that `calls` holds.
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
