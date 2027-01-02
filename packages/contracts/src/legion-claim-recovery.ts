import { z } from "zod";
import { lazySchema } from "./lazy-schema";
import { isStepRole } from "./legion-roles";

const nonEmptyString = /* @__PURE__ */ lazySchema("nonEmptyString", () => z.string().min(1));

export const legionStepRole = z.string().refine(isStepRole, {
  message:
    "a role of the step grammar, ^[a-z][a-z0-9-]{0,31}$, and not the controller or a name an issue pod uses for itself",
});

export const LegionClaimRequest = /* @__PURE__ */ lazySchema("LegionClaimRequest", () =>
  z.strictObject({
    grantId: nonEmptyString,
    claim: nonEmptyString,
  })
);

export const LegionFreshSessionResponse = /* @__PURE__ */ lazySchema(
  "LegionFreshSessionResponse",
  () =>
    z.object({
      phaseNotRestarted: nonEmptyString.optional(),
    })
);

export const LegionCompactResponse = /* @__PURE__ */ lazySchema("LegionCompactResponse", () =>
  z.object({
    compacted: z.boolean().optional(),
    reason: z.string().optional(),
  })
);

export const LegionCancelTurnResponse = /* @__PURE__ */ lazySchema("LegionCancelTurnResponse", () =>
  z.object({
    cancelled: z.boolean(),
  })
);

export const LegionIssueRetryResponse = /* @__PURE__ */ lazySchema("LegionIssueRetryResponse", () =>
  z.object({
    issues: z.array(z.string()),
  })
);

export const LegionPodDeleteResponse = /* @__PURE__ */ lazySchema("LegionPodDeleteResponse", () =>
  z.object({
    pod: z.string(),
    triesGoOn: z.boolean(),
    paused: z.boolean(),
  })
);
