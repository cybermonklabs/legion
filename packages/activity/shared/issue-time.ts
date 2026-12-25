import { z } from "zod";
import { issueKeySchema, receiptSchema } from "./contract";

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
  before_observed_days: "The requested window starts before the first observed UTC day.",
  generation_not_prepared:
    "This generation has no issue time. Wait for a refresh that prepares it.",
  window_not_prepared:
    "Issue time is available only for the last 24 hours and the last 7 days before the data cut.",
  source_error: "The refresh could not read issue time from the store for this window.",
  population_unknown: "The read model found no member sessions to verify for this window.",
  pending_certification: "Some sessions have no certified interval totals for this window.",
  unsupported_classifier:
    "Some sessions have time from a classifier version or state this view does not support.",
  incomplete_split: "The store returned no issue time rows for some member sessions.",
  unreconciled_split:
    "The read model could not verify that every session's store split matches its certified intervals within 1 ms.",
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
