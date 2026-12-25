import { z } from "zod";
import {
  coverageSchema,
  issueKeySchema,
  pageSchema,
  type Selection,
  timestampSchema,
} from "../../../../shared/contract";
import { claimsSchema } from "../figures";

export const checkinSections = [
  "finished",
  "merged",
  "notMerged",
  "changes",
  "summaries",
  "decisions",
] as const;
export const checkinSectionSchema = z.enum(checkinSections);
export type CheckinSection = z.infer<typeof checkinSectionSchema>;

/** The rows each Not merged group shows before its "Show all". */
export const groupRows = 5;
/**
 * Why an open pull request is not merged, in the order the Overview decides it: its one hold
 * record, then draft, then, while a source is not ready, not known; then its review decision.
 */
export const notMergedReasons = [
  "failing_check",
  "changes_requested",
  "out_of_queue",
  "waits_for_issue",
  "draft",
  "reason_not_known",
  "no_approval",
  "approved",
  "no_recorded_reason",
] as const;
export const notMergedReasonSchema = z.enum(notMergedReasons);
export type NotMergedReason = z.infer<typeof notMergedReasonSchema>;
export const notMergedLabels = {
  failing_check: "Failing check",
  changes_requested: "Changes requested",
  out_of_queue: "Out of the merge queue",
  waits_for_issue: "Waits for another issue",
  draft: "Draft",
  reason_not_known: "Reason not known",
  no_approval: "No approval recorded",
  approved: "Approved, not merged yet",
  no_recorded_reason: "No recorded reason",
} as const satisfies Record<NotMergedReason, string>;

/** A later page of a list that the check-in holds in full: the rest of the list after the cursor. */
function restSchema<T extends z.ZodType>(row: T) {
  return z.strictObject({ rows: z.array(row), next: z.null() });
}

export const checkinCommentSchema = z.strictObject({
  id: z.string().min(1),
  issueKey: issueKeySchema,
  at: timestampSchema,
  href: z.string().min(1),
  text: z.string(),
  actor: z.string().nullable(),
});
export const checkinDecisionSchema = checkinCommentSchema.extend({
  requests: z.array(z.string().min(1)).min(1),
});
export const pullHoldKinds = ["check", "review", "queue", "dependency"] as const;
/**
 * One record that holds an open pull request. A dependency hold is the link from the pull
 * request's issue to its first open prerequisite, which has no outcome of its own.
 */
export const pullHoldSchema = z.strictObject({
  kind: z.enum(pullHoldKinds),
  label: z.string().min(1),
  outcome: z.string().min(1).nullable(),
  at: timestampSchema.nullable(),
  receivedAt: timestampSchema,
  href: z.string().min(1),
});
const pullFields = {
  repository: z.string().min(1),
  number: z.int().positive(),
  title: z.string().nullable(),
  issueKeys: z.array(issueKeySchema),
  href: z.string().min(1),
};
export const checkinOpenPullSchema = z.strictObject({
  ...pullFields,
  draft: z.boolean(),
  updatedAt: timestampSchema.nullable(),
  hold: pullHoldSchema.nullable(),
});
const notMergedGroupSchema = z.strictObject({
  reason: notMergedReasonSchema,
  label: z.string().min(1),
  count: z.int().positive(),
  /** The newest records first. */
  rows: z.array(checkinOpenPullSchema).min(1).max(groupRows),
  next: z.string().min(1).nullable(),
});
/** The open pull requests grouped by why each is not merged, the largest group first. */
export const notMergedSchema = z
  .strictObject({ total: z.int().nonnegative(), groups: z.array(notMergedGroupSchema) })
  .refine(
    ({ total, groups }) => groups.reduce((sum, { count }) => sum + count, 0) === total,
    "The Not merged groups must sum to the open pull requests."
  );
export const checkinMergedSchema = z.strictObject({
  ...pullFields,
  creditAtMerge: issueKeySchema.nullable(),
  mergedAt: timestampSchema,
});
export const checkinChangeSchema = z.strictObject({
  id: z.string().min(1),
  kind: z.string().min(1),
  at: timestampSchema,
  observedAt: timestampSchema,
  issueKey: issueKeySchema,
  href: z.string().min(1),
  text: z.string(),
  actor: z.string().nullable(),
  commentId: z.string().nullable(),
  previousStatus: z.string().nullable(),
  status: z.string().nullable(),
  deployment: z
    .strictObject({
      repository: z.string().nullable(),
      revision: z.string().nullable(),
      number: z.int().positive().nullable(),
    })
    .nullable(),
});
export const checkinSchema = z.strictObject({
  checkpoint: z.strictObject({
    kind: z.enum(["explicit", "comment", "window_start"]),
    at: timestampSchema,
    comment: z
      .strictObject({ id: z.string().min(1), issueKey: issueKeySchema, href: z.string().min(1) })
      .nullable(),
  }),
  asOf: timestampSchema,
  /** The receipt cutoff of the Dispatch check-in records. */
  observedAt: timestampSchema,
  /** The receipt cutoff at which the pull requests and their holds were read; a hold's age runs to it. */
  pullsObservedAt: timestampSchema,
  /** What each check-in figure may claim. A list whose claim is unknown is empty, and its count null. */
  claims: claimsSchema.pick({
    hosts: true,
    merged: true,
    finished: true,
    doneThrough: true,
    openPulls: true,
    notMergedThrough: true,
    records: true,
    recordsThrough: true,
    checkpoint: true,
  }),
  /** The Pulls receipts and the transcript receipt of each host that can hide work. */
  coverage: z.array(coverageSchema),
  counts: z
    .strictObject({
      changes: z.int().nonnegative(),
      comments: z.int().nonnegative(),
      stateChanges: z.int().nonnegative(),
      finished: z.int().nonnegative(),
      deployed: z.int().nonnegative(),
      summaries: z.int().nonnegative(),
      decisions: z.int().nonnegative(),
    })
    .nullable(),
  pullCounts: z
    .strictObject({
      open: z.int().nonnegative(),
      merged: z.int().nonnegative(),
      /** Credited pull requests in scope whose state at the cutoff is unknown; in neither list. */
      unknown: z.int().nonnegative(),
    })
    .nullable(),
  finished: pageSchema(checkinChangeSchema),
  merged: pageSchema(checkinMergedSchema),
  /** Null when the open pull requests are unknown. */
  notMerged: notMergedSchema.nullable(),
  changes: pageSchema(checkinChangeSchema),
  summaries: pageSchema(checkinCommentSchema),
  decisions: pageSchema(checkinDecisionSchema),
});
const records = claimsSchema.pick({ records: true });
export const checkinPageSchema = z.discriminatedUnion("section", [
  z.strictObject({
    section: z.literal("finished"),
    claims: claimsSchema.pick({ finished: true }),
    page: pageSchema(checkinChangeSchema),
  }),
  z.strictObject({
    section: z.literal("merged"),
    claims: claimsSchema.pick({ merged: true }),
    page: pageSchema(checkinMergedSchema),
  }),
  z.strictObject({
    section: z.literal("notMerged"),
    reason: notMergedReasonSchema,
    claims: claimsSchema.pick({ openPulls: true }),
    page: restSchema(checkinOpenPullSchema),
  }),
  z.strictObject({
    section: z.literal("changes"),
    claims: records,
    page: pageSchema(checkinChangeSchema),
  }),
  z.strictObject({
    section: z.literal("summaries"),
    claims: records,
    page: pageSchema(checkinCommentSchema),
  }),
  z.strictObject({
    section: z.literal("decisions"),
    claims: records,
    page: pageSchema(checkinDecisionSchema),
  }),
]);
export type Checkin = z.infer<typeof checkinSchema>;
export type CheckinChange = z.infer<typeof checkinChangeSchema>;
export type CheckinComment = z.infer<typeof checkinCommentSchema>;
export type CheckinDecision = z.infer<typeof checkinDecisionSchema>;
export type CheckinOpenPull = z.infer<typeof checkinOpenPullSchema>;
export type CheckinMerged = z.infer<typeof checkinMergedSchema>;
export type PullHold = z.infer<typeof pullHoldSchema>;
/** A check-in read: its checkpoint, caller, observation time and window selector. */
export interface CheckinInput {
  since?: string;
  caller: string;
  observedAt?: number;
  dispatchOrigin?: string;
  window: Selection["window"];
}
