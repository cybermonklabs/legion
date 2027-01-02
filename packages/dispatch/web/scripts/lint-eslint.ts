import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";

const ROOT = resolve(import.meta.dir, "../../../..");
const SOURCES = "packages/dispatch/web/src";
const SUPPRESSIONS = "packages/dispatch/eslint-suppressions.json";
const HEAP_MIB = 6144;

const TEST_FILE = /\.(test|spec|e2e)(\.[^/]*)?\.tsx?$|fixture[^/]*$|\/__tests__\//;
const BUILD_FILE = /-in-build[^/]*$/;
const REVIEW_FILE = /\.review\.ts$/;

function programOf(path: string): number {
  if (BUILD_FILE.test(path)) return 1;
  if (REVIEW_FILE.test(path)) return 3;
  return TEST_FILE.test(path) ? 2 : 0;
}

export function shareOf(files: readonly string[], index: number, total: number): string[] {
  const ordered = [...files].sort((one, other) => programOf(one) - programOf(other));
  const cut = (at: number) => Math.floor((at * ordered.length) / total);
  return ordered.slice(cut(index), cut(index + 1));
}

type List = Record<string, Record<string, { count: number }>>;

export function grownRules(before: List, after: List): string[] {
  const countOf = (list: List, rule: string) =>
    Object.values(list).reduce((sum, rules) => sum + (rules[rule]?.count ?? 0), 0);
  const rules = new Set(Object.values(after).flatMap(Object.keys));
  return [...rules]
    .filter((rule) => countOf(after, rule) > countOf(before, rule))
    .map((rule) => `${rule}: ${countOf(before, rule)} -> ${countOf(after, rule)}`);
}

function filesNamed(name: string, candidates: readonly string[]): string[] {
  if (candidates.includes(name)) return [name];
  const pattern = new Bun.Glob(name);
  return candidates.filter((file) => file.startsWith(`${name}/`) || pattern.match(file));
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

function writeSuppressions(
  files: readonly string[],
  all: readonly string[],
  path: string,
  eslint: typeof lint
): number {
  const before = readFileSync(path, "utf8");
  const listed: List = JSON.parse(before);
  const kept = Object.entries(listed).filter(
    ([file]) => all.includes(file) && !files.includes(file)
  );
  writeFileSync(path, JSON.stringify(Object.fromEntries(kept)));
  const present = files.filter((file) => all.includes(file));
  for (const file of files) {
    if (!present.includes(file))
      console.log(`${file} does not exist, so the list names it no more`);
  }
  const status = present.length === 0 ? 0 : eslint(present, ["--suppress-all"]);
  const written: List = JSON.parse(readFileSync(path, "utf8"));
  const grown = grownRules(listed, written);
  const good = status === 0 && grown.length === 0;
  writeFileSync(path, good ? `${JSON.stringify(written, null, 2)}\n` : before);
  if (grown.length > 0) {
    console.error(`${SUPPRESSIONS} only gets shorter, so it stays as it was. Repair what is new:`);
    for (const rule of grown) console.error(`  ${rule}`);
  }
  return good ? 0 : status || 1;
}

export function main(args: readonly string[], root = ROOT, eslint = lint): number {
  const all = readdirSync(join(root, SOURCES), { recursive: true, withFileTypes: true })
    .filter((entry) => entry.isFile() && /\.tsx?$/.test(entry.name))
    .map((entry) => relative(root, join(entry.parentPath, entry.name)))
    .sort();
  const { values, positionals } = parseArgs({
    args: [...args],
    allowPositionals: true,
    options: { write: { type: "boolean" }, shard: { type: "string", default: "0/1" } },
  });
  const listed: List = JSON.parse(readFileSync(join(root, SUPPRESSIONS), "utf8"));
  const candidates = [...new Set([...all, ...Object.keys(listed)])].sort();
  const named = new Set<string>();
  for (const path of positionals) {
    const name = relative(root, resolve(path));
    const found = filesNamed(name, candidates);
    if (found.length === 0) {
      console.error(`${name}: no file of ${SOURCES} and no entry of ${SUPPRESSIONS}`);
      return 1;
    }
    for (const file of found) named.add(file);
  }
  const [index, total] = values.shard.split("/").map(Number);
  const files = shareOf(positionals.length > 0 ? [...named] : all, index, total);
  if (files.length === 0) {
    console.error(`UNKNOWN: no file of ${SOURCES} to lint`);
    return 1;
  }
  if (values.write) return writeSuppressions(files, all, join(root, SUPPRESSIONS), eslint);
  const present = files.filter((file) => all.includes(file));
  const status = present.length === 0 ? 0 : eslint(present);
  console.log(`ESLint read ${present.length} files.`);
  const gone = Object.keys(listed).filter((path) => index === 0 && !all.includes(path));
  for (const path of gone) console.error(`${SUPPRESSIONS}: ${path} does not exist`);
  if (status === 0 && gone.length === 0) return 0;
  console.error(
    "After a repair, a move or a deletion: bun run lint:eslint --write <file or folder>..."
  );
  return status || 1;
}

if (import.meta.main) process.exit(main(process.argv.slice(2)));
