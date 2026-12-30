import { hourMs } from "./storage";

type Start = "$from" | "$costFrom";

/**
 * The part of the window a call row must fall in, as SQL: `[from, to)` in milliseconds, narrowed by
 * `fromTrim` nanoseconds after `from` and `toTrim` before `to`.
 */
interface Bounds {
  from: string;
  to: string;
  fromTrim: string;
  toTrim: string;
}

/**
 * The selected sessions: those of a CTE or table, one row of the caller's (`member`), or `periods`,
 * a query of `host, session_id, from_at, to_at` whose rows are disjoint for each session. A
 * period scope counts each session's calls only inside its periods: a label's session belongs to
 * the label only inside its ties (API design, "Membership and role, at the API boundary": "the same
 * scope bounds the hours and totals").
 */
export type Scope = "ids" | "listed" | { member: "i" | "u"; periods?: true } | { periods: string };

const periodic = (scope: Scope | undefined) =>
  typeof scope === "object" && (typeof scope.periods === "string" || scope.periods === true);

/**
 * The window from `lower`, or with a period scope each period's part of it. A period bound inside
 * the window is a whole millisecond, so it narrows nothing; a calls lookback reaches an hour
 * before the period as it does before the window.
 */
function boundsOf(lower: Start, scope: Scope | undefined): Bounds {
  if (!periodic(scope))
    return { from: lower, to: "$to", fromTrim: "$fromTrimNs", toTrim: "$toTrimNs" };
  const alias = typeof scope === "object" && "member" in scope ? scope.member : "p";
  const start = lower === "$costFrom" ? `${alias}.from_at - ${hourMs}` : `${alias}.from_at`;
  return {
    from: `max(${lower}, ${start})`,
    to: `min($to, ${alias}.to_at)`,
    fromTrim: `iif(${start} > ${lower}, 0, $fromTrimNs)`,
    toTrim: `iif(${alias}.to_at < $to, 0, $toTrimNs)`,
  };
}

const firstPoint = ({ from, fromTrim }: Bounds) => `${from} + (${fromTrim} > 0)`;
const lastWhole = ({ to, toTrim }: Bounds) => `(${to} - (${toTrim} > 0))`;

const wholeHours = (bounds: Bounds) =>
  `hour >= ${firstPoint(bounds)} AND hour < ${bounds.to} AND hour + ${hourMs} <= ${lastWhole(bounds)}`;

const edgeHours = (bounds: Bounds) =>
  `hour IN (floor(${bounds.from} * 1.0 / ${hourMs}) * ${hourMs},
     floor(${lastWhole(bounds)} * 1.0 / ${hourMs}) * ${hourMs})
   AND hour < ${bounds.to} AND (hour < ${firstPoint(bounds)} OR hour + ${hourMs} > ${lastWhole(bounds)})`;

function source(table: string, scope: Scope | undefined) {
  if (typeof scope === "object" && typeof scope.periods === "string")
    return `(${scope.periods}) p JOIN ${table} USING (host, session_id)`;
  return table;
}

function inScope(scope: Scope | undefined) {
  if (scope === undefined || (typeof scope === "object" && typeof scope.periods === "string"))
    return "";
  if (typeof scope === "string")
    return `AND (host, session_id) IN (SELECT host, session_id FROM ${scope})`;
  return `AND host = ${scope.member}.host AND session_id = ${scope.member}.session_id`;
}

const pointAt = "hour + json_extract(point.value, '$[0]')";

/** Model calls in the window, or in its one-hour lookback when checking for a missing call. */
export function costRowsSql(lower: Start, scope?: Scope) {
  const bounds = boundsOf(lower, scope);
  const price = "json_extract(point.value, '$[1]')";
  const filter = inScope(scope);
  return `
    SELECT host, session_id, usd, unpriced FROM ${source("experiment_cost_hours", scope)}
    WHERE ${wholeHours(bounds)} ${filter}
    UNION ALL
    SELECT host, session_id, coalesce(${price}, 0) AS usd, (${price} IS NULL) AS unpriced
    FROM ${source("experiment_cost_points", scope)}, json_each(points) AS point
    WHERE ${edgeHours(bounds)} AND ${pointAt} >= ${firstPoint(bounds)} AND ${pointAt} < ${bounds.to}
      ${filter}`;
}

/**
 * The number of model calls in the window: each saved point is one model call at its first row
 * (the store's spend rule), so a whole hour counts its points and an edge hour the points inside
 * the exact window.
 */
export function modelCallRowsSql(scope: Scope) {
  const bounds = boundsOf("$from", scope);
  const filter = inScope(scope);
  return `
    SELECT host, session_id, json_array_length(points) AS calls
    FROM ${source("experiment_cost_points", scope)} WHERE ${wholeHours(bounds)} ${filter}
    UNION ALL
    SELECT host, session_id, 1 FROM ${source("experiment_cost_points", scope)}, json_each(points) AS point
    WHERE ${edgeHours(bounds)} AND ${pointAt} >= ${firstPoint(bounds)} AND ${pointAt} < ${bounds.to}
      ${filter}`;
}

const startOffset = "json_extract(slice.value, '$[0]')";
const endOffset = "json_extract(slice.value, '$[1]')";
const start = `hour + ${startOffset}`;
const end = `hour + ${endOffset}`;
const nanosPerMs = 1_000_000;

/** An edge hour's tool time in the bounds, in integer nanoseconds: its slice cut at both ends. */
const edgeNs = ({ from, to, fromTrim, toTrim }: Bounds) =>
  `(min(${endOffset} * ${nanosPerMs}, (${to} - hour) * ${nanosPerMs} - ${toTrim})
     - max(${startOffset} * ${nanosPerMs}, (${from} - hour) * ${nanosPerMs} + ${fromTrim}))`;

/**
 * Tool time and starts in the window. Only edge hours unpack their saved intervals. `ns` is the
 * same time in integer nanoseconds: a whole hour's column holds whole milliseconds, and an edge
 * hour keeps each nanosecond its window bound cuts, which `ms` holds only as a float.
 */
export function toolRowsSql(scope?: Scope) {
  const bounds = boundsOf("$from", scope);
  const filter = inScope(scope);
  return `
  SELECT host, session_id, class, ms, calls, ms * ${nanosPerMs} AS ns
  FROM ${source("experiment_tool_hours", scope)} WHERE ${wholeHours(bounds)} ${filter}
  UNION ALL
  SELECT host, session_id, class, ${edgeNs(bounds)} / ${nanosPerMs}.0 AS ms,
    (json_extract(slice.value, '$[2]') = 1 AND ${start} >= ${firstPoint(bounds)}) AS calls,
    ${edgeNs(bounds)} AS ns
  FROM ${source("experiment_tool_slices", scope)}, json_each(slices) AS slice
  WHERE ${edgeHours(bounds)} AND ${start} < ${bounds.to} AND ${end} > ${bounds.from} ${filter}`;
}
