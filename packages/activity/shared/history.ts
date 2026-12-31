import { z } from "zod";

/**
 * What a span of a bar shows. A row has two lanes of spans: the wait lane (`spans`), where the
 * first wait of this order that holds at a moment colours it (an open question, unknown, the merge
 * queue, approved and not merged, review, CI running, a failed check, a draft), and the work lane
 * (`work`): work recorded or nothing recorded, at the same moments as the waits. A third lane,
 * the agent sessions lane, shows the row's `presence` and `claims`.
 */
export const historyStates = [
  "person",
  "unknown",
  "queue",
  "approved",
  "review",
  "ci",
  "failed",
  "draft",
  "work",
  "idle",
] as const;
export type HistoryState = (typeof historyStates)[number];
export const waitStates = historyStates.filter(
  (state): state is Exclude<HistoryState, "work" | "idle"> => state !== "work" && state !== "idle"
);
export type WaitState = (typeof waitStates)[number];

const iso = z.string();
const ref = z.strictObject({ label: z.string(), href: z.string() });

const cause = z.strictObject({
  what: z.string(),
  /** The thing that waited, in its own words: a pull request's title or an ask's question. */
  subject: z.string(),
  who: z.string().nullable(),
  reason: z.string().nullable(),
  /** How the wait ended, where the records say it: "answered by Avery Lee". */
  ended: z.string().nullable(),
  from: iso,
  to: iso.nullable(),
  ref,
});

const span = z.strictObject({
  state: z.enum(historyStates),
  from: iso,
  to: iso,
  open: z.boolean(),
  causes: z.array(cause),
});

export const markKinds = [
  "spec",
  "plan",
  "approved",
  "changes",
  "status",
  "merged",
  "unmerged",
  "comment",
] as const;
export type MarkKind = (typeof markKinds)[number];

const mark = z.strictObject({ kind: z.enum(markKinds), at: iso, label: z.string(), ref });

const row = z.strictObject({
  key: z.string(),
  title: z.string(),
  parent: z.string().nullable(),
  depth: z.number().int(),
  status: z.string(),
  /** Milliseconds from creation to close, or to now while open. */
  openMs: z.number(),
  href: z.string(),
  lives: z.array(z.strictObject({ from: iso, to: iso.nullable() })),
  /** The wait lane: what the issue waited on, one wait at a time; no span where nothing waited. */
  spans: z.array(span),
  /**
   * Every wait of this issue while it was open, each once, whatever the lane shows: the lane shows
   * one wait at a time, and the detail lists all of them. Empty on the whole tree's row, whose
   * waits are those of all the rows.
   */
  waits: z.array(
    cause.extend({
      state: z.enum(["person", "unknown", "queue", "approved", "review", "ci", "failed", "draft"]),
    })
  ),
  /**
   * The work lane: work recorded (the first and the last event that mark it) and nothing recorded
   * (the event before and the event after), beside the waits.
   */
  work: z.array(span),
  marks: z.array(mark),
  /**
   * When the agent sessions shown on this row wrote to it. A session shows on the row of the
   * issue it claimed first; one that claimed none of the issues shows on the issue's own row.
   */
  presence: z.array(z.strictObject({ from: iso, to: iso, sessions: z.array(z.string()) })),
  /** The sessions on this row that claimed none of the issues: not attributed to an issue. */
  unattributed: z.array(z.string()),
  /** When an agent session held the issue: from its claim until it released it, or still. */
  claims: z.array(z.strictObject({ session: z.string(), from: iso, to: iso.nullable(), ref })),
});

/** One number of the summary with the records it is computed from. */
const fact = z.strictObject({
  id: z.string(),
  text: z.string(),
  value: z.number(),
  unit: z.enum(["days", "hours", "minutes", "count"]),
  /** The exact quantity before rounding: milliseconds for a time, else the count. */
  exact: z.number(),
  refs: z.array(ref),
});

/**
 * A period of the milestone history: the main work of that time. Other work and waits ran beside
 * it. The periods add up to the time since the first date given for the whole issue.
 */
const period = z.strictObject({
  cause: z.string(),
  title: z.string(),
  from: iso,
  to: iso,
  hours: z.number(),
  text: z.string(),
  refs: z.array(ref),
});

/** Why the issue is late, from a milestone history written outside this page and read with it. */
const causes = z.strictObject({
  /** When the milestone history was read from the records. */
  asOf: iso,
  source: ref,
  /** The milestone history's own words for the top of the page. */
  lead: z.string(),
  /** The time past the first date, split by cause, largest first. */
  sentence: z.string(),
  firstDue: iso,
  /** Who gave the first date, and how it was read. */
  firstDueBasis: z.string(),
  firstDueRef: ref,
  overdueHours: z.number(),
  periods: z.array(period),
});

const promise = z.strictObject({
  milestone: z.string(),
  saidAt: iso,
  promisedFor: iso,
  kind: z.string(),
  outcome: z.string(),
  lateHours: z.number().nullable(),
  metAt: iso.nullable(),
  quote: z.string(),
  ref,
});

/** The milestones with the dates promised for each, from the same outside history. */
const milestones = z.strictObject({
  asOf: iso,
  source: ref,
  items: z.array(
    z.strictObject({
      id: z.string(),
      name: z.string(),
      status: z.string(),
      /** Null when no start record of its own is on record (only the issue's creation). */
      startedAt: iso.nullable(),
      doneAt: iso.nullable(),
      ref: ref.nullable(),
      promises: z.array(promise),
    })
  ),
  /** Dates promised for the whole issue rather than one milestone. */
  whole: z.array(promise),
});

export const historySchema = z.strictObject({
  issue: z.strictObject({
    key: z.string(),
    title: z.string(),
    status: z.string(),
    href: z.string(),
    createdAt: iso,
    closedAt: iso.nullable(),
    owner: z.string().nullable(),
  }),
  readAt: iso,
  /**
   * Null when this answer is the newest read. Else a newer read has run since `startedAt`, or the
   * last read failed at `failedAt` with `error`: the page then says its records are older.
   */
  refresh: z
    .strictObject({
      startedAt: iso.nullable(),
      failedAt: iso.nullable(),
      error: z.string().nullable(),
    })
    .nullable(),
  workHours: z.number(),
  summary: z.array(z.string()),
  /** Null when no milestone history was read; `unknowns` then says why. */
  causes: causes.nullable(),
  milestones: milestones.nullable(),
  /** The agents' working hours from a measurement read with the records; null when not read. */
  hours: z.strictObject({ line: z.string(), unit: z.string(), asOf: iso, source: ref }).nullable(),
  facts: z.array(fact),
  all: row,
  rows: z.array(row),
  waits: z.array(
    z.strictObject({
      state: z.enum(["person", "queue", "approved", "review", "ci", "failed", "draft"]),
      key: z.string(),
      what: z.string(),
      subject: z.string(),
      who: z.string().nullable(),
      ended: z.string().nullable(),
      from: iso,
      to: iso,
      open: z.boolean(),
      ms: z.number(),
      ref,
    })
  ),
  scope: z.strictObject({
    issues: z.array(z.strictObject({ at: iso, added: z.number(), done: z.number() })),
    spec: z.array(z.strictObject({ at: iso, number: z.number(), afterApproval: z.boolean() })),
    firstApproval: iso.nullable(),
    unmerged: z.array(
      z.strictObject({ at: iso, label: z.string(), title: z.string(), href: z.string() })
    ),
  }),
  /** What the page could not read, and why; never shown as zero. */
  unknowns: z.array(z.strictObject({ what: z.string(), reason: z.string() })),
});
export type History = z.infer<typeof historySchema>;
export type HistoryRow = History["rows"][number];
export type HistorySpan = HistoryRow["spans"][number];
export type HistoryMark = HistoryRow["marks"][number];
