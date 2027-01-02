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
  /** Null when the selection's issues are not proved and no recorded one is blocked. */
  blocked: count.nullable(),
  unresolved: count,
});
const history = z.strictObject({
  basis: z.literal("scope-at-end"),
  points: z.array(
    z.strictObject({
      at: timestampSchema,
      /** Null for a 0 when the selection's issues are not proved; `claims.series` has the reason. */
      total: count.nullable(),
      /** Null for a 0 when the selection's issues are not proved; `claims.series` has the reason. */
      done: count.nullable(),
      unknown: count,
    })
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
/**
 * The priorities whose work should move: Dispatch's coarse priority is 0 (P0) to 3 (P3), and this
 * card reads the two most urgent, 0 as critical and 1 as high.
 */
export const shouldMovePriorities = { 0: "critical", 1: "high" } as const;
const shouldMoveRow = issue.extend({
  /** The priority the card used, 0 (critical) or 1 (high). */
  priority: z.literal([0, 1]),
  /** Whether that priority is the issue's own or the one Dispatch resolved from an issue above it. */
  priorityFrom: z.enum(["own", "resolved"]),
  /** The event time of the issue's newest record at the cut, which is at or before the checkpoint. */
  lastChangeAt: timestampSchema,
});
/**
 * The issues of the selection that should move and do not: at the cut their resolved priority is
 * critical or high, their status is one the current issue tree shows and is neither done nor
 * closed, nobody holds a claim on them, no prerequisite of theirs is unfinished, and they have no
 * record after the checkpoint.
 * `unclaimed` counts the wider set that only the first three parts hold, so a reader sees that the
 * list is a selection of it. A figure whose claim is unknown is null, and the rows are empty.
 */
const shouldMove = z.strictObject({
  /** The checkpoint the staleness is read from: the request's `since`, else the window start. */
  checkpoint: timestampSchema,
  count: count.nullable(),
  unclaimed: count.nullable(),
  /**
   * Issues of the selection with a record at the cut that carries no priority. An issue with no
   * record at the cut has no priority either, and the open-work counts already state it as
   * unknown, so it is not one of these.
   */
  priorityUnknown: count.nullable(),
  /**
   * Issues of the selection whose resolved priority is critical or high and on which nobody holds
   * a claim, but whose status the current issue tree withholds. The card leaves them out whatever
   * that status is, so it can miss some of them.
   */
  statusWithheld: count.nullable(),
  /**
   * The card's own words that its count is of issues with no change since the checkpoint, so a
   * daily reader and a weekly reader do not read it as the same list. Null when the card refuses.
   */
  basis: text.nullable(),
  /**
   * The card's own words when a shown issue's own priority differs from the resolved one, which
   * says which of the two the card used; null when none of them differ.
   */
  note: text.nullable(),
  ...pageSchema(shouldMoveRow).shape,
});
const workClaimsSchema = claimsSchema.pick({
  counts: true,
  series: true,
  forecast: true,
  shouldMove: true,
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
    shouldMove,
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

export const shouldMovePageSchema = z.strictObject({
  asOf: timestampSchema,
  observedAt: timestampSchema,
  checkpoint: timestampSchema,
  claims: claimsSchema.pick({ shouldMove: true }),
  issues: pageSchema(shouldMoveRow),
});

export type Work = z.infer<typeof workSchema>;
export type WorkPage = z.infer<typeof workPageSchema>;
export type WorkValidation = z.infer<typeof validationSchema>;
export type ShouldMove = Work["shouldMove"];
export type ShouldMovePage = z.infer<typeof shouldMovePageSchema>;
