import { expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";

const root = join(import.meta.dir, "../../..");
const self = relative(root, import.meta.path);

function storeTests(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    if (name === "node_modules" || name === "dist") return [];
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return storeTests(path);
    return name.endsWith(".clickhouse.test.ts") ? [relative(root, path)] : [];
  });
}

const files = storeTests(root)
  .filter((path) => path !== self)
  .sort();

test("the scan finds the four store test files", () => {
  expect(files).toEqual(
    expect.arrayContaining([
      "server/surfaces/experiment/grades.clickhouse.test.ts",
      "server/surfaces/experiment/merge-facts.clickhouse.test.ts",
      "server/surfaces/experiment/message-presence.clickhouse.test.ts",
      "server/surfaces/experiment/storage.clickhouse.test.ts",
    ])
  );
});

test("each store test file gets its ClickHouse URL only from clickhouseUrl", () => {
  const offenders = files.filter((path) => {
    const text = readFileSync(join(root, path), "utf8");
    return (
      text.includes("ACTIVITY_TEST_CLICKHOUSE_URL") ||
      !text.includes("clickhouseUrl(import.meta.file)")
    );
  });
  expect(offenders).toEqual([]);
});
