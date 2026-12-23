import { writeFileSync } from "node:fs";
import { join } from "node:path";
import type { FullConfig, Reporter, Suite } from "@playwright/test/reporter";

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
