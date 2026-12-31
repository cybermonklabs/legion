import { z } from "zod";
import { receiptSchema, timestampSchema, withheldSchema } from "../../../shared/contract";
import { claimsSchema } from "./figures";
import { workSchema } from "./work/contract";

export const overviewSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  /** What the header's issue count and the session count may claim. */
  claims: claimsSchema.pick({ issues: true, sessions: true }),
  activity: z.strictObject({
    issues: z.int().nonnegative(),
    /** Null when its claim is unknown. */
    linkedSessions: z.int().nonnegative().nullable(),
    /**
     * Of `linkedSessions`, those whose title and transcript are withheld. Absent when none, or
     * when `linkedSessions` is null.
     */
    withheldSessions: withheldSchema.optional(),
  }),
  work: workSchema,
});

export type Overview = z.infer<typeof overviewSchema>;
