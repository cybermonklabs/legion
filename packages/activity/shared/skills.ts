import { z } from "zod";
import { receiptSchema, timestampSchema } from "./contract";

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

const sessionSkillReadsSchema = z.strictObject({
  sessionId: z.string().min(1),
  offered: z.array(z.string()).nullable(),
  parentSession: z.string().nullable(),
  role: z.string().nullable(),
  workerRole: z.string().nullable(),
  depth: z.int().nonnegative().nullable(),
  callsObserved: z.int().nonnegative().nullable(),
  appended: z.literal(true).optional(),
  reads: z.array(skillReadSchema),
  earlierReads: z.array(skillReadSchema).nullable(),
});

export const sessionSkillsSchema = z.strictObject({
  receipt: receiptSchema,
  sessions: z.tuple([sessionSkillReadsSchema]),
});

export const skillSubagentsSchema = z.strictObject({
  receipt: receiptSchema,
  subagents: z.array(z.strictObject({ sessionId: z.string(), role: z.string().nullable() })),
  total: z.int().nonnegative(),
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

export function isSkillPathSegment(segment: string): boolean {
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
