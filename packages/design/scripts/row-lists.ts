import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { FullConfig, Reporter, Suite, TestCase, TestRun } from "@playwright/test/reporter";

type RowSeconds = Readonly<Record<string, number>>;

export function placeRows(rows: readonly string[], seconds: RowSeconds, total: number): number[] {
  const known = rows.flatMap((row) => seconds[row] ?? []).sort((a, b) => a - b);
  const median = known[Math.floor(known.length / 2)] ?? 1;
  const longestFirst = rows
    .map((row, index) => ({ cost: seconds[row] ?? median, index, row }))
    .sort((a, b) => b.cost - a.cost || (a.row < b.row ? -1 : 1));
  const loads = Array.from({ length: total }, () => 0);
  const shards: number[] = [];
  for (const { cost, index } of longestFirst) {
    const least = Math.min(...loads);
    const shard = loads.indexOf(least);
    loads[shard] = least + cost;
    shards[index] = shard + 1;
  }
  return shards;
}

export default class RowLists implements Reporter {
  printsToStdio(): boolean {
    return false;
  }

  async preprocess({
    config: { shard },
    suite,
    testRun,
  }: {
    config: FullConfig;
    suite: Suite;
    testRun: TestRun;
  }): Promise<void> {
    write("selection", suite);
    if (!shard) return;
    testRun.skipSharding();
    const tests = suite.allTests();
    tests.forEach(refuseOrderedSuite);
    const { seconds } = JSON.parse(
      readFileSync(new URL("./shard-weights.json", import.meta.url), "utf8")
    ) as { readonly seconds: RowSeconds };
    const placed = placeRows(
      tests.map((test) => test.titlePath().slice(1).join(" › ")),
      seconds,
      shard.total
    );
    tests.forEach((test, index) => {
      if (placed[index] !== shard.current) testRun.exclude(test);
    });
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    write("ran", suite);
  }
}

// Rows are placed one by one, which would part the rows of a serial suite between shards.
function refuseOrderedSuite(test: TestCase): void {
  for (let suite: Suite | undefined = test.parent; suite; suite = suite.parent) {
    const mode = "_parallelMode" in suite ? suite._parallelMode : undefined;
    if (mode !== "none" && mode !== "parallel") {
      throw new Error(`scripts/row-lists.ts cannot shard "${suite.title}": its mode is ${mode}`);
    }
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
