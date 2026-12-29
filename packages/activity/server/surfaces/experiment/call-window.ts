import { hourMs } from "./storage";

type Start = "$from" | "$costFrom";
type Scope = "ids" | "listed" | { member: "i" | "u" };

const wholeHours = (lower: Start) => `hour >= ${lower} AND hour < $to AND hour + ${hourMs} <= $to`;

const edgeHours = (lower: Start) =>
  `hour IN (floor(${lower} * 1.0 / ${hourMs}) * ${hourMs}, floor($to * 1.0 / ${hourMs}) * ${hourMs})
   AND hour < $to AND (hour < ${lower} OR hour + ${hourMs} > $to)`;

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
    WHERE ${edgeHours(lower)} AND ${at} >= ${lower} AND ${at} < $to ${filter}`;
}

const start = "hour + json_extract(slice.value, '$[0]')";
const end = "hour + json_extract(slice.value, '$[1]')";

/** Tool time and starts in the window. Only edge hours unpack their saved intervals. */
export const toolRowsSql = (scope?: Scope) => `
  SELECT host, session_id, class, ms, calls FROM experiment_tool_hours
  WHERE ${wholeHours("$from")} ${inScope(scope)}
  UNION ALL
  SELECT host, session_id, class,
    min(${end}, $to) - max(${start}, $from) AS ms,
    (json_extract(slice.value, '$[2]') = 1 AND ${start} >= $from) AS calls
  FROM experiment_tool_slices, json_each(slices) AS slice
  WHERE ${edgeHours("$from")} AND ${start} < $to AND ${end} > $from ${inScope(scope)}`;
