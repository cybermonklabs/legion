/** The named data shapes of `e2e/shapes.ts`, which every measure of the web app reads: `ci`,
 *  `production`, `production-10x` and `empty`.
 *
 *  `production` is the dated census of `e2e/shapes/census.json`, `production-10x` ten times each
 *  of its counts, `ci` the question-map load row's former `ci` counts for the subject issue and one
 *  hundredth of each other count, and `empty` no row at all. `bun run shapes:counts` writes a
 *  shape's resolved counts as JSON, and `dispatch-seed --counts` reads that file in Go: the rule
 *  that derives a shape is written once, here in TypeScript, and the seed's testdata holds the
 *  bytes this module writes. The module is the only table of shape counts under `e2e/`.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  ci,
  empty,
  production,
  type ShapeCounts,
  shapeNamed,
  shapeNames,
  "production-10x" as tenTimes,
} from "../shapes";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));

/** Every count a resolved shape holds, by its path, in the order `shapes:counts` writes them. */
const COUNT_PATHS = [
  "subject_issue.comments",
  "subject_issue.candidates",
  "subject_issue.asks",
  "subject_issue.block_asks",
  "subject_issue.spec_bytes",
  "project_issues",
  "roster_agents",
  "other_open_asks",
  "reader_waiting_asks",
  "inbox_open_asks",
] as const;

/** The counts the census holds: every count of a shape but the Inbox read's rows, which the
 *  module derives from the subject issue's open asks and the other open asks. */
const CENSUS_PATHS = COUNT_PATHS.filter((path) => path !== "inbox_open_asks");

/** Each count of `shape` by its path (`subject_issue.comments`), in the shape's own order. */
function countsOf(shape: ShapeCounts): [string, number][] {
  // Spread, so each part reads as a record of counts, which an interface does not.
  const fields: Readonly<Record<string, number | Readonly<Record<string, number>>>> = {
    ...shape,
    subject_issue: { ...shape.subject_issue },
  };
  return Object.entries(fields).flatMap(([name, value]): [string, number][] =>
    typeof value === "number"
      ? [[name, value]]
      : Object.entries(value).map(([part, count]): [string, number] => [`${name}.${part}`, count])
  );
}

/** One entry of the census and where it stands in the file. */
interface CensusEntry {
  readonly path: string;
  readonly entry: Readonly<Record<string, unknown>>;
}

/** Every entry of the census, an object that holds a `count`, by its path; every other object is
 *  a group of entries, and anything else is neither and throws. */
function censusEntries(node: unknown, path: readonly string[] = []): CensusEntry[] {
  if (typeof node !== "object" || node === null || Array.isArray(node)) {
    throw new Error(
      `census.json holds ${JSON.stringify(node)} at ${path.join(".") || "its root"}, which is ` +
        "neither an entry nor a group of entries"
    );
  }
  if ("count" in node) return [{ entry: node as Record<string, unknown>, path: path.join(".") }];
  return Object.entries(node).flatMap(([key, child]) => censusEntries(child, [...path, key]));
}

/** A day (`2026-11-29`) or a UTC time to the second (`2026-12-04T04:07:05Z`). */
const CENSUS_DATE = /^\d{4}-\d{2}-\d{2}(T\d{2}:\d{2}:\d{2}Z)?$/;

/** Whether `text` holds a table of shape counts: a `SHAPES` object, or an object keyed by a
 *  shape's name whose value sets one of a shape's counts, as `question-map-load.e2e.ts` held at
 *  the base (`ci: { asks: 4, candidates: 12, ... }`). A `SHAPES` list, such as the word shapes of
 *  `whole-text-input.e2e.ts`, holds no counts. */
function holdsShapeTable(text: string): boolean {
  return (
    /\b(?:const|let|var)\s+SHAPES\b[^=]*=\s*\{/.test(text) ||
    /(?:\b(?:ci|production|empty)|["']production-10x["'])\s*:\s*\{[^{}]*?\b(?:comments|candidates|asks|block_asks|blockAsks|specBytes|spec_bytes|project_issues|roster_agents|other_open_asks|reader_waiting_asks|inbox_open_asks)\s*:/.test(
      text
    )
  );
}

test("production-10x is ten times each count of production", () => {
  expect(shapeNamed("production-10x"), "shapeNamed and the named export are one shape").toBe(
    tenTimes
  );
  expect(countsOf(production).map(([path]) => path)).toEqual([...COUNT_PATHS]);
  expect(countsOf(tenTimes)).toEqual(
    countsOf(production).map(([path, count]): [string, number] => [path, count * 10])
  );
  expect({
    block_asks: tenTimes.subject_issue.block_asks,
    inbox_open_asks: tenTimes.inbox_open_asks,
    spec_bytes: tenTimes.subject_issue.spec_bytes,
  }).toEqual({ block_asks: 30, inbox_open_asks: 1_550, spec_bytes: 457_930 });
});

test("ci holds question-map-load's former ci counts for the subject issue, and one hundredth of each other count, at least 1", () => {
  expect(shapeNamed("ci")).toBe(ci);
  expect(ci.subject_issue).toEqual({
    asks: 4,
    block_asks: 3,
    candidates: 12,
    comments: 24,
    spec_bytes: 4_096,
  });
  const hundredth = (count: number) => Math.max(1, Math.floor(count / 100));
  expect({
    project_issues: ci.project_issues,
    roster_agents: ci.roster_agents,
  }).toEqual({
    project_issues: hundredth(production.project_issues),
    roster_agents: hundredth(production.roster_agents),
  });
  // The Inbox of `ci` holds one ask besides the subject issue's, and it waits on the reader.
  expect({
    inbox_open_asks: ci.inbox_open_asks,
    other_open_asks: ci.other_open_asks,
    reader_waiting_asks: ci.reader_waiting_asks,
  }).toEqual({ inbox_open_asks: 8, other_open_asks: 1, reader_waiting_asks: 1 });
});

test("empty holds no row", () => {
  expect(shapeNamed("empty")).toBe(empty);
  expect(countsOf(empty)).toEqual(COUNT_PATHS.map((path): [string, number] => [path, 0]));
});

test("each census entry carries its date and its source, no count is below 0, the Inbox read of production answers the census's stated total, and no reader waits on more asks than the Inbox's other open asks", () => {
  const census = JSON.parse(
    readFileSync(new URL("../shapes/census.json", import.meta.url), "utf8")
  );
  const entries = censusEntries(census);
  expect(entries.map(({ path }) => path).sort()).toEqual([...CENSUS_PATHS].sort());
  const productionCounts = new Map(countsOf(production));
  const wrong: string[] = [];
  for (const { entry, path } of entries) {
    const { count, date, source } = entry;
    const keys = Object.keys(entry).sort().join(", ");
    if (keys !== "count, date, source") wrong.push(`${path} holds ${keys}`);
    if (typeof date !== "string" || !CENSUS_DATE.test(date) || Number.isNaN(Date.parse(date))) {
      wrong.push(`${path}'s date is ${JSON.stringify(date)}`);
    }
    if (typeof source !== "string" || source.trim() === "") {
      wrong.push(`${path}'s source is ${JSON.stringify(source)}`);
    }
    // A count that is no whole number of 0 or more fails at the import: `shapes.ts` refuses it.
    if (productionCounts.get(path) !== count) {
      wrong.push(`production holds ${productionCounts.get(path)} at ${path}, the census ${count}`);
    }
  }
  for (const name of shapeNames) {
    const shape = shapeNamed(name);
    for (const [path, count] of countsOf(shape)) {
      if (!Number.isSafeInteger(count) || count < 0)
        wrong.push(`${name} holds ${count} at ${path}`);
    }
    if (shape.reader_waiting_asks > shape.other_open_asks) {
      wrong.push(
        `${name} has ${shape.reader_waiting_asks} asks waiting on one reader, more than its ` +
          `${shape.other_open_asks} other open asks`
      );
    }
  }
  // The census reads the Inbox's open asks as one total, which the shape derives from the subject
  // issue's asks and the others: the derived total is the one the census states.
  const stated = /\btotal (\d+)\b/u.exec(String(census.other_open_asks?.source))?.[1];
  expect(stated, "the source of other_open_asks states the Inbox's total").toBeDefined();
  expect(production.inbox_open_asks).toBe(Number(stated));
  expect(wrong).toEqual([]);
  expect([...shapeNames].sort()).toEqual(["ci", "empty", "production", "production-10x"]);
});

test(
  "shapes:counts writes the resolved shape, and dispatch-seed's testdata holds the same bytes",
  async () => {
    const runs = await Promise.all(
      (["ci", "empty"] as const).map(async (name) => {
        const run = await runBounded({
          argv: ["bun", "e2e/shapes/counts.ts", "--shape", name],
          bound: "short",
          cwd: dispatchPackage,
          env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
          from: import.meta.url,
        });
        const testdata = readFileSync(
          new URL(`../../../envoy/cmd/dispatch-seed/testdata/counts-${name}.json`, import.meta.url),
          "utf8"
        );
        return { name, run, testdata };
      })
    );
    for (const { name, run, testdata } of runs) {
      expect(run.code, `${run.named} exited ${run.code}:\n${run.stderr}`).toBe(0);
      expect(JSON.parse(run.stdout), `${name}'s printed counts`).toEqual(shapeNamed(name));
      expect(run.stdout, `testdata/counts-${name}.json against ${run.named}`).toBe(testdata);
    }
  },
  rowLimit({ atOnce: ["short", "short"] })
);

test("no other file under e2e holds a table of shape counts", () => {
  expect(
    holdsShapeTable(
      "const SHAPES: Readonly<Record<string, Shape>> = {\n" +
        "  ci: { asks: 4, candidates: 12, comments: 24, repeats: 2, specBytes: 4_096 },\n"
    ),
    "the scan finds a SHAPES table of shape counts"
  ).toBe(true);
  expect(
    holdsShapeTable("const SHAPES = {\n  small: { issues: 1 },\n};\n"),
    "the scan finds a SHAPES object under any shape's name"
  ).toBe(true);
  expect(
    holdsShapeTable('const SHAPES = [\n  "Zed",\n  " Zed",\n] as const;\n'),
    "a SHAPES list of words holds no counts"
  ).toBe(false);
  const scanned = [...new Bun.Glob("**/*.ts").scanSync({ cwd: e2eDirectory })]
    .filter(
      (path) =>
        !path.startsWith("__tests__/") && path !== "shapes.ts" && !path.startsWith("shapes/")
    )
    .sort();
  expect(scanned).toContain("question-map-load.e2e.ts");
  expect(
    scanned.filter((path) => holdsShapeTable(readFileSync(`${e2eDirectory}/${path}`, "utf8")))
  ).toEqual([]);
});
