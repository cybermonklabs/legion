import {
  type PullCounts,
  type PullRow,
  pullsCoverageSources,
} from "../../../../server/surfaces/pulls/contract";
import type { Receipt } from "../../../../shared/contract";
import { hasGitHubRecord, orList, plural } from "./parts";

export type UnitSource = "reviews" | "attempts" | "jobs" | "unresolved";

/**
 * The receipt coverage row behind each unit. The service marks a row unknown when no pull request
 * in the selection has that kind of record.
 */
export const unitSource: Record<keyof PullCounts, UnitSource> = {
  reviews: "reviews",
  decisions: "reviews",
  attempts: "attempts",
  requests: "attempts",
  jobs: "jobs",
  unresolved: "unresolved",
};
const unitSources: readonly UnitSource[] = ["reviews", "attempts", "jobs", "unresolved"];

export function absentSources(receipt: Receipt | undefined): ReadonlySet<UnitSource> {
  const unknown = new Set(
    receipt?.coverage.filter((row) => row.state === "unknown").map((row) => row.source)
  );
  return new Set(unitSources.filter((unit) => unknown.has(pullsCoverageSources[unit])));
}

const absentWords: Record<UnitSource, string | undefined> = {
  reviews: "reviews",
  attempts: "workflow attempts",
  jobs: "jobs",
  unresolved: undefined,
};

/** One sentence for the units with a column whose source has no record in the selection. */
export function absentSentence(absent: ReadonlySet<UnitSource>) {
  const words = unitSources.flatMap((unit) => (absent.has(unit) ? (absentWords[unit] ?? []) : []));
  return words.length ? `No ${orList(words)} are recorded.` : undefined;
}

/** The rows that show a dash: a pull request with GitHub records and no record of a shown unit. */
export function dashRows(rows: readonly PullRow[], units: readonly (keyof PullCounts)[]) {
  return rows.filter(
    (row) => hasGitHubRecord(row) && units.some((unit) => row.counts[unit] === null)
  ).length;
}

/** What a dash means and how many rows show one, of the loaded rows when more can load. */
export function dashSentence(dashed: number, loaded: number, complete: boolean) {
  if (dashed === 0) return undefined;
  const rows = complete
    ? `${dashed.toLocaleString()} of ${plural(loaded, "row", "rows")}`
    : `${dashed.toLocaleString()} of the ${plural(loaded, "loaded row", "loaded rows")}`;
  return `A dash means that the store has no record of that kind for the pull request. ${rows} ${dashed === 1 ? "has" : "have"} a dash.`;
}
