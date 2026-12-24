import { z } from "zod";
import { timestampSchema, windowSchema } from "../../../shared/contract";

export const effectMarkerParameters = [
  { name: "repository" },
  { name: "changeKind" },
  { name: "changeAt" },
  { name: "revision" },
  { name: "number" },
  { name: "destination" },
  { name: "case" },
] as const;

const revisionSchema = z
  .string()
  .regex(/^[0-9a-f]{40}$/i)
  .toLowerCase();
const sourceLink = z.url({ protocol: /^https$/ });
const pullNumber = z.int().positive();
const count = z.int().nonnegative();

export const effectInputSchema = z
  .strictObject({
    repository: z
      .string()
      .regex(/^[\w-]+\/[\w.-]+$/)
      .max(150)
      .toLowerCase(),
    changeKind: z.enum(["merge", "deploy"]),
    changeAt: timestampSchema,
    revision: revisionSchema,
    number: pullNumber.optional(),
    destination: z
      .string()
      .trim()
      .min(1)
      .max(255)
      .refine(
        (value) => !/^(program:|refs\/heads\/)$/.test(value),
        "Enter an exact program or branch name."
      ),
    metric: z.enum(["ci-wait", "workflow-duration"]),
    workflow: z
      .string()
      .regex(/^\.github\/workflows\/[\w.-]+\.ya?ml$/)
      .optional(),
    workflowEvent: z
      .string()
      .regex(/^[a-z][a-z_]*$/)
      .max(50)
      .optional(),
    workflowBranch: z.string().trim().min(1).max(255).optional(),
    baseline: windowSchema,
    comparison: windowSchema,
    cutoff: timestampSchema,
    criteria: z.strictObject({
      medianPercent: z.number().positive().nullable(),
      medianMinutes: z.number().nonnegative().nullable(),
      p90Percent: z.number().positive().nullable().optional(),
      p90Minutes: z.number().nonnegative().nullable().optional(),
      minSamples: z.int().positive(),
      maxMissingPercent: z.number().min(0).lt(100),
      sourceKind: z.enum(["change-record", "reader"]),
      source: sourceLink.nullable(),
    }),
  })
  .superRefine((input, ctx) => {
    const { medianPercent, medianMinutes, p90Percent, p90Minutes } = input.criteria;
    if (
      medianPercent === null &&
      medianMinutes === null &&
      p90Percent == null &&
      p90Minutes == null
    ) {
      ctx.addIssue({
        code: "custom",
        path: ["criteria"],
        message: "Enter at least one duration limit.",
      });
    }
    if (input.criteria.sourceKind === "change-record" && input.criteria.source === null) {
      ctx.addIssue({
        code: "custom",
        path: ["criteria", "source"],
        message: "Link to the change's criteria.",
      });
    }
    if (Date.parse(input.baseline.to) > Date.parse(input.comparison.from)) {
      ctx.addIssue({
        code: "custom",
        path: ["baseline"],
        message: "End the baseline before the comparison starts.",
      });
    }
    if (
      Math.max(Date.parse(input.comparison.to), Date.parse(input.changeAt)) >
      Date.parse(input.cutoff)
    ) {
      ctx.addIssue({
        code: "custom",
        path: ["cutoff"],
        message: "Set the cutoff at or after the change and both windows.",
      });
    }
    if (
      (input.metric === "workflow-duration" || input.destination.startsWith("refs/heads/")) &&
      !input.workflow
    ) {
      ctx.addIssue({
        code: "custom",
        path: ["workflow"],
        message: "Enter the workflow file path.",
      });
    }
    if (input.metric === "workflow-duration" && !input.workflowEvent) {
      ctx.addIssue({
        code: "custom",
        path: ["workflowEvent"],
        message: "Enter the workflow trigger.",
      });
    }
  });

export type EffectInput = z.infer<typeof effectInputSchema>;

export const effectCaseChoiceSchema = z.strictObject({
  id: z
    .string()
    .regex(/^[a-z0-9]+(?:-[a-z0-9]+)*$/)
    .max(80),
  label: z.string().trim().min(1).max(120),
});
export const effectCasesSchema = z.strictObject({ rows: z.array(effectCaseChoiceSchema) });
export const effectCaseRequestSchema = z.strictObject({ case: effectCaseChoiceSchema.shape.id });
export const effectRequestSchema = z.union([effectCaseRequestSchema, effectInputSchema]);

export const effectMergeParameters = [
  { name: "repository", required: true, description: "The GitHub repository as owner/name." },
  { name: "number", required: true, description: "The pull request number." },
] as const;
export const effectMergeSchema = z.strictObject({
  number: pullNumber,
  revision: revisionSchema,
  mergedAt: timestampSchema,
  base: z.string().min(1),
  href: sourceLink,
  workflows: z.array(
    z.strictObject({ path: z.string().min(1), at: timestampSchema, href: sourceLink })
  ),
});
export type EffectMerge = z.infer<typeof effectMergeSchema>;

const duration = z.number().nonnegative().nullable();
const distributionSchema = z.strictObject({
  total: count.nullable(),
  measured: count,
  min: duration,
  p25: duration,
  median: duration,
  p75: duration,
  p90: duration,
  max: duration,
});

export const effectResponseSchema = z.strictObject({
  input: effectInputSchema,
  verdict: z.enum(["met", "not-met", "not-verifiable"]),
  reasons: z.array(z.string().min(1)).min(1),
  baseline: distributionSchema,
  comparison: distributionSchema,
  destination: z.strictObject({
    state: z.enum(["observed", "mismatch", "unknown"]),
    detail: z.string().min(1),
    revision: revisionSchema.nullable(),
    at: timestampSchema.nullable(),
    href: sourceLink.nullable(),
  }),
  changes: z.array(
    z.strictObject({
      number: pullNumber,
      at: timestampSchema.nullable(),
      state: z.enum(["merged", "open", "unknown"]).optional(),
      revision: revisionSchema.nullable(),
      href: sourceLink,
    })
  ),
  coverage: z.array(
    z.strictObject({
      source: z.string().min(1),
      state: z.enum(["observed", "unknown"]),
      through: timestampSchema.nullable(),
      href: sourceLink.optional(),
      detail: z.string().min(1),
    })
  ),
});

export type EffectResponse = z.infer<typeof effectResponseSchema>;
export type Distribution = z.infer<typeof distributionSchema>;
