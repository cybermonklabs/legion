import { z } from "zod";

import { DISPATCH_SCOPES } from "./dispatch-api-constants";
import { ActorSchema } from "./dispatch-api-core";

/** Authorization written by Dispatch, not an admission decision. `last_seq` is the
 * request event's actual sequence. Raw labels let the daemon fence lifecycle changes.
 * Only a credential-proven session in actor.act may become a permit's session. */
export const ForceStartRequestSchema = z.strictObject({
  request_id: z.string().uuid(),
  project: z.string(),
  issue: z.string(),
  last_seq: z.number().int().positive(),
  labels: z.array(z.string()),
  actor: ActorSchema,
  credential_kind: z.enum(["cookie", "personal_token", "broker_token"]),
  scopes: z.array(z.enum(DISPATCH_SCOPES)),
  created_at: z.string(),
  deadline: z.string(),
});
export type ForceStartRequest = z.output<typeof ForceStartRequestSchema>;

export const ForceStartInputSchema = z.strictObject({ actor: ActorSchema.optional() });
export type ForceStartInput = z.output<typeof ForceStartInputSchema>;

/** Only the authenticated own-project daemon may publish either terminal state.
 * A session named in actor is attribution, never daemon authority. */
export const ForceStartStateInputSchema = z.discriminatedUnion("state", [
  z.strictObject({
    state: z.literal("started"),
    generation: z.number().int().nonnegative().optional(),
    actor: ActorSchema.optional(),
  }),
  z.strictObject({
    state: z.literal("refused"),
    generation: z.number().int().nonnegative().optional(),
    code: z.string().min(1),
    message: z.string().min(1),
    actor: ActorSchema.optional(),
  }),
]);
export type ForceStartStateInput = z.output<typeof ForceStartStateInputSchema>;

const resultIdentity = {
  request_id: z.string().uuid(),
  issue: z.string(),
  generation: z.number().int().nonnegative().optional(),
};

/** A daemon's durable terminal decision. Neither an event acknowledgement nor a
 * timeout is a terminal decision. The collection create returns it with HTTP 201.
 * A reader strips a member a newer Dispatch adds; the state and a refusal's
 * prerequisite still decide the outcome. */
export const ForceStartResultSchema = z.discriminatedUnion("state", [
  z.object({ ...resultIdentity, state: z.literal("started") }),
  z.object({
    ...resultIdentity,
    state: z.literal("refused"),
    code: z.string().min(1),
    message: z.string().min(1),
  }),
]);
export type ForceStartResult = z.output<typeof ForceStartResultSchema>;

/** GET recovery writes nothing. A null result remains recoverable after the deadline. */
export const ForceStartRequestStateSchema = z.strictObject({
  request: ForceStartRequestSchema,
  result: ForceStartResultSchema.nullable(),
});
export type ForceStartRequestState = z.output<typeof ForceStartRequestStateSchema>;

/** HTTP 201 from the collection create, including after a keyed replay. Pending
 * carries its id for recovery and reports no outcome or prerequisite refusal.
 * A member a newer Dispatch adds is stripped, so it cannot change the state. */
export const ForceStartResponseSchema = z.union([
  ForceStartResultSchema,
  z.object({
    request_id: z.string().uuid(),
    issue: z.string(),
    state: z.literal("pending"),
  }),
]);
export type ForceStartResponse = z.output<typeof ForceStartResponseSchema>;

/** The authenticated inventory of actual explicit_scope_grants rows. No credential
 * material, synthetic defaults or boot-log inference enters this answer. */
export const ForceStartGrantSchema = z.strictObject({
  holder: z.union([
    z.strictObject({ person: z.string() }),
    z.strictObject({ token: z.strictObject({ owner: z.string(), id: z.string().uuid() }) }),
  ]),
  granted_by: z.string(),
  granted_at: z.string(),
});
export type ForceStartGrant = z.output<typeof ForceStartGrantSchema>;

/** The mutable grant inventory uses Dispatch's usual bounded list envelope.
 * Pagination changes only the read, never a grant. */
export const ForceStartGrantsPageSchema = z.strictObject({
  items: z.array(ForceStartGrantSchema),
  total: z.number().int().nonnegative(),
  limit: z.number().int().nonnegative(),
  offset: z.number().int().nonnegative(),
});
export type ForceStartGrantsPage = z.output<typeof ForceStartGrantsPageSchema>;
