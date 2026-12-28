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
    reported: z.boolean().optional(),
  })
);

export const WrittenSubscriptionRemovedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "WrittenSubscriptionRemovedEventPayloadSchema",
  () => z.strictObject(subscriptionRemovedEventPayloadFields).readonly()
);

/**
 * The payload of `subscription.remove_requested` and `subscription.removed`.
 * `subscription.remove_requested` without `pending: true` is a request to the session's own program
 * to end the subscription, and `subscription.removed` with `reported: true` is that program's
 * report of the request that `request_event_id` names. `subscription.removed` without
 * `reported: true` is a request too.
 */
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
      reported: subscriptionRemovedEventPayloadFields.reported,
    })
);

export const RoleUndeliveredEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "RoleUndeliveredEventPayloadSchema",
  () =>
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
      .readonly()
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
