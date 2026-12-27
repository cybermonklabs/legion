import { z } from "zod";

/**
 * The protocol a role claim's request and answer carry. A reader refuses a body that names
 * another, so a later revision of either shape is a new protocol, never a body an older reader
 * misreads.
 */
export const ROLE_CLAIM_PROTOCOL = 1;

const STRICT_UTF8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

const JSON_ESCAPE = /\\(?:u([0-9a-f]{4})|.)/gis;

const LONE_SURROGATE = /\p{Cs}/u;

/**
 * The JSON value of `body`. It throws for bytes that are no UTF-8 and for a lone surrogate, escaped
 * or not: no UTF-8 text holds one, so a reader in another language would keep U+FFFD in its place
 * and take two claims' ids for one.
 */
function readJson(body: string | Uint8Array): unknown {
  const text = typeof body === "string" ? body : STRICT_UTF8.decode(body);
  const unescaped = text.replace(JSON_ESCAPE, (_, unit: string | undefined) =>
    unit === undefined ? " " : String.fromCharCode(Number.parseInt(unit, 16))
  );
  if (LONE_SURROGATE.test(unescaped)) {
    throw new TypeError("a role claim holds a lone surrogate, which has no UTF-8 encoding");
  }
  return JSON.parse(text);
}

/**
 * A session's claim of a role: the body of today's `POST /v1/roles/set` without its
 * `session_id`, since the claimant is the session its authenticated subject names and never a
 * body field. `client_instance_id` is the process the claim is made for, and the empty string is
 * the session's connections that name no process: a body that leaves it out is refused, never
 * read as those. `soft` asks for the role only where today's soft claim takes it: a role nobody
 * holds, a holder that is not live, or the claimant's own predecessor; a hard claim is
 * last-claim-wins. `previous_session_id` is the session this claim continues or replaces, whose
 * unread messages pass to the claimant; it is absent for a claim that replaces none.
 * `control_id` is the claim's own id, which the claimant chooses and sends unchanged on every ask of
 * one claim within one process, so the role service knows a repeated ask from a new claim. A
 * process that starts again makes a new claim under a new id.
 *
 * Every field is required but `previous_session_id`, and a key the shape does not name is
 * refused. `scripts/gen-go.ts` renders the shape as `schemas/role-claim.schema.json` and as the Go
 * type `listenerwire.RoleClaimRequest`, which `listenerwire.DecodeRoleClaimRequest` reads with the
 * same refusals; `fixtures/role-claim.json` holds the two readers to one verdict per body.
 */
export const RoleClaimRequestSchema = z.strictObject({
  protocol: z.literal(ROLE_CLAIM_PROTOCOL),
  control_id: z.string().min(1),
  role: z.string().min(1),
  client_instance_id: z.string(),
  soft: z.boolean(),
  previous_session_id: z.string().min(1).optional(),
});

export type RoleClaimRequest = z.infer<typeof RoleClaimRequestSchema>;

/** The role claim's request `body` holds, or a throw for a body `RoleClaimRequestSchema` refuses. */
export function decodeRoleClaimRequest(body: string | Uint8Array): RoleClaimRequest {
  return RoleClaimRequestSchema.parse(readJson(body));
}

/**
 * The holder a granted claim names: its session, and the process the claim was made for, the
 * empty string for the session's connections that name no process. A holder that leaves
 * `client_instance_id` out is refused, never read as those connections.
 */
export const RoleClaimHolderSchema = z.strictObject({
  session: z.string().min(1),
  client_instance_id: z.string(),
});

export type RoleClaimHolder = z.infer<typeof RoleClaimHolderSchema>;

/**
 * One project of the claimant's scope as the revision the claim committed records it: the
 * position the role's holders have handled through, and the floor below which the role's
 * messages have expired. Both are required, so a missing position is refused rather than read as
 * position 0.
 */
export const RoleClaimProjectSchema = z.strictObject({
  handled_position: z.number().int().nonnegative(),
  expiry_floor: z.number().int().nonnegative(),
});

export type RoleClaimProject = z.infer<typeof RoleClaimProjectSchema>;

const HOLDER_PAIR = ["holder_generation", "holder_epoch"] as const;

/**
 * A granted claim, every value from the revision the claim committed: the holder,
 * the pair (`holder_generation`, `holder_epoch`) that orders the role's holders, compared in that
 * order, and each project of the claimant's scope by its project token. An empty `projects` is a
 * claimant with no project in its scope.
 *
 * At generation 0 `holder_epoch` is a clock reading and at least 1. A lease's generation is at
 * least 1, and its count starts at 0: the holder that the role's first lease took over. So a pair
 * of two zeros is refused, and a zero in one half alone is read. The refinement checks that here,
 * and the metadata beside it carries the same rule into the JSON Schema, since the conversion drops
 * a refinement.
 *
 * Every field is required, and a key the shape does not name is refused, at every level.
 */
export const RoleClaimGrantSchema = z
  .strictObject({
    protocol: z.literal(ROLE_CLAIM_PROTOCOL),
    outcome: z.literal("granted"),
    holder: RoleClaimHolderSchema,
    holder_generation: z.number().int().nonnegative(),
    holder_epoch: z.number().int().nonnegative(),
    projects: z.record(z.string().min(1), RoleClaimProjectSchema),
  })
  .refine((answer) => HOLDER_PAIR.some((half) => answer[half] >= 1), {
    error: `${HOLDER_PAIR.join(" or ")} must be at least 1`,
  })
  .meta({ anyOf: HOLDER_PAIR.map((half) => ({ properties: { [half]: { minimum: 1 } } })) });

export type RoleClaimGrant = z.infer<typeof RoleClaimGrantSchema>;

/** The reason of a refusal where another live process of the same session holds the role. */
export const ROLE_CLAIM_HELD_BY_ANOTHER_PROCESS = "held_by_another_process";

/**
 * A refused claim: the claimant holds nothing by it. `reason` is an open word: a reader keeps one it
 * does not know, and the claim stays refused.
 */
export const RoleClaimRefusalSchema = z.strictObject({
  protocol: z.literal(ROLE_CLAIM_PROTOCOL),
  outcome: z.literal("refused"),
  reason: z.string().min(1),
});

export type RoleClaimRefusal = z.infer<typeof RoleClaimRefusalSchema>;

/**
 * A claim the role service did not decide, asked again under the same `control_id` no sooner than
 * `retry_after_ms`. `reason` is an open word where one names the cause: a reader takes the answer as
 * unavailable whatever it is. `effect_unknown` says that an earlier ask under this id may have taken
 * the role, so the claimant neither holds the role by it nor knows that it does not. It is required,
 * so an answer that leaves it out is refused, never read as false.
 */
export const RoleClaimUnavailableSchema = z.strictObject({
  protocol: z.literal(ROLE_CLAIM_PROTOCOL),
  outcome: z.literal("unavailable"),
  retry_after_ms: z.number().int().min(1),
  reason: z.string().min(1).optional(),
  effect_unknown: z.boolean(),
});

export type RoleClaimUnavailable = z.infer<typeof RoleClaimUnavailableSchema>;

const ANSWER_FORMS = [
  RoleClaimGrantSchema,
  RoleClaimRefusalSchema,
  RoleClaimUnavailableSchema,
] as const;

const ANSWER_OUTCOMES: readonly string[] = ANSWER_FORMS.map((form) => form.shape.outcome.value);

/** What the reason of a refusal starts with where the reader did not know the answer's outcome; the
 *  outcome's own word follows it. The role service sends no such reason. */
export const ROLE_CLAIM_UNKNOWN_OUTCOME = "unknown_outcome:";

const NamedOutcomeSchema = z.looseObject({
  protocol: z.literal(ROLE_CLAIM_PROTOCOL),
  outcome: z.string().min(1),
});

function unknownOutcomeRefused(body: unknown): unknown {
  const named = NamedOutcomeSchema.safeParse(body);
  if (!named.success || ANSWER_OUTCOMES.includes(named.data.outcome)) return body;
  return {
    protocol: ROLE_CLAIM_PROTOCOL,
    outcome: "refused",
    reason: `${ROLE_CLAIM_UNKNOWN_OUTCOME}${named.data.outcome}`,
  } satisfies RoleClaimRefusal;
}

/**
 * Every answer the claim endpoint gives, told apart by `outcome`. A body of one of the three forms
 * is read by that form's own rules. One of this protocol whose outcome is another word reads as a
 * refusal whose reason keeps the word behind `ROLE_CLAIM_UNKNOWN_OUTCOME`, whatever else the body
 * holds, so a later form is never read as a grant or as `unavailable`. A body that names no outcome
 * is refused.
 *
 * `scripts/gen-go.ts` renders the three forms as `schemas/role-claim.schema.json` and as the Go
 * types that implement `listenerwire.RoleClaimAnswer`, which `listenerwire.DecodeRoleClaimAnswer`
 * reads with the same refusals; `fixtures/role-claim.json` holds the two readers to one verdict per
 * body.
 */
export const RoleClaimAnswerSchema = z.preprocess(
  unknownOutcomeRefused,
  z.discriminatedUnion("outcome", ANSWER_FORMS)
);

export type RoleClaimAnswer = z.infer<typeof RoleClaimAnswerSchema>;

/** The claim answer `body` holds, or a throw for a body `RoleClaimAnswerSchema` refuses. */
export function decodeRoleClaimAnswer(body: string | Uint8Array): RoleClaimAnswer {
  return RoleClaimAnswerSchema.parse(readJson(body));
}
