import { z } from "zod";
import { receiptSchema, timestampSchema } from "../../../shared/contract";
import { claimsSchema } from "./figures";
import { workSchema } from "./work/contract";

export const overviewSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  /** What the header's issue count and the session count may claim. */
  claims: claimsSchema.pick({ issues: true, sessions: true }),
  activity: z.strictObject({
    issues: z.int().nonnegative().nullable(),
    /** Null when its claim is unknown. */
    linkedSessions: z.int().nonnegative().nullable(),
  }),
  work: workSchema,
});

export type Overview = z.infer<typeof overviewSchema>;
