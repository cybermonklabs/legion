import { z } from "zod";
import {
  experimentIdSchema,
  issueKeySchema,
  pageSchema,
  receiptSchema,
  timestampSchema,
} from "./contract";

export const activityResolutionMs = 60_000;

const count = z.int().nonnegative();
const buckets = z.array(count).max(168);
const timePartsSchema = z.strictObject({
  work: count,
  waiting: count,
  stalled: count,
  interrupted: count,
  outsideClassifier: count,
  residualGap: count,
  unknown: count,
});
export type TimeParts = z.infer<typeof timePartsSchema>;

export interface WorkStateDuration {
  state: string;
  classifier: string | null;
  ms: number;
}

export const workTimeClassification: {
  readonly classifierVersion: string;
  readonly stateToPart: Readonly<Partial<Record<string, keyof TimeParts>>>;
} = {
  classifierVersion: "r6-2026-12-22.2",
  stateToPart: {
    model: "work",
    tool_work: "work",
    message_wait: "waiting",
    poll_loop: "waiting",
    parked: "waiting",
    stalled: "stalled",
    interrupted: "interrupted",
  },
};

export function workTimeParts(rows: readonly WorkStateDuration[]): TimeParts | null {
  if (rows.length === 0) return null;
  const parts: TimeParts = {
    work: 0,
    waiting: 0,
    stalled: 0,
    interrupted: 0,
    outsideClassifier: 0,
    residualGap: 0,
    unknown: 0,
  };
  const { classifierVersion, stateToPart } = workTimeClassification;
  for (const { state, classifier, ms } of rows) {
    if (classifier === null && state === "outside_classifier") {
      parts.outsideClassifier += ms;
    } else if (classifier === null && state === "residual_gap") {
      parts.residualGap += ms;
    } else {
      const part =
        classifier === classifierVersion && Object.hasOwn(stateToPart, state)
          ? stateToPart[state]
          : undefined;
      parts[part ?? "unknown"] += ms;
    }
  }
  return parts;
}

const measures = {
  timeByState: z.record(z.string().min(1), count).nullable(),
  timeByPart: timePartsSchema.nullable(),
  partialWorkSessions: count,
  activityThrough: timestampSchema.nullable(),
};
const evidence = z.enum(["title", "folder", "parent", "claim", "experiment_path", "trial_folder"]);
const marks = z.array(z.strictObject({ bucket: count.max(167), kind: z.string().min(1) }));
const sourceLink = z
  .string()
  .refine((text) => {
    try {
      return ["https:", "http:", "dispatch:"].includes(new URL(text).protocol);
    } catch {
      return false;
    }
  })
  .nullable();

export const issueRowSchema = z.strictObject({
  key: issueKeySchema,
  title: z.string().nullable(),
  status: z.string().nullable(),
  href: sourceLink.optional(),
  sessions: count,
  buckets,
  ...measures,
  marks,
});
export const experimentRowSchema = z.strictObject({
  id: experimentIdSchema,
  sessions: count,
  buckets,
  ...measures,
  marks,
});
export const roleRowSchema = z.strictObject({
  role: z.string().min(1),
  sessions: count,
  buckets,
  ...measures,
});
export const sessionRowSchema = z.strictObject({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  title: z.string().nullable(),
  // The session's recorded time in the generation: its first recorded event, and the exclusive
  // end after its last one, clipped to the generation.
  startedAt: timestampSchema,
  endedAt: timestampSchema,
  evidence: z.array(evidence).min(1),
  buckets,
  ...measures,
  partialWorkSessions: count.max(1),
});
/** A marker label holds at most this many characters (Unicode code points). */
export const markerLabelCharacters = 600;
export const markerSchema = z.strictObject({
  id: z.string().min(1),
  at: timestampSchema,
  kind: z.string().min(1),
  label: z.string().min(1),
  href: sourceLink,
  // Present when the source label was longer than `markerLabelCharacters` and was cut.
  truncated: z.literal(true).optional(),
});
export const entrySchema = z.strictObject({
  id: z.string().min(1),
  at: timestampSchema,
  kind: z.string().min(1),
  text: z.string(),
});
export const summarySchema = z
  .strictObject({
    receipt: receiptSchema,
    totals: z.strictObject({
      issues: count,
      experiments: count.optional(),
      sessions: count,
      ...measures,
    }),
  })
  .refine(({ receipt, totals }) =>
    receipt.scope.kind === "experiments"
      ? totals.issues === 0 && totals.experiments !== undefined
      : totals.experiments === undefined
  );
export const timelineSchema = summarySchema
  .safeExtend({
    bucketMs: z.int().positive(),
    density: buckets,
    issues: pageSchema(issueRowSchema),
    experiments: pageSchema(experimentRowSchema).optional(),
  })
  .refine(({ density, issues, experiments, receipt }) => {
    if (
      receipt.scope.kind === "experiments"
        ? !experiments || issues.rows.length !== 0 || issues.next !== null
        : experiments !== undefined
    )
      return false;
    return [...issues.rows, ...(experiments?.rows ?? [])].every(
      (row) =>
        row.buckets.length === density.length &&
        row.marks.every((mark) => mark.bucket < density.length)
    );
  });
const agentHours = z.strictObject({ activeMs: count, sessions: count }).nullable();
const issueHoursSchema = z
  .strictObject({
    own: agentHours,
    subagents: agentHours,
    sharedSessionMs: count,
  })
  .refine(
    ({ own, subagents, sharedSessionMs }) =>
      sharedSessionMs <= (own?.activeMs ?? 0) + (subagents?.activeMs ?? 0)
  );

export type IssueHours = z.infer<typeof issueHoursSchema>;

export const rolesSchema = z.strictObject({
  receipt: receiptSchema,
  roles: z.array(roleRowSchema),
  issueHours: issueHoursSchema.optional(),
});
export const sessionsSchema = z.strictObject({
  receipt: receiptSchema,
  sessions: pageSchema(sessionRowSchema),
});
export const markersSchema = z.strictObject({
  receipt: receiptSchema,
  markers: pageSchema(markerSchema),
});
export const transcriptSchema = z.strictObject({
  receipt: receiptSchema,
  entries: pageSchema(entrySchema),
});

export type IssueRow = z.infer<typeof issueRowSchema>;
export type ExperimentRow = z.infer<typeof experimentRowSchema>;
export type RoleRow = z.infer<typeof roleRowSchema>;
export type SessionRow = z.infer<typeof sessionRowSchema>;
export type Marker = z.infer<typeof markerSchema>;
export type Entry = z.infer<typeof entrySchema>;
export type Summary = z.infer<typeof summarySchema>;
export type Timeline = z.infer<typeof timelineSchema>;
export type Roles = z.infer<typeof rolesSchema>;
export type Sessions = z.infer<typeof sessionsSchema>;
export type Markers = z.infer<typeof markersSchema>;
export type Transcript = z.infer<typeof transcriptSchema>;
