import { z } from "zod";

/**
 * The rows one issue's chart draws beside the rows its own tracker keeps: agent sessions, the
 * checks of each pull request, documents and production deploys, each on one time axis. Each span
 * names its task or milestone in `parent`; null means its records tie it to none. A span with `to`
 * null runs on at `as_of`.
 */
const time = z.string().refine((value) => !Number.isNaN(Date.parse(value)), "not a time");
const parent = z.string().min(1).nullable();
const span = <S extends z.ZodTypeAny>(state: S) =>
  z.object({ from: time, to: time.nullable(), state, parent });

/**
 * A span's source. `record`: the session's Dispatch records, from the first to the last of them
 * that name the same parent; it shows that the agent was there, not how long it worked, so its
 * state is unknown. `transcript`: the session's own messages, active or idle.
 */
export const spanBases = ["record", "transcript"] as const;
export const agentStates = ["active", "idle", "unknown"] as const;
/** How the checks of one attempt ended; unknown while one ran at the read. */
export const checkStates = ["pass", "fail", "cancelled", "unknown"] as const;
export const roles = ["plan", "implement", "test", "review", "accept", "merge", "unknown"] as const;
export type Role = (typeof roles)[number];
/** The version of this shape; a file says which it follows. */
export const issueRowsVersion = 2;

const base = { key: z.string().min(1), label: z.string().min(1), link: z.string().min(1) };

export const issueRowSchema = z.discriminatedUnion("kind", [
  z.object({
    kind: z.literal("agent"),
    key: base.key,
    /** The session's own title; null where it has none. */
    label: z.string().min(1).nullable(),
    link: base.link,
    role: z.enum(roles),
    spans: z.array(span(z.enum(agentStates)).extend({ basis: z.enum(spanBases) })),
  }),
  z.object({
    kind: z.literal("ci"),
    ...base,
    repo: z.string().regex(/^[\w.-]+\/[\w.-]+$/),
    number: z.number().int().positive(),
    /**
     * One span per run of a push's GitHub Actions checks, numbered in time order from 1 as
     * `attempt`: a workflow run again, or checks that start after every earlier check of the push
     * ended, open a span of their own, so no span holds a time when none of its checks ran.
     * `reran` marks a span with a check that ran again where its attempts were not read: that
     * check gives the span its start only.
     */
    spans: z.array(
      span(z.enum(checkStates)).extend({
        attempt: z.number().int().positive(),
        reran: z.literal(true).optional(),
      })
    ),
  }),
  z.object({ kind: z.literal("document"), ...base, spans: z.array(span(z.literal("written"))) }),
  z.object({ kind: z.literal("deploy"), ...base, spans: z.array(span(z.literal("installed"))) }),
]);

export const issueRowsSchema = z.object({
  version: z.literal(issueRowsVersion),
  issue: z.string().min(1),
  as_of: time,
  rows: z.array(issueRowSchema),
  /** The label of each parent a span names that is not a task of the issue's current plan. */
  parents: z.record(z.string(), z.string()),
  /**
   * Agent sessions in all, those with no span tied to a task or milestone, and the spans of each
   * basis. Hours come only from transcript spans, so they are absent while there are none.
   */
  attribution: z.object({
    agent_sessions: z.number().int().nonnegative(),
    unattributed_sessions: z.number().int().nonnegative(),
    record_spans: z.number().int().nonnegative(),
    unattributed_record_spans: z.number().int().nonnegative(),
    transcript_spans: z.number().int().nonnegative(),
    active_hours: z.number().nonnegative().optional(),
    unattributed_active_hours: z.number().nonnegative().optional(),
    rule: z.string(),
  }),
  /** What the rows leave out, and why. */
  missing: z.array(z.object({ what: z.string(), reason: z.string() })),
  /**
   * Present when the rows come from an older read: when a newer read started (null when none
   * runs), and when and why the last read failed (null when it did not).
   */
  refresh: z
    .object({
      startedAt: time.nullable(),
      failedAt: time.nullable(),
      error: z.string().nullable(),
    })
    .optional(),
});

export type IssueRow = z.infer<typeof issueRowSchema>;
export type IssueRows = z.infer<typeof issueRowsSchema>;
