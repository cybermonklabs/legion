// closure.ts, a browser-cover plant: `bun closure.ts <out.json> <spec>...`, run from
// packages/dispatch with this file copied into e2e/. Writes each spec's own import closure on its
// stack (e2e/browser-imports.ts's groupClosure, the walk e2e/import-closure.bzl runs for a group),
// as paths from the repository root, so a change to a harness module reaches the specs that import
// it and no other.
import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { groupClosure } from "./browser-imports";

const [outPath, ...specs] = process.argv.slice(2);
const packageDir = process.cwd();
const root = resolve(packageDir, "../..");
const e2e = join(packageDir, "e2e");
const read = (path: string) =>
  existsSync(path) && statSync(path).isFile() ? readFileSync(path, "utf8") : undefined;
const cache = new Map<string, string[]>();
const result: Record<string, string[] | { error: string }> = {};
for (const spec of specs) {
  const stack = spec.endsWith(".stub.e2e.ts") ? "stub" : "real";
  try {
    result[spec] = groupClosure(e2e, [join(packageDir, spec)], stack, read, cache).map((path) =>
      relative(root, path)
    );
  } catch (error) {
    result[spec] = { error: String(error).slice(0, 300) };
  }
}
writeFileSync(outPath, JSON.stringify(result));
console.log(`closure: ${specs.length} specs`);
