import { z } from "zod";
import type {
  AskAnswer,
  AskEditPrevious,
  AskEditWithTrees,
  AskResolution,
  AskWithTrees,
  TextRewrite,
} from "./dispatch-api.generated";
import { ASK_TURNS } from "./dispatch-api-constants";
import {
  ActorActSchema,
  ActorSchema,
  AnchorSchema,
  anchorFields,
  anchorPositionFields,
  InboundBySchema,
  InboundWriterSchema,
} from "./dispatch-api-core";
import {
  AskApprovalDocumentSchema,
  artifactReviewEventPayloadFields,
} from "./dispatch-api-documents";
import { type IssueRouteReach, issueFields } from "./dispatch-api-issues";
import { referenceChangesFields, threadLoginsFields } from "./dispatch-api-refs";
import { ASK_URGENCIES } from "./dispatch-tools-constants";

export const AskKindSchema = z.enum(["question", "approval"]);

export type AskKind = z.output<typeof AskKindSchema>;

const AskExactSnapshotSchema = z.strictObject({
  artifact_id: z.string(),
  version: z.number().int(),
  content_sha256: z.string(),
});

const AskExactAffectedBlockSchema = z.strictObject({
  artifact_id: z.string(),
  block_id: z.string(),
  text: z.string(),
});

const AskExactEditSchema = z.strictObject({
  replacements: z
    .array(z.strictObject({ block_id: z.string(), before: z.string(), after: z.string() }))
    .nullable(),
  base: z.array(AskExactSnapshotSchema).optional(),
  result: z.array(AskExactSnapshotSchema).optional(),
  affected_requirements: z.array(AskExactAffectedBlockSchema).optional(),
  affected_checks: z.array(AskExactAffectedBlockSchema).optional(),
  approver: z.string().optional(),
  approval_reviews: z.array(z.string()).optional(),
});

export const askOptionFields = {
  id: z.string().optional(),
  label: z.string(),
  description: z.string().optional(),
};

const eventAskOptionSchema = z.strictObject(askOptionFields);

export const AskOptionSchema = eventAskOptionSchema
  .extend({ exact_edit: AskExactEditSchema.optional() })
  .readonly();

export type AskOption = z.output<typeof AskOptionSchema>;

export const textWordingFields = {
  title: z.string().optional(),
  body: z.string(),
  options: z.array(eventAskOptionSchema.readonly()).optional(),
  multiple: z.boolean().optional(),
};

export const TextWordingSchema = z.strictObject(textWordingFields).readonly();

export const TEXT_REWRITE_STATES = ["rewriting", "rewritten", "failed"] as const;

export const TEXT_REWRITE_BY = ["person"] as const;

export const textRewriteFields = {
  state: z.enum(TEXT_REWRITE_STATES),
  by: z.enum(TEXT_REWRITE_BY),
  at: z.string(),
  original: TextWordingSchema,
  reason: z.string().optional(),
  instructions: z.string().optional(),
};

export const TextRewriteSchema = z.strictObject(textRewriteFields).readonly();

const AskExactDecisionSchema = z.strictObject({
  option: z.string(),
  reason: z.string(),
  approver: z.string(),
  approval_reviews: z.array(z.string()).nullable(),
  base: z.array(AskExactSnapshotSchema).nullable(),
  result: z.array(AskExactSnapshotSchema).nullable(),
});

export const askAnswerFields = {
  id: z.string().optional(),
  user: z.string(),
  selected: z.array(z.string()),
  text: z.string().nullable(),
  at: z.string(),
  act: ActorActSchema.optional(),
};

const eventAskAnswerSchema = z.strictObject(askAnswerFields);

export const AskAnswerSchema = eventAskAnswerSchema
  .extend({ exact_edit: AskExactDecisionSchema.optional() })
  .readonly();

export const askResolutionFields = {
  kind: z.enum(["retracted", "resolved", "withdrawn", "document_deleted", "declined"]),
  reason: z.string(),
  dispatch_words: z.string().optional(),
  actor: ActorSchema,
  at: z.string(),
};

export const AskResolutionSchema = z.strictObject(askResolutionFields).readonly();

export const askEditPreviousFields = {
  question: z.string(),
  options: z.array(eventAskOptionSchema.readonly()),
  multiple: z.boolean(),
  urgency: z.enum(ASK_URGENCIES),
};

export const AskEditPreviousSchema = z.strictObject(askEditPreviousFields).readonly();

export const AskEditSchema = z
  .strictObject({ previous: AskEditPreviousSchema, edited_by: ActorSchema, at: z.string() })
  .readonly();

export type AskEdit = Omit<AskEditWithTrees, "previous"> & { readonly previous: AskEditPrevious };

export const askAnchorArtifactFields = {
  project: z.string(),
  slug: z.string(),
  name: z.string(),
  primary: z.boolean(),
};

export const AskAnchorArtifactSchema = z.strictObject(askAnchorArtifactFields).readonly();

export type AskAnchorArtifact = z.output<typeof AskAnchorArtifactSchema>;

export const AskBlockArtifactSchema = z
  .strictObject({ id: z.string(), slug: z.string(), primary: z.boolean() })
  .readonly();

export type AskBlockArtifact = z.output<typeof AskBlockArtifactSchema>;

export const AskLastReplySchema = z
  .strictObject({ author: ActorSchema, created_at: z.string() })
  .readonly();

export const InboxDocumentSchema = z
  .strictObject({ project: z.string(), slug: z.string(), name: z.string() })
  .readonly();

export type InboxDocument = z.output<typeof InboxDocumentSchema>;

export const AskApprovalApprovedSchema = z
  .strictObject({
    version: z.number().int(),
    carries_version: artifactReviewEventPayloadFields.carries_version,
    at: z.string(),
    by: ActorSchema,
  })
  .readonly();

export const AskApprovalSchema = z
  .strictObject({
    artifact_id: z.string(),
    name: z.string(),
    version: z.number().int(),
    requested_version: z.number().int(),
    approved: AskApprovalApprovedSchema.optional(),
    documents: z.array(AskApprovalDocumentSchema).optional(),
  })
  .readonly();

export const askFields = {
  ...anchorPositionFields,
  id: z.string(),
  issue_key: z.string().nullable(),
  artifact_id: z.string().nullable().optional(),
  block_id: z.string().nullable().optional(),
  anchor_artifact: AskAnchorArtifactSchema.optional(),
  block_artifact: AskBlockArtifactSchema.optional(),
  author: ActorSchema,
  kind: AskKindSchema,
  question: z.string(),
  options: z.array(AskOptionSchema),
  multiple: z.boolean(),
  urgency: z.enum(ASK_URGENCIES),
  anchor: AnchorSchema.nullable(),
  state: z.enum(["open", "answered", "resolved"]),
  answer: AskAnswerSchema.nullable(),
  resolution: AskResolutionSchema.optional(),
  opened_event_id: z.number().int().positive(),
  created_at: z.string(),
  referenced_by_count: z.number().int().optional(),
  revision: z.number().int().positive().optional(),
  issue: z
    .strictObject({
      key: issueFields.key,
      title: issueFields.title,
      assignee: issueFields.assignee,
    })
    .readonly()
    .optional(),
  document: InboxDocumentSchema.optional(),
  last_reply: AskLastReplySchema.nullable().optional(),
  asked_of: z.string().nullable(),
  asked_of_by: z.string().nullable(),
  asked_of_at: z.string().nullable(),
  waiting_on: z.enum(ASK_TURNS).optional(),
  edited_at: z.string().nullable(),
  approval: AskApprovalSchema.optional(),
  approval_artifact: AskAnchorArtifactSchema.optional(),
  rewrite: TextRewriteSchema.optional(),
};

export const AskSchema = z.strictObject(askFields).readonly();

export type Ask = Omit<
  AskWithTrees,
  "question_tree" | "options" | "answer" | "resolution" | "rewrite"
> & {
  readonly options: AskOption[] | null;
  readonly answer: AskAnswer | null;
  readonly resolution?: AskResolution;
  readonly rewrite?: TextRewrite;
};

export interface AskReach extends IssueRouteReach {
  readonly claimant: string | null;
  readonly route: string | null;
}

export const AskFollowerSchema = z
  .strictObject({ session_id: z.string(), since: z.string() })
  .readonly();

export const askScopeFields = {
  scope_artifact_id: z.string().optional(),
};

export const askEventPayloadFields = {
  ...askFields,
  options: z.array(eventAskOptionSchema.readonly()),
  answer: eventAskAnswerSchema.readonly().nullable(),
  ...referenceChangesFields,
  ...threadLoginsFields,
  restored: z.boolean().optional(),
  quiet: z.boolean().optional(),
  ...askScopeFields,
};

export const WrittenAskEventPayloadSchema = z.strictObject(askEventPayloadFields).readonly();

export type AskEventPayload = z.output<typeof WrittenAskEventPayloadSchema>;

export const AskAnsweredEventPayloadSchema = z
  .strictObject({
    ...askEventPayloadFields,
    previous_answer: eventAskAnswerSchema.readonly().optional(),
    named_targets: z.array(z.string()).optional(),
  })
  .readonly();

export type AskAnsweredEventPayload = z.output<typeof AskAnsweredEventPayloadSchema>;

export const WrittenAskEditEventPayloadSchema = z
  .strictObject({
    ...askEventPayloadFields,
    previous: AskEditPreviousSchema,
    edited_by: ActorSchema,
    quiet: z.literal(true).optional(),
    rewrite: z
      .strictObject({
        by: z.enum(TEXT_REWRITE_BY),
        asked_by: ActorSchema,
        reason: z.string(),
        kept: z.array(z.string()).optional(),
        agent_answer: z.boolean().optional(),
        question_message: z.string().optional(),
        original: TextWordingSchema.optional(),
      })
      .optional(),
  })
  .readonly();

export type AskEditEventPayload = z.output<typeof WrittenAskEditEventPayloadSchema>;

export const askRewriteEventPayloadFields = {
  id: z.string(),
  issue_key: z.string().nullable(),
  artifact_id: z.string().nullable(),
  rewrite: TextRewriteSchema,
  ...askScopeFields,
};

export const WrittenAskRewriteEventPayloadSchema = z
  .strictObject(askRewriteEventPayloadFields)
  .readonly();

export type AskRewriteEventPayload = z.output<typeof WrittenAskRewriteEventPayloadSchema>;

export const AskRewriteEventPayloadSchema = z.object({
  id: askRewriteEventPayloadFields.id.optional(),
  issue_key: askRewriteEventPayloadFields.issue_key.optional(),
  artifact_id: askRewriteEventPayloadFields.artifact_id.optional(),
  rewrite: z
    .object({
      state: z.string().optional(),
      by: z.string().optional(),
      at: textRewriteFields.at.optional(),
      reason: textRewriteFields.reason,
    })
    .optional(),
  scope_artifact_id: askScopeFields.scope_artifact_id,
});

const inboundAskEventPayloadFields = {
  id: askFields.id.optional(),
  opened_event_id: askFields.opened_event_id,
  kind: z.string().optional(),
  question: askFields.question.optional(),
  options: z
    .array(z.object({ id: askOptionFields.id, label: askOptionFields.label.optional() }))
    .optional(),
  revision: askFields.revision,
  answer: z
    .object({
      id: askAnswerFields.id,
      selected: askAnswerFields.selected.nullish(),
      text: askAnswerFields.text.optional(),
    })
    .nullish(),
  previous_answer: z
    .object({
      user: askAnswerFields.user.optional(),
      selected: askAnswerFields.selected.nullish(),
      text: askAnswerFields.text.optional(),
      at: askAnswerFields.at.optional(),
    })
    .nullish(),
  named_targets: z.array(z.string()).optional(),
  restored: askEventPayloadFields.restored,
  anchor: z
    .object({
      quote: anchorFields.quote.optional(),
      mark_id: anchorFields.mark_id.optional(),
      block_id: anchorFields.block_id.optional(),
    })
    .passthrough()
    .nullish(),
  anchor_artifact: z
    .object({
      project: askAnchorArtifactFields.project.optional(),
      slug: askAnchorArtifactFields.slug.optional(),
      name: askAnchorArtifactFields.name.optional(),
      primary: askAnchorArtifactFields.primary.optional(),
    })
    .optional(),
  resolution: z
    .object({
      kind: z.string().optional(),
      reason: askResolutionFields.reason.optional(),
      dispatch_words: askResolutionFields.dispatch_words,
      actor: z
        .object({ kind: z.string().optional(), id: z.string().optional() })
        .passthrough()
        .optional(),
      at: askResolutionFields.at.optional(),
    })
    .nullish(),
  asked_of: askFields.asked_of.optional(),
  asked_of_by: askFields.asked_of_by.optional(),
  asked_of_at: askFields.asked_of_at.optional(),
  thread_logins: threadLoginsFields.thread_logins,
  scope_artifact_id: askScopeFields.scope_artifact_id,
};

export const AskEventPayloadSchema = z.intersection(
  z.object(inboundAskEventPayloadFields),
  z.object({
    previous: z.never().optional(),
    edited_by: z.never().optional(),
  })
);

export const AskEditEventPayloadSchema = z.object({
  ...inboundAskEventPayloadFields,
  multiple: askFields.multiple,
  urgency: z.string(),
  edited_at: askFields.edited_at.optional(),
  previous: z.object({
    question: askEditPreviousFields.question,
    options: z.array(z.object({ label: askOptionFields.label.optional() })),
    multiple: askEditPreviousFields.multiple,
    urgency: z.string(),
  }),
  edited_by: InboundWriterSchema,
});

export const AskEditedEventPayloadSchema = AskEditEventPayloadSchema;

export const askFollowerEventPayloadFields = {
  ask_id: z.string(),
  session_id: z.string(),
  by: ActorSchema,
  ...askScopeFields,
};

export const WrittenAskFollowerEventPayloadSchema = z
  .strictObject(askFollowerEventPayloadFields)
  .readonly();

export type AskFollowerEventPayload = z.output<typeof WrittenAskFollowerEventPayloadSchema>;

export const AskFollowerEventPayloadSchema = z.object({
  ask_id: askFollowerEventPayloadFields.ask_id.optional(),
  session_id: askFollowerEventPayloadFields.session_id.optional(),
  by: InboundBySchema.optional(),
  scope_artifact_id: askScopeFields.scope_artifact_id,
});
