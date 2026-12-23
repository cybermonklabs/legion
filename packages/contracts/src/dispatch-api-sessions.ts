import { z } from "zod";
import { ActorSchema, InboundBySchema } from "./dispatch-api-core";

export const subscriptionRemovedEventPayloadFields = {
  session_id: z.string(),
  by: ActorSchema,
  topics: z.array(z.string()).readonly(),
  pending: z.boolean().optional(),
  request_event_id: z.number().int().positive().optional(),
  asker: z
    .strictObject({ kind: z.enum(["person", "session"]), id: z.string() })
    .readonly()
    .optional(),
  change: z
    .string()
    .regex(/^[0-9a-f]{32}$/)
    .optional(),
  seq: z.number().int().nonnegative().optional(),
  native_removal_protocol: z.literal(1).optional(),
  no_legacy_follow: z.boolean().optional(),
  none_removed: z.boolean().optional(),
};

export const WrittenSubscriptionRemovedEventPayloadSchema = z
  .strictObject(subscriptionRemovedEventPayloadFields)
  .readonly();

export type SubscriptionRemovedEventPayload = z.output<
  typeof WrittenSubscriptionRemovedEventPayloadSchema
>;

export const SubscriptionRemovedEventPayloadSchema = z.object({
  session_id: subscriptionRemovedEventPayloadFields.session_id.optional(),
  by: InboundBySchema.optional(),
  topics: subscriptionRemovedEventPayloadFields.topics.optional(),
  pending: subscriptionRemovedEventPayloadFields.pending,
  request_event_id: subscriptionRemovedEventPayloadFields.request_event_id,
});

export const SubscriptionRemoveLegacyDoneEventPayloadSchema = z
  .strictObject({
    request_event_id: z.number().int().positive(),
  })
  .readonly();

export type SubscriptionRemoveLegacyDoneEventPayload = z.output<
  typeof SubscriptionRemoveLegacyDoneEventPayloadSchema
>;

export const SubscriptionRemoveRefusedEventPayloadSchema = z
  .strictObject({
    request_event_id: z.number().int().positive(),
    code: z.string(),
  })
  .readonly();

export type SubscriptionRemoveRefusedEventPayload = z.output<
  typeof SubscriptionRemoveRefusedEventPayloadSchema
>;
export const RoleUndeliveredEventPayloadSchema = z
  .strictObject({
    event_id: z.number().int().positive(),
    event_type: z.string(),
    role: z.string(),
    keeps: z.number().int().positive(),
    kept_at: z.string(),
    dropped_at: z.string(),
    reason: z.enum(["expired", "copy_gone"]),
  })
  .readonly();

export type RoleUndeliveredEventPayload = z.output<typeof RoleUndeliveredEventPayloadSchema>;

export const AgentInterruptNoAnswerCauseSchema = z.enum(["no_responder", "timeout", "unreadable"]);
export type AgentInterruptNoAnswerCause = z.output<typeof AgentInterruptNoAnswerCauseSchema>;

export const AgentInterruptNoAnswerResponseSchema = z.object({
  code: z.literal("AGENT_NO_ANSWER"),
  error: z.string(),
  cause: AgentInterruptNoAnswerCauseSchema.optional(),
});
export type AgentInterruptNoAnswerResponse = z.output<typeof AgentInterruptNoAnswerResponseSchema>;
