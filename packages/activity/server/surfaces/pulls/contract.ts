import { z } from "zod";
import { issueKeySchema, pageSize, receiptSchema, timestampSchema } from "../../../shared/contract";

export const pullStateSchema = z.enum(["open", "draft", "merged", "closed", "unknown"]);
export const pullSortSchema = z.enum(["reviews", "checks", "recent", "name"]);
export const pullSortLabels: Record<z.infer<typeof pullSortSchema>, string> = {
  reviews: "Change requests",
  checks: "Failed jobs",
  recent: "Last updated",
  name: "Repository and number",
};
export const pullOrderSchema = z.enum(["asc", "desc"]);
export const pullRepoSchema = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_.-]*\/[A-Za-z0-9_.-]+$/);
export const pullDecisionSchema = z.enum(["approved", "changes_requested"]);
// GitHub job conclusions that count as a failed job; cancellations and skips do not.
export const failedOutcomes = ["failure", "timed_out"] as const;
const count = z.int().nonnegative();
const coveredCount = count.nullable();
const next = z.string().min(1).nullable();

export const pullCountsSchema = z.strictObject({
  reviews: coveredCount,
  decisions: coveredCount,
  attempts: coveredCount,
  requests: coveredCount,
  jobs: coveredCount,
  unresolved: coveredCount,
});

export const pullRowSchema = z.strictObject({
  repo: pullRepoSchema,
  number: z.int().positive(),
  title: z.string().nullable(),
  state: pullStateSchema,
  decision: pullDecisionSchema.nullable(),
  updatedAt: timestampSchema.nullable(),
  issues: z.array(issueKeySchema).min(1),
  counts: pullCountsSchema,
  failedJobs: coveredCount,
  changesRequested: coveredCount,
});

export const pullEventKindSchema = z.enum([
  "review",
  "decision",
  "attempt",
  "request",
  "job",
  "unresolved",
]);

export const pullEventSchema = z.strictObject({
  id: z.string().min(1),
  kind: pullEventKindSchema,
  label: z.string(),
  outcome: z.string().nullable(),
  at: timestampSchema.nullable(),
  receivedAt: timestampSchema,
  revision: z.string().nullable(),
  url: z.url({ protocol: /^https$/ }).nullable(),
  runId: z.string().nullable(),
  attempt: z.int().positive().nullable(),
});

export const pullsListSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  total: count,
  rows: z.array(pullRowSchema).max(pageSize),
  next,
});

export const pullsDetailSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  pull: pullRowSchema,
  events: z.array(pullEventSchema).max(pageSize),
  next,
});

export type PullRow = z.infer<typeof pullRowSchema>;
export type PullCounts = z.infer<typeof pullCountsSchema>;
export type PullEvent = z.infer<typeof pullEventSchema>;
export type PullSort = z.infer<typeof pullSortSchema>;
export type PullsList = z.infer<typeof pullsListSchema>;
export type PullsDetail = z.infer<typeof pullsDetailSchema>;
