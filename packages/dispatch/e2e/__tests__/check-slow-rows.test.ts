import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const temp = temporaryDirectories("slow-rows-");

function checkSeed(seedPhaseMs: number, blockState: boolean) {
  const dir = temp();
  const report = join(dir, "report.json");
  const cost = join(dir, "cost.json");
  const file = "work.e2e.ts";
  writeFileSync(
    join(dir, file),
    '// SLOW(>=2s): checks the two callers\ntest("work", async () => {});\n'
  );
  writeFileSync(
    report,
    JSON.stringify({
      suites: [
        {
          specs: [
            {
              file,
              line: 2,
              title: "work",
              tests: [{ projectName: "chromium", results: [{ duration: 4000, status: "passed" }] }],
            },
          ],
        },
      ],
    })
  );
  writeFileSync(
    cost,
    JSON.stringify({
      seed: {
        attempts: [
          {
            blockState,
            identity: "chromium | e2e/work.e2e.ts | work",
            retry: 0,
            seedPhaseMs,
          },
        ],
      },
    })
  );
  return Bun.spawnSync([
    process.execPath,
    join(import.meta.dir, "../tools/check-slow-rows.ts"),
    report,
    "--dir",
    dir,
    "--seed-cost",
    cost,
  ]);
}

test("a marked row with more than two seconds of unshared seeding fails", () => {
  const result = checkSeed(2001, false);
  expect(result.stderr.toString()).toContain("2001 ms");
  expect(result.stderr.toString()).toContain("work.e2e.ts");
  expect(result.exitCode).toBe(1);
});

test("the seed guard allows the two-second boundary and rows that use blockState", () => {
  for (const result of [checkSeed(2000, false), checkSeed(2001, true)]) {
    expect(result.exitCode, result.stderr.toString()).toBe(0);
  }
});
