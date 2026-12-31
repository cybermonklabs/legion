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
/** The latest review decision at the cutoff; `unknown` when the newest decision record is a dismissal. */
export const pullDecisionStateSchema = z.enum([...pullDecisionSchema.options, "unknown"]);
/** GitHub job conclusions that count as a failed job; cancellations and skips do not. */
export const failedOutcomes = ["failure", "timed_out"] as const;
/** GitHub workflow statuses of an attempt that has not started: an unstarted workflow request. */
export const unstartedStatuses = ["requested", "queued", "waiting", "pending"] as const;
/** Workflow job statuses that do not establish completion. */
export const unfinishedJobStatuses = [...unstartedStatuses, "in_progress"] as const;
export const reviewedCommitSchema = z.string().regex(/^[a-f0-9]{40}$/i);
export const unverifiedReviewRevision =
  "The original webhook head and its match to the reviewed commit are unknown.";
/** The job verdict has no verified native completion time at the cutoff. */
export const unknownJobCompletionTime = "Exact job completion time is unknown.";
/** Evidence for whether the current pull request head has an approval. */
export const headApprovalSchema = z.strictObject({
  approved: z.boolean().nullable(),
  reason: z.string().nullable(),
});
export type HeadApproval = z.infer<typeof headApprovalSchema>;

/** Job clocks and the reason for an unknown completion in detail and hold responses. */
export const pullJobTimingFields = {
  startedAt: timestampSchema.optional(),
  availableAt: timestampSchema.optional(),
  timeReason: z.string().optional(),
};

/** Approval on a pull request does not establish approval of its head. */
export function headApproval(decision: z.infer<typeof pullDecisionStateSchema> | null) {
  return decision === "approved"
    ? {
        headApproval: {
          approved: null,
          reason:
            "Approval of the current head is unverified because the original webhook head is unknown.",
        },
      }
    : {};
}
/** The `source` of each coverage row that the Pulls routes add to a receipt. */
export const pullsCoverageSources = {
  credit: "Pull request credit",
  states: "GitHub pull states",
  reviews: "GitHub reviews",
  attempts: "GitHub workflow attempts",
  jobs: "GitHub workflow jobs",
  unresolved: "Unresolved receipts",
} as const;
export const pullCreditCoverageReason =
  "The store could not verify that it has every pull request credit.";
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

/**
 * What the read model holds for a credited pull request: `loaded` (its GitHub receipts are
 * loaded), `not_loaded` (the fill has not reached it yet), or `none` (loaded, and the store has no
 * GitHub receipt for it).
 */
export const pullRecordSchema = z.enum(["loaded", "not_loaded", "none"]);
export const pullRowSchema = z.strictObject({
  repo: pullRepoSchema,
  number: z.int().positive(),
  title: z.string().nullable(),
  state: pullStateSchema,
  decision: pullDecisionStateSchema.nullable(),
  headApproval: headApprovalSchema.optional(),
  updatedAt: timestampSchema.nullable(),
  issues: z.array(issueKeySchema).min(1),
  counts: pullCountsSchema,
  failedJobs: coveredCount,
  changesRequested: coveredCount,
  record: pullRecordSchema,
  /** True when this pull request changed after its rows were prepared and a refresh could not read it again yet. */
  behind: z.boolean(),
});

/**
 * `attempt_unknown` and `job_unknown` cover the time from a workflow attempt's or job's start
 * until the one receipt the store kept for it: the store keeps only the newest status, so the
 * state in that time is not known; their `receivedAt` is that kept row's receipt. `queue` is one
 * merge-queue or auto-merge action: its outcome is the action, its label the reason, and it has no
 * native time.
 */
export const pullEventKindSchema = z.enum([
  "review",
  "decision",
  "attempt",
  "request",
  "attempt_unknown",
  "job",
  "job_unknown",
  "unresolved",
  "queue",
]);
/**
 * The detail's event list: `all`, or `findings` (change requests, failed or timed-out attempts
 * and jobs, and the queue actions that a queue hold counts), each newest first.
 */
export const pullDetailViewSchema = z.enum(["all", "findings"]);

const reviewProvenanceSchema = z.strictObject({
  githubRest: z
    .strictObject({
      reviewedCommit: reviewedCommitSchema,
      submittedAt: timestampSchema,
      observedAt: timestampSchema,
    })
    .nullable(),
  webhookHead: z.null(),
  reviewedCommitMatchesWebhookHead: z.null(),
});

export const pullEventSchema = z.strictObject({
  id: z.string().min(1),
  kind: pullEventKindSchema,
  label: z.string(),
  outcome: z.string().nullable(),
  at: timestampSchema.nullable(),
  receivedAt: timestampSchema,
  ...pullJobTimingFields,
  revision: z.string().nullable(),
  revisionReason: z.string().optional(),
  reviewProvenance: reviewProvenanceSchema.optional(),
  url: z.url({ protocol: /^https$/ }).nullable(),
  runId: z.string().nullable(),
  attempt: z.int().positive().nullable(),
  /** True when the record is a finding: a change request, a failed or timed-out attempt or job, or a queue action that a queue hold counts. */
  finding: z.boolean(),
});

/**
 * Pull requests in the selection that changed after their kept rows were prepared and that a
 * refresh could not read again within its budget: their rows stay as last prepared, and the next
 * wait updates them first. `since` is the earliest change among them.
 */
export const pullsBehindSchema = z.strictObject({
  count: z.int().positive(),
  since: timestampSchema,
});

export const pullsListSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  total: count,
  behind: pullsBehindSchema.nullable(),
  rows: z.array(pullRowSchema).max(pageSize),
  next,
});

export const pullsDetailSchema = z.strictObject({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  behind: pullsBehindSchema.nullable(),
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
