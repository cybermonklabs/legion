/**
 * The bodies of the five request subjects that the Envoy listener serves for Dispatch
 * (`dispatchEndpointSubject`, `ENVOY_DISPATCH_ENDPOINTS`). `scripts/gen-go-envoy-dispatch-endpoints.ts`
 * renders each schema here as a Go type and its decoder in `listenerwire`, and
 * `fixtures/envoy-native/dispatch-endpoints.json` holds the bodies that both languages read alike.
 *
 * A request is read strictly: an unknown or a missing field refuses it, so a caller that leaves out
 * the item's private project, or the `read_only` mark, is refused instead of acted for. An answer's
 * unknown fields are ignored, so the listener can add one before Dispatch reads it.
 */
import { z } from "zod";
import { EnvelopeSchema } from "./envelope";
import type { DispatchEndpoint } from "./envoy-native-subjects";
import { lazySchema } from "./lazy-schema";

/** Printable ASCII, so the id is one word of the listener's log line in any encoding. */
export const DISPATCH_ENDPOINT_REQUEST_ID_PATTERN = /^[!-~]{1,128}$/;

export const DISPATCH_ENDPOINT_UNAVAILABLE_REASONS = [
  "busy",
  "failed",
  "refilling",
  "too_large",
] as const;

export const DISPATCH_ENDPOINT_RETRY_AFTER_MS = 1000;

export const UNFOLLOW_TOPICS_MAX = 16;

export const UNFOLLOW_ASKERS = ["person", "session"] as const;

export const RESOLVE_READS = ["send", "live_move", "stopped_move"] as const;

export const RESOLVED_SESSION_STATES = [
  "live",
  "unresponsive",
  "stopped",
  "gone",
  "unknown",
] as const;

const requestId = () => z.string().regex(DISPATCH_ENDPOINT_REQUEST_ID_PATTERN);
const text = () => z.string().min(1);

export const InterestsListRequestSchema = /* @__PURE__ */ lazySchema(
  "InterestsListRequestSchema",
  () => z.strictObject({ request_id: requestId(), subject: text() })
);

/** A `session` asker names its own id, which the listener holds to the request's session. */
export const UnfollowAskerSchema = /* @__PURE__ */ lazySchema("UnfollowAskerSchema", () =>
  z.discriminatedUnion("kind", [
    z.strictObject({ kind: z.literal("person") }),
    z.strictObject({ kind: z.literal("session"), session_id: text() }),
  ])
);

export const InterestsUnfollowRequestSchema = /* @__PURE__ */ lazySchema(
  "InterestsUnfollowRequestSchema",
  () =>
    z.strictObject({
      request_id: requestId(),
      session_id: text(),
      topics: z.array(text()).min(1).max(UNFOLLOW_TOPICS_MAX),
      asker: UnfollowAskerSchema,
    })
);

/** A person's direct Send: Dispatch's message and the number of this attempt at it. */
export const DirectSendSchema = /* @__PURE__ */ lazySchema("DirectSendSchema", () =>
  z.strictObject({ message_id: text(), attempt: z.number().int().min(1) })
);

/** The whole envelope that Dispatch stores, of the one format that the listener reads. */
export const StoredEnvelopeSchema = /* @__PURE__ */ lazySchema("StoredEnvelopeSchema", () =>
  EnvelopeSchema.refine(({ format }) => format === undefined || format === 1)
);

/**
 * `project` is the item's project where that project is private, and `null` for any other item.
 * `handoff` false keeps the item from the daemon of a stopped Legion agent.
 */
export const SendsResolveRequestSchema = /* @__PURE__ */ lazySchema(
  "SendsResolveRequestSchema",
  () =>
    z.strictObject({
      request_id: requestId(),
      read_only: z.literal(false),
      session_id: text(),
      subject: text(),
      envelope: StoredEnvelopeSchema,
      project: text().nullable(),
      handoff: z.boolean(),
      connected_only: z.boolean(),
      direct_send: DirectSendSchema.nullable(),
    })
);

export const SendsResolveReadRequestSchema = /* @__PURE__ */ lazySchema(
  "SendsResolveReadRequestSchema",
  () =>
    z.strictObject({
      request_id: requestId(),
      read_only: z.literal("send"),
      session_id: text(),
      project: text().nullable(),
    })
);

export const SendsResolveMoveRequestSchema = /* @__PURE__ */ lazySchema(
  "SendsResolveMoveRequestSchema",
  () =>
    z.strictObject({
      request_id: requestId(),
      read_only: z.enum(["live_move", "stopped_move"]),
      session_id: text(),
    })
);

export const SessionsSuccessorsRequestSchema = /* @__PURE__ */ lazySchema(
  "SessionsSuccessorsRequestSchema",
  () => z.strictObject({ request_id: requestId(), session_id: text() })
);

export const SessionsRolesRequestSchema = /* @__PURE__ */ lazySchema(
  "SessionsRolesRequestSchema",
  () => z.strictObject({ request_id: requestId() })
);

/** The request that it answers may hold no id that reads, and `request_id` is then empty. */
export const DispatchBadRequestSchema = /* @__PURE__ */ lazySchema("DispatchBadRequestSchema", () =>
  z.object({ request_id: z.string(), outcome: z.literal("bad_request"), error: text() })
);

/** `reason` is any word: one that a later listener adds is still `unavailable` to its reader. */
export const DispatchUnavailableSchema = /* @__PURE__ */ lazySchema(
  "DispatchUnavailableSchema",
  () =>
    z.object({
      request_id: requestId(),
      outcome: z.literal("unavailable"),
      reason: text(),
      error: text(),
      retry_after_ms: z.number().int().min(1),
    })
);

const answered = <Outcome extends string, Fields extends z.core.$ZodLooseShape>(
  outcome: Outcome,
  fields: Fields
) => z.object({ request_id: requestId(), outcome: z.literal(outcome), ...fields });

export const InterestRowSchema = /* @__PURE__ */ lazySchema("InterestRowSchema", () =>
  z.object({
    session_id: text(),
    machine_id: z.string(),
    dir: z.string(),
    topics: z.array(z.string()),
    updated_at: z.number().int().min(0),
    stopped: z.boolean().optional(),
    last_seen: z.number().int().min(0).optional(),
  })
);

export const InterestsListAnswerSchema = /* @__PURE__ */ lazySchema(
  "InterestsListAnswerSchema",
  () =>
    z.discriminatedUnion("outcome", [
      answered("interests", { interests: z.array(InterestRowSchema) }),
      DispatchBadRequestSchema,
      DispatchUnavailableSchema,
    ])
);

export const InterestsUnfollowAnswerSchema = /* @__PURE__ */ lazySchema(
  "InterestsUnfollowAnswerSchema",
  () =>
    z.discriminatedUnion("outcome", [
      answered("removed", { removed: z.array(z.string()) }),
      DispatchBadRequestSchema,
      DispatchUnavailableSchema,
    ])
);

/** What the stored publish of a direct Send that qualifies carries for its proof of first handling. */
export const DirectSendReceiverSchema = /* @__PURE__ */ lazySchema("DirectSendReceiverSchema", () =>
  z.object({ epoch: text(), stream_id: text() })
);

/** `handoff` says whether a send to a session of state `gone` or `unknown` would be handed off. */
export const ResolvedSessionSchema = /* @__PURE__ */ lazySchema("ResolvedSessionSchema", () =>
  z.object({
    session_id: text(),
    state: z.enum(RESOLVED_SESSION_STATES),
    title: z.string(),
    capabilities: z.array(z.string()),
    last_seen: z.number().int().min(0),
    handoff: z.boolean(),
  })
);

export const LiveMoveRegistrationSchema = /* @__PURE__ */ lazySchema(
  "LiveMoveRegistrationSchema",
  () =>
    z.object({
      session_id: text(),
      key_thumbprint: z.string().optional(),
      proof_hash: z.string().optional(),
      registration_principal: z.string().optional(),
    })
);

export const StoppedMoveOwnerSchema = /* @__PURE__ */ lazySchema("StoppedMoveOwnerSchema", () =>
  z.object({
    session_id: text(),
    person: z.string().optional(),
    non_person: z.boolean().optional(),
    unsupported: z.boolean().optional(),
  })
);

/**
 * The first seven outcomes answer a request to act, and `outside_projects` also a read of the word
 * `send`, which is otherwise answered `session`. A move word is answered `registration`, `owner` or
 * `not_found`.
 */
export const SendsResolveAnswerSchema = /* @__PURE__ */ lazySchema("SendsResolveAnswerSchema", () =>
  z.discriminatedUnion("outcome", [
    answered("connected", { direct_send: DirectSendReceiverSchema.optional() }),
    answered("no_receiver", {}),
    answered("stopped", { direct_send: DirectSendReceiverSchema.optional() }),
    answered("handed_off", {}),
    answered("unknown", { error: text() }),
    answered("refused", { error: text() }),
    answered("outside_projects", {}),
    answered("session", { session: ResolvedSessionSchema }),
    answered("registration", { registration: LiveMoveRegistrationSchema }),
    answered("owner", { owner: StoppedMoveOwnerSchema }),
    answered("not_found", { error: text() }),
    DispatchBadRequestSchema,
    DispatchUnavailableSchema,
  ])
);

export const SessionSuccessorsSchema = /* @__PURE__ */ lazySchema("SessionSuccessorsSchema", () =>
  z.object({
    session_id: text(),
    principal: z.string(),
    successors: z.array(z.string()),
    read_pending: z.boolean().optional(),
  })
);

export const SessionsSuccessorsAnswerSchema = /* @__PURE__ */ lazySchema(
  "SessionsSuccessorsAnswerSchema",
  () =>
    z.discriminatedUnion("outcome", [
      answered("successors", { successors: SessionSuccessorsSchema }),
      DispatchBadRequestSchema,
      DispatchUnavailableSchema,
    ])
);

export const SessionRolesSchema = /* @__PURE__ */ lazySchema("SessionRolesSchema", () =>
  z.object({ session_id: text(), roles: z.array(text()).min(1) })
);

export const SessionsRolesAnswerSchema = /* @__PURE__ */ lazySchema(
  "SessionsRolesAnswerSchema",
  () =>
    z.discriminatedUnion("outcome", [
      answered("roles", { sessions: z.array(SessionRolesSchema) }),
      DispatchBadRequestSchema,
      DispatchUnavailableSchema,
    ])
);

/** Each endpoint's requests, each a form of its own, and its answer. */
export const DISPATCH_ENDPOINT_BODIES = {
  interests_list: { requests: [InterestsListRequestSchema], answer: InterestsListAnswerSchema },
  interests_unfollow: {
    requests: [InterestsUnfollowRequestSchema],
    answer: InterestsUnfollowAnswerSchema,
  },
  sends_resolve: {
    requests: [
      SendsResolveRequestSchema,
      SendsResolveReadRequestSchema,
      SendsResolveMoveRequestSchema,
    ],
    answer: SendsResolveAnswerSchema,
  },
  sessions_successors: {
    requests: [SessionsSuccessorsRequestSchema],
    answer: SessionsSuccessorsAnswerSchema,
  },
  sessions_roles: { requests: [SessionsRolesRequestSchema], answer: SessionsRolesAnswerSchema },
} as const satisfies Record<
  DispatchEndpoint,
  { readonly requests: readonly z.ZodType[]; readonly answer: z.ZodType }
>;
