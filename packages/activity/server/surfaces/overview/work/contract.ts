import { z } from "zod";
import { issueKeySchema, pageSchema, timestampSchema } from "../../../../shared/contract";
import { claimsSchema } from "../figures";

const count = z.int().nonnegative();
const fraction = z.number().min(0).max(1);
const text = z.string().min(1);
const issue = z.strictObject({
  key: issueKeySchema,
  title: text.nullable(),
  status: text.nullable(),
  href: text,
});
const prerequisite = issue.extend({
  outsideScope: z.boolean(),
  state: z.enum(["open", "cleared", "unknown"]),
  /** Event time of the first snapshot of the waiting issue that holds this link since it last held none. */
  recordedAt: timestampSchema,
  evidenceHref: text,
  /** The event of that snapshot. */
  eventId: text,
});
const range = z
  .strictObject({ from: timestampSchema, to: timestampSchema })
  .refine(({ from, to }) => Date.parse(from) <= Date.parse(to));
/** The groups of the open-work list, in its order. */
export const workGroups = ["blocked", "in_progress", "rest"] as const;
export type WorkGroup = (typeof workGroups)[number];
const workIssue = issue.extend({
  /** Blocked: an open recorded prerequisite; in progress: a status other than backlog or todo. */
  group: z.enum(workGroups),
  owner: text.nullable(),
  ownerEstimate: z.strictObject({ text, owner: text, at: timestampSchema, href: text }).nullable(),
  range: range.nullable(),
  prerequisites: z.array(prerequisite),
});
const counts = z.strictObject({
  total: count,
  open: count,
  done: count,
  closedOther: count,
  unknown: count,
  blocked: count,
  unresolved: count,
});
const history = z.strictObject({
  basis: z.literal("scope-at-end"),
  points: z.array(
    z.strictObject({ at: timestampSchema, total: count, done: count, unknown: count })
  ),
});
export const validationSchema = z.strictObject({
  method: text,
  outcome: text,
  targetCoverage: z.literal(0.8),
  minimumCoverage: z.literal(0.7),
  minimumSample: z.literal(20),
  testFrom: timestampSchema,
  testTo: timestampSchema,
  training: count,
  /** Test issues that finished. The minimum sample counts only these. */
  finished: count,
  /** Test issues still open after their range ended. They count as misses. */
  overdue: count,
  sample: count,
  covered: count,
  coverage: fraction.nullable(),
  abstained: count,
  censored: count,
});
const forecast = z.discriminatedUnion("status", [
  z.strictObject({
    status: z.literal("unavailable"),
    reason: text,
    validation: validationSchema.nullable(),
  }),
  z.strictObject({
    status: z.literal("available"),
    reason: z.null(),
    validation: validationSchema.refine(
      ({ finished, overdue, sample, covered, coverage }) =>
        finished >= 20 &&
        sample === finished + overdue &&
        coverage !== null &&
        covered <= finished &&
        coverage === covered / sample &&
        coverage >= 0.7
    ),
    dated: z.int().positive(),
  }),
]);
const workClaimsSchema = claimsSchema.pick({
  counts: true,
  series: true,
  forecast: true,
  workThrough: true,
});

export const workSchema = z
  .strictObject({
    asOf: timestampSchema,
    observedAt: timestampSchema,
    /** What each open-work figure may claim. A figure whose claim is unknown is null or empty. */
    claims: workClaimsSchema,
    counts: counts.nullable(),
    /** Blocked first, then in progress, then the rest, each by key; `total` counts the whole list, and is null when the counts are unknown. */
    issues: pageSchema(workIssue).extend({ total: count.nullable() }),
    /** One witnessed chain from the work that waits to the work it needs, not a critical path. */
    prerequisiteChain: z.array(issue),
    history: history.nullable(),
    forecast: forecast.nullable(),
  })
  .refine(
    ({ forecast, issues }) =>
      forecast?.status === "available" || issues.rows.every(({ range }) => range === null),
    "An issue range needs an available forecast."
  );

export const workPageSchema = z
  .strictObject({
    asOf: timestampSchema,
    observedAt: timestampSchema,
    claims: claimsSchema.pick({ counts: true, forecast: true }),
    /** Whether the forecast test passed at this cut, decided by the server. Ranges show only when it is "available". */
    forecastStatus: z.enum(["available", "unavailable"]),
    issues: pageSchema(workIssue),
  })
  .refine(
    ({ forecastStatus, issues }) =>
      forecastStatus === "available" || issues.rows.every(({ range }) => range === null),
    "An issue range needs an available forecast."
  );

export type Work = z.infer<typeof workSchema>;
export type WorkPage = z.infer<typeof workPageSchema>;
export type WorkValidation = z.infer<typeof validationSchema>;
