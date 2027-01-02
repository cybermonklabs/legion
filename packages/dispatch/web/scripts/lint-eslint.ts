import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";

const ROOT = resolve(import.meta.dir, "../../../..");
const SOURCES = "packages/dispatch/web/src";
const SUPPRESSIONS = "packages/dispatch/eslint-suppressions.json";
const HEAP_MIB = 6144;

const TEST_FILE = /\.(test|spec|e2e)(\.[^/]*)?\.tsx?$|fixture[^/]*$|\/__tests__\//;
const BUILD_FILE = /-in-build[^/]*$/;

function programOf(path: string): number {
  if (BUILD_FILE.test(path)) return 1;
  return TEST_FILE.test(path) ? 2 : 0;
}

export function shareOf(files: readonly string[], index: number, total: number): string[] {
  const ordered = [...files].sort((one, other) => programOf(one) - programOf(other));
  const cut = (at: number) => Math.floor((at * ordered.length) / total);
  return ordered.slice(cut(index), cut(index + 1));
}

function lint(files: readonly string[], options: readonly string[] = []): number {
  const { exitCode } = Bun.spawnSync(
    [
      join(ROOT, "packages/dispatch/node_modules/.bin/eslint"),
      "--config",
      "packages/dispatch/eslint.config.js",
      "--suppressions-location",
      SUPPRESSIONS,
      "--max-warnings",
      "0",
      ...options,
      ...files,
    ],
    {
      cwd: ROOT,
      env: { ...process.env, NODE_OPTIONS: `--max-old-space-size=${HEAP_MIB}` },
      stdio: ["ignore", "inherit", "inherit"],
    }
  );
  return exitCode;
}

function writeSuppressions(files: readonly string[], all: readonly string[]): number {
  const path = join(ROOT, SUPPRESSIONS);
  const before = readFileSync(path, "utf8");
  const kept = Object.entries(JSON.parse(before)).filter(
    ([file]) => all.includes(file) && !files.includes(file)
  );
  writeFileSync(path, JSON.stringify(Object.fromEntries(kept)));
  const status = lint(files, ["--suppress-all"]);
  const listed: unknown = JSON.parse(readFileSync(path, "utf8"));
  writeFileSync(path, status === 0 ? `${JSON.stringify(listed, null, 2)}\n` : before);
  return status;
}

function main(args: readonly string[]): number {
  const all = readdirSync(join(ROOT, SOURCES), { recursive: true, withFileTypes: true })
    .filter((entry) => entry.isFile() && /\.tsx?$/.test(entry.name))
    .map((entry) => relative(ROOT, join(entry.parentPath, entry.name)))
    .sort();
  const { values, positionals } = parseArgs({
    args: [...args],
    allowPositionals: true,
    options: { write: { type: "boolean" }, shard: { type: "string", default: "0/1" } },
  });
  const named = positionals.map((path) => relative(ROOT, resolve(path)));
  const [index, total] = values.shard.split("/").map(Number);
  const files = shareOf(named.length > 0 ? named : all, index, total);
  if (files.length === 0) {
    console.error(`UNKNOWN: no file of ${SOURCES} to lint`);
    return 1;
  }
  if (values.write) return writeSuppressions(files, all);
  const status = lint(files);
  console.log(`ESLint read ${files.length} files.`);
  const listed: object = JSON.parse(readFileSync(join(ROOT, SUPPRESSIONS), "utf8"));
  const gone = Object.keys(listed).filter((path) => !all.includes(path));
  for (const path of gone) console.error(`${SUPPRESSIONS}: ${path} does not exist`);
  return status === 0 && gone.length > 0 ? 1 : status;
}

if (import.meta.main) process.exit(main(process.argv.slice(2)));
