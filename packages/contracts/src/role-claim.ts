import { z } from "zod";

/**
 * The protocol a role claim's request and answer carry. A reader refuses a body that names
 * another, so a later revision of either shape is a new protocol, never a body an older reader
 * misreads.
 */
export const ROLE_CLAIM_PROTOCOL = 1;

/**
 * A session's claim of a role: the body of today's `POST /v1/roles/set` without its
 * `session_id`, since the claimant is the session its authenticated subject names and never a
 * body field. `client_instance_id` is the process the claim is made for, and the empty string is
 * the session's connections that name no process: a body that leaves it out is refused, never
 * read as those. `soft` asks for the role only where today's soft claim takes it: a role nobody
 * holds, a holder that is not live, or the claimant's own predecessor; a hard claim is
 * last-claim-wins. `previous_session_id` is the session this claim continues or replaces, whose
 * unread messages pass to the claimant; it is absent for a claim that replaces none.
 *
 * Every field is required but `previous_session_id`, and a key the shape does not name is
 * refused. `scripts/gen-go.ts` renders the shape as `schemas/role-claim.schema.json` and as the Go
 * type `listenerwire.RoleClaimRequest`, which `listenerwire.DecodeRoleClaimRequest` reads with the
 * same refusals; `fixtures/role-claim.json` holds the two readers to one verdict per body.
 */
export const RoleClaimRequestSchema = z.strictObject({
  protocol: z.literal(ROLE_CLAIM_PROTOCOL),
  role: z.string().min(1),
  client_instance_id: z.string(),
  soft: z.boolean(),
  previous_session_id: z.string().min(1).optional(),
});

export type RoleClaimRequest = z.infer<typeof RoleClaimRequestSchema>;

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
 * The answer to a granted claim, every value from the revision the claim committed: the holder,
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
 * `scripts/gen-go.ts` renders the shape as `schemas/role-claim.schema.json` and as the Go type
 * `listenerwire.RoleClaimAnswer`, which `listenerwire.DecodeRoleClaimAnswer` reads with the same
 * refusals; `fixtures/role-claim.json` holds the two readers to one verdict per body.
 */
export const RoleClaimAnswerSchema = z
  .strictObject({
    protocol: z.literal(ROLE_CLAIM_PROTOCOL),
    holder: RoleClaimHolderSchema,
    holder_generation: z.number().int().nonnegative(),
    holder_epoch: z.number().int().nonnegative(),
    projects: z.record(z.string().min(1), RoleClaimProjectSchema),
  })
  .refine((answer) => HOLDER_PAIR.some((half) => answer[half] >= 1), {
    error: `${HOLDER_PAIR.join(" or ")} must be at least 1`,
  })
  .meta({ anyOf: HOLDER_PAIR.map((half) => ({ properties: { [half]: { minimum: 1 } } })) });

export type RoleClaimAnswer = z.infer<typeof RoleClaimAnswerSchema>;
