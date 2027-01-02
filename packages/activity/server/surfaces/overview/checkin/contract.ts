import { z } from "zod";
import {
  coverageSchema,
  issueKeySchema,
  pageSchema,
  type Selection,
  timestampSchema,
} from "../../../../shared/contract";
import { headApprovalSchema, pullJobTimingFields } from "../../pulls/contract";
import { claimsSchema } from "../figures";
import { pullTitleMentionsSchema } from "./mentions-contract";

export const checkinSections = [
  "doneByIssue",
  "notMerged",
  "changes",
  "summaries",
  "decisions",
] as const;
export const checkinSectionSchema = z.enum(checkinSections);
export type CheckinSection = z.infer<typeof checkinSectionSchema>;

export const buildObservationHeader = "Activity-Build-Observation";

/** The issue rows the page shows before its "Show all". */
export const doneRows = 10;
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
  ...pullJobTimingFields,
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
  headApproval: headApprovalSchema.optional(),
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
/**
 * Placement in the recorded builds read at `observedAt`. Both counts are null when the answer is
 * unknown. In that case `reason` explains which evidence is missing.
 */
export const mergeProductionSchema = z.strictObject({
  deployed: z.int().nonnegative().nullable(),
  affected: z.int().nonnegative().nullable(),
  reason: z.string().min(1).nullable(),
  observedAt: timestampSchema.optional(),
});
export const checkinMergedSchema = z.strictObject({
  ...pullFields,
  creditAtMerge: issueKeySchema.nullable(),
  mergedAt: timestampSchema,
  /** Null while no refresh has prepared the production tables. */
  production: mergeProductionSchema.nullable(),
});
/** One reason, with the count of a single issue's own open pull requests that have it. */
const issueReasonSchema = z.strictObject({
  reason: notMergedReasonSchema,
  label: z.string().min(1),
  count: z.int().positive(),
});
/**
 * One issue of the issue rows: an issue that reached done since the checkpoint, or one that a
 * pull request merged since then belongs to. A merge belongs to the issue it was credited to
 * when it merged, when that is known and in scope, else to its first credited issue in scope.
 * A row carries its own numbers only; the totals stay in the cards.
 */
const doneIssueSchema = z.strictObject({
  key: issueKeySchema,
  title: z.string().nullable(),
  href: z.string().min(1),
  /** Null when the issues done are unknown. */
  done: z.boolean().nullable(),
  /** Null when the merges are unknown. */
  merges: z.int().nonnegative().nullable(),
  newestMerge: timestampSchema.nullable(),
  /** The newest merge first. */
  pulls: z.array(checkinMergedSchema),
  /** This issue's own open pull requests by reason, the largest first; empty when unknown. */
  openByReason: z.array(issueReasonSchema),
  /**
   * The active agent time of this issue tree between the checkpoint and the cutoff, in whole
   * milliseconds. Null when the Timeline's prepared hours do not cover the period.
   */
  agentMs: z.int().nonnegative().nullable(),
});
/** Most merged pull requests first, then most agent time, then the newest merge, then the key. */
export const doneByIssueSchema = z.strictObject({
  total: z.int().nonnegative(),
  rows: z.array(doneIssueSchema).max(doneRows),
  next: z.string().min(1).nullable(),
});
const issueChangeSchema = z.strictObject({
  id: z.string().min(1),
  issueKey: issueKeySchema,
  href: z.string().min(1),
  at: timestampSchema,
  actor: z.string().nullable(),
  actorKind: z.string().nullable(),
  changedFields: z.array(z.string().min(1)).nullable(),
  previousStatus: z.string().nullable(),
  status: z.string().nullable(),
  statusChanged: z.boolean().nullable(),
  alreadyDone: z.boolean().nullable(),
  resolvedPriority: z
    .strictObject({ from: z.int().nonnegative().nullable(), to: z.int().nonnegative().nullable() })
    .nullable(),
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
  issueChanges: z.array(issueChangeSchema).min(1).optional(),
  grouping: z.enum(["native", "inferred"]).optional(),
  issueCount: z.int().positive().optional(),
  fieldCounts: z
    .array(z.strictObject({ field: z.string().min(1), issueCount: z.int().positive() }))
    .optional(),
  deployment: z
    .strictObject({
      repository: z.string().nullable(),
      revision: z.string().nullable(),
      number: z.int().positive().nullable(),
    })
    .nullable(),
});
/**
 * The production card: the merges of the check-in by how far they have reached the running
 * builds, each reason some of them are not known, and the newest deploy of the repositories
 * those merges are in. A merge that is not known is never counted as waiting for a deploy.
 * Under a partial claim each count is a lower bound, so a 0 proves nothing: the live, partly
 * live and waiting counts are then null, and the claim states why.
 */
export const productionSchema = z.strictObject({
  inProduction: z.int().nonnegative().nullable(),
  partly: z.int().nonnegative().nullable(),
  waiting: z.int().nonnegative().nullable(),
  notKnown: z.int().nonnegative(),
  /** Each reason, the commonest first, with the merges it covers. */
  reasons: z.array(z.strictObject({ reason: z.string().min(1), merges: z.int().positive() })),
  /** The repositories of these merges that have deploy records, by name. */
  repositories: z.array(
    z.strictObject({
      repository: z.string().min(1),
      programs: z.int().nonnegative(),
      newestDeployAt: timestampSchema,
    })
  ),
  /** The newest deploy of those repositories' programs; null when none of them has one. */
  newestDeployAt: timestampSchema.nullable(),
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
  /** The caller whose last comment sets the default checkpoint; the page names an assignee only when it is someone else. */
  reader: z.string(),
  /** The receipt cutoff of the Dispatch check-in records. */
  observedAt: timestampSchema,
  /** The receipt cutoff at which the pull requests and their holds were read; a hold's age runs to it. */
  pullsObservedAt: timestampSchema,
  /** What each check-in figure may claim. A list whose claim is unknown is empty, and its count null. */
  claims: claimsSchema.pick({
    hosts: true,
    merged: true,
    production: true,
    finished: true,
    doneThrough: true,
    agentHours: true,
    openPulls: true,
    notMergedThrough: true,
    records: true,
    recordsThrough: true,
    checkpoint: true,
  }),
  /** The Pulls receipts and the transcript receipt of each host that can hide work. */
  coverage: z.array(coverageSchema),
  /**
   * Each count is of the selection's issues or their records since the checkpoint, and is null
   * when it is 0 and no complete issue-snapshot receipt proves which issues the selection holds.
   */
  counts: z
    .strictObject({
      changes: z.int().nonnegative().nullable(),
      comments: z.int().nonnegative().nullable(),
      stateChanges: z.int().nonnegative().nullable(),
      /** Issues done since the checkpoint; null when no receipt proves a recorded 0. */
      finished: z.int().nonnegative().nullable(),
      finishedUnverified: z.int().positive().optional(),
      stateChangesUnverified: z.int().positive().optional(),
      deployed: z.int().nonnegative().nullable(),
      summaries: z.int().nonnegative().nullable(),
      decisions: z.int().nonnegative().nullable(),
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
  pullTitleMentions: pullTitleMentionsSchema.nullable().optional(),
  /** Null when the merges are unknown, or while no refresh has prepared the production tables. */
  production: productionSchema.nullable(),
  /** Null when both the merges and the issues done are unknown. */
  doneByIssue: doneByIssueSchema.nullable(),
  /** Null when the open pull requests are unknown. */
  notMerged: notMergedSchema.nullable(),
  changes: pageSchema(checkinChangeSchema),
  summaries: pageSchema(checkinCommentSchema),
  decisions: pageSchema(checkinDecisionSchema),
});
const records = claimsSchema.pick({ records: true });
export const checkinPageSchema = z.discriminatedUnion("section", [
  z.strictObject({
    section: z.literal("doneByIssue"),
    claims: claimsSchema.pick({ doneThrough: true, agentHours: true }),
    page: restSchema(doneIssueSchema),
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
export type CheckinDoneIssue = z.infer<typeof doneIssueSchema>;
export type CheckinProduction = z.infer<typeof productionSchema>;
export type CheckinMergeProduction = z.infer<typeof mergeProductionSchema>;
export type PullHold = z.infer<typeof pullHoldSchema>;
/** A check-in read: its checkpoint, caller, observation time and window selector. */
export interface CheckinInput {
  since?: string;
  caller: string;
  observedAt?: number;
  buildObservation?: boolean;
  dispatchOrigin?: string;
  window: Selection["window"];
}
