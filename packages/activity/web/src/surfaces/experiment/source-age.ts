import type { Experiment } from "../../../../server/surfaces/experiment/contract";

type Source = Experiment["sources"]["sessions"];

const readTime = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

/**
 * The words shown beside a number that this source feeds, when the source's data is older than
 * the limit the server states for its generation (`ageLimitSeconds`, what normal running gives);
 * null when the source was never read, the receipt states no limit, or the data is within the
 * limit. Age and limit are whole minutes, both rounded up, as `dataAge` rounds them, so the page
 * never calls data old at the age it states as normal.
 */
export function sourceAge(
  source: Source,
  ageLimitSeconds: number | undefined,
  now: number,
  label: string
): string | null {
  if (source.observedAt === null || ageLimitSeconds === undefined) return null;
  const limitMinutes = Math.max(1, Math.ceil(ageLimitSeconds / 60));
  const age = Math.max(0, now - Date.parse(source.observedAt)) / 1_000;
  if (age <= limitMinutes * 60) return null;
  const read = readTime.format(new Date(source.observedAt));
  const why = source.reason === null ? "" : `: ${source.reason}`;
  return `${label} as of ${read} UTC, ${Math.ceil(age / 60)} min old${why}.`;
}
