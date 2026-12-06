/**
 * The named data shapes every measure of Dispatch's web app runs on, and the one table of shape
 * counts under `e2e/` (dispatch://INFRA-7740/spec R2; `__tests__/shapes.test.ts` holds that no
 * other file keeps one):
 *
 * - `production`: each count of the dated census of production, `shapes/census.json`, each entry
 *   of which carries its count, its date and its source.
 * - `production-10x`: ten times each count of `production`, the subject issue's parts included.
 * - `ci`: the counts the browser lane runs, the subject issue at the counts `SHAPES.ci` of
 *   `question-map-load.e2e.ts` held before this module, and one hundredth of each other count,
 *   at least 1. Its Inbox holds one ask besides the subject issue's, which waits on the reader.
 * - `empty`: no row, so a measure that reads nothing prints UNKNOWN rather than passing.
 *
 * The resolved counts of a shape are what `bun run shapes:counts` (`shapes/counts.ts`) writes as
 * JSON and what `dispatch-seed --counts` decodes in Go, by these field names. The
 * subject issue is the issue of the shape of dispatch://INFRA-3862: its comments, those of them
 * that write a `#` candidate, its asks that no question block opens, the asks the question blocks
 * of its spec open, and its spec's bytes. `project_issues` is the issues of the largest project,
 * `roster_agents` the agents of the roster, `other_open_asks` the open asks besides the subject
 * issue's, and `reader_waiting_asks` the most of those that wait on one person, which is at most
 * `other_open_asks`. `inbox_open_asks` is the rows a seeded Inbox read answers: the subject
 * issue's open asks and the other open asks.
 */

import { readFileSync } from "node:fs";

import { validateCensus } from "./shapes/census";

interface SubjectIssueCounts {
  readonly comments: number;
  readonly candidates: number;
  readonly asks: number;
  readonly block_asks: number;
  readonly spec_bytes: number;
}

/** The resolved counts of one shape. */
export interface ShapeCounts {
  readonly subject_issue: SubjectIssueCounts;
  readonly project_issues: number;
  readonly roster_agents: number;
  readonly other_open_asks: number;
  readonly reader_waiting_asks: number;
  readonly inbox_open_asks: number;
}

/** The counts a shape is made of; `resolved` adds the Inbox read's rows, which they settle. */
type ShapeParts = Omit<ShapeCounts, "inbox_open_asks">;

/** Every shape's name, in the order the module lists them. */
export const shapeNames = ["ci", "production", "production-10x", "empty"] as const;

export type ShapeName = (typeof shapeNames)[number];

/** The count of the census entry at `path` (`subject_issue.comments`), refused unless it is a
 *  whole number of 0 or more. `__tests__/shapes.test.ts` holds each entry's date and source. */
function censusCount(census: unknown, path: string): number {
  let entry = census;
  for (const key of path.split(".")) {
    entry = typeof entry === "object" && entry !== null ? Reflect.get(entry, key) : undefined;
  }
  const count: unknown =
    typeof entry === "object" && entry !== null ? Reflect.get(entry, "count") : undefined;
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) {
    throw new Error(
      `shapes/census.json holds ${JSON.stringify(entry)} at ${path}, not a count of 0 or more`
    );
  }
  return count;
}

/** `parts` with the rows a seeded Inbox read answers, every field in the order `shapes:counts`
 *  writes it, whatever order `parts` holds them in. */
function resolved(parts: ShapeParts): ShapeCounts {
  const { asks, block_asks, candidates, comments, spec_bytes } = parts.subject_issue;
  return {
    subject_issue: { comments, candidates, asks, block_asks, spec_bytes },
    project_issues: parts.project_issues,
    roster_agents: parts.roster_agents,
    other_open_asks: parts.other_open_asks,
    reader_waiting_asks: parts.reader_waiting_asks,
    inbox_open_asks: asks + block_asks + parts.other_open_asks,
  };
}

/** `parts` with each count, the subject issue's included, put through `scale`. */
function scaled(parts: ShapeParts, scale: (count: number) => number): ShapeParts {
  const { asks, block_asks, candidates, comments, spec_bytes } = parts.subject_issue;
  return {
    subject_issue: {
      comments: scale(comments),
      candidates: scale(candidates),
      asks: scale(asks),
      block_asks: scale(block_asks),
      spec_bytes: scale(spec_bytes),
    },
    project_issues: scale(parts.project_issues),
    roster_agents: scale(parts.roster_agents),
    other_open_asks: scale(parts.other_open_asks),
    reader_waiting_asks: scale(parts.reader_waiting_asks),
  };
}

const census: unknown = JSON.parse(
  readFileSync(new URL("./shapes/census.json", import.meta.url), "utf8")
);
validateCensus(census);

const censusParts: ShapeParts = {
  subject_issue: {
    comments: censusCount(census, "subject_issue.comments"),
    candidates: censusCount(census, "subject_issue.candidates"),
    asks: censusCount(census, "subject_issue.asks"),
    block_asks: censusCount(census, "subject_issue.block_asks"),
    spec_bytes: censusCount(census, "subject_issue.spec_bytes"),
  },
  project_issues: censusCount(census, "project_issues"),
  roster_agents: censusCount(census, "roster_agents"),
  other_open_asks: censusCount(census, "other_open_asks"),
  reader_waiting_asks: censusCount(census, "reader_waiting_asks"),
};

export const production: ShapeCounts = resolved(censusParts);

const production10x: ShapeCounts = resolved(scaled(censusParts, (count) => count * 10));

export { production10x as "production-10x" };

export const ci: ShapeCounts = resolved({
  ...scaled(censusParts, (count) => Math.max(1, Math.floor(count / 100))),
  // The subject issue at the counts `SHAPES.ci` of `question-map-load.e2e.ts` held at 6fe28d84,
  // and the three asks the question blocks of its spec open.
  subject_issue: { comments: 24, candidates: 12, asks: 4, block_asks: 3, spec_bytes: 4_096 },
});

export const empty: ShapeCounts = resolved(scaled(censusParts, () => 0));

const BY_NAME: Readonly<Record<ShapeName, ShapeCounts>> = {
  ci,
  production,
  "production-10x": production10x,
  empty,
};

/** Whether `name` names a shape. */
export function isShapeName(name: string): name is ShapeName {
  return (shapeNames as readonly string[]).includes(name);
}

/** The resolved counts of the shape `name`; a name that is no shape's throws, naming them all. */
export function shapeNamed(name: string): ShapeCounts {
  if (!isShapeName(name)) {
    throw new Error(
      `${JSON.stringify(name)} names no shape: the shapes are ${shapeNames.join(", ")}`
    );
  }
  return BY_NAME[name];
}
