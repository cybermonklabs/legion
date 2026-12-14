/** Job: Playwright attaches the coverage records of `table-controls.stub.e2e.ts`'s rows to its
 *  report but compares them with nothing, so this command holds them to the base inventory.
 *
 *  `bun e2e/tools/check-table-controls-coverage.ts <report.json>`: holds the coverage records that
 *  `table-controls.stub.e2e.ts`'s rows `k-one-row`, `k-bar` and `k-no-growth` attached in one run's
 *  Playwright JSON report to the base inventory (`e2e/table-controls-coverage.ts`).
 *
 *  It prints each problem the report's records hold - a row or project with no record, a record of
 *  a row that did not pass, each base tuple a record lacks - and exits 1. Else it prints how many
 *  records it read, which hold one way of each fork of the inventory they reach and every base
 *  check of the ways they took, beside the inventory's own numbers of checks and forks, and exits
 *  0. A report of one run holds both projects only where the run ran both:
 *
 *    PLAYWRIGHT_JSON_OUTPUT_NAME="${TMPDIR:-/tmp}/report.json" bun run e2e:stub -- \
 *      --reporter=list,json e2e/table-controls.stub.e2e.ts -g "(k-one-row|k-bar): each page|k-no-growth:"
 *    bun e2e/tools/check-table-controls-coverage.ts "${TMPDIR:-/tmp}/report.json"
 */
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
