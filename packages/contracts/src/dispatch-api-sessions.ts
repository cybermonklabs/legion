import { z } from "zod";
import { AGENT_INTERRUPT_NO_ANSWER_CAUSES } from "./dispatch-api-constants";
import { ActorSchema, InboundBySchema } from "./dispatch-api-core";
import { lazySchema } from "./lazy-schema";

export const subscriptionRemovedEventPayloadFields = /* @__PURE__ */ lazySchema(
  "subscriptionRemovedEventPayloadFields",
  () => ({
    session_id: z.string(),
    by: ActorSchema,
    topics: z.array(z.string()).readonly(),
    pending: z.boolean().optional(),
    request_event_id: z.number().int().positive().optional(),
  })
);

export const WrittenSubscriptionRemovedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenSubscriptionRemovedEventPayloadSchema",
  () => z.strictObject(subscriptionRemovedEventPayloadFields).readonly()
);

export type SubscriptionRemovedEventPayload = z.output<
  typeof WrittenSubscriptionRemovedEventPayloadSchema
>;

export const SubscriptionRemovedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "SubscriptionRemovedEventPayloadSchema",
  () =>
    z.object({
      session_id: subscriptionRemovedEventPayloadFields.session_id.optional(),
      by: InboundBySchema.optional(),
      topics: subscriptionRemovedEventPayloadFields.topics.optional(),
      pending: subscriptionRemovedEventPayloadFields.pending,
      request_event_id: subscriptionRemovedEventPayloadFields.request_event_id,
    })
);

export const RoleUndeliveredEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "RoleUndeliveredEventPayloadSchema",
  () =>
    z.union([
      z
        .strictObject({
          event_id: z.number().int().positive(),
          event_type: z.string(),
          role: z.string(),
          keeps: z.number().int().positive(),
          kept_at: z.string(),
          dropped_at: z.string(),
          reason: z.enum(["expired", "copy_gone"]),
        })
        .readonly(),
      z
        .strictObject({
          event_id: z.number().int().positive(),
          event_type: z.string(),
          post: z
            .strictObject({
              kind: z.enum(["comment", "message"]),
              id: z.string(),
              attempt: z.number().int().positive(),
            })
            .optional(),
          publication_id: z.string(),
          role: z.string(),
          first_attempt_at: z.string().nullable(),
          stopped_at: z.string(),
          reason: z.string(),
          read_state: z.string().optional(),
        })
        .readonly(),
    ])
);

export type RoleUndeliveredEventPayload = z.output<typeof RoleUndeliveredEventPayloadSchema>;

export const AgentInterruptNoAnswerCauseSchema = /* @__PURE__ */ lazySchema(
  "AgentInterruptNoAnswerCauseSchema",
  () => z.enum(AGENT_INTERRUPT_NO_ANSWER_CAUSES)
);
export type AgentInterruptNoAnswerCause = z.output<typeof AgentInterruptNoAnswerCauseSchema>;

export const AgentInterruptNoAnswerResponseSchema = /* @__PURE__ */ lazySchema(
  "AgentInterruptNoAnswerResponseSchema",
  () =>
    z.object({
      code: z.literal("AGENT_NO_ANSWER"),
      error: z.string(),
      cause: AgentInterruptNoAnswerCauseSchema.optional(),
    })
);
export type AgentInterruptNoAnswerResponse = z.output<typeof AgentInterruptNoAnswerResponseSchema>;
