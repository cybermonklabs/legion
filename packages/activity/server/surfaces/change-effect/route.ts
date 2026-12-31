import { z } from "zod";
import { timestampSchema, windowSchema } from "../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../http";
import {
  type EffectInput,
  type EffectMerge,
  effectCaseChoiceSchema,
  effectCaseRequestSchema,
  effectCasesSchema,
  effectInputSchema,
  effectMergeParameters,
  effectMergeSchema,
  effectRequestSchema,
  effectResponseSchema,
  httpsLink,
  pullNumber,
} from "./contract";
import { compare, type EffectEvidence } from "./method";

const archiveSchema = z.strictObject({
  repository: effectInputSchema.shape.repository,
  window: windowSchema,
  observedAt: timestampSchema,
  href: httpsLink,
  total: z.int().positive(),
  samples: z.array(z.int().nonnegative()),
});

const caseConfigSchema = effectCaseChoiceSchema
  .extend({
    input: effectInputSchema,
    changeNumbers: z.array(pullNumber).optional(),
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
  number: z
    .string()
    .regex(/^[1-9]\d*$/)
    .transform(Number)
    .pipe(pullNumber),
});

function withArchives(entry: EffectCase, live: EffectEvidence): EffectEvidence {
  const evidence = { ...live, coverage: [...live.coverage] };
  const replaced: string[] = [];
  for (const [cohort, archive] of [
    ["baseline", entry.baselineArchive],
    ["comparison", entry.comparisonArchive],
  ] as const) {
    if (!archive) continue;
    replaced.push(cohort);
    evidence[cohort] = { total: archive.total, failed: null, samples: archive.samples };
    evidence.coverage.push({
      source: `Archived CI wait: ${cohort}`,
      state: "observed",
      through: archive.observedAt,
      href: archive.href,
      detail: "The linked replay records CI wait for this exact repository and window.",
    });
  }
  if (replaced.length === 0) return live;
  evidence.coverage = evidence.coverage.map((row) =>
    replaced.some((cohort) => row.source === `Merged pull requests: ${cohort}`) ||
    row.source === "CI wait intervals"
      ? {
          ...row,
          detail: `${row.detail} The archived replay supplies the ${replaced.join(" and ")} ${replaced.length > 1 ? "windows" : "window"} instead.`,
        }
      : row
  );
  return evidence;
}

function refuseFutureCutoff(input: EffectInput) {
  if (Date.parse(input.cutoff) > Date.now()) {
    throw new HttpError(
      400,
      "invalid_change_effect",
      "cutoff: Set the cutoff at or before the current time."
    );
  }
}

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
  const choices = cases.map(({ id, label, note }) => ({ id, label, ...(note && { note }) }));
  const comparison = defineRoute({
    path: "/api/change-effect",
    method: "POST",
    summary: "Compare one repository's delivery measure before and after a change.",
    requestSchema: effectRequestSchema,
    schema: effectResponseSchema,
    // A repository's delivery measure, read by repository, not by project.
    projectRows: false,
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
        refuseFutureCutoff(entry.input);
        const live = await read(entry.input, signal, entry.changeNumbers);
        return compare(entry.input, withArchives(entry, live));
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
      refuseFutureCutoff(parsed.data);
      return compare(parsed.data, await read(parsed.data, signal));
    },
  });
  return [
    comparison,
    defineRoute({
      path: "/api/change-effect/cases",
      summary: "List the comparison cases configured for this preview.",
      schema: effectCasesSchema,
      projectRows: false,
      handle: () => ({ rows: choices }),
    }),
    defineRoute({
      path: "/api/change-effect/merge",
      summary:
        "Find a merged pull request's merge revision, base branch and the push workflows that ran on that revision.",
      parameters: effectMergeParameters,
      schema: effectMergeSchema,
      projectRows: false,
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
    }),
  ];
}
