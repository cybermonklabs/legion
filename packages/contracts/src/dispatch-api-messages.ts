import { z } from "zod";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  SETTLED_DELIVERY_STATES,
} from "./dispatch-api-constants";
import { ActorSchema, InboundActorSchema } from "./dispatch-api-core";
import {
  carriedBodyFields,
  ReplyBlockSchema,
  referenceChangesFields,
  threadLoginsFields,
  WrittenReplyBlockSchema,
} from "./dispatch-api-refs";

export const messageDeliveryFields = {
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
  withdrawn_at: z.string().nullable().optional(),
  error_session_id: z.string().nullable().optional(),
  shown_as_comment: z.boolean().optional(),
};

export const MessageDeliverySchema = z.strictObject(messageDeliveryFields).readonly();

export const messageFields = {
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
};

export const MessageSchema = z.strictObject(messageFields).readonly();

export const messageEventPayloadFields = {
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
};

export const WrittenMessageEventPayloadSchema = z
  .strictObject(messageEventPayloadFields)
  .readonly();

export type MessageEventPayload = z.output<typeof WrittenMessageEventPayloadSchema>;

export const MessageEventPayloadSchema = z.object({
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
});

export const messageDeliveryEventPayloadFields = {
  message_id: z.string(),
  attempt: z.number().int().positive(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string(),
  target: z.string().optional(),
  title: z.string(),
  state: z.enum(SETTLED_DELIVERY_STATES),
  duplicate: z.boolean().optional(),
  error: z.string().optional(),
};

export const WrittenMessageDeliveryEventPayloadSchema = z
  .strictObject(messageDeliveryEventPayloadFields)
  .readonly();

export type MessageDeliveryEventPayload = z.output<typeof WrittenMessageDeliveryEventPayloadSchema>;

export const MessageDeliveryEventPayloadSchema = z.object({
  message_id: messageDeliveryEventPayloadFields.message_id.optional(),
  attempt: messageDeliveryEventPayloadFields.attempt.optional(),
  delivery: messageDeliveryEventPayloadFields.delivery.optional(),
  session_id: messageDeliveryEventPayloadFields.session_id.optional(),
  target: messageDeliveryEventPayloadFields.target,
  title: messageDeliveryEventPayloadFields.title.optional(),
  state: messageDeliveryEventPayloadFields.state.optional(),
  duplicate: messageDeliveryEventPayloadFields.duplicate,
  error: messageDeliveryEventPayloadFields.error,
});

export const MessageAcceptedEventPayloadSchema = z
  .strictObject({
    message_id: z.string(),
    attempt: z.number().int().positive(),
    session_id: z.string(),
    accepted_as: z.literal("user_turn"),
    target: z.string(),
  })
  .readonly();

export type MessageAcceptedEventPayload = z.output<typeof MessageAcceptedEventPayloadSchema>;

export const MessageWithdrawnEventPayloadSchema = z
  .strictObject({
    message_id: z.string(),
    attempt: z.number().int().positive(),
    session_id: z.string(),
    target: z.string(),
    turn_id: z.string(),
  })
  .readonly();

export type MessageWithdrawnEventPayload = z.output<typeof MessageWithdrawnEventPayloadSchema>;
