import { readFileSync } from "node:fs";

import { compareCoverage, coverageOfReport, readBaseInventory } from "../table-controls-coverage";

if (import.meta.main) {
  const [file, ...rest] = process.argv.slice(2);
  if (file === undefined || rest.length > 0) {
    console.error("usage: bun e2e/tools/check-table-controls-coverage.ts <report.json>");
    process.exit(2);
  }
  const base = readBaseInventory();
  const { problems: unread, records } = coverageOfReport(JSON.parse(readFileSync(file, "utf8")));
  const problems = [...unread, ...compareCoverage(base, records)];
  for (const problem of problems) console.log(problem);
  if (problems.length > 0) {
    console.log(`${problems.length} problems in ${records.length} coverage records`);
    process.exit(1);
  }
  console.log(
    `${records.length} coverage records hold one way of each fork they reach and every check of the ways they took, of the base inventory's ${base.checks.length} checks and ${base.forks.length} forks`
  );
}
