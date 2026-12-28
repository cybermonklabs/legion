import { z } from "zod";
import { AGENT_INTERRUPT_NO_ANSWER_CAUSES } from "./dispatch-api-constants";
import { ActorSchema, InboundBySchema, readReason } from "./dispatch-api-core";
import { lazySchema } from "./lazy-schema";

export const SessionHeldReasonSchema = /* @__PURE__ */ lazySchema("SessionHeldReasonSchema", () =>
  z.enum([
    "record_unsaved",
    "behind_undecided",
    "undecided_input",
    "output_unsaved",
    "output_and_messages",
  ])
);
export type SessionHeldReason = z.output<typeof SessionHeldReasonSchema>;

export const SessionHeldUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "SessionHeldUpdatedEventPayloadSchema",
  () =>
    z
      .strictObject({
        session_id: z.string(),
        held_count: z.number().int().nonnegative(),
        held_reason: readReason(SessionHeldReasonSchema).nullable(),
      })
      .readonly()
);
export type SessionHeldUpdatedEventPayload = z.output<typeof SessionHeldUpdatedEventPayloadSchema>;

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
