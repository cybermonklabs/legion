import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";

// Every read of session spans goes through `sessionSpans` or `belongingPeriods`, which refuse
// spans of another generation. Only the writer and these named places may name the table itself,
// each as many times as listed: a new direct read anywhere else, or one more in these files, fails.
const allowed = new Map<string, { count: number; why: string }>([
  [
    "server/model/session-spans.ts",
    { count: 8, why: "the writer of the spans and the checked reader" },
  ],
  ["server/model/schema.ts", { count: 1, why: "a comment on the migration that adds the stamp" }],
  [
    "server/model/index.ts",
    {
      count: 4,
      why: "the writer's own reads during a refresh: recovery, retained work, held sessions",
    },
  ],
  [
    "server/model/work-sums.ts",
    { count: 1, why: "the writer staging the previous spans of retained work" },
  ],
  [
    "server/surfaces/ask/read.ts",
    { count: 1, why: "the guard that refuses model SQL naming the table" },
  ],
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
  // SQLite table names ignore case, so the match does too.
  const table = /(?<![a-z_])session_spans(?!_generation_id)/gi;
  const named = new Map(
    ["server", "shared", "web/src"]
      .flatMap((dir) => sources(join(root, dir)))
      .map(
        (path) =>
          [relative(root, path), readFileSync(path, "utf8").match(table)?.length ?? 0] as const
      )
      .filter(([, count]) => count > 0)
  );
  const unexpected = [...named].filter(([path, count]) => count > (allowed.get(path)?.count ?? 0));
  expect(unexpected).toEqual([]);
  // The guard can see a direct read: the writer's own file names the table.
  expect(named.get("server/model/session-spans.ts")).toBeGreaterThan(0);
});
