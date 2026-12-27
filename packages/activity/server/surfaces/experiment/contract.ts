import { z } from "zod";
import { receiptSchema, timestampSchema } from "../../../shared/contract";
import { timePartsSchema } from "../../../shared/timeline";

const count = z.int().nonnegative();
const milliseconds = z.number().nonnegative();
const dollars = z.number().nonnegative();

/** A class of tool call as the pipeline names it, and its time. */
const classTime = z.strictObject({ class: z.string().min(1), ms: milliseconds });

export const deliveredKinds = ["proof", "link", "other"] as const;
export type DeliveredKind = (typeof deliveredKinds)[number];

const kindCounts = z.strictObject({ proof: count, link: count, other: count });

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
  /** When the grade run started (the push that it grades) and when it ended. */
  startedAt: timestampSchema,
  finishedAt: timestampSchema,
  /** The grader's own times of the push and of the grade, where its result names them. */
  pushedAt: timestampSchema.nullable(),
  gradedAt: timestampSchema.nullable(),
  /**
   * A function grade's functions whose proof and link both built, and each of the two counts
   * alone; null for a target grade, which counts no functions.
   */
  functions: count.nullable(),
  proofs: count.nullable(),
  links: count.nullable(),
  /** Boot points proved, and for a target grade the fixed points still open. */
  points: count,
  openPoints: count.nullable(),
});

export const experimentSchema = z.strictObject({
  receipt: receiptSchema,
  /**
   * The experiment's CI grades of `main`: the grader's counts at each graded commit, read from the
   * `experiment` workflow's results. `added` is the change from `from`, the last grade before the
   * window or else the first in it, to `through`, the newest grade in the window; null when the
   * window holds no readable grade. `coversWindow` is true when `from` is before the window.
   */
  graded: z.strictObject({
    repositories: z.array(
      z.strictObject({
        repo: z.string().min(1),
        before: gradeSchema.nullable(),
        grades: z.array(gradeSchema),
        /** Grade runs in the window whose result could not be read, with the reason. */
        unread: z.array(
          z.strictObject({
            commit: z.string().min(1),
            startedAt: timestampSchema,
            reason: z.string().min(1),
          })
        ),
        added: z
          .strictObject({
            functions: z.int().nullable(),
            points: z.int(),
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
  delivered: z.strictObject({
    /** How a merged pull request's title sorts it, and how well that agrees with its files. */
    rule: z.string().min(1),
    /** The experiments' repositories; an experiment with no repository has no delivered proofs. */
    repositories: z.array(z.string().min(1)),
    counts: kindCounts,
    days: z.array(kindCounts.safeExtend({ day: timestampSchema })),
    pulls: z.array(
      z.strictObject({
        repo: z.string().min(1),
        number: count,
        title: z.string().nullable(),
        mergedAt: timestampSchema,
        kind: z.enum(deliveredKinds),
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
    })
  ),
  total: z.strictObject({ sessions: count, parts: timePartsSchema.nullable() }),
  /** Agent work per graded function added; null when none was added or either is unknown. */
  workPerFunctionMs: milliseconds.nullable(),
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
      perFunctionUsd: dollars.nullable(),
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
