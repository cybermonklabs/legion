import { z } from "zod";
import {
  experimentIdSchema,
  issueKeySchema,
  pageSchema,
  receiptSchema,
  sessionCutCoverageSchema,
  timestampSchema,
} from "./contract";

export const activityResolutionMs = 60_000;
export const timelineCompactionsParam = "compactions";
export const timelineFinishedParam = "finished";
export const finishedIssueStatus = "done";
export const markerFilterParam = "filter";
export const markerFilters = ["all", "comments", "status", "asks"] as const;
export type MarkerFilter = (typeof markerFilters)[number];

const countFormat = new Intl.NumberFormat();

export function countLabel(value: number, singular: string) {
  return `${countFormat.format(value)} ${singular}${value === 1 ? "" : "s"}`;
}

/** How many sessions may miss work in the window. The import's lag is not part of it. */
export function workCoverageLabel(partial: number, sessions?: number) {
  if (partial === 0) return null;
  const affected =
    sessions !== undefined && partial < sessions
      ? `${countFormat.format(partial)} of ${countLabel(sessions, "session")}`
      : countLabel(partial, "session");
  return `${affected} with incomplete work coverage`;
}

const count = z.int().nonnegative();
const buckets = z.array(count).max(168);
export const timePartsSchema = z.strictObject({
  work: count,
  waiting: count,
  stalled: count,
  interrupted: count,
  outsideClassifier: count,
  residualGap: count,
  unknown: count,
});
export type TimeParts = z.infer<typeof timePartsSchema>;

const decimalHours = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

export function hours(ms: number) {
  return ms > 0 && ms < 360_000 ? "<0.1 h" : `${decimalHours.format(ms / 3_600_000)} h`;
}

export function timeIsUnknown(parts: TimeParts | null, partialWorkSessions: number, value: number) {
  return parts === null || (value === 0 && (partialWorkSessions > 0 || parts.unknown > 0));
}

export function unknownTimeLabel(parts: TimeParts | null) {
  return parts !== null && parts.unknown > 0
    ? `${hours(parts.unknown)} with unknown classification`
    : null;
}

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
// `other` is a link kind the store gave that this version does not name. A link always has at
// least one word, so a new kind never leaves the list empty.
const evidence = z.enum([
  "title",
  "folder",
  "parent",
  "claim",
  "experiment_path",
  "experiment_repository",
  "trial_folder",
  "experiment_tag",
  "other",
]);
/**
 * A lane's marks: at most one per bucket, the event a lane draws there. A pull request event wins
 * over an alert (a compaction, a failure or a request for changes); other events are not drawn,
 * so they are not sent. The inspector lists every event of a bucket from `/api/timeline/markers`.
 */
const marks = z
  .array(z.strictObject({ bucket: count.max(167), kind: z.string().min(1) }))
  .refine((list) => new Set(list.map(({ bucket }) => bucket)).size === list.length, {
    message: "One mark per bucket",
  });

/** The tone a lane draws for an event kind; `other` events are not drawn. */
export function markerTone(kind: string): "delivery" | "alert" | "other" {
  if (kind.startsWith("pull.")) return "delivery";
  if (/compaction|fail|changes[-_ ]requested/i.test(kind)) return "alert";
  return "other";
}

/** The marks a lane draws: per bucket, the first delivery event, else the first alert. */
export function laneMarks(events: readonly { bucket: number; kind: string }[]) {
  const chosen = new Map<number, { bucket: number; kind: string; delivery: boolean }>();
  for (const { bucket, kind } of events) {
    const tone = markerTone(kind);
    if (tone === "other") continue;
    const current = chosen.get(bucket);
    if (!current || (tone === "delivery" && !current.delivery))
      chosen.set(bucket, { bucket, kind, delivery: tone === "delivery" });
  }
  return [...chosen.values()]
    .sort((a, b) => a.bucket - b.bucket)
    .map(({ bucket, kind }) => ({ bucket, kind }));
}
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
  workBeingMeasuredAgain: z.literal(true).optional(),
  cutCoverage: sessionCutCoverageSchema.optional(),
  compactions: z.array(count.max(167)).optional(),
});
/** A marker label holds at most this many characters (Unicode code points). */
export const markerLabelCharacters = 600;
export const markerAuthorSchema = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("person"), name: z.string().min(1) }),
  z.strictObject({
    kind: z.literal("agent"),
    host: z.string().min(1).nullable(),
    sessionId: z.string().min(1),
    role: z.string().min(1).nullable(),
  }),
]);
export const markerSchema = z.strictObject({
  id: z.string().min(1),
  at: timestampSchema,
  kind: z.string().min(1),
  label: z.string().min(1),
  href: sourceLink,
  // Present when the source label was longer than `markerLabelCharacters` and was cut.
  truncated: z.literal(true).optional(),
  author: markerAuthorSchema.nullable(),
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
    recordedCompactions: count.optional(),
    finishedIssues: count.optional(),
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
/**
 * A later page of the Timeline ("Load more"): only its rows and the selection's receipt. The
 * first page carries the totals and the density, which do not change between pages.
 */
export const timelineMoreSchema = z
  .strictObject({
    receipt: receiptSchema,
    issues: pageSchema(issueRowSchema),
    experiments: pageSchema(experimentRowSchema).optional(),
  })
  .refine(({ issues, experiments, receipt }) =>
    receipt.scope.kind === "experiments"
      ? experiments !== undefined && issues.rows.length === 0 && issues.next === null
      : experiments === undefined
  );
/** Any page of the Timeline: the first has the totals, later pages only rows. */
export const timelinePageSchema = z.union([timelineSchema, timelineMoreSchema]);
const agentHours = z.strictObject({ activeMs: count, sessions: count }).nullable();
const issueHoursSchema = z
  .strictObject({
    own: agentHours,
    ownReason: z.string().min(1).optional(),
    subagents: agentHours,
    subagentsReason: z.string().min(1).optional(),
    sharedSessionMs: count,
  })
  .refine(
    ({ own, subagents, sharedSessionMs }) =>
      sharedSessionMs <= (own?.activeMs ?? 0) + (subagents?.activeMs ?? 0)
  );

export type IssueHours = z.infer<typeof issueHoursSchema>;

/**
 * One page of a row's roles, by active effort in the window, highest first, then by name; `total`
 * counts every role of the row in the window. Each role row and `issueHours` measure all of their
 * sessions, on every page.
 */
export const rolesSchema = z
  .strictObject({
    receipt: receiptSchema,
    roles: pageSchema(roleRowSchema),
    total: count,
    issueHours: issueHoursSchema.optional(),
  })
  .refine(({ roles, total }) => roles.rows.length <= total);
export const sessionsSchema = z.strictObject({
  receipt: receiptSchema,
  sessions: pageSchema(sessionRowSchema),
});
export const markersSchema = z.strictObject({
  receipt: receiptSchema,
  visibilityRevision: z.string().optional(),
  markers: pageSchema(markerSchema),
});
export const transcriptSchema = z.strictObject({
  receipt: receiptSchema,
  entries: pageSchema(entrySchema),
});
export const subagentsSchema = z
  .strictObject({
    receipt: receiptSchema,
    buckets: buckets.nullable(),
    sessions: count.nullable(),
    reason: z.string().min(1).optional(),
  })
  .refine(
    ({ buckets, sessions, reason }) =>
      (buckets === null) === (sessions === null) && (buckets === null) === (reason !== undefined)
  );

export type IssueRow = z.infer<typeof issueRowSchema>;
export type ExperimentRow = z.infer<typeof experimentRowSchema>;
export type RoleRow = z.infer<typeof roleRowSchema>;
export type SessionRow = z.infer<typeof sessionRowSchema>;
export type Marker = z.infer<typeof markerSchema>;
export type MarkerAuthor = z.infer<typeof markerAuthorSchema>;
export type Entry = z.infer<typeof entrySchema>;
export type Summary = z.infer<typeof summarySchema>;
export type Timeline = z.infer<typeof timelineSchema>;
export type TimelinePage = z.infer<typeof timelinePageSchema>;
export type Roles = z.infer<typeof rolesSchema>;
export type Sessions = z.infer<typeof sessionsSchema>;
export type Markers = z.infer<typeof markersSchema>;
export type Transcript = z.infer<typeof transcriptSchema>;
export type Subagents = z.infer<typeof subagentsSchema>;
