import type { ExperimentSource } from "../../../../server/surfaces/experiment/contract";
import { ageAgainstLimit } from "../../data-age";
import { receiptTime } from "../../receipt";

/**
 * The words shown beside a number that this source feeds: that the source was never read, with
 * its reason; that the age of its data is unknown, with its reason, when its publication time is
 * null; or, when its data is older than the limit the server states for its generation
 * (`ageLimitSeconds`), the time its data is from, its age as `ageAgainstLimit` counts it, and its
 * reason. The age counts from the data's publication (`publishedAt`); an answer with no
 * `publishedAt` member counts from the server's read (`observedAt`). A source with a
 * `publishedAt` member whose data is within the limit, or that has no limit stated, shows only its
 * reason, such as why a scope of several publications ages from the oldest. Null otherwise.
 *
 * With `timeWithReason`, a source that has a reason shows the time its data is from and the
 * reason whatever its age: a source that keeps its last good read after a failed one, so the
 * reader sees how old the kept data is as soon as a read fails.
 */
export function sourceAge(
  source: ExperimentSource & { publishedAt?: string | null },
  ageLimitSeconds: number | undefined,
  now: number,
  label: string,
  { timeWithReason = false }: { timeWithReason?: boolean } = {}
): string | null {
  const why = source.reason === null ? "" : `: ${source.reason.replace(/\.+$/, "")}`;
  if (source.observedAt === null) return `${label} not read${why}.`;
  const from = source.publishedAt === undefined ? source.observedAt : source.publishedAt;
  if (from === null) return `${label}, age unknown${why}.`;
  const age = ageLimitSeconds === undefined ? null : ageAgainstLimit(from, ageLimitSeconds, now);
  const at = receiptTime.format(new Date(from));
  if (age?.old) return `${label} as of ${at} UTC, ${age.ageMinutes} min old${why}.`;
  if (timeWithReason && why !== "")
    return `${label} as of ${at} UTC${age === null ? "" : `, ${age.ageMinutes} min old`}${why}.`;
  return source.publishedAt === undefined || why === "" ? null : `${label}${why}.`;
}
