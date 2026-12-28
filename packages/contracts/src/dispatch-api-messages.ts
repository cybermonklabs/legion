import { z } from "zod";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  SETTLED_DELIVERY_STATES,
} from "./dispatch-api-constants";
import { ActorSchema, InboundActorSchema, readReason } from "./dispatch-api-core";
import {
  carriedBodyFields,
  ReplyBlockSchema,
  referenceChangesFields,
  threadLoginsFields,
  WrittenReplyBlockSchema,
} from "./dispatch-api-refs";
import { lazySchema } from "./lazy-schema";

export const DeliveryHeldReasonSchema = /* @__PURE__ */ lazySchema(
  "DeliveryHeldReasonSchema",
  () => z.enum(["record_unsaved", "behind_undecided", "undecided_input", "awaiting_take"])
);
export type DeliveryHeldReason = z.output<typeof DeliveryHeldReasonSchema>;

export const DeliveryReplyReasonSchema = /* @__PURE__ */ lazySchema(
  "DeliveryReplyReasonSchema",
  () => z.enum(["transcript_unread"])
);
export type DeliveryReplyReason = z.output<typeof DeliveryReplyReasonSchema>;

export const DeliveryHandoffSchema = /* @__PURE__ */ lazySchema("DeliveryHandoffSchema", () =>
  z.enum(["pending", "recorded"])
);
export type DeliveryHandoff = z.output<typeof DeliveryHandoffSchema>;

export const DeliveryTakeReasonSchema = /* @__PURE__ */ lazySchema(
  "DeliveryTakeReasonSchema",
  () => z.enum(["row_unsaved", "turn_incomplete"])
);

export const DeliveryTakeToolRecordSchema = /* @__PURE__ */ lazySchema(
  "DeliveryTakeToolRecordSchema",
  () => z.enum(["named", "none", "unknown"])
);

export const DeliveryTakeSchema = /* @__PURE__ */ lazySchema("DeliveryTakeSchema", () =>
  z.object({
    reason: readReason(DeliveryTakeReasonSchema),
    tools: z.array(z.string()).optional(),
    tool_record: readReason(DeliveryTakeToolRecordSchema).optional(),
    turn_ended: z.boolean().optional(),
    history_lost: z.boolean().optional(),
  })
);

export const messageDeliveryFields = /* @__PURE__ */ lazySchema("messageDeliveryFields", () => ({
  message_id: z.string(),
  attempt: z.number().int().positive(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string(),
  envelope_id: z.string().nullable(),
  duplicate: z.boolean().optional(),
  state: z.enum(DELIVERY_ATTEMPT_STATES),
  error: z.string().nullable(),
  reply_id: z.string().nullable(),
  created_at: z.string(),
  requested_by: ActorSchema.nullable().optional(),
  accepted_as: z.literal("user_turn").nullable().optional(),
  accepted_at: z.string().nullable().optional(),
  write_receipt: z.enum(["pending", "written", "unconfirmed", "taken"]).nullable().optional(),
  written_at: z.string().nullable().optional(),
  taken: DeliveryTakeSchema.nullable().optional(),
  handoff: readReason(DeliveryHandoffSchema).nullable().optional(),
  handed_over_at: z.string().nullable().optional(),
  write_receipt_expired_at: z.string().nullable().optional(),
  withdrawn_at: z.string().nullable().optional(),
  held_reason: readReason(DeliveryHeldReasonSchema).nullable().optional(),
  held_at: z.string().nullable().optional(),
  reply_reason: readReason(DeliveryReplyReasonSchema).optional(),
}));

export const MessageDeliverySchema = /* @__PURE__ */ lazySchema("MessageDeliverySchema", () =>
  z.strictObject(messageDeliveryFields).readonly()
);

export const messageFields = /* @__PURE__ */ lazySchema("messageFields", () => ({
  id: z.string(),
  issue_key: z.string().nullable(),
  author: ActorSchema,
  body: z.string(),
  target: z.string().nullable(),
  in_reply_to: z.string().nullable(),
  broadcast_id: z.string().nullable().optional(),
  deliveries: z.array(MessageDeliverySchema),
  created_at: z.string(),
  edited_at: z.string().nullable(),
  deleted_at: z.string().nullable(),
  deleted_by: ActorSchema.nullable(),
  reply_block: WrittenReplyBlockSchema.nullable().optional(),
}));

export const MessageSchema = /* @__PURE__ */ lazySchema("MessageSchema", () =>
  z.strictObject(messageFields).readonly()
);

export const messageEventPayloadFields = /* @__PURE__ */ lazySchema(
  "messageEventPayloadFields",
  () => ({
    ...messageFields,
    body: messageFields.body.optional(),
    edited_at: messageFields.edited_at.optional(),
    deleted_at: messageFields.deleted_at.optional(),
    deleted_by: messageFields.deleted_by.optional(),
    reply_body: z.string().optional(),
    thread_target: z.string().optional(),
    ...referenceChangesFields,
    ...threadLoginsFields,
    ...carriedBodyFields,
  })
);

export const WrittenMessageEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenMessageEventPayloadSchema",
  () => z.strictObject(messageEventPayloadFields).readonly()
);

export type MessageEventPayload = z.output<typeof WrittenMessageEventPayloadSchema>;

export const MessageEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "MessageEventPayloadSchema",
  () =>
    z.object({
      id: messageFields.id.optional(),
      body: messageFields.body.optional(),
      target: messageFields.target.optional(),
      in_reply_to: messageFields.in_reply_to.optional(),
      reply_body: messageEventPayloadFields.reply_body,
      thread_target: messageEventPayloadFields.thread_target,
      edited_at: messageFields.edited_at.optional(),
      deleted_at: messageFields.deleted_at.optional(),
      deleted_by: InboundActorSchema.nullish(),
      author: InboundActorSchema.optional(),
      reply_block: ReplyBlockSchema.nullish(),
      thread_logins: threadLoginsFields.thread_logins,
      body_truncated: carriedBodyFields.body_truncated,
      payload_omitted: carriedBodyFields.payload_omitted,
    })
);

export const messageDeliveryEventPayloadFields = /* @__PURE__ */ lazySchema(
  "messageDeliveryEventPayloadFields",
  () => ({
    message_id: z.string(),
    attempt: z.number().int().positive(),
    delivery: z.enum(DELIVERY_CAPABILITIES),
    session_id: z.string(),
    target: z.string().optional(),
    title: z.string(),
    state: z.enum(SETTLED_DELIVERY_STATES),
    duplicate: z.boolean().optional(),
    error: z.string().optional(),
    write_receipt: messageDeliveryFields.write_receipt,
    written_at: messageDeliveryFields.written_at,
    taken: messageDeliveryFields.taken,
    handoff: DeliveryHandoffSchema.nullable().optional(),
    handed_over_at: messageDeliveryFields.handed_over_at,
    write_receipt_expired_at: messageDeliveryFields.write_receipt_expired_at,
    held_reason: DeliveryHeldReasonSchema.nullable().optional(),
    held_at: messageDeliveryFields.held_at,
    reply_reason: DeliveryReplyReasonSchema.optional(),
  })
);

export const WrittenMessageDeliveryEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenMessageDeliveryEventPayloadSchema",
  () => z.strictObject(messageDeliveryEventPayloadFields).readonly()
);

export type MessageDeliveryEventPayload = z.output<typeof WrittenMessageDeliveryEventPayloadSchema>;

export const MessageDeliveryEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "MessageDeliveryEventPayloadSchema",
  () =>
    z.object({
      message_id: messageDeliveryEventPayloadFields.message_id.optional(),
      attempt: messageDeliveryEventPayloadFields.attempt.optional(),
      delivery: messageDeliveryEventPayloadFields.delivery.optional(),
      session_id: messageDeliveryEventPayloadFields.session_id.optional(),
      target: messageDeliveryEventPayloadFields.target,
      title: messageDeliveryEventPayloadFields.title.optional(),
      state: messageDeliveryEventPayloadFields.state.optional(),
      duplicate: messageDeliveryEventPayloadFields.duplicate,
      error: messageDeliveryEventPayloadFields.error,
      write_receipt: messageDeliveryFields.write_receipt,
      written_at: messageDeliveryFields.written_at,
      taken: messageDeliveryFields.taken,
      handoff: messageDeliveryFields.handoff,
      handed_over_at: messageDeliveryFields.handed_over_at,
      write_receipt_expired_at: messageDeliveryFields.write_receipt_expired_at,
      held_reason: messageDeliveryFields.held_reason,
      held_at: messageDeliveryFields.held_at,
      reply_reason: messageDeliveryFields.reply_reason,
    })
);

export const MessageAcceptedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "MessageAcceptedEventPayloadSchema",
  () =>
    z
      .strictObject({
        message_id: z.string(),
        attempt: z.number().int().positive(),
        session_id: z.string(),
        accepted_as: z.literal("user_turn"),
        target: z.string(),
      })
      .readonly()
);

export type MessageAcceptedEventPayload = z.output<typeof MessageAcceptedEventPayloadSchema>;

export const MessageWithdrawnEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "MessageWithdrawnEventPayloadSchema",
  () =>
    z
      .strictObject({
        message_id: z.string(),
        attempt: z.number().int().positive(),
        session_id: z.string(),
        target: z.string(),
        turn_id: z.string(),
      })
      .readonly()
);

export type MessageWithdrawnEventPayload = z.output<typeof MessageWithdrawnEventPayloadSchema>;
