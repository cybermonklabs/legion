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
  outsideClassifierMs: milliseconds,
});
export type Breakdown = z.infer<typeof breakdownSchema>;

const sharedTimeSchema = z.strictObject({
  attribution: z.enum(["direct", "inherited"]),
  issues: z.array(issueKeySchema),
  activeMs: milliseconds,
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
} as const;
export type UnavailableReason = keyof typeof unavailableReasons;

export const omissionReasonSchema = z.enum([
  "pending_certification",
  "unsupported_classifier",
  "incomplete_split",
  "ambiguous_split",
  "outside_measured_period",
  "unreconciled_split",
]);
export type OmissionReason = z.infer<typeof omissionReasonSchema>;

const populationSchema = z.strictObject({
  sessions: z.int().positive(),
  reconciledSessions: z.int().nonnegative(),
  omissions: z.array(z.strictObject({ reason: omissionReasonSchema, count: z.int().positive() })),
});

function countsMatch({
  sessions,
  reconciledSessions,
  omissions,
}: z.infer<typeof populationSchema>) {
  const omitted = omissions.reduce((sum, { count }) => sum + count, 0);
  return (
    reconciledSessions + omitted === sessions &&
    new Set(omissions.map(({ reason }) => reason)).size === omissions.length
  );
}

const timeSchema = z.union([
  populationSchema
    .extend({
      state: z.literal("available"),
      reconciledSessions: z.int().positive(),
      totalActiveMs: milliseconds.nullable(),
      splitActiveMs: milliseconds,
      omittedActiveMs: milliseconds.nullable(),
      waitingMs: milliseconds,
      breakdown: breakdownSchema,
      shared: z.array(sharedTimeSchema),
    })
    .refine(countsMatch)
    .refine(({ totalActiveMs, splitActiveMs, omittedActiveMs }) =>
      totalActiveMs === null
        ? omittedActiveMs === null
        : omittedActiveMs !== null && totalActiveMs === splitActiveMs + omittedActiveMs
    ),
  populationSchema
    .extend({
      state: z.literal("unavailable"),
      reason: z.literal("no_reconciled_sessions"),
      detail: z.string().min(1),
      reconciledSessions: z.literal(0),
    })
    .refine(countsMatch),
  z.strictObject({
    state: z.literal("unavailable"),
    reason: z.enum(Object.keys(unavailableReasons) as UnavailableReason[]),
    detail: z.string().min(1),
  }),
]);
export type IssueTime = z.infer<typeof timeSchema>;

export const scopeTimeSchema = z.strictObject({ receipt: receiptSchema, time: timeSchema });
export const issueTimeSchema = scopeTimeSchema.extend({ issue: issueKeySchema });
