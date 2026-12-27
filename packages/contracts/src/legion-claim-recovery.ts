import { z } from "zod";
import { isStepRole } from "./legion-roles";

const nonEmptyString = z.string().min(1);

export const legionStepRole = z.string().refine(isStepRole, {
  message:
    "a role of the step grammar, ^[a-z][a-z0-9-]{0,31}$, and not the controller or a name an issue pod uses for itself",
});

export const LegionClaimRequest = z.strictObject({
  grantId: nonEmptyString,
  claim: nonEmptyString,
});

export const LegionFreshSessionResponse = z.object({
  phaseNotRestarted: nonEmptyString.optional(),
});

export const LegionForgetSessionRequest = z.strictObject({
  grantId: nonEmptyString,
  claim: nonEmptyString,
  expectedSession: nonEmptyString,
});

export const LegionForgetSessionResponse = z.object({
  claim: nonEmptyString,
  forgottenSession: nonEmptyString,
  handoverSuppressed: z.literal(true),
});

export const LegionCompactResponse = z.object({
  compacted: z.boolean().optional(),
  reason: z.string().optional(),
});
