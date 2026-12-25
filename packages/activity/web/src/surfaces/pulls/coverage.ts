import { type PullCounts, pullsCoverageSources } from "../../../../server/surfaces/pulls/contract";
import type { Receipt } from "../../../../shared/contract";

import { orList } from "./parts";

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
