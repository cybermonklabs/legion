import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";

// Every read of session spans goes through `sessionSpans` or `belongingPeriods`, which refuse
// spans of another generation. Only these files may name the table itself, each for a reason.
const allowed = new Map([
  ["server/model/session-spans.ts", "the writer of the spans and the checked reader"],
  ["server/model/index.ts", "the writer's recovery read, which checks the stamp in its own SQL"],
  ["server/model/schema.ts", "the migration that adds the stamp"],
  ["server/surfaces/ask/read.ts", "the guard that refuses model SQL naming the table"],
]);
const root = join(import.meta.dir, "..", "..");

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === "node_modules" ? [] : sources(path);
    return /\.tsx?$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name) ? [path] : [];
  });
}

test("no page reads session spans except through the checked reader", () => {
  const named = ["server", "shared", "web/src"]
    .flatMap((dir) => sources(join(root, dir)))
    .filter((path) => /(?<![a-z_])session_spans(?!_generation_id)/.test(readFileSync(path, "utf8")))
    .map((path) => relative(root, path))
    .sort();
  expect(named.filter((path) => !allowed.has(path))).toEqual([]);
  // The guard can see a direct read: the writer's own file names the table.
  expect(named).toContain("server/model/session-spans.ts");
});
