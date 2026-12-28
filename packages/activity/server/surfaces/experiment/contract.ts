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
 * What a merged pull request, or a commit pushed outside one, did, by the framework's rule,
 * judging each side of a changed file by its own path (a proof side is a `Proof.lean` not under
 * `LinuxProof/`): `proof` when some proof file's count falls from its old side to its new side,
 * across a rename too, or a new proof side has none (a delivered proof, for a merge); `proofChange`
 * when it touches a proof side in any other way, such as a removal, a rename away from a proof
 * path, a new proof file with placeholders or a rising count; `other` when no side is a proof side
 * and the facts hold its file list in full; and `unknown` when its evidence is not complete or does
 * not agree with itself: for a merge, the facts give it no positive pull request number or no
 * exact merge time, name two pull requests for its merge commit or two merge commits for its pull
 * request, or give it two merge times; a proof side has no count, or its entry is not complete;
 * the facts do not say its file list is complete; or its files and evidence do not fit together
 * (an added file with an old path or an earlier count, a removed file with a new path or a later
 * count, a renamed or copied file with no old path, a modified file with no path, an unchanged
 * file whose count moves, a status the rule does not name, a list said to change no proof file
 * that holds a proof side, or a list said to be complete that holds none).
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
  /** When the graded commit was pushed, and when its grade ended. */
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
   * The experiment's CI grades, shown beside the merges, as the scoped grade read
   * `events.experiment_grade_facts_scoped(project, experiment_id, since, until)` gives them; that
   * read is reserved and not deployed or granted yet. By push time; unknown, with `reason`, while
   * no refresh step reads them.
   * `added` is the change from `from`, the last grade pushed before the window or else the
   * first in it, to `through`, the newest grade pushed in it; null when the window holds no grade.
   * `coversWindow` is true when `from` is before the window.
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
     * listed direct push, for audit only: each repository's full name and positive GitHub ID (the
     * step keeps no answer whose rows lack one), and the run key the read resolved for the
     * experiment, as the read gives them. Nothing is chosen by them.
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
     * its ID does not match the launcher's rule); the merge facts were never read, or their last
     * read failed; the read names no source for an experiment; the rows of one answer do not
     * agree, or the answers of one experiment name two publications or two run keys; the window
     * is not inside the period the read asked for; the read recorded no coverage for a source of
     * a merge or commit; a source's coverage is not complete over the window ("Merge coverage for
     * this repository and period is not verified." where the read gives no reason of its own); or
     * a merge has no merge time, or two, so it could fall in any period. A covered window with no
     * merge has 0.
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
    pulls: z.array(
      z.strictObject({
        /** The repository's full name, as the read gives it, for audit only. */
        repo: z.string().min(1),
        /** The repository's GitHub ID, as the read gives it, for audit only. */
        repositoryId: z.int().positive(),
        /** The run key the read resolved for the merge's experiment, for audit only. */
        runKey: z.string().min(1),
        /**
         * The pull request the facts attribute the merge to; null when they give no positive
         * number, or two pull requests for its merge commit.
         */
        number: count.nullable(),
        /** The exact merge commit. */
        sha: z.string().min(1),
        mergedAt: timestampSchema,
        kind: z.enum(mergeKinds),
        /**
         * The paths of the files the facts hold for the merge, which are the files with a proof
         * side; null when they hold none.
         */
        changedPaths: z.array(z.string().min(1)).nullable(),
      })
    ),
    /**
     * Changes outside a pull request: the commits of the window that the facts confirm as direct
     * pushes and that touch a proof file, by commit time, each with its kind by the same rule. A
     * confirmed direct push with no single commit time is listed too, with `committedAt` null. A
     * direct push is not a merge: it is in no count, day or per-proof figure.
     */
    commits: z.array(
      z.strictObject({
        repo: z.string().min(1),
        repositoryId: z.int().positive(),
        runKey: z.string().min(1),
        sha: z.string().min(1),
        committedAt: timestampSchema.nullable(),
        kind: z.enum(mergeKinds),
        /** The paths of the files the facts hold for the commit; null when they hold none. */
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
   * Agent work over the window, and the model cost of the window, each divided by the delivered
   * proofs merged in the window (`proofs`, `delivered.proofs`). Each quotient is null when the
   * count is unknown or 0, or its total is unknown. Its reason says why, the count first: the
   * merges' reason while `proofs` is unknown; exactly "no delivered proof in the window" when it
   * is 0; else the reason of the unknown total. A reason is null when its quotient is known.
   */
  perProof: z.strictObject({
    workMs: milliseconds.nullable(),
    workMsReason: z.string().min(1).nullable(),
    usd: dollars.nullable(),
    usdReason: z.string().min(1).nullable(),
    proofs: count.nullable(),
  }),
  /**
   * Tool time by the pipeline's class of tool call, and model cost, over the window's hours (its
   * bounds are whole UTC hours), with the state of the calls read: `costed` when it holds every
   * hour of the window for every host of the window's sessions; `partial` when it holds only the
   * hours `from` to `through`, so neither is shown; `notRead` while it holds none of the window,
   * or holds no call of a host of the window's sessions. `cost` and `others` are null unless the
   * state is `costed`.
   */
  tools: z.discriminatedUnion("state", [
    z.strictObject({
      state: z.literal("notRead"),
      /**
       * The hosts of the window's sessions whose calls the calls read does not hold; empty when
       * the calls were never read, or when they hold a call of every host and none of the window.
       */
      hosts: z.array(z.string().min(1)),
    }),
    z.strictObject({
      state: z.literal("partial"),
      from: timestampSchema,
      through: timestampSchema,
    }),
    z.strictObject({
      state: z.literal("costed"),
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
   * `merges` (the scoped merge facts read) feeds `delivered`; `grades` feeds `graded`.
   * `perProof.workMs` takes `sessions` and `merges`, `perProof.usd` takes `calls` and `merges`,
   * and `perProof.proofs` takes `merges`.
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
