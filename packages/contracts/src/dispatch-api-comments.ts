import { z } from "zod";
import { askFields } from "./dispatch-api-asks";
import {
  ASK_TURNS,
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  SETTLED_DELIVERY_STATES,
  WRITE_RECEIPTS,
} from "./dispatch-api-constants";
import {
  ActorSchema,
  AnchorSchema,
  anchorFields,
  anchorPositionFields,
  InboundActorSchema,
  InboundBySchema,
} from "./dispatch-api-core";
import {
  carriedBodyFields,
  ReplyBlockSchema,
  referenceChangesFields,
  threadLoginsFields,
  WrittenReplyBlockSchema,
} from "./dispatch-api-refs";
import { ASK_URGENCIES } from "./dispatch-tools-constants";
import { lazySchema } from "./lazy-schema";

export const commentMentionFields = /* @__PURE__ */ lazySchema("commentMentionFields", () => ({
  target: z.string(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string().nullable(),
}));

export const WrittenCommentMentionSchema = /* @__PURE__ */ lazySchema(
  "WrittenCommentMentionSchema",
  () => z.strictObject(commentMentionFields).readonly()
);

export const CommentMentionSchema = /* @__PURE__ */ lazySchema("CommentMentionSchema", () =>
  z.object(commentMentionFields)
);

export const commentDeliveryFields = /* @__PURE__ */ lazySchema("commentDeliveryFields", () => ({
  comment_id: z.string(),
  target: z.string(),
  attempt: z.number().int().positive(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string().nullable(),
  envelope_id: z.string().nullable(),
  duplicate: z.boolean().optional(),
  state: z.enum(DELIVERY_ATTEMPT_STATES),
  error: z.string().nullable(),
  resolve_error: z.string().nullable(),
  reply_id: z.string().nullable(),
  created_at: z.string(),
  requested_by: InboundActorSchema.nullable().optional(),
  accepted_as: z.enum(["user_turn"]).nullable().optional(),
  accepted_at: z.string().nullable().optional(),
  withdrawn_at: z.string().nullable().optional(),
  urgency: z.enum(ASK_URGENCIES).nullable().optional(),
  connected_only: z.boolean().optional(),
  command_outcome: z.enum(["ran", "refused", "not_sent"]).nullable().optional(),
  write_receipt: z.enum(WRITE_RECEIPTS).nullable().optional(),
  write_receipt_at: z.string().nullable().optional(),
  first_tried_at: z.string().optional(),
  stopped_at: z.string().optional(),
}));

export const WrittenCommentDeliverySchema = /* @__PURE__ */ lazySchema(
  "WrittenCommentDeliverySchema",
  () => z.strictObject(commentDeliveryFields).readonly()
);

export const CommentDeliverySchema = /* @__PURE__ */ lazySchema("CommentDeliverySchema", () =>
  z.object(commentDeliveryFields)
);

export const suggestionFields = /* @__PURE__ */ lazySchema("suggestionFields", () => ({
  replace_with: z.string(),
  accepted: z.boolean().nullable(),
}));

export const SuggestionSchema = /* @__PURE__ */ lazySchema("SuggestionSchema", () =>
  z.strictObject(suggestionFields).readonly()
);

export type Suggestion = z.output<typeof SuggestionSchema>;

const checkInReportFieldsFields = /* @__PURE__ */ lazySchema("checkInReportFieldsFields", () => ({
  overall: z.string(),
  finished: z.array(z.string()),
  doing: z.array(z.string()),
  blocked: z.array(z.strictObject({ what: z.string(), cause: z.string() }).readonly()),
  from_you: z.array(z.string()),
  tasks: z.array(z.strictObject({ task: z.string(), line: z.string() }).readonly()),
}));

const checkInReportMarkFields = /* @__PURE__ */ lazySchema("checkInReportMarkFields", () => ({
  check_in_id: z.string(),
  due_at: z.string(),
}));

const CheckInReportMarkSchema = /* @__PURE__ */ lazySchema("CheckInReportMarkSchema", () =>
  z.strictObject(checkInReportMarkFields).readonly()
);

export const CommentCheckInReportSchema = /* @__PURE__ */ lazySchema(
  "CommentCheckInReportSchema",
  () =>
    z
      .strictObject({
        ...checkInReportMarkFields,
        fields: z.strictObject(checkInReportFieldsFields).readonly().optional(),
      })
      .readonly()
);

export const commentFields = /* @__PURE__ */ lazySchema("commentFields", () => ({
  ...anchorPositionFields,
  id: z.string(),
  issue_key: z.string().nullable(),
  artifact_id: z.string().nullable().optional(),
  direct_session_id: z.string().nullish(),
  broadcast_id: z.string().nullish(),
  author: ActorSchema,
  body: z.string(),
  anchor: AnchorSchema.nullable(),
  reply_to: z.string().nullable(),
  answers: z.string().nullish(),
  ask_id: z.string().nullable(),
  turn: z.enum(ASK_TURNS).nullable(),
  resolved: z.boolean(),
  resolved_by: ActorSchema.nullable(),
  resolved_at: z.string().nullable(),
  edited_at: z.string().nullable(),
  deleted_at: z.string().nullable(),
  deleted_by: ActorSchema.nullable(),
  suggestion: SuggestionSchema.nullable(),
  created_at: z.string(),
  mentions: z.array(WrittenCommentMentionSchema),
  deliveries: z.array(WrittenCommentDeliverySchema),
  reply_block: WrittenReplyBlockSchema.nullable().optional(),
  check_in_report: CommentCheckInReportSchema.optional(),
}));

export const CommentSchema = /* @__PURE__ */ lazySchema("CommentSchema", () =>
  z
    .strictObject({
      ...commentFields,
      addressed_to: z.string().optional(),
      moved: z.boolean().optional(),
      note: z.boolean().optional(),
      mentions: z.array(
        z.strictObject({ ...commentMentionFields, added_at: z.string().optional() }).readonly()
      ),
    })
    .readonly()
);

export const commentEventPayloadFields = /* @__PURE__ */ lazySchema(
  "commentEventPayloadFields",
  () => ({
    ...commentFields,
    mentions: z.array(WrittenCommentMentionSchema).optional(),
    deliveries: z.array(WrittenCommentDeliverySchema).optional(),
    body: commentFields.body.optional(),
    suggestion: commentFields.suggestion.optional(),
    deleted_at: commentFields.deleted_at.optional(),
    deleted_by: commentFields.deleted_by.optional(),
    artifact_name: z.string(),
    project_key: z.string().optional(),
    artifact_slug: z.string().optional(),
    ask_question: z.string().optional(),
    ask_state: askFields.state.optional(),
    ask_waiting_on: z.enum(ASK_TURNS).optional(),
    ask_sessions: z.array(z.string()).optional(),
    thread_root_id: z.string().optional(),
    reply_block_projects: z.array(z.string()).optional(),
    renamed_version: z
      .strictObject({
        artifact_id: z.string(),
        number: z.number().int().positive(),
        summary: z.string(),
      })
      .readonly()
      .optional(),
    cleared_block_id: z.string().optional(),
    orphaned_before: z.boolean().optional(),
    ...referenceChangesFields,
    ...threadLoginsFields,
    ...carriedBodyFields,
    left_out: z.string().optional(),
    under: z.string().optional(),
    check_in_report: CheckInReportMarkSchema.optional(),
  })
);

export const WrittenCommentEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenCommentEventPayloadSchema",
  () => z.strictObject(commentEventPayloadFields).readonly()
);

export type CommentEventPayload = z.output<typeof WrittenCommentEventPayloadSchema>;

export const CommentEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CommentEventPayloadSchema",
  () =>
    z
      .object({
        id: commentFields.id.optional(),
        artifact_id: commentFields.artifact_id,
        direct_session_id: commentFields.direct_session_id,
        broadcast_id: commentFields.broadcast_id,
        artifact_name: commentEventPayloadFields.artifact_name.optional(),
        project_key: commentEventPayloadFields.project_key,
        artifact_slug: commentEventPayloadFields.artifact_slug,
        body: commentFields.body.optional(),
        reply_to: commentFields.reply_to.optional(),
        ask_id: commentFields.ask_id.optional(),
        ask_question: commentEventPayloadFields.ask_question,
        ask_state: commentEventPayloadFields.ask_state,
        ask_waiting_on: commentEventPayloadFields.ask_waiting_on,
        ask_sessions: commentEventPayloadFields.ask_sessions,
        turn: commentFields.turn.optional(),
        anchor: z
          .object({
            artifact_id: anchorFields.artifact_id.optional(),
            block_id: anchorFields.block_id.optional(),
            mark_id: anchorFields.mark_id.optional(),
            orphaned: anchorFields.orphaned.optional(),
            quote: anchorFields.quote.optional(),
            version: anchorFields.version.optional(),
          })
          .nullish(),
        suggestion: z.object({ replace_with: suggestionFields.replace_with.optional() }).nullish(),
        author: InboundActorSchema.optional(),
        created_at: commentFields.created_at.optional(),
        deleted_at: commentFields.deleted_at.optional(),
        deleted_by: InboundActorSchema.nullish(),
        mentions: z.array(CommentMentionSchema).optional(),
        deliveries: z.array(CommentDeliverySchema).optional(),
        reply_block: ReplyBlockSchema.nullish(),
        thread_logins: threadLoginsFields.thread_logins,
        body_truncated: carriedBodyFields.body_truncated,
        payload_omitted: carriedBodyFields.payload_omitted,
        left_out: commentEventPayloadFields.left_out,
        under: commentEventPayloadFields.under,
      })
      .passthrough()
);

export const CommentDeliveryEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CommentDeliveryEventPayloadSchema",
  () =>
    z
      .strictObject({
        comment_id: z.string(),
        ask_id: z.string().nullable().optional(),
        target: z.string(),
        attempt: z.number().int().positive(),
        delivery: z.enum(DELIVERY_CAPABILITIES),
        session_id: z.string().nullable(),
        state: z.enum(SETTLED_DELIVERY_STATES),
        duplicate: z.boolean().optional(),
        delivered_as_message: z.boolean().optional(),
        error: z.string().optional(),
        reply_id: z.string().nullable(),
        direct_session_id: z.string().optional(),
      })
      .readonly()
);

export type CommentDeliveryEventPayload = z.output<typeof CommentDeliveryEventPayloadSchema>;

export const CommentAcceptedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CommentAcceptedEventPayloadSchema",
  () =>
    z
      .strictObject({
        comment_id: z.string(),
        attempt: z.number().int().positive(),
        session_id: z.string(),
        accepted_as: z.literal("user_turn"),
        target: z.string(),
        direct_session_id: z.string().optional(),
      })
      .readonly()
);

export type CommentAcceptedEventPayload = z.output<typeof CommentAcceptedEventPayloadSchema>;

export const CommentWrittenEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CommentWrittenEventPayloadSchema",
  () =>
    z
      .strictObject({
        comment_id: z.string(),
        attempt: z.number().int().positive(),
        session_id: z.string(),
        target: z.string(),
        direct_session_id: z.string().optional(),
        write_receipt: z.enum(WRITE_RECEIPTS),
        write_receipt_at: z.string(),
      })
      .readonly()
);

export type CommentWrittenEventPayload = z.output<typeof CommentWrittenEventPayloadSchema>;

export const CommentWithdrawnEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "CommentWithdrawnEventPayloadSchema",
  () =>
    z
      .strictObject({
        comment_id: z.string(),
        attempt: z.number().int().positive(),
        session_id: z.string(),
        target: z.string(),
        turn_id: z.string(),
        direct_session_id: z.string().optional(),
      })
      .readonly()
);

export type CommentWithdrawnEventPayload = z.output<typeof CommentWithdrawnEventPayloadSchema>;

export const threadFollowerEventPayloadFields = /* @__PURE__ */ lazySchema(
  "threadFollowerEventPayloadFields",
  () => ({
    comment_id: z.string(),
    session_id: z.string().optional(),
    by: ActorSchema,
  })
);

export const WrittenThreadFollowerEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenThreadFollowerEventPayloadSchema",
  () => z.strictObject(threadFollowerEventPayloadFields).readonly()
);

export type ThreadFollowerEventPayload = z.output<typeof WrittenThreadFollowerEventPayloadSchema>;

export const ThreadFollowerEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "ThreadFollowerEventPayloadSchema",
  () =>
    z.object({
      comment_id: threadFollowerEventPayloadFields.comment_id.optional(),
      session_id: threadFollowerEventPayloadFields.session_id,
      by: InboundBySchema.optional(),
    })
);
