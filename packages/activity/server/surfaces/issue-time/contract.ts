import { z } from "zod";
import { issueKeySchema, receiptSchema } from "../../../shared/contract";

const milliseconds = z.int().nonnegative();
const breakdownSchema = z.strictObject({
  directUniqueMs: milliseconds,
  inheritedUniqueMs: milliseconds,
  directSharedMs: milliseconds,
  inheritedSharedMs: milliseconds,
  unassignedMs: milliseconds,
  otherIssuesMs: milliseconds,
  classifiedMs: milliseconds,
  outsideClassifierMs: milliseconds,
});
export type Breakdown = z.infer<typeof breakdownSchema>;

const sharedTimeSchema = z.strictObject({
  attribution: z.enum(["direct", "inherited"]),
  issues: z.array(issueKeySchema),
  classifiedMs: milliseconds,
});
export type SharedTime = z.infer<typeof sharedTimeSchema>;

export const unavailableReasons = {
  before_horizon: "The requested window starts before the store retains issue time.",
  generation_not_prepared:
    "This generation has no issue time. Wait for a refresh that prepares it.",
  window_not_prepared:
    "Issue time is prepared for the exact 24-hour and 7-day windows ending at the data cut.",
  source_error: "The store failed to return the issue time split for this window.",
  population_unknown: "The read model found no member sessions to verify for this window.",
  pending_certification:
    "Some member sessions have unverified classifier intervals for this window.",
  incomplete_split: "The store has no issue time rows for some member sessions with measured time.",
  unreconciled_split:
    "The store split differs from the certified intervals for some member sessions.",
} as const;
export type UnavailableReason = keyof typeof unavailableReasons;

const timeSchema = z.discriminatedUnion("state", [
  z.strictObject({
    state: z.literal("available"),
    sessions: z.int().positive(),
    breakdown: breakdownSchema,
    shared: z.array(sharedTimeSchema),
  }),
  z.strictObject({
    state: z.literal("unavailable"),
    reason: z.enum(Object.keys(unavailableReasons) as UnavailableReason[]),
    detail: z.string().min(1),
  }),
]);
export type IssueTime = z.infer<typeof timeSchema>;

export const scopeTimeSchema = z.strictObject({ receipt: receiptSchema, time: timeSchema });
export const issueTimeSchema = scopeTimeSchema.extend({ issue: issueKeySchema });
