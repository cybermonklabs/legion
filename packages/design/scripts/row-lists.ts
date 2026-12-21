import { writeFileSync } from "node:fs";
import { join } from "node:path";
import type { FullConfig, Reporter, Suite } from "@playwright/test/reporter";

/** The consumer run's two row lists, which ci-ok's browser row accounting holds against each
 *  other (packages/dispatch/e2e/leg-rows.ts): `<leg>.selection.jsonl`, every row of the selection
 *  as `preprocess` reads it, before Playwright's own filters, and `<leg>.ran.jsonl`, the rows
 *  `onBegin` is handed, which Playwright schedules. One row a line, sorted, written as the reader
 *  reads a row: its project, file and titles, `JSON.stringify(titlePath().slice(1))`. It writes
 *  them to DESIGN_CONSUMER_ROWS_DIR, named for DESIGN_CONSUMER_LEG (scripts/consumer-browser.sh),
 *  and writes nothing where either is unset. */
export default class RowLists implements Reporter {
  printsToStdio(): boolean {
    return false;
  }

  async preprocess({ suite }: { config: FullConfig; suite: Suite }): Promise<void> {
    write("selection", suite);
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    write("ran", suite);
  }
}

function write(kind: "selection" | "ran", suite: Suite): void {
  const dir = process.env["DESIGN_CONSUMER_ROWS_DIR"];
  const leg = process.env["DESIGN_CONSUMER_LEG"];
  if (!dir || !leg) return;
  const rows = suite
    .allTests()
    .map((test) => JSON.stringify(test.titlePath().slice(1)))
    .sort();
  writeFileSync(join(dir, `${leg}.${kind}.jsonl`), rows.length > 0 ? `${rows.join("\n")}\n` : "");
}
