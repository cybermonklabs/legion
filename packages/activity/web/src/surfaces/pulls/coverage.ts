import type { PullCounts } from "../../../../server/surfaces/pulls/contract";
import type { Receipt } from "../../../../shared/contract";

/**
 * The receipt coverage row behind each unit, named as `server/surfaces/pulls/read.ts` writes it.
 * The service marks a row unknown when no pull request in the selection has that kind of record.
 */
const sourceNames = {
  reviews: "GitHub reviews",
  attempts: "GitHub workflow attempts",
  jobs: "GitHub workflow jobs",
  unresolved: "Unresolved receipts",
} as const;
export type UnitSource = keyof typeof sourceNames;
export const unitSource: Record<keyof PullCounts, UnitSource> = {
  reviews: "reviews",
  decisions: "reviews",
  attempts: "attempts",
  requests: "attempts",
  jobs: "jobs",
  unresolved: "unresolved",
};

export function absentSources(receipt: Receipt | undefined): ReadonlySet<UnitSource> {
  const unknown = new Set(
    receipt?.coverage.filter((row) => row.state === "unknown").map((row) => row.source)
  );
  return new Set(
    (Object.keys(sourceNames) as UnitSource[]).filter((unit) => unknown.has(sourceNames[unit]))
  );
}

/** Unresolved has no column, so its absence needs no sentence. */
const absentWords: Partial<Record<UnitSource, string>> = {
  reviews: "reviews",
  attempts: "workflow attempts",
  jobs: "jobs",
};

export function absentSentence(absent: ReadonlySet<UnitSource>) {
  const words = [...absent].flatMap((unit) => absentWords[unit] ?? []);
  const last = words.pop();
  if (last === undefined) return undefined;
  return `No ${words.length ? `${words.join(", ")} or ${last}` : last} are recorded.`;
}
