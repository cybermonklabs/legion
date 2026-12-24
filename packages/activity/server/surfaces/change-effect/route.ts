import { z } from "zod";
import { timestampSchema, windowSchema } from "../../../shared/contract";
import { HttpError, type Route } from "../../http";
import {
  type EffectInput,
  type EffectMerge,
  type EffectResponse,
  effectCaseChoiceSchema,
  effectCaseRequestSchema,
  effectCasesSchema,
  effectInputSchema,
  effectMergeParameters,
  effectMergeSchema,
  effectRequestSchema,
  effectResponseSchema,
} from "./contract";
import { compare, type EffectEvidence } from "./method";

const archiveSchema = z.strictObject({
  repository: effectInputSchema.shape.repository,
  window: windowSchema,
  observedAt: timestampSchema,
  href: z.url({ protocol: /^https$/ }),
  total: z.int().positive(),
  samples: z.array(z.int().nonnegative()),
});

const caseConfigSchema = effectCaseChoiceSchema
  .extend({
    input: effectInputSchema,
    changeNumbers: z.array(z.int().positive()).optional(),
    baselineArchive: archiveSchema.optional(),
    comparisonArchive: archiveSchema.optional(),
  })
  .refine(({ input, baselineArchive, comparisonArchive }) =>
    (
      [
        [baselineArchive, input.baseline],
        [comparisonArchive, input.comparison],
      ] as const
    ).every(
      ([archive, window]) =>
        !archive ||
        (input.metric === "ci-wait" &&
          archive.repository === input.repository &&
          Date.parse(archive.window.from) === Date.parse(window.from) &&
          Date.parse(archive.window.to) === Date.parse(window.to) &&
          Date.parse(archive.observedAt) >= Date.parse(window.to) &&
          Date.parse(archive.observedAt) <= Date.parse(input.cutoff) &&
          archive.samples.length <= archive.total)
    )
  );
type EffectCase = z.infer<typeof caseConfigSchema>;

type ChangeEffectSources = {
  evidence: (
    input: EffectInput,
    signal: AbortSignal,
    changeNumbers?: readonly number[]
  ) => Promise<EffectEvidence>;
  merge: (
    repository: string,
    number: number,
    cutoffMs: number,
    signal: AbortSignal
  ) => Promise<EffectMerge | null>;
};

const mergeQuerySchema = z.strictObject({
  repository: effectInputSchema.shape.repository,
  number: z.coerce.number().pipe(z.int().positive()),
});

export function parseCases(raw: string | undefined): EffectCase[] {
  if (raw === undefined) return [];
  let config: unknown;
  try {
    config = JSON.parse(raw);
  } catch {
    throw new Error("ACTIVITY_CHANGE_EFFECT_CASES must contain a JSON array.");
  }
  const parsed = z.array(caseConfigSchema).safeParse(config);
  if (!parsed.success) throw new Error("ACTIVITY_CHANGE_EFFECT_CASES contains an invalid case.");
  if (new Set(parsed.data.map(({ id }) => id)).size !== parsed.data.length) {
    throw new Error("ACTIVITY_CHANGE_EFFECT_CASES contains duplicate IDs.");
  }
  return parsed.data;
}

export function changeEffectRoutes(
  cases: readonly EffectCase[],
  { evidence: read, merge }: ChangeEffectSources
): readonly Route[] {
  const byId = new Map(cases.map((entry) => [entry.id, entry]));
  const choices = cases.map(({ id, label }) => ({ id, label }));
  const comparison = {
    path: "/api/change-effect",
    method: "POST",
    summary: "Compare one repository's delivery measure before and after a change.",
    requestSchema: effectRequestSchema,
    schema: effectResponseSchema,
    async handle({ request, signal }) {
      let body: unknown;
      try {
        body = await request.json();
      } catch {
        throw new HttpError(400, "invalid_change_effect", "Send the comparison as a JSON object.");
      }
      if (body && typeof body === "object" && "case" in body) {
        const parsed = effectCaseRequestSchema.safeParse(body);
        if (!parsed.success)
          throw new HttpError(400, "invalid_change_effect", "Send only a valid case ID.");
        const entry = byId.get(parsed.data.case);
        if (!entry)
          throw new HttpError(
            404,
            "change_effect_case_not_found",
            "This comparison case is not available."
          );
        const live = await read(entry.input, signal, entry.changeNumbers);
        if (!entry.baselineArchive && !entry.comparisonArchive) return compare(entry.input, live);
        const evidence = { ...live, coverage: [...live.coverage] };
        for (const [cohort, archive] of [
          ["baseline", entry.baselineArchive],
          ["comparison", entry.comparisonArchive],
        ] as const) {
          if (!archive) continue;
          evidence[cohort] = { total: archive.total, samples: archive.samples };
          evidence.coverage.push({
            source: `Archived CI wait: ${cohort}`,
            state: "observed",
            through: archive.observedAt,
            href: archive.href,
            detail: "The linked replay records CI wait for this exact repository and window.",
          });
        }
        return compare(entry.input, evidence);
      }
      const parsed = effectInputSchema.safeParse(body);
      if (!parsed.success) {
        const issue = parsed.error.issues[0];
        const field = issue?.path.join(".");
        throw new HttpError(
          400,
          "invalid_change_effect",
          field && issue ? `${field}: ${issue.message}` : "Enter a valid change and comparison."
        );
      }
      return compare(parsed.data, await read(parsed.data, signal));
    },
  } satisfies Route<EffectResponse> & { requestSchema: typeof effectRequestSchema };
  return [
    comparison,
    {
      path: "/api/change-effect/cases",
      summary: "List the comparison cases configured for this preview.",
      schema: effectCasesSchema,
      handle: () => ({ rows: choices }),
    },
    {
      path: "/api/change-effect/merge",
      summary:
        "Find a merged pull request's merge revision, base branch and the push workflows that ran on that revision.",
      parameters: effectMergeParameters,
      schema: effectMergeSchema,
      async handle({ url, signal }) {
        const parsed = mergeQuerySchema.safeParse({
          repository: url.searchParams.get("repository") ?? undefined,
          number: url.searchParams.get("number") ?? undefined,
        });
        if (!parsed.success) {
          throw new HttpError(
            400,
            "invalid_change_effect",
            "Send the repository as owner/name and a positive pull request number."
          );
        }
        const found = await merge(parsed.data.repository, parsed.data.number, Date.now(), signal);
        if (!found) {
          throw new HttpError(
            404,
            "change_effect_merge_not_found",
            "The store has no merge receipt for this pull request."
          );
        }
        return found;
      },
    },
  ];
}
