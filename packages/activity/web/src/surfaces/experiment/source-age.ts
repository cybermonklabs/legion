import type { ExperimentSource } from "../../../../server/surfaces/experiment/contract";
import { ageAgainstLimit } from "../../data-age";

const readTime = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

/**
 * The words shown beside a number that this source feeds: that the source was never read, with
 * its reason, or, when its data is older than the limit the server states for its generation
 * (`ageLimitSeconds`), when it was read, its age as `ageAgainstLimit` counts it, and its reason.
 * Null when the source was read and the receipt states no limit or the data is within it.
 */
export function sourceAge(
  source: ExperimentSource,
  ageLimitSeconds: number | undefined,
  now: number,
  label: string
): string | null {
  const why = source.reason === null ? "" : `: ${source.reason.replace(/\.+$/, "")}`;
  if (source.observedAt === null) return `${label} not read${why}.`;
  if (ageLimitSeconds === undefined) return null;
  const { ageMinutes, old } = ageAgainstLimit(source.observedAt, ageLimitSeconds, now);
  if (!old) return null;
  const read = readTime.format(new Date(source.observedAt));
  return `${label} as of ${read} UTC, ${ageMinutes} min old${why}.`;
}
