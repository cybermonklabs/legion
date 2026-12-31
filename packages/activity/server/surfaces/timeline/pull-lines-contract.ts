import { z } from "zod";
import {
  issueKeySchema,
  pageSchema,
  receiptSchema,
  timestampSchema,
} from "../../../shared/contract";
import { pullRepoSchema } from "../pulls/contract";

export const pullLinesPath = "/api/timeline/pull-lines";

/** Words that say why a field has no value, or what a value rests on. */
const words = z.string().min(1);
const reason = words.nullable();
const url = z.url({ protocol: /^https$/ });
const sha = z.string().regex(/^[0-9a-f]{7,64}$/);

/** The GitHub state of a pull request at the observation. */
export const pullLineStateSchema = z.enum(["open", "draft", "merged", "closed"]);

/**
 * The checks on the current head at the observation, from the newest attempt of each workflow
 * run: `failing` when a check concluded other than success, neutral or skipped; else `running`
 * when a check is queued or running, or started with no recorded state; else `passing` when a
 * check succeeded; else `none`.
 */
export const pullCheckVerdictSchema = z.enum(["failing", "running", "passing", "none"]);

/**
 * The review decision for the current head at the observation, from each reviewer's newest
 * approval or change request that no dismissal cancels: `changes_requested` when a reviewer's
 * newest decision requests changes, on any commit; else `approved` when an approval names the
 * current head; else `approved_older` when an approval names an older commit; else `none`.
 */
export const pullApprovalVerdictSchema = z.enum([
  "changes_requested",
  "approved",
  "approved_older",
  "none",
]);

/**
 * The merge queue at the observation, from the newest queue or auto-merge record: `waiting`
 * after an enqueue, `auto_merge` while auto-merge is on, `not_waiting` after a dequeue, an
 * auto-merge disable, or a merge or close, and `no_record` when no queue record is saved.
 */
export const pullQueueStateSchema = z.enum(["waiting", "auto_merge", "not_waiting", "no_record"]);

const checkSchema = z.strictObject({
  name: words,
  outcome: words.nullable(),
  href: url.nullable(),
});

export const pullLineSchema = z.strictObject({
  repo: pullRepoSchema,
  number: z.int().positive(),
  title: words.nullable(),
  titleReason: reason,
  href: url,
  /** The issues that Dispatch credits with this pull request. */
  issues: z.array(issueKeySchema),
  state: pullLineStateSchema.nullable(),
  stateReason: reason,
  head: z.strictObject({ sha, short: sha, href: url }).nullable(),
  headReason: reason,
  checks: z.strictObject({
    verdict: pullCheckVerdictSchema,
    failing: z.array(checkSchema),
    running: z.array(checkSchema),
    /**
     * When the verdict began: for `failing` the first failing result on the head reached
     * Activity, for `running` the first running check started, and for `passing` the last
     * successful result reached Activity.
     */
    since: timestampSchema.nullable(),
    reason,
  }),
  approval: z.strictObject({
    verdict: pullApprovalVerdictSchema,
    by: words.nullable(),
    at: timestampSchema.nullable(),
    /** The commit the shown review names, shortened. */
    commit: sha.nullable(),
    href: url.nullable(),
    reason,
  }),
  queue: z.strictObject({
    state: pullQueueStateSchema,
    /** The GitHub action of the newest queue record, and the reason GitHub gave with it. */
    action: z
      .enum(["enqueued", "dequeued", "auto_merge_enabled", "auto_merge_disabled"])
      .nullable(),
    detail: words.nullable(),
    /** When the pull request entered the queue. GitHub's queue records do not give it. */
    since: timestampSchema.nullable(),
    sinceReason: reason,
    /** When Activity received the newest queue record. */
    recordedAt: timestampSchema.nullable(),
    reason,
  }),
  /** A fact that affects the whole line, such as records not read again since a change. */
  reason,
});

export const pullLinesSchema = pageSchema(pullLineSchema).extend({
  receipt: receiptSchema,
  observedAt: timestampSchema,
  target: z.discriminatedUnion("kind", [
    z.strictObject({ kind: z.literal("issue"), issue: issueKeySchema }),
    z.strictObject({
      kind: z.literal("session"),
      session: words,
      /** The issues the session claimed at or before the observation, with its first claim. */
      claims: z.array(z.strictObject({ issue: issueKeySchema, at: timestampSchema })),
    }),
  ]),
  /** Which pull requests the list holds. */
  rule: words,
  /** Facts the records cannot give about the whole list. */
  notes: z.array(words),
});

export type PullLine = z.infer<typeof pullLineSchema>;
export type PullLines = z.infer<typeof pullLinesSchema>;
