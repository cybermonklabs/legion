import { hourMs } from "./storage";

type Start = "$from" | "$costFrom";

const wholeHours = (lower: Start) => `hour >= ${lower} AND hour < $to AND hour + ${hourMs} <= $to`;

const edgeHours = (lower: Start) =>
  `hour IN (floor(${lower} * 1.0 / ${hourMs}) * ${hourMs}, floor($to * 1.0 / ${hourMs}) * ${hourMs})
   AND hour < $to AND (hour < ${lower} OR hour + ${hourMs} > $to)`;

/** Model calls in the window, or in its one-hour lookback when checking for a missing call. */
export function costRowsSql(lower: Start) {
  const at = "hour + json_extract(point.value, '$[0]')";
  const price = "json_extract(point.value, '$[1]')";
  return `
    SELECT host, session_id, usd, unpriced FROM experiment_cost_hours WHERE ${wholeHours(lower)}
    UNION ALL
    SELECT host, session_id, coalesce(${price}, 0) AS usd, (${price} IS NULL) AS unpriced
    FROM experiment_cost_points, json_each(points) AS point
    WHERE ${edgeHours(lower)} AND ${at} >= ${lower} AND ${at} < $to`;
}

const start = "hour + json_extract(slice.value, '$[0]')";
const end = "hour + json_extract(slice.value, '$[1]')";

/** Tool time and starts in the window. Only edge hours unpack their saved intervals. */
export const toolRowsSql = `
  SELECT host, session_id, class, ms, calls FROM experiment_tool_hours WHERE ${wholeHours("$from")}
  UNION ALL
  SELECT host, session_id, class,
    min(${end}, $to) - max(${start}, $from) AS ms,
    (json_extract(slice.value, '$[2]') = 1 AND ${start} >= $from) AS calls
  FROM experiment_tool_slices, json_each(slices) AS slice
  WHERE ${edgeHours("$from")} AND ${start} < $to AND ${end} > $from`;
