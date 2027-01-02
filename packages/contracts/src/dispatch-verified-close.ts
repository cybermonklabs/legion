import { z } from "zod";
import { lazySchema } from "./lazy-schema";

const BLANK_GLYPHS = new Set([0x115f, 0x1160, 0x3164, 0xffa0, 0x2800]);
const MARK = /[\p{L}\p{N}\p{P}\p{S}]/u;
const UNASSIGNED = /\p{Cn}/u;
const IGNORED = /[\p{Noncharacter_Code_Point}\p{Default_Ignorable_Code_Point}]/u;

/**
 * Whether a reader sees at least one mark in `text`, by the rule Dispatch applies to a close's
 * reason: a letter, digit, punctuation mark or symbol other than the Hangul fillers and the blank
 * Braille pattern, or an unassigned code point that is neither a noncharacter nor ignorable.
 */
export function hasVisibleCharacter(text: string): boolean {
  for (const character of text) {
    if (MARK.test(character)) {
      if (!BLANK_GLYPHS.has(character.codePointAt(0) ?? 0)) return true;
    } else if (UNASSIGNED.test(character) && !IGNORED.test(character)) {
      return true;
    }
  }
  return false;
}

const key = /* @__PURE__ */ lazySchema("verifiedCloseKey", () => z.string().min(1));
const revision = /* @__PURE__ */ lazySchema("verifiedCloseRevision", () =>
  z.number().int().nonnegative()
);
const timestamp = /* @__PURE__ */ lazySchema("verifiedCloseTimestamp", () =>
  z.iso.datetime({ offset: true })
);
const closeWords = /* @__PURE__ */ lazySchema("verifiedCloseWords", () =>
  z.string().refine((words) => hasVisibleCharacter(words) && !words.includes("\0"))
);
const actor = /* @__PURE__ */ lazySchema("verifiedCloseActor", () =>
  z.looseObject({ kind: key, id: key })
);

/**
 * The rules of Dispatch's verified close (R22, R41, R51), each a refusal of
 * `POST /api/v2/issues/{key}/close`. `CLOSE_DEFECT_OPEN` holds while a defect's task is
 * neither delivered nor cancelled with a recorded reason, a defect with no task yet included;
 * `CLOSE_ASK_OPEN` holds while an ask on the issue is neither answered nor resolved.
 */
export const VerifiedCloseRefusalCodes = [
  "CLOSE_REVISION_STALE",
  "CLOSE_CHILD_OPEN",
  "CLOSE_PULL_REQUEST_OPEN",
  "CLOSE_DELIVERY_MISSING",
  "CLOSE_CHECK_FAILED",
  "CLOSE_CHECK_PENDING",
  "CLOSE_DEFECT_OPEN",
  "CLOSE_ASK_OPEN",
] as const;

const refusalCode = /* @__PURE__ */ lazySchema("verifiedCloseRefusalCode", () =>
  z.enum(VerifiedCloseRefusalCodes)
);

/**
 * The body of `POST /api/v2/issues/{key}/close`. One request ID names one request at one
 * expected revision: a repeat of the ID replays its first answer, and a request at a new
 * revision takes a new ID. A `reason` asks to cancel work that was abandoned or superseded, and
 * needs at least one visible character. It takes a person, or the proven architect of the issue's
 * current managing parent or, when the issue has no other proven architect, of the nearest issue
 * above it in its Legion tree that has one. The tree of the issue, and of each ancestor, is the one the
 * Legion daemon reports for it or, where it reports none, for its nearest ancestor that reports
 * one. The walk stops at the Legion-labelled root, at an issue that reports itself as its tree's
 * root, at an ancestor whose key is the issue's tree, and before an ancestor whose tree differs
 * from the issue's. An ancestor whose key is the issue's tree counts as reporting that tree. While
 * the issue's tree is known, an ancestor whose tree is unknown, as neither it nor any issue above
 * it reports one, counts as another tree: it stops the walk, and as the parent it bars the
 * parent's architect. While the issue's own tree is unknown, no tree stops the walk. The parent's
 * architect may not cancel an issue that reports itself as a tree root, an issue whose key is its
 * own tree, or one whose tree differs from the parent's. Dispatch refuses it with `CLOSE_CHILD_OPEN` while a child is open and closes the issue as verified when
 * nothing blocks. Otherwise it records a cancelled close with the request ID and the reason,
 * never a pass, and keeps the check results. A `comment` cancels nothing: Dispatch posts it as the
 * caller's comment when it closes the issue as verified. A request holds at most one of the two.
 */
export const VerifiedCloseRequestSchema = /* @__PURE__ */ lazySchema(
  "VerifiedCloseRequestSchema",
  () =>
    z
      .object({
        request_id: z.uuid(),
        expected_revision: revision,
        reason: closeWords.optional(),
        comment: closeWords.optional(),
      })
      .refine(({ reason, comment }) => reason === undefined || comment === undefined)
);

/**
 * Dispatch's record of one close request, the answer of the request and of each repeat of its
 * ID, a stale refusal included. `reason` names only keys the record's reader may read.
 * The route answers 200 with `outcome` closed or already_closed and 409 with `outcome` refused.
 */
export const VerifiedCloseRecordSchema = /* @__PURE__ */ lazySchema(
  "VerifiedCloseRecordSchema",
  () =>
    z.object({
      issue: key,
      request_id: z.uuid(),
      expected_revision: revision,
      actor,
      outcome: z.enum(["closed", "already_closed", "refused"]),
      code: refusalCode.nullable(),
      reason: z.string(),
      revision,
      answered_at: timestamp,
    })
);

const blocker = /* @__PURE__ */ lazySchema("verifiedCloseBlocker", () =>
  z.object({
    rule: refusalCode.exclude(["CLOSE_REVISION_STALE"]),
    keys: z.array(key),
    count: z.number().int().nonnegative(),
    checks: z
      .array(
        z.object({
          check: key,
          repository: key,
          pull_request: z.number().int().positive().optional(),
          merge_commit: key,
        })
      )
      .optional(),
  })
);

/**
 * `GET /api/v2/issues/{key}/close`: what blocks the verified close now, in rule order, and how
 * the issue closed once it has. An open issue with no blocker closes on the next request;
 * `blockers` lists and counts only keys the reader may read. `close_request_id` is the
 * request the newest close names: a verified close's or a reasoned cancellation's, and
 * null for a fold, an ordinary close or an open issue. A fold is a cancelled close with no request.
 */
export const VerifiedCloseStateSchema = /* @__PURE__ */ lazySchema("VerifiedCloseStateSchema", () =>
  z.object({
    issue: key,
    revision,
    state: z.enum(["open", "closed"]),
    blockers: z.array(blocker),
    disposition: z.enum(["verified", "ordinary", "cancelled"]).nullable(),
    close_request_id: z.uuid().nullable(),
    close_sequence: revision.optional(),
    folded_into: key.optional(),
    reason: z.string().optional(),
    request: VerifiedCloseRecordSchema.nullable(),
  })
);

/**
 * The `close` member of an `issue.closed` event identifies a verified, cancelled, or ordinary
 * close. A reasoned cancellation records the request ID and the reason of its close request.
 * A fold records the revision its original request used in `expected_sequence`.
 */
export const IssueClosedDispositionSchema = /* @__PURE__ */ lazySchema(
  "IssueClosedDispositionSchema",
  () =>
    z.object({
      disposition: z.enum(["verified", "ordinary", "cancelled"]),
      request_id: z.uuid().nullable(),
      actor,
      folded_into: key.optional(),
      reason: z.string().min(1).optional(),
      expected_sequence: z.number().int().positive().optional(),
    })
);

/**
 * The payload of `pull_request.finalized`, on the stream of the issue a pull request is attributed
 * to, once per merged or closed state, and once more for that state whenever `protected` changes,
 * as it does when Dispatch first records the repository's default branch. `protected` is a merge
 * the pull request itself made into the repository's default branch with a merge commit; `merge` is
 * empty for a pull request closed unmerged.
 */
export const PullRequestFinalizedPayloadSchema = /* @__PURE__ */ lazySchema(
  "PullRequestFinalizedPayloadSchema",
  () =>
    z.object({
      repository: key,
      number: z.number().int().positive(),
      head: key,
      merge: z.string(),
      state: z.enum(["merged", "closed"]),
      base: key,
      protected: z.boolean(),
    })
);

/**
 * A plan task's optional `fixes_defect`, in the stored plan record and the plan_task block: the
 * receipt of the defect report the task fixes. A defect is a new task (R22): `CLOSE_DEFECT_OPEN`
 * holds until a task naming the defect is delivered or cancelled with a recorded reason.
 */
export const PlanTaskFixesDefectSchema = /* @__PURE__ */ lazySchema(
  "PlanTaskFixesDefectSchema",
  () => z.object({ fixes_defect: z.uuid().optional() })
);

/**
 * One task a plan version removes, named with the reason its architect records. The plan write
 * carries them as `cancellations`; Dispatch stores each reason on the task's slot as `cancel_reason`.
 */
export const PlanTaskCancellationSchema = /* @__PURE__ */ lazySchema(
  "PlanTaskCancellationSchema",
  () => z.object({ task: key, reason: z.string().min(1) })
);

export const PlanTaskTransferSchema = /* @__PURE__ */ lazySchema("PlanTaskTransferSchema", () =>
  z.object({ task: key, binding: key })
);

export const PlanTaskArchiveSchema = /* @__PURE__ */ lazySchema("PlanTaskArchiveSchema", () =>
  z.object({
    task: key,
    repository: key,
    tag: key,
    commit: key,
  })
);

export const PlanCancellationsSchema = /* @__PURE__ */ lazySchema("PlanCancellationsSchema", () =>
  z.object({ cancellations: z.array(PlanTaskCancellationSchema).optional() })
);

/** A restored task keeps its latest cancellation reason. Null means no reason is stored. */
export const TaskSlotCancelReasonSchema = /* @__PURE__ */ lazySchema(
  "TaskSlotCancelReasonSchema",
  () => z.object({ cancel_reason: z.string().nullable() })
);

export type VerifiedCloseRefusalCode = z.output<typeof refusalCode>;
export type VerifiedCloseRequest = z.output<typeof VerifiedCloseRequestSchema>;
export type VerifiedCloseRecord = z.output<typeof VerifiedCloseRecordSchema>;
export type VerifiedCloseState = z.output<typeof VerifiedCloseStateSchema>;
export type IssueClosedDisposition = z.output<typeof IssueClosedDispositionSchema>;
export type PullRequestFinalizedPayload = z.output<typeof PullRequestFinalizedPayloadSchema>;
export type PlanTaskFixesDefect = z.output<typeof PlanTaskFixesDefectSchema>;
export type PlanTaskCancellation = z.output<typeof PlanTaskCancellationSchema>;
export type TaskSlotCancelReason = z.output<typeof TaskSlotCancelReasonSchema>;
