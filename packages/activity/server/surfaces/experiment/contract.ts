import { z } from "zod";
import { receiptSchema, timestampSchema } from "../../../shared/contract";
import { timePartsSchema } from "../../../shared/timeline";

const count = z.int().nonnegative();
const milliseconds = z.number().nonnegative();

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
});

export const experimentSchema = z.strictObject({
  receipt: receiptSchema,
  delivered: z.strictObject({
    /** How a merged pull request counts as a proof, a link or another change. */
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
    })
  ),
  total: z.strictObject({ sessions: count, parts: timePartsSchema.nullable() }),
  /** Agent work per delivered proof; null when no proof was delivered or the work is unknown. */
  workPerProofMs: milliseconds.nullable(),
  /** Model cost is not in the read model yet. */
  cost: z.null(),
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
