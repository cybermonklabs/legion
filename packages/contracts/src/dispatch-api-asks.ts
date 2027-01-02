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
import { lazySchema } from "./lazy-schema";

export const AskKindSchema = /* @__PURE__ */ lazySchema("AskKindSchema", () =>
  z.enum(["question", "approval"])
);

export type AskKind = z.output<typeof AskKindSchema>;

export const askOptionFields = /* @__PURE__ */ lazySchema("askOptionFields", () => ({
  id: z.string().optional(),
  label: z.string(),
  description: z.string().optional(),
}));

export const AskOptionSchema = /* @__PURE__ */ lazySchema("AskOptionSchema", () =>
  z.strictObject(askOptionFields).readonly()
);

export type AskOption = z.output<typeof AskOptionSchema>;

export const textWordingFields = /* @__PURE__ */ lazySchema("textWordingFields", () => ({
  title: z.string().optional(),
  body: z.string(),
  options: z.array(AskOptionSchema).optional(),
  multiple: z.boolean().optional(),
}));

export const TextWordingSchema = /* @__PURE__ */ lazySchema("TextWordingSchema", () =>
  z.strictObject(textWordingFields).readonly()
);

export const TEXT_REWRITE_STATES = ["rewriting", "rewritten", "failed"] as const;

export const TEXT_REWRITE_BY = ["person"] as const;

const blockRewriteReceiptSchema = /* @__PURE__ */ lazySchema("blockRewriteReceiptSchema", () =>
  z
    .strictObject({
      block_id: z.string(),
      run_at: z.string(),
      saved: z.string(),
      snapshot: z.string(),
      unchanged: z.boolean().optional(),
    })
    .readonly()
);

export const textRewriteFields = /* @__PURE__ */ lazySchema("textRewriteFields", () => ({
  state: z.enum(TEXT_REWRITE_STATES),
  by: z.enum(TEXT_REWRITE_BY),
  at: z.string(),
  original: TextWordingSchema,
  reason: z.string().optional(),
  instructions: z.string().optional(),
  block_receipt: blockRewriteReceiptSchema.optional(),
}));

export const TextRewriteSchema = /* @__PURE__ */ lazySchema("TextRewriteSchema", () =>
  z.strictObject(textRewriteFields).readonly()
);

export const askAnswerFields = /* @__PURE__ */ lazySchema("askAnswerFields", () => ({
  id: z.string().optional(),
  user: z.string(),
  selected: z.array(z.string()),
  text: z.string().nullable(),
  at: z.string(),
  act: ActorActSchema.optional(),
}));

export const AskAnswerSchema = /* @__PURE__ */ lazySchema("AskAnswerSchema", () =>
  z.strictObject(askAnswerFields).readonly()
);

export const askResolutionFields = /* @__PURE__ */ lazySchema("askResolutionFields", () => ({
  kind: z.enum(["retracted", "resolved", "withdrawn", "document_deleted", "declined"]),
  reason: z.string(),
  dispatch_words: z.string().optional(),
  actor: ActorSchema,
  at: z.string(),
}));

export const AskResolutionSchema = /* @__PURE__ */ lazySchema("AskResolutionSchema", () =>
  z.strictObject(askResolutionFields).readonly()
);

export const askEditPreviousFields = /* @__PURE__ */ lazySchema("askEditPreviousFields", () => ({
  question: z.string(),
  options: z.array(AskOptionSchema),
  multiple: z.boolean(),
  urgency: z.enum(ASK_URGENCIES),
}));

export const AskEditPreviousSchema = /* @__PURE__ */ lazySchema("AskEditPreviousSchema", () =>
  z.strictObject(askEditPreviousFields).readonly()
);

export const AskEditSchema = /* @__PURE__ */ lazySchema("AskEditSchema", () =>
  z
    .strictObject({ previous: AskEditPreviousSchema, edited_by: ActorSchema, at: z.string() })
    .readonly()
);

export type AskEdit = Omit<AskEditWithTrees, "previous"> & { readonly previous: AskEditPrevious };

export const askAnchorArtifactFields = /* @__PURE__ */ lazySchema(
  "askAnchorArtifactFields",
  () => ({
    project: z.string(),
    slug: z.string(),
    name: z.string(),
    primary: z.boolean(),
  })
);

export const AskAnchorArtifactSchema = /* @__PURE__ */ lazySchema("AskAnchorArtifactSchema", () =>
  z.strictObject(askAnchorArtifactFields).readonly()
);

export type AskAnchorArtifact = z.output<typeof AskAnchorArtifactSchema>;

export const AskBlockArtifactSchema = /* @__PURE__ */ lazySchema("AskBlockArtifactSchema", () =>
  z.strictObject({ id: z.string(), slug: z.string(), primary: z.boolean() }).readonly()
);

export type AskBlockArtifact = z.output<typeof AskBlockArtifactSchema>;

export const AskLastReplySchema = /* @__PURE__ */ lazySchema("AskLastReplySchema", () =>
  z.strictObject({ author: ActorSchema, created_at: z.string() }).readonly()
);

export const InboxDocumentSchema = /* @__PURE__ */ lazySchema("InboxDocumentSchema", () =>
  z.strictObject({ project: z.string(), slug: z.string(), name: z.string() }).readonly()
);

export type InboxDocument = z.output<typeof InboxDocumentSchema>;

export const AskApprovalApprovedSchema = /* @__PURE__ */ lazySchema(
  "AskApprovalApprovedSchema",
  () =>
    z
      .strictObject({
        version: z.number().int(),
        carries_version: artifactReviewEventPayloadFields.carries_version,
        at: z.string(),
        by: ActorSchema,
      })
      .readonly()
);

export const AskApprovalSchema = /* @__PURE__ */ lazySchema("AskApprovalSchema", () =>
  z
    .strictObject({
      artifact_id: z.string(),
      name: z.string(),
      version: z.number().int(),
      requested_version: z.number().int(),
      approved: AskApprovalApprovedSchema.optional(),
      documents: z.array(AskApprovalDocumentSchema).optional(),
    })
    .readonly()
);

export const askFields = /* @__PURE__ */ lazySchema("askFields", () => ({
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
      status: issueFields.status.optional(),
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
}));

export const AskSchema = /* @__PURE__ */ lazySchema("AskSchema", () =>
  z
    .strictObject({
      ...askFields,
      question_document: z.string().nullable().optional(),
    })
    .readonly()
);

export type Ask = Omit<
  AskWithTrees,
  "question_tree" | "options" | "answer" | "resolution" | "rewrite"
> & {
  readonly options: AskOption[] | null;
  readonly answer: AskAnswer | null;
  readonly resolution?: AskResolution;
  readonly rewrite?: TextRewrite;
};

export type AskComparisonReason =
  | "time"
  | "unread"
  | "search"
  | "model"
  | "private"
  | "off"
  | "unrecorded";

export const AskComparisonMatchSchema = /* @__PURE__ */ lazySchema("AskComparisonMatchSchema", () =>
  z.object({
    ask: z.string(),
    issue_key: z.string().nullable(),
    href: z.string(),
    question: z.string(),
    chosen: z.array(z.string()),
    written: z.string().nullable(),
    answered_at: z.string(),
    answered_by: z.object({
      user: z.string(),
      act: z
        .object({
          session: z.string().optional(),
          token_name: z.string().optional(),
          agent: z.string().optional(),
        })
        .optional(),
    }),
    other_person: z.boolean(),
  })
);

export type AskComparisonMatch = z.output<typeof AskComparisonMatchSchema>;

export const AskVerdictSchema = /* @__PURE__ */ lazySchema("AskVerdictSchema", () =>
  z.union([
    z.object({ id: z.string(), outcome: z.literal("passed") }),
    z.object({ id: z.string(), outcome: z.literal("not_made"), reason: z.string() }),
    z.object({
      id: z.string(),
      outcome: z.literal("refused"),
      would_go_to: z.string().optional(),
      matches: z.array(AskComparisonMatchSchema).min(1),
    }),
  ])
);

export type AskVerdict = z.output<typeof AskVerdictSchema>;

export interface ComparedAsk {
  readonly comparison?:
    | { readonly id: string; readonly outcome: "passed" }
    | { readonly id: string; readonly outcome: "not_made"; readonly reason: string }
    | { readonly id: string; readonly outcome: "forced"; readonly refusal_unknown?: true };
}

export interface AskReach extends IssueRouteReach {
  readonly claimant: string | null;
  readonly route: string | null;
}

export const AskFollowerSchema = /* @__PURE__ */ lazySchema("AskFollowerSchema", () =>
  z.strictObject({ session_id: z.string(), since: z.string() }).readonly()
);

export const askScopeFields = /* @__PURE__ */ lazySchema("askScopeFields", () => ({
  scope_artifact_id: z.string().optional(),
}));

export const askEventPayloadFields = /* @__PURE__ */ lazySchema("askEventPayloadFields", () => ({
  ...askFields,
  ...referenceChangesFields,
  ...threadLoginsFields,
  restored: z.boolean().optional(),
  quiet: z.boolean().optional(),
  ...askScopeFields,
  cleared_block_id: z.string().optional(),
  orphaned_before: z.boolean().optional(),
  under: z.string().optional(),
}));

export const WrittenAskEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenAskEventPayloadSchema",
  () => z.strictObject(askEventPayloadFields).readonly()
);

export type AskEventPayload = z.output<typeof WrittenAskEventPayloadSchema>;

const askOpenedRecipientFields = /* @__PURE__ */ lazySchema("askOpenedRecipientFields", () => ({
  waiting_on_person: z.string().optional(),
}));

export const WrittenAskOpenedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenAskOpenedEventPayloadSchema",
  () => z.strictObject({ ...askEventPayloadFields, ...askOpenedRecipientFields }).readonly()
);

export type AskOpenedEventPayload = z.output<typeof WrittenAskOpenedEventPayloadSchema>;

export const AskAnsweredEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "AskAnsweredEventPayloadSchema",
  () =>
    z
      .strictObject({
        ...askEventPayloadFields,
        previous_answer: AskAnswerSchema.optional(),
        named_targets: z.array(z.string()).optional(),
      })
      .readonly()
);

export type AskAnsweredEventPayload = z.output<typeof AskAnsweredEventPayloadSchema>;

export const WrittenAskEditEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenAskEditEventPayloadSchema",
  () =>
    z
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
            block_receipt: blockRewriteReceiptSchema.optional(),
          })
          .optional(),
      })
      .readonly()
);

export type AskEditEventPayload = z.output<typeof WrittenAskEditEventPayloadSchema>;

export const askRewriteEventPayloadFields = /* @__PURE__ */ lazySchema(
  "askRewriteEventPayloadFields",
  () => ({
    id: z.string(),
    issue_key: z.string().nullable(),
    artifact_id: z.string().nullable(),
    rewrite: TextRewriteSchema,
    ...askScopeFields,
  })
);

export const WrittenAskRewriteEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenAskRewriteEventPayloadSchema",
  () => z.strictObject(askRewriteEventPayloadFields).readonly()
);

export type AskRewriteEventPayload = z.output<typeof WrittenAskRewriteEventPayloadSchema>;

export const AskRewriteEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "AskRewriteEventPayloadSchema",
  () =>
    z.object({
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
    })
);

const inboundAskEventPayloadFields = /* @__PURE__ */ lazySchema(
  "inboundAskEventPayloadFields",
  () => ({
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
    under: askEventPayloadFields.under,
  })
);

export const AskEventPayloadSchema = /* @__PURE__ */ lazySchema("AskEventPayloadSchema", () =>
  z.intersection(
    z.object(inboundAskEventPayloadFields),
    z.object({
      previous: z.never().optional(),
      edited_by: z.never().optional(),
    })
  )
);

export const AskOpenedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "AskOpenedEventPayloadSchema",
  () => z.intersection(AskEventPayloadSchema, z.object(askOpenedRecipientFields))
);

export const AskEditEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "AskEditEventPayloadSchema",
  () =>
    z.object({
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
    })
);

export const AskEditedEventPayloadSchema = AskEditEventPayloadSchema;

export const askFollowerEventPayloadFields = /* @__PURE__ */ lazySchema(
  "askFollowerEventPayloadFields",
  () => ({
    ask_id: z.string(),
    session_id: z.string().optional(),
    by: ActorSchema,
    ...askScopeFields,
  })
);

export const WrittenAskFollowerEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenAskFollowerEventPayloadSchema",
  () => z.strictObject(askFollowerEventPayloadFields).readonly()
);

export type AskFollowerEventPayload = z.output<typeof WrittenAskFollowerEventPayloadSchema>;

export const AskFollowerEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "AskFollowerEventPayloadSchema",
  () =>
    z.object({
      ask_id: askFollowerEventPayloadFields.ask_id.optional(),
      session_id: askFollowerEventPayloadFields.session_id,
      by: InboundBySchema.optional(),
      scope_artifact_id: askScopeFields.scope_artifact_id,
    })
);
