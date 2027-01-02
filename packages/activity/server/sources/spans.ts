import { z } from "zod";
import type { ExperimentMembership } from "./experiments";
import { type Params, type StoreReader, StoreResponseError } from "./store";
import type { ReadCut } from "./types";

/**
 * The setting that names the store's span view, as `database.view`. The view gives one row per
 * Langfuse span with the fields Activity reads after the transcript importers stop. Its name
 * moves with the store's schema, so it lives in this one setting; every span read takes it from
 * here.
 */
export const spanViewSetting = "ACTIVITY_SPAN_VIEW";
/** The span view's name when the setting is unset. */
export const defaultSpanView = "langfuse_views.langfuse_spans";
const viewName = /^[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*$/;

export function parseSpanView(env: NodeJS.ProcessEnv): string {
  const setting = env[spanViewSetting];
  if (setting === undefined) return defaultSpanView;
  if (!viewName.test(setting))
    throw new Error(
      `Set ${spanViewSetting} to a view name as database.view, in lower case, such as ${defaultSpanView}.`
    );
  return setting;
}

/**
 * The store answers these codes when the view or its database does not exist: 60 is an unknown
 * table, 81 an unknown database. The view is outside the store's backups, so a restored store has
 * neither until the store's schema loader makes the view again.
 */
const missingViewCodes = new Set([60, 81]);

export function isMissingSpanView(error: unknown): boolean {
  return (
    error instanceof StoreResponseError &&
    error.clickHouseCode !== undefined &&
    missingViewCodes.has(error.clickHouseCode)
  );
}

/**
 * A span read's coverage. A span count is partial: the store gives no time through which a span
 * source is complete, so spans that reach the view after the read's observation are left out.
 */
export interface SpanCoverage {
  state: "partial";
  detail: string;
}

export const noCompletenessSource =
  "no completeness source: spans that reach the span view after this generation's observation are left out";
/**
 * The coverage detail of a span read that succeeded. A read of what changed takes its span
 * frontier from the previous generation only when that generation's span line has this detail.
 * Changing this text, or `noCompletenessSource`, makes the first refresh after the deploy read
 * the spans of the whole window once, as after a span read that did not succeed.
 */
export const spanReadDetail = `Span membership has ${noCompletenessSource}.`;

/**
 * The coverage of a span read that found no view. When the caller reads only what changed
 * (`keepsEarlier`), it keeps the span members an earlier read found, and the read leaves out the
 * members it would have added or widened; a whole read leaves out every member that only the
 * spans name.
 */
export function missingSpanView(view: string, keepsEarlier: boolean): SpanCoverage {
  const effect = keepsEarlier
    ? "This refresh read only what changed: it kept the experiment members that only spans name from earlier refreshes, with their earlier times, and left out the new ones."
    : "This refresh read the whole window, so it left out every experiment member that only spans name.";
  return {
    state: "partial",
    detail: `The span view ${view} is missing. ${effect} The view is outside the store's backups: a store restore does not bring it back.`,
  };
}

// The experiment pod launcher's ID rule, the same as the transcript path rule's
// (`experiments.ts`). A tag that breaks it names no experiment.
const experimentId = "^[a-z][a-z0-9-]{0,28}[a-z0-9]$";

/**
 * The experiment members that the span view names in the window: each gateway session with an
 * `experiment` value, one row per session and experiment, with the first and last time of its
 * spans in the window. `experiment` is the value of a span's first `experiment:` tag. The read
 * selects only the columns it needs and is bounded by `start_time` to the window, and it leaves
 * out spans the view received at or after the observation. With `createdFrom` it also leaves out
 * spans the view received before that time: a sweep reads only the spans that arrived in one
 * range.
 */
export function spanExperimentQuery(
  view: string,
  cut: ReadCut,
  createdFrom?: number
): { sql: string; params: Params } {
  const { from, to, observedAt = to } = cut;
  if (!viewName.test(view)) throw new Error("Use a span view name as database.view.");
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from >= to)
    throw new RangeError("Use a nonempty span window with integer UTC milliseconds.");
  if (!Number.isSafeInteger(observedAt))
    throw new RangeError("Use an integer span observation time.");
  if (
    createdFrom !== undefined &&
    (!Number.isSafeInteger(createdFrom) || createdFrom >= observedAt)
  )
    throw new RangeError("Use an integer arrival start before the observation.");
  const arrivedFrom =
    createdFrom === undefined
      ? ""
      : "\n    AND created_at >= fromUnixTimestamp64Milli({createdFrom:Int64}, 'UTC')";
  const sql = `SELECT session_id AS sessionId, experiment AS experimentId,
    toUnixTimestamp64Milli(min(start_time)) AS startedAt,
    toUnixTimestamp64Milli(max(coalesce(end_time, start_time))) AS endedAt
  FROM ${view}
  WHERE start_time >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')
    AND start_time < fromUnixTimestamp64Milli({to:Int64}, 'UTC')${arrivedFrom}
    AND created_at < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')
    AND session_id != ''
    AND match(experiment, '${experimentId}')
  GROUP BY session_id, experiment
  ORDER BY sessionId, experimentId`;
  return {
    sql,
    params:
      createdFrom === undefined ? { from, to, observedAt } : { from, to, createdFrom, observedAt },
  };
}

/**
 * The most hours of spans one read covers. A day of spans costs the store several seconds, so a
 * longer window is read in parts of this size.
 */
export const spanPartMs = 6 * 3_600_000;
/**
 * How far before the previous observation a read of what changed starts. A span reaches the
 * view when its call ends, so a call that started before the previous observation can arrive
 * after it. A span that arrives later, after a longer call or in an ingestion backlog, is read by
 * the next sweep.
 */
export const spanLateMs = 30 * 60_000;
/**
 * The sweep's period, which is also the arrival range of one sweep query. The first read of what
 * changed after each whole hour reads the spans of the window, before the range the read of what
 * changed covers, that arrived in the past hours: the range ends `spanSweepLagMs` before the
 * newest whole hour at or before the observation, and starts where the previous sweep's range
 * ended, `spanSweepLagMs` before the newest whole hour at or before the previous observation.
 * Each sweep reads one hour of arrivals in normal running; after an outage it reads one query
 * for each hour it missed, so no one query grows.
 */
export const spanSweepMs = 3_600_000;
/**
 * How long a sweep waits for a span the view received: a row the store shows a few minutes after
 * its `created_at` is in the next range, not lost.
 */
export const spanSweepLagMs = 10 * 60_000;

/**
 * The arrival ranges of the sweep that a read of what changed runs, in order, or none when the
 * read crosses no whole hour since the previous observation. Each range is one hour: it ends
 * `spanSweepLagMs` before a whole hour, and the ranges of successive sweeps meet.
 */
export function spanSweepRanges(previous: number, observedAt: number): [number, number][] {
  const first = Math.floor(previous / spanSweepMs) * spanSweepMs;
  const last = Math.floor(observedAt / spanSweepMs) * spanSweepMs;
  const ranges: [number, number][] = [];
  for (let hour = first; hour < last; hour += spanSweepMs)
    ranges.push([hour - spanSweepLagMs, hour + spanSweepMs - spanSweepLagMs]);
  return ranges;
}

const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.number().int());
const spanMember = z.object({
  sessionId: z.string().min(1),
  experimentId: z.string().regex(new RegExp(experimentId)),
  startedAt: integer,
  endedAt: integer,
});

function decodeSpanMember(raw: unknown): z.infer<typeof spanMember> | null {
  const decoded = spanMember.safeParse(raw);
  return decoded.success ? decoded.data : null;
}

export function spanInvalidRowsDetail(invalid: number): string {
  return `${spanReadDetail} ${invalid} invalid span member ${invalid === 1 ? "row was" : "rows were"} left out.`;
}

/**
 * The experiment members of the window that only the span view names, as members of `host`, the
 * experiment pods' host: a session that `held` names is left out, because its transcript rows
 * decide its membership. A whole read reads the window in parts of `spanPartMs`. A read of what
 * changed (`cut.sessions` and `cut.previous` set) reads only spans that started since `spanLateMs`
 * before the previous observation, in the same parts, and its caller keeps the members it read
 * before; when it crosses a whole hour it also sweeps the rest of the window for spans that
 * arrived late (`spanSweepRanges`), one query per hour of arrivals. The previous observation is
 * the span frontier only when the previous generation's span read succeeded: with
 * `cut.wholeSpanRead` set, a read of what changed reads the spans of the whole window, in parts,
 * with no sweep, and its caller still keeps the members it read before. A member found in several
 * queries keeps its first start and its last end. `onCoverage` receives the read's coverage:
 * partial with no completeness source (`spanReadDetail`), or partial because the view is missing.
 * A row it cannot decode is left out and counted in the detail (`spanInvalidRowsDetail`). A
 * missing view ends the read with no member; any other failure fails it.
 */
export async function* readSpanExperimentMembers(
  store: StoreReader,
  view: string,
  host: string,
  cut: ReadCut,
  held: ReadonlySet<string>,
  signal: AbortSignal,
  onCoverage?: (coverage: SpanCoverage) => void
): AsyncIterable<ExperimentMembership> {
  const keepsEarlier = cut.sessions !== undefined && cut.previous !== null;
  const changedOnly = keepsEarlier && cut.wholeSpanRead !== true;
  const observedAt = cut.observedAt ?? cut.to;
  const start =
    changedOnly && cut.previous !== null
      ? Math.min(Math.max(cut.from, cut.previous - spanLateMs), cut.to - 1)
      : cut.from;
  const reads: { sql: string; params: Params }[] = [];
  for (let from = start; from < cut.to; from += spanPartMs)
    reads.push(
      spanExperimentQuery(view, { ...cut, from, to: Math.min(cut.to, from + spanPartMs) })
    );
  if (changedOnly && cut.previous !== null && start > cut.from)
    for (const [arrivedFrom, arrivedTo] of spanSweepRanges(cut.previous, observedAt))
      reads.push(
        spanExperimentQuery(
          view,
          { ...cut, from: cut.from, to: start, observedAt: arrivedTo },
          arrivedFrom
        )
      );
  const members = new Map<string, z.infer<typeof spanMember>>();
  let invalid = 0;
  try {
    for (const { sql, params } of reads) {
      for await (const row of store(sql, params, decodeSpanMember, signal)) {
        if (row === null) {
          invalid += 1;
          continue;
        }
        const key = JSON.stringify([row.sessionId, row.experimentId]);
        const seen = members.get(key);
        members.set(
          key,
          seen === undefined
            ? row
            : {
                ...row,
                startedAt: Math.min(seen.startedAt, row.startedAt),
                endedAt: Math.max(seen.endedAt, row.endedAt),
              }
        );
      }
    }
  } catch (error) {
    if (!isMissingSpanView(error)) throw error;
    onCoverage?.(missingSpanView(view, keepsEarlier));
    return;
  }
  for (const row of members.values()) {
    if (held.has(row.sessionId)) continue;
    yield { ...row, host, title: null, role: null, evidence: "experiment_tag" };
  }
  onCoverage?.({
    state: "partial",
    detail: invalid === 0 ? spanReadDetail : spanInvalidRowsDetail(invalid),
  });
}
