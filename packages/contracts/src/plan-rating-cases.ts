import { z } from "zod";
import { GO_TRIM_SPLIT } from "./go-blank";

export const PlanRatingCases = z.strictObject({
  cases: z
    .array(
      z.strictObject({
        name: z.string().min(1),
        planRating: z.number().int().optional(),
        planReason: z.string().optional(),
        verdict: z.union([z.literal("accepted"), z.string().startsWith("PLAN_RATING_")]),
      })
    )
    .min(1)
    .refine((cases) => cases.some((c) => c.verdict === "accepted"), {
      error: "the cases hold no rating the daemon accepted",
    })
    .refine((cases) => cases.some((c) => c.verdict !== "accepted"), {
      error: "the cases hold no rating the daemon refused",
    })
    .refine((cases) => GO_TRIM_SPLIT.every((blank) => cases.some((c) => c.planReason === blank)), {
      error: "the cases hold no reason of one of GO_TRIM_SPLIT alone (./go-blank.ts)",
    }),
});
