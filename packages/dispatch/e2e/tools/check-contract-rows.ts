import { readFileSync } from "node:fs";
import type { JSONReport, JSONReportSuite, JSONReportTest } from "@playwright/test/reporter";

import { titleSeparator } from "../configurations";

type Row = {
  file: string;
  title: string;
  test: JSONReportTest;
};

function* rowsIn(suite: JSONReportSuite, parents: readonly string[]): Generator<Row> {
  for (const spec of suite.specs) {
    const title = [...parents, spec.title].join(titleSeparator);
    for (const test of spec.tests) yield { file: spec.file, title, test };
  }
  for (const child of suite.suites ?? []) yield* rowsIn(child, [...parents, child.title]);
}

function* rowsOf(json: string): Generator<Row> {
  const report = JSON.parse(json) as JSONReport;
  for (const file of report.suites) yield* rowsIn(file, []);
}

function keyOf({ file, title, test }: Row): string {
  return JSON.stringify([test.projectName, file, title]);
}

function problemWith(run: JSONReportTest): string | undefined {
  if (run.expectedStatus === "failed") return "expectedStatus failed";
  if (run.expectedStatus === "skipped" || run.status === "skipped") return "skipped";
  const result = run.results.at(-1)?.status;
  if (result === undefined) return "did not run";
  if (result !== "passed") return result;
  if (run.expectedStatus !== "passed") return `expectedStatus ${run.expectedStatus}`;
  if (run.status !== "expected") return run.status;
  return undefined;
}

/** Match rows by project, file and full title. Only an actual pass counts. */
export function verifyContractRows(
  ids: readonly string[],
  listingJson: string,
  reportJson: string
): { ok: boolean; message: string } {
  if (ids.length === 0) return { ok: false, message: "UNKNOWN: no contract ids" };

  const listed = [...rowsOf(listingJson)];
  const reported = new Map<string, JSONReportTest[]>();
  for (const row of rowsOf(reportJson)) {
    const key = keyOf(row);
    const matches = reported.get(key);
    if (matches === undefined) reported.set(key, [row.test]);
    else matches.push(row.test);
  }

  const problems: string[] = [];
  for (const id of ids) {
    const matching = listed.filter((row) => row.title.includes(`[${id}]`));
    if (matching.length === 0) {
      problems.push(`[${id}]: 0 listed rows`);
      continue;
    }
    const occurrences = new Map<string, number>();
    for (const row of matching) {
      const key = keyOf(row);
      const index = occurrences.get(key) ?? 0;
      occurrences.set(key, index + 1);
      const run = reported.get(key)?.[index];
      const problem = run === undefined ? "absent from the report" : problemWith(run);
      if (problem !== undefined) {
        problems.push(`[${id}]: ${row.test.projectName} ${row.file} › ${row.title}: ${problem}`);
      }
    }
  }
  return problems.length === 0
    ? { ok: true, message: `All listed rows for ${ids.length} contract ids passed.` }
    : { ok: false, message: problems.join("\n") };
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  if (args.length !== 3) {
    console.error("Usage: bun e2e/tools/check-contract-rows.ts <ids.txt> <list.json> <rows.json>");
    process.exit(2);
  }
  const [idsFile, listingFile, reportFile] = args;
  try {
    const ids = readFileSync(idsFile, "utf8")
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
    const verdict = verifyContractRows(
      ids,
      readFileSync(listingFile, "utf8"),
      readFileSync(reportFile, "utf8")
    );
    if (verdict.ok) console.log(verdict.message);
    else console.error(verdict.message);
    process.exitCode = verdict.ok ? 0 : 1;
  } catch (error) {
    console.error(error instanceof Error ? error.message : error);
    process.exitCode = 1;
  }
}
