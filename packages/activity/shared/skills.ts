import { z } from "zod";
import {
  type Coverage,
  coverageSchema,
  receiptSchema,
  sessionCutCoverageSchema,
  timestampSchema,
} from "./contract";

const readFields = {
  id: z.string().min(1),
  at: timestampSchema,
  name: z.string().min(1),
  file: z.string().nullable(),
  method: z.enum(["skill-uri", "file-path", "bundled-shell"]),
};

const skillReadSchema = z.discriminatedUnion("state", [
  z.strictObject({ ...readFields, state: z.literal("loaded"), reason: z.null() }),
  z.strictObject({
    ...readFields,
    state: z.literal("failed"),
    reason: z.enum(["tool-error", "nonzero-exit"]),
  }),
  z.strictObject({
    ...readFields,
    state: z.literal("unknown"),
    reason: z.enum([
      "completion-missing",
      "result-missing",
      "exit-status-missing",
      "bundle-result-unattributed",
      "setup-result-unattributed",
      "reader-not-supported",
      "async-completion-unproven",
      "shell-output-unverified",
      "partial-read",
    ]),
  }),
]);

export const skillCallTimeUnknownSource = "skill call time unknown";
export const skillTranscriptReplacedSource = "skill transcript replaced";
export const skillTranscriptCoverageUnknownSource = "skill transcript coverage unknown";
export const skillTranscriptCoverageUnknownDetail =
  "Transcript import coverage is unknown for this host.";
export const skillOfferInventoryUnknownSource = "skill offer inventory unknown";

const skillTranscriptSourceSchema = z.enum([
  "skill transcript absent",
  "skill transcript loading",
  "skill transcript changed",
  skillTranscriptReplacedSource,
  skillCallTimeUnknownSource,
  skillTranscriptCoverageUnknownSource,
]);
const skillTranscriptCoverageSchema = coverageSchema.extend({
  source: skillTranscriptSourceSchema,
  host: z.string().min(1),
  state: z.enum(["unknown", "partial"]),
  detail: z.string().trim().min(1),
});

export type SkillTranscriptSource = z.infer<typeof skillTranscriptSourceSchema>;
export const skillSubagentsLoadingSource = "skill subagents loading";
export const skillSubagentsLoadingCode = "skill_subagents_loading";
export const skillSubagentsReplacedSource = "skill subagents replaced";
export const skillSubagentsReplacedCode = "skill_subagents_replaced";
export const workflowSkillSessionsReplacedSource = "workflow skill sessions replaced";
export const workflowSkillSessionsLoadingSource = "workflow skill sessions loading";

const sessionSkillReadsSchema = z.strictObject({
  sessionId: z.string().min(1),
  offered: z.array(z.string()).nullable(),
  parentSession: z.string().nullable(),
  role: z.string().nullable(),
  workerRole: z.string().nullable(),
  depth: z.int().nonnegative().nullable(),
  callsObserved: z
    .int()
    .nonnegative()
    .nullable()
    .describe(
      `Null requires one unknown receipt coverage entry with a host and detail. Its source is ${skillTranscriptSourceSchema.options.join(", ")}.`
    ),
  appended: z
    .literal(true)
    .optional()
    .describe("The store has call rows outside the selected generation's commit cutoff."),
  cutCoverage: sessionCutCoverageSchema.optional(),
  reads: z.array(skillReadSchema),
  earlierReads: z
    .array(skillReadSchema)
    .nullable()
    .describe("Retained earlier reads may be incomplete when callsObserved is null."),
});

/** The success payload also accepted from servers predating structured transcript reasons. */
export const readableSessionSkillsSchema = z.strictObject({
  receipt: receiptSchema,
  sessions: z.tuple([sessionSkillReadsSchema]),
});

export const sessionSkillsSchema = readableSessionSkillsSchema.refine(
  ({ receipt, sessions: [session] }) => {
    const reasons = receipt.coverage.filter(
      (row) => skillTranscriptSourceSchema.safeParse(row.source).success
    );
    if (session.callsObserved !== null) return reasons.length === 0;
    const reason = skillTranscriptCoverageSchema.safeParse(reasons[0]);
    return reasons.length === 1 && reason.success && reason.data.state === "unknown";
  },
  { path: ["receipt", "coverage"], message: "Unknown skill counts require one transcript reason." }
);

export function skillTranscriptCoverage(coverage: readonly Coverage[], host: string) {
  for (const row of coverage) {
    const reason = skillTranscriptCoverageSchema.safeParse(row);
    if (reason.success && reason.data.host === host) return reason.data;
  }
}

export const skillSubagentsSchema = z.strictObject({
  receipt: receiptSchema,
  subagents: z.array(
    z.strictObject({
      sessionId: z.string(),
      role: z.string().nullable(),
    })
  ),
  total: z
    .int()
    .nonnegative()
    .describe("Counts visible children. The receipt reports any incomplete transcript coverage."),
  next: z.int().nonnegative().nullable(),
});

export const workflowSkillSessionSchema = z.strictObject({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  role: z.string().nullable(),
});

export const workflowSkillSessionsSchema = z.strictObject({
  receipt: receiptSchema,
  sessions: z.array(workflowSkillSessionSchema),
  truncated: z.boolean(),
});

export type SkillRead = z.infer<typeof skillReadSchema>;
export type SessionSkills = z.infer<typeof sessionSkillsSchema>;

const skillPathSegment = /^[A-Za-z0-9_-][A-Za-z0-9_.-]*$/;
const guideFilename = "SKILL.md";

function isSkillPathSegment(segment: string): boolean {
  return skillPathSegment.exec(segment)?.[0] === segment;
}

/** Get the guide name from a bare or single-namespace path with an optional filename. */
export function skillGuideName(path: string): string | undefined {
  const segments = path.split("/");
  if (segments.length > 1 && segments.at(-1) === guideFilename) segments.pop();
  if (
    segments.length > 2 ||
    segments.at(-1) === guideFilename ||
    !segments.every(isSkillPathSegment)
  )
    return undefined;
  return segments.join("/");
}

export function unmatchedSkillOffers(
  offered: readonly string[],
  reads: readonly Pick<SkillRead, "name" | "state">[],
  transcriptComplete = true
): { name: string; state: "not_observed" | "unknown" }[] {
  const seen = new Set(reads.map(({ name }) => name));
  const state =
    transcriptComplete && reads.some((read) => read.state === "loaded")
      ? "not_observed"
      : "unknown";
  return offered
    .filter((name) => {
      const guide = skillGuideName(name) ?? name;
      return (
        !seen.has(name) && !seen.has(guide) && !seen.has(guide.slice(guide.lastIndexOf("/") + 1))
      );
    })
    .map((name) => ({ name, state }));
}
