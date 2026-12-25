import { failedOutcomes } from "./contract";

export const hourMs = 3_600_000;
export const rollingHours = [24, 168] as const;

const failed = failedOutcomes.map((outcome) => `'${outcome}'`).join(", ");
const dated = "e.native IS NOT NULL";

/** Units counted in the activity window, by native time; prepared buckets hold the same columns. */
export const metrics = [
  ["reviews", `e.kind = 'review' AND ${dated}`],
  ["decisions", `e.kind = 'decision' AND ${dated}`],
  ["changes_requested", `e.kind = 'decision' AND ${dated} AND e.outcome = 'changes_requested'`],
  ["attempts", `e.kind = 'attempt' AND ${dated}`],
  ["requests", `e.kind = 'request' AND ${dated}`],
  ["jobs", `e.kind = 'job' AND ${dated}`],
  ["failed_jobs", `e.kind = 'job' AND ${dated} AND e.outcome IN (${failed})`],
  ["unresolved", "e.kind = 'unresolved' OR e.native IS NULL"],
  ["records", "1"],
] as const;

/** Records at the cutoff, all times: a unit with none is unknown, not zero. */
export const evidence = [
  ["ev_reviews", "reviews"],
  ["ev_decisions", "decisions"],
  ["ev_attempts", "attempts"],
  ["ev_requests", "requests"],
  ["ev_jobs", "jobs"],
  ["ev_records", "records"],
] as const;

const metricFilter = Object.fromEntries(metrics) as Record<(typeof metrics)[number][0], string>;
export const metricNames = metrics.map(([name]) => name);
export const evidenceNames = evidence.map(([name]) => name);
/** `evidence` with each column's record filter. */
export const evidenceFilters = evidence.map(
  ([name, metric]) => [name, metricFilter[metric]] as const
);

/** `aggregate FILTER (WHERE filter AND condition) AS name` for each column. */
export function aggregates(
  columns: readonly (readonly [string, string])[],
  aggregate = "count(*)",
  condition = "1"
) {
  return columns
    .map(([name, filter]) => `${aggregate} FILTER (WHERE (${filter}) AND ${condition}) AS ${name}`)
    .join(", ");
}

const timeline = "coalesce(e.native, e.received)";
const rawColumns = "e.repo, e.number, e.kind, e.native, e.received, e.outcome";

/**
 * Bindings for `countsSql`: the window [from, to) splits into whole hours and partial edge hours,
 * and the cutoff's hour separates versions whose visibility the hour alone decides from those
 * that need their exact receipt time.
 */
export function countBindings(from: number, to: number, observed: number) {
  const firstHour = Math.ceil(from / hourMs);
  const endHour = Math.floor(to / hourMs);
  const whole = firstHour < endHour;
  const cutHour = Math.floor(observed / hourMs);
  return {
    from,
    to,
    observed,
    firstHour: whole ? firstHour : 0,
    endHour: whole ? endHour : 0,
    headEnd: whole ? firstHour * hourMs : to,
    tailStart: whole ? endHour * hourMs : to,
    cutHour,
    cutStart: cutHour * hourMs,
    cutEnd: (cutHour + 1) * hourMs,
  };
}

/**
 * CTE `<cte>(repo, number, <metrics>, <evidence>)` for the pull requests in CTE `<selection>`, for
 * the window and cutoff in `countBindings`. A version is visible at cutoff C when
 * `visible <= C AND (until IS NULL OR until > C)`.
 * - `cells`: prepared hours whose versions were received before the cutoff's hour and not
 *   superseded before the hour after it, so the hour decides their visibility.
 * - `raw`: visible versions in a partial window hour, and versions received or superseded in the
 *   cutoff's own hour, read with their exact times.
 * The cost follows the selected pull requests and one hour of receipts, not the generation.
 */
export function countsSql(selection = "selected", cte = "counts") {
  return `${cte}_cells AS (
    SELECT b.* FROM ${selection} s CROSS JOIN pulls_bucket b ON b.repo = s.repo AND b.number = s.number
    WHERE b.visible_hour < $cutHour AND (b.until_hour IS NULL OR b.until_hour > $cutHour)
  ), ${cte}_raw AS (
    SELECT ${rawColumns}, 1 AS inside, 0 AS evidence
    FROM ${selection} s CROSS JOIN pulls_event e ON e.repo = s.repo AND e.number = s.number
      AND ${timeline} >= $from AND ${timeline} < $headEnd
    WHERE e.visible < $cutStart AND (e.until IS NULL OR e.until >= $cutEnd)
    UNION ALL
    SELECT ${rawColumns}, 1, 0
    FROM ${selection} s CROSS JOIN pulls_event e ON e.repo = s.repo AND e.number = s.number
      AND ${timeline} >= $tailStart AND ${timeline} < $to
    WHERE e.visible < $cutStart AND (e.until IS NULL OR e.until >= $cutEnd)
    UNION ALL
    SELECT ${rawColumns}, ${timeline} >= $from AND ${timeline} < $to, 1
    FROM pulls_event e INDEXED BY pulls_event_arrival
      CROSS JOIN ${selection} s ON s.repo = e.repo AND s.number = e.number
    WHERE e.visible >= $cutStart AND e.visible <= $observed AND (e.until IS NULL OR e.until > $observed)
    UNION ALL
    SELECT ${rawColumns}, ${timeline} >= $from AND ${timeline} < $to, 1
    FROM pulls_event e INDEXED BY pulls_event_superseded
      CROSS JOIN ${selection} s ON s.repo = e.repo AND s.number = e.number
    WHERE e.until > $observed AND e.until < $cutEnd AND e.visible < $cutStart
  ), ${cte}_parts AS (
    SELECT repo, number,
      ${metricNames.map((name) => `sum(${name}) FILTER (WHERE hour >= $firstHour AND hour < $endHour) AS ${name}`).join(", ")},
      ${evidence.map(([name, metric]) => `sum(${metric}) AS ${name}`).join(", ")}
    FROM ${cte}_cells GROUP BY repo, number
    UNION ALL
    SELECT e.repo, e.number, ${aggregates(metrics, "count(*)", "e.inside")},
      ${aggregates(evidenceFilters, "count(*)", "e.evidence")}
    FROM ${cte}_raw e GROUP BY e.repo, e.number
  ), ${cte} AS (
    SELECT repo, number, ${[...metricNames, ...evidenceNames].map((name) => `sum(${name}) AS ${name}`).join(", ")}
    FROM ${cte}_parts GROUP BY repo, number
  )`;
}
