import { z } from "zod";
import { receiptSchema, timestampSchema } from "../../../shared/contract";
import { workSchema } from "./work/contract";

export const overviewSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  activity: z.strictObject({
    issues: z.int().nonnegative(),
    /** Null when the read model's session spans do not describe this generation. */
    linkedSessions: z.int().nonnegative().nullable(),
  }),
  work: workSchema,
});

export type Overview = z.infer<typeof overviewSchema>;
