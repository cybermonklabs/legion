// check:limits holds the size limits of the Dispatch web app to a list that only gets shorter.
//
//   biome.limits.jsonc                  the limits (Biome 2.5.15): cognitive complexity 15 and 60
//                                       lines per function, outside tests; 400 lines per file,
//                                       1,000 for a test file
//   lint/biome-limits/dispatch-web.json each file over a limit at adoption: per rule, the count of
//                                       findings, and for a file's length its ceiling in lines
//
// It fails on a finding in a file and rule that the list does not hold, on a count above the
// listed count, on a file longer than its ceiling, on a listed count above today's (lower it: the
// finding is gone), on a suppression comment of a limit, and on a rule whose total is above the
// list's total at the change base. Run it from anywhere:
//
//   bun packages/dispatch/web/scripts/check-limits.ts           check
//   bun packages/dispatch/web/scripts/check-limits.ts --write   rewrite the list from the findings
import { spawnSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

export const ROOT_DIR = "packages/dispatch/web/src";
export const LIST = "lint/biome-limits/dispatch-web.json";
export const FILE_LENGTH = "style/noExcessiveLinesPerFile";
export const LIMITS = new Set([
  "complexity/noExcessiveCognitiveComplexity",
  "complexity/noExcessiveLinesPerFunction",
  FILE_LENGTH,
]);
// A suppression of a limit, or of the whole linter or a whole group that holds one.
const SUPPRESSION =
  /biome-ignore(?:-all|-start)?\s+lint(?:\/(?:complexity|style)(?:\/(noExcessiveCognitiveComplexity|noExcessiveLinesPerFunction|noExcessiveLinesPerFile))?)?(?=[\s:(]|$)/gm;

export type Finding = { count: number; lines?: number };
export type List = Record<string, Record<string, Finding>>;
type Diagnostic = { category: string; message: string; location: { path: string } };

// The findings of Biome's JSON report, by path and rule: a count, and for a file's length the
// line count that Biome prints.
export function findings(diagnostics: Diagnostic[]): List {
  const out: List = {};
  for (const d of diagnostics) {
    const rule = d.category.replace(/^lint\//, "");
    if (!LIMITS.has(rule)) continue;
    const byRule = out[d.location.path] ?? {};
    out[d.location.path] = byRule;
    const f = byRule[rule] ?? { count: 0 };
    byRule[rule] = f;
    f.count += 1;
    if (rule === FILE_LENGTH) {
      const lines = /too many lines \((\d+)\)/.exec(d.message)?.[1];
      if (lines === undefined) throw new Error(`no line count in "${d.message}"`);
      f.lines = Number(lines);
    }
  }
  return out;
}

const entries = (list: List): [string, string, Finding][] =>
  Object.keys(list)
    .sort()
    .flatMap((path) =>
      Object.keys(list[path] ?? {})
        .sort()
        .map((rule): [string, string, Finding] => [path, rule, list[path]?.[rule] ?? { count: 0 }])
    );

function totals(list: List): Map<string, { count: number; lines: number }> {
  const out = new Map<string, { count: number; lines: number }>();
  for (const [, rule, f] of entries(list)) {
    const t = out.get(rule) ?? { count: 0, lines: 0 };
    out.set(rule, { count: t.count + f.count, lines: t.lines + (f.lines ?? 0) });
  }
  return out;
}

export type Result = { problems: string[]; report: string[] };

// Compares today's findings with the list, and the list with the list at the change base (no
// rule's total count, or total of file ceilings, may grow; no listed file's count or ceiling may
// grow). base is undefined where the run has no base or the base holds no list.
export function compare(found: List, listed: List, base: List | undefined): Result {
  const problems: string[] = [];
  for (const [path, rule, f] of entries(found)) {
    const l = listed[path]?.[rule];
    if (l === undefined) {
      problems.push(`new ${rule}: ${path} (${f.lines ?? f.count}${f.lines ? " lines" : ""})`);
    } else if (f.count > l.count) {
      problems.push(`${rule}: ${path} has ${f.count} findings, ${l.count} listed`);
    } else if (f.lines !== undefined && f.lines > (l.lines ?? 0)) {
      problems.push(`${rule}: ${path} has ${f.lines} lines, above its ceiling of ${l.lines}`);
    }
  }
  for (const [path, rule, l] of entries(listed)) {
    const f = found[path]?.[rule];
    if (f === undefined || f.count < l.count) {
      problems.push(
        `stale entry in ${LIST}: ${path} ${rule} lists ${l.count}, today ${f?.count ?? 0}; lower it, or run with --write`
      );
    }
    const b = base?.[path]?.[rule];
    if (b !== undefined && (l.count > b.count || (l.lines ?? 0) > (b.lines ?? 0))) {
      problems.push(`${LIST}: ${path} ${rule} lists more than at the change base`);
    }
  }
  const report: string[] = [];
  const now = totals(listed);
  const then = base === undefined ? undefined : totals(base);
  for (const rule of [...LIMITS].sort()) {
    const n = now.get(rule) ?? { count: 0, lines: 0 };
    const b = then?.get(rule) ?? { count: 0, lines: 0 };
    const lines = rule === FILE_LENGTH ? ` (${n.lines} lines of ceilings)` : "";
    report.push(
      `${rule}: ${n.count} listed${lines}${then ? `, ${b.count} at the change base` : ""}`
    );
    if (then && (n.count > b.count || n.lines > b.lines)) {
      problems.push(
        `${LIST}: ${rule} lists more than at the change base; the list only gets shorter`
      );
    }
  }
  return { problems, report };
}

// Each suppression comment of a limit in the files under dir: a suppression hides a finding from
// the list, so none is allowed.
export function suppressions(root: string, dir: string): string[] {
  const out: string[] = [];
  const walk = (rel: string): void => {
    for (const name of readdirSync(join(root, rel)).sort()) {
      const path = `${rel}/${name}`;
      if (statSync(join(root, path)).isDirectory()) {
        walk(path);
      } else if (/\.(ts|tsx)$/.test(name)) {
        for (const m of readFileSync(join(root, path), "utf8").matchAll(SUPPRESSION)) {
          out.push(`${path}: "${m[0]}"`);
        }
      }
    }
  };
  walk(dir);
  return out;
}

const sortList = (list: List): List =>
  Object.fromEntries(
    Object.keys(list)
      .sort()
      .map((path) => [
        path,
        Object.fromEntries(
          Object.keys(list[path] ?? {})
            .sort()
            .map((rule) => [rule, list[path]?.[rule]])
        ),
      ])
  );

// The list at the change base, from the change_base repository whose state file CHANGE_BASE_STATE
// names as a runfiles path (bazel/change_base.bzl); undefined where the base holds none.
function baseList(): { note: string; list?: List } {
  const named = process.env.CHANGE_BASE_STATE;
  if (!named) {
    return { note: "no change base named (CHANGE_BASE_STATE unset): no shrink-only comparison" };
  }
  const statePath = join(process.env.TEST_SRCDIR ?? "", named);
  const state = readFileSync(statePath, "utf8").trim();
  if (state !== "base") {
    if (process.env.LEGION_BASE_REQUIRED === "1") {
      throw new Error(`the change base's state is ${state}, and LEGION_BASE_REQUIRED=1`);
    }
    return { note: `the change base's state is ${state}: no shrink-only comparison` };
  }
  const at = join(dirname(statePath), "files", LIST);
  if (!existsSync(at)) return { note: `the change base holds no ${LIST}` };
  return {
    note: "compared with the list at the change base",
    list: JSON.parse(readFileSync(at, "utf8")),
  };
}

function main(): number {
  const root = join(import.meta.dir, "..", "..", "..", "..");
  const run = spawnSync(
    join(root, "node_modules", "@biomejs", "biome", "bin", "biome"),
    [
      "lint",
      "--config-path=biome.limits.jsonc",
      "--reporter=json",
      "--max-diagnostics=none",
      "--colors=off",
      ROOT_DIR,
    ],
    { cwd: root, encoding: "utf8", maxBuffer: 1 << 30 }
  );
  // Biome exits 1 on any finding; only its report tells a run that could not read the tree.
  if (run.error || !run.stdout.startsWith("{")) {
    throw new Error(`biome did not finish: ${run.error?.message ?? run.stderr}`);
  }
  const report = JSON.parse(run.stdout) as {
    summary: { changed: number; unchanged: number };
    diagnostics: Diagnostic[];
  };
  const read = report.summary.changed + report.summary.unchanged;
  // A lint of a tree it could not read reads as clean; a floor makes that fail.
  if (read < 1000) {
    console.log(`check:limits: UNKNOWN: biome read ${read} files`);
    return 2;
  }
  const found = findings(report.diagnostics);
  const listPath = join(root, LIST);
  if (process.argv.includes("--write")) {
    writeFileSync(listPath, `${JSON.stringify(sortList(found), null, 2)}\n`);
    console.log(`check:limits: wrote ${entries(found).length} entries to ${LIST}`);
    return 0;
  }
  const listed: List = existsSync(listPath) ? JSON.parse(readFileSync(listPath, "utf8")) : {};
  const base = baseList();
  const { problems, report: lines } = compare(found, listed, base.list);
  for (const s of suppressions(root, ROOT_DIR)) {
    problems.push(`a suppression of a limit: ${s}`);
  }
  console.log(`check:limits: biome read ${read} files`);
  for (const line of lines) console.log(`  ${line}`);
  console.log(`check:limits: ${base.note}`);
  for (const p of problems) console.log(`check:limits: ${p}`);
  if (problems.length > 0) {
    console.log(
      `check:limits: ${problems.length} problem(s). Split the function or the file; the list only gets shorter.`
    );
    return 1;
  }
  console.log("check:limits: clean");
  return 0;
}

if (import.meta.main) {
  try {
    process.exitCode = main();
  } catch (error) {
    console.error(`check:limits: cannot check: ${error instanceof Error ? error.message : error}`);
    process.exitCode = 2;
  }
}
