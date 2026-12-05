import { readFileSync } from "node:fs";

export const searchQueryClasses = ["keys", "rare", "common", "prefix", "multiword"] as const;

/** Benchmark data is private and provided at run time, not part of the released tree. */
export function readSearchQueries(
  path: string | undefined
): Record<(typeof searchQueryClasses)[number], string[]> {
  if (!path) throw new Error("Set DISPATCH_SEARCH_QUERIES to the private query file.");
  let value: unknown;
  try {
    value = JSON.parse(readFileSync(path, "utf8"));
  } catch {
    throw new Error("Cannot read the private search query file as JSON.");
  }
  if (typeof value !== "object" || value === null)
    throw new Error("Expected a query-class object.");
  const queries = value as Record<string, unknown>;
  for (const kind of searchQueryClasses) {
    const words = queries[kind];
    if (
      !Array.isArray(words) ||
      words.length !== 20 ||
      words.some(
        (word: unknown) => typeof word !== "string" || word.trim() !== word || word.length < 2
      )
    ) {
      throw new Error(`Expected 20 non-empty queries in ${kind}.`);
    }
  }
  return queries as Record<(typeof searchQueryClasses)[number], string[]>;
}

export function p95(samples: number[]): number {
  const measured = samples.sort((a, b) => a - b)[Math.ceil(0.95 * samples.length) - 1];
  if (measured === undefined) throw new Error("No measurements.");
  return measured;
}
