import { spawnSync } from "node:child_process";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { changeBase, touchedFiles } from "./change-base";

const ROOT = resolve(import.meta.dir, "../../../..");
const SOURCES = "packages/dispatch/web/src";
const LIMITS = {
  "lint/complexity/noExcessiveCognitiveComplexity": "function(s) over the complexity limit",
  "lint/style/noExcessiveLinesPerFile": "file(s) over the length limit",
};

export type Finding = { category: string; message: string; location: { path: string } };
type Report = { summary: { changed: number; unchanged: number }; diagnostics: Finding[] };

function overBy({ message }: { message: string }): number {
  const [value, limit] = [...message.matchAll(/\d+/g)].map(Number);
  if (value === undefined || limit === undefined) {
    throw new Error(`Biome's message names no value and limit: ${message}`);
  }
  return value - limit;
}

export function breaches(findings: readonly Finding[]): string[] {
  return Object.entries(LIMITS).flatMap(([category, limit]) => {
    const sideOf = (side: string) =>
      findings
        .filter((found) => found.category === category && found.location.path.startsWith(side))
        .map((found) => ({ path: found.location.path.slice(side.length), message: found.message }));
    const [before, after] = [sideOf("base/"), sideOf("head/")];
    const totalOver = (found: typeof after) => found.reduce((sum, one) => sum + overBy(one), 0);
    if (after.length <= before.length || totalOver(after) <= totalOver(before)) return [];
    const grown = after.filter(
      ({ path }) =>
        after.filter((found) => found.path === path).length >
        before.filter((found) => found.path === path).length
    );
    return [
      `the changed files hold ${after.length} ${limit}, and held ${before.length}:`,
      ...grown.map(({ path, message }) => `  ${path}: ${message}`),
    ];
  });
}

function run(command: string, args: readonly string[], cwd: string): string {
  const { error, status, stdout, stderr } = spawnSync(command, args, {
    cwd,
    encoding: "utf8",
    maxBuffer: 1 << 30,
  });
  if (error || (status !== 0 && stdout === "")) {
    throw new Error(`${command} ${args[0]} exited ${status}: ${error?.message ?? stderr}`);
  }
  return stdout;
}

function baseTree(work: string): string | undefined {
  const base = changeBase("TREE_BASE_STATE");
  if (base !== undefined) return base.files;
  const commit = run("git", ["merge-base", "HEAD", "origin/main"], ROOT).trim();
  const archive = join(work, "base.tar");
  run("git", ["archive", `--output=${archive}`, commit, SOURCES], ROOT);
  const tree = join(work, "tree");
  mkdirSync(tree);
  run("tar", ["-xf", archive, "-C", tree], ROOT);
  return tree;
}

function main(work: string): number {
  const base = baseTree(work);
  if (base === undefined) {
    console.log("check:limits: no change base, so nothing to compare");
    return 0;
  }
  const touched = [...touchedFiles(ROOT, base, [SOURCES])].filter((path) =>
    /(?<!\.generated)\.tsx?$/.test(path)
  );
  const both = join(work, "both");
  let copied = 0;
  for (const [side, tree] of [
    ["base", base],
    ["head", ROOT],
  ]) {
    mkdirSync(join(both, side), { recursive: true });
    for (const path of touched.filter((file) => existsSync(join(tree, file)))) {
      mkdirSync(join(both, side, dirname(path)), { recursive: true });
      copyFileSync(join(tree, path), join(both, side, path));
      copied += 1;
    }
  }
  console.log(`check:limits: the change touches ${touched.length} files of ${SOURCES}`);
  if (copied === 0) return 0;
  copyFileSync(join(ROOT, "packages/dispatch/biome.limits.jsonc"), join(both, "biome.jsonc"));
  const biome = join(ROOT, "packages/dispatch/node_modules/.bin/biome");
  const options = [
    "lint",
    "--reporter=json",
    "--max-diagnostics=none",
    "--colors=off",
    "base",
    "head",
  ];
  const report: Report = JSON.parse(run(biome, options, both));
  const read = report.summary.changed + report.summary.unchanged;
  if (read !== copied) {
    console.error(`check:limits: UNKNOWN: Biome read ${read} of ${copied} files`);
    return 2;
  }
  const found = breaches(report.diagnostics);
  for (const line of found) console.error(`check:limits: ${line}`);
  return found.length > 0 ? 1 : 0;
}

if (import.meta.main) {
  const work = mkdtempSync(join(tmpdir(), "check-limits-"));
  try {
    process.exitCode = main(work);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
}
