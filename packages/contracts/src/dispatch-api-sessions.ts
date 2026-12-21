import { z } from "zod";
import { ActorSchema, InboundBySchema } from "./dispatch-api-core";

/**
 * The sessions Dispatch knows: the registry rows the Agents page lists, who is subscribed to an
 * owner's topics, the payloads of a follow removal's events (`subscription.remove_requested`, its
 * progress and `subscription.removed`), and the payload of `role.undelivered`, an event's copy for
 * a role that reached no session.
 */

// SubscriptionRemovedEventPayload is the wire payload of subscription.removed:
// a human unsubscribed session_id from topics on this issue or document, and
// this record is both the audit trail and the direct notice routed to that
// session's own agent topic regardless of the issue's route.
export const subscriptionRemovedEventPayloadFields = {
  session_id: z.string(),
  by: ActorSchema,
  topics: z.array(z.string()).readonly(),
  /** True only while Dispatch is retrying the listener-side removal. */
  pending: z.boolean().optional(),
  request_event_id: z.number().int().positive().optional(),
  /** Who asked for the removal, as catch-up is told: a person by id, or the session whose own
   *  credential asked. Written on `subscription.removed` once catch-up's part ran. */
  asker: z
    .strictObject({ kind: z.enum(["person", "session"]), id: z.string() })
    .readonly()
    .optional(),
  /** The change id catch-up applies once in each of the session's contexts: 32 lowercase
   *  hexadecimal characters, the same on every attempt of one removal. */
  change: z
    .string()
    .regex(/^[0-9a-f]{32}$/)
    .optional(),
  /** Catch-up's sequence for the removal, where its answer carried one. */
  seq: z.number().int().nonnegative().optional(),
  /** The native removal step's mark, on every `subscription.removed` a build with the step writes:
   *  while the step's turn-on record exists, a trigger on `events` refuses one without it. */
  native_removal_protocol: z.literal(1).optional(),
  /** On `subscription.remove_requested`: the session had no legacy follow of the owner, so the
   *  removal asks catch-up alone. */
  no_legacy_follow: z.boolean().optional(),
  /** On `subscription.removed`: the removal removed nothing, written only as true, where no legacy
   *  follow matched when the record was committed (`no_legacy_follow`) and catch-up's part removed
   *  the topics from no context or answered `not_native`. A keyed repeat of the ended removal
   *  answers 404 where it holds, and 204 otherwise. */
  none_removed: z.literal(true).optional(),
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

/**
 * `subscription.remove_legacy_done`: the legacy part of the follow removal that the
 * `subscription.remove_requested` event `request_event_id` names succeeded, so no later attempt of
 * that removal removes the session's follow at the listener again, and a follow made after it
 * stays.
 */
export const SubscriptionRemoveLegacyDoneEventPayloadSchema = z
  .strictObject({
    request_event_id: z.number().int().positive(),
  })
  .readonly();

export type SubscriptionRemoveLegacyDoneEventPayload = z.output<
  typeof SubscriptionRemoveLegacyDoneEventPayloadSchema
>;

/**
 * `subscription.remove_refused`: the follow removal that the `subscription.remove_requested` event
 * `request_event_id` names ended without a removal, refused with `code`: catch-up's final refusal,
 * or `OAUTH_SCOPE_REQUIRED` for a request whose stored actor proves no session. A new request for
 * the same follow records a new removal.
 */
export const SubscriptionRemoveRefusedEventPayloadSchema = z
  .strictObject({
    request_event_id: z.number().int().positive(),
    code: z.string(),
  })
  .readonly();

export type SubscriptionRemoveRefusedEventPayload = z.output<
  typeof SubscriptionRemoveRefusedEventPayloadSchema
>;

/**
 * `role.undelivered`: an event's copy for a role reached no session. Dispatch's outbox kept the
 * copy on the role's kept lane for an hour, up to three times, and no session took it
 * (`reason: "expired"`), or Envoy no longer held the copy, so there was nothing to keep again
 * (`reason: "copy_gone"`). The outbox appends it on that event's own owner - an issue, a project
 * document or a project - as a system actor (`{kind: "system", id: "dispatch-outbox"}`), so it
 * wakes nobody: a person reads it in the owner's history, and a session that follows the owner's
 * topic is sent it.
 *
 * `event_id` and `event_type` name the event whose copy reached no session and `role` the role
 * it was routed to; `keeps` is how many times its copy was kept, `kept_at` when the last copy was
 * kept and `dropped_at` when Envoy dropped it, both RFC 3339 times.
 */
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

/** Why Dispatch's HTTP stop route could not read an answer from the session. */
export const AgentInterruptNoAnswerCauseSchema = z.enum(["no_responder", "timeout", "unreadable"]);
export type AgentInterruptNoAnswerCause = z.output<typeof AgentInterruptNoAnswerCauseSchema>;

/** A 409 from the HTTP stop route, not an answer on the session's NATS reply subject.
 * Older Dispatch builds omit `cause`; a cause this reader does not know gives no certainty. */
export const AgentInterruptNoAnswerResponseSchema = z.object({
  code: z.literal("AGENT_NO_ANSWER"),
  error: z.string(),
  cause: AgentInterruptNoAnswerCauseSchema.optional(),
});
export type AgentInterruptNoAnswerResponse = z.output<typeof AgentInterruptNoAnswerResponseSchema>;
