import { hourMs } from "./storage";

type Start = "$from" | "$costFrom";
type Scope = "ids" | "listed" | { member: "i" | "u" };

const firstPoint = (lower: Start) => `${lower} + ($fromTrimNs > 0)`;
const lastWhole = "($to - ($toTrimNs > 0))";

const wholeHours = (lower: Start) =>
  `hour >= ${firstPoint(lower)} AND hour < $to AND hour + ${hourMs} <= ${lastWhole}`;

const edgeHours = (lower: Start) =>
  `hour IN (floor(${lower} * 1.0 / ${hourMs}) * ${hourMs},
     floor(${lastWhole} * 1.0 / ${hourMs}) * ${hourMs})
   AND hour < $to AND (hour < ${firstPoint(lower)} OR hour + ${hourMs} > ${lastWhole})`;

function inScope(scope: Scope | undefined) {
  if (scope === undefined) return "";
  if (typeof scope === "string")
    return `AND (host, session_id) IN (SELECT host, session_id FROM ${scope})`;
  return `AND host = ${scope.member}.host AND session_id = ${scope.member}.session_id`;
}

/** Model calls in the window, or in its one-hour lookback when checking for a missing call. */
export function costRowsSql(lower: Start, scope?: Scope) {
  const at = "hour + json_extract(point.value, '$[0]')";
  const price = "json_extract(point.value, '$[1]')";
  const filter = inScope(scope);
  return `
    SELECT host, session_id, usd, unpriced FROM experiment_cost_hours WHERE ${wholeHours(lower)} ${filter}
    UNION ALL
    SELECT host, session_id, coalesce(${price}, 0) AS usd, (${price} IS NULL) AS unpriced
    FROM experiment_cost_points, json_each(points) AS point
    WHERE ${edgeHours(lower)} AND ${at} >= ${firstPoint(lower)} AND ${at} < $to ${filter}`;
}

const startOffset = "json_extract(slice.value, '$[0]')";
const endOffset = "json_extract(slice.value, '$[1]')";
const start = `hour + ${startOffset}`;
const end = `hour + ${endOffset}`;
const nanosPerMs = 1_000_000;

/** An edge hour's tool time in the window, in integer nanoseconds: its slice cut at both bounds. */
const edgeNs = `(min(${endOffset} * ${nanosPerMs}, ($to - hour) * ${nanosPerMs} - $toTrimNs)
     - max(${startOffset} * ${nanosPerMs}, ($from - hour) * ${nanosPerMs} + $fromTrimNs))`;

/**
 * Tool time and starts in the window. Only edge hours unpack their saved intervals. `ns` is the
 * same time in integer nanoseconds: a whole hour's column holds whole milliseconds, and an edge
 * hour keeps each nanosecond its window bound cuts, which `ms` holds only as a float.
 */
export const toolRowsSql = (scope?: Scope) => `
  SELECT host, session_id, class, ms, calls, ms * ${nanosPerMs} AS ns FROM experiment_tool_hours
  WHERE ${wholeHours("$from")} ${inScope(scope)}
  UNION ALL
  SELECT host, session_id, class, ${edgeNs} / ${nanosPerMs}.0 AS ms,
    (json_extract(slice.value, '$[2]') = 1 AND ${start} >= ${firstPoint("$from")}) AS calls,
    ${edgeNs} AS ns
  FROM experiment_tool_slices, json_each(slices) AS slice
  WHERE ${edgeHours("$from")} AND ${start} < $to AND ${end} > $from ${inScope(scope)}`;
