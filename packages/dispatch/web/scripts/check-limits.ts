// check:limits holds the size limits of the Dispatch web app to a list that only gets shorter.
//
//   biome.limits.jsonc                  the limits (Biome 2.5.15): cognitive complexity 15 and 60
//                                       lines per function, outside tests; 400 lines per file,
//                                       1,000 for a test file
//   lint/biome-limits/dispatch-web.json each file over a limit: per rule, the count of findings,
//                                       and for a file's length its ceiling in lines
//
// In each file the change touches, it fails on a finding that the list does not hold, on a count
// above the listed count, on a file longer than its ceiling, on a listed count above today's
// (lower it: the finding is gone), and on a suppression comment of a limit (a finding that a lint
// of a copy with each "biome-ignore" renamed reports and the real lint does not). The files the change
// touches may not list more than at the change base, in a file or in a rule's total. A file the
// change does not touch is the same as on main, so a difference there is drift on main: the check
// reports it, and the list may record today's value for it. A run with no base tree (a local run)
// checks every file. Run it from anywhere:
//
//   bun packages/dispatch/web/scripts/check-limits.ts           check (a local run checks every file)
//   bun packages/dispatch/web/scripts/check-limits.ts --write   rewrite the list from the findings
import { spawnSync } from "node:child_process";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { changeBase, touchedFiles } from "./change-base";

export const ROOT_DIR = "packages/dispatch/web/src";
export const LIST = "lint/biome-limits/dispatch-web.json";
export const FILE_LENGTH = "style/noExcessiveLinesPerFile";
export const LIMITS = new Set([
  "complexity/noExcessiveCognitiveComplexity",
  "complexity/noExcessiveLinesPerFunction",
  FILE_LENGTH,
]);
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

// The diagnostics that are not a finding of a limit and that say Biome did not lint a file (a
// parse error, a file it skipped). suppressions/unused is a suppression of a rule this
// configuration leaves off.
export function unlinted(diagnostics: Diagnostic[]): string[] {
  return diagnostics
    .filter(
      (d) => !LIMITS.has(d.category.replace(/^lint\//, "")) && d.category !== "suppressions/unused"
    )
    .map((d) => `${d.location.path}: ${d.category}: ${d.message}`);
}

const isCount = (n: unknown): n is number => Number.isSafeInteger(n) && (n as number) > 0;

// The list in a file, each count and each ceiling a positive whole number.
export function parseList(text: string, at: string): List {
  const value: unknown = JSON.parse(text);
  const bad = (why: string): never => {
    throw new Error(`${at}: ${why}`);
  };
  if (typeof value !== "object" || value === null || Array.isArray(value)) bad("not an object");
  for (const [path, byRule] of Object.entries(value as object)) {
    if (typeof byRule !== "object" || byRule === null) bad(`${path}: not an object`);
    for (const [rule, f] of Object.entries(byRule as object)) {
      if (!LIMITS.has(rule)) bad(`${path}: ${rule} is not a limit`);
      if (!isCount(f?.count)) bad(`${path} ${rule}: count is not a positive whole number`);
      if (
        (rule === FILE_LENGTH) !== isCount(f?.lines) ||
        (rule !== FILE_LENGTH && f?.lines !== undefined)
      ) {
        bad(`${path} ${rule}: lines must be a positive whole number for ${FILE_LENGTH} alone`);
      }
    }
  }
  return value as List;
}

const entries = (list: List): [string, string, Finding][] =>
  Object.keys(list)
    .sort()
    .flatMap((path) =>
      Object.keys(list[path] ?? {})
        .sort()
        .map((rule): [string, string, Finding] => [path, rule, list[path]?.[rule] ?? { count: 0 }])
    );

function totals(
  list: List,
  keep: (path: string) => boolean
): Map<string, { count: number; lines: number }> {
  const out = new Map<string, { count: number; lines: number }>();
  for (const [path, rule, f] of entries(list)) {
    if (!keep(path)) continue;
    const t = out.get(rule) ?? { count: 0, lines: 0 };
    out.set(rule, { count: t.count + f.count, lines: t.lines + (f.lines ?? 0) });
  }
  return out;
}

export type Result = { problems: string[]; drift: string[]; report: string[] };

// Compares today's findings with the list, and the list with the list at the change base. touched
// holds the files the change touches; undefined means every file (no base tree). base is
// undefined where the run has no base or the base holds no list.
export function compare(
  found: List,
  listed: List,
  base: List | undefined,
  touched?: Set<string>
): Result {
  const isTouched = (path: string): boolean => touched === undefined || touched.has(path);
  const problems: string[] = [];
  const drift: string[] = [];
  const keys = new Map<string, [string, string]>();
  for (const [path, rule] of [...entries(found), ...entries(listed)])
    keys.set(`${path}\0${rule}`, [path, rule]);
  for (const [path, rule] of [...keys.values()].sort()) {
    const f = found[path]?.[rule];
    const l = listed[path]?.[rule];
    const out = isTouched(path) ? problems : drift;
    if (f !== undefined && l === undefined) {
      out.push(`new ${rule}: ${path} (${f.lines === undefined ? f.count : `${f.lines} lines`})`);
    } else if (f !== undefined && l !== undefined && f.count > l.count) {
      out.push(`${rule}: ${path} has ${f.count} findings, ${l.count} listed`);
    } else if (f?.lines !== undefined && f.lines > (l?.lines ?? 0)) {
      out.push(`${rule}: ${path} has ${f.lines} lines, above its ceiling of ${l?.lines}`);
    }
    if (l !== undefined && (f?.count ?? 0) < l.count) {
      out.push(
        `stale entry in ${LIST}: ${path} ${rule} lists ${l.count}, today ${f?.count ?? 0}; lower it, or run with --write`
      );
    }
  }
  const report: string[] = [];
  if (base !== undefined) {
    for (const [path, rule, l] of entries(listed)) {
      const b = base[path]?.[rule];
      const f = found[path]?.[rule];
      if (isTouched(path)) {
        if (b !== undefined && (l.count > b.count || (l.lines ?? 0) > (b.lines ?? 0))) {
          problems.push(`${LIST}: ${path} ${rule} lists more than at the change base`);
        }
      } else if (
        l.count > Math.max(b?.count ?? 0, f?.count ?? 0) ||
        (l.lines ?? 0) > Math.max(b?.lines ?? 0, f?.lines ?? 0)
      ) {
        problems.push(
          `${LIST}: ${path} ${rule}, a file this change does not touch, lists more than main holds`
        );
      }
    }
    const now = totals(listed, isTouched);
    const then = totals(base, isTouched);
    for (const rule of [...LIMITS].sort()) {
      const n = now.get(rule) ?? { count: 0, lines: 0 };
      const b = then.get(rule) ?? { count: 0, lines: 0 };
      if (n.count > b.count || n.lines > b.lines) {
        problems.push(
          `${LIST}: ${rule} lists more for the files this change touches than at the change base; the list only gets shorter`
        );
      }
    }
  }
  const all = totals(listed, () => true);
  for (const rule of [...LIMITS].sort()) {
    const n = all.get(rule) ?? { count: 0, lines: 0 };
    report.push(
      `${rule}: ${n.count} listed${rule === FILE_LENGTH ? ` (${n.lines} lines of ceilings)` : ""}`
    );
  }
  return { problems, drift, report };
}

// Each limit finding that a suppression comment hides: a finding of the files linted with every
// "biome-ignore" renamed (unsuppressed) that the real lint (found) does not report. Biome itself
// reads the comments, so each comment form it obeys counts, and a string that holds the words
// does not.
export function hiddenFindings(found: List, unsuppressed: List): string[] {
  const out: string[] = [];
  for (const [path, rule, u] of entries(unsuppressed)) {
    const f = found[path]?.[rule];
    if (f === undefined || u.count > f.count)
      out.push(`a suppression comment hides ${rule} in ${path}`);
  }
  return out;
}

type Report = {
  summary: { changed: number; unchanged: number; skipped: number };
  diagnostics: Diagnostic[];
};

function lint(biome: string, cwd: string): Report {
  const run = spawnSync(
    biome,
    [
      "lint",
      "--config-path=biome.limits.jsonc",
      "--reporter=json",
      "--max-diagnostics=none",
      "--colors=off",
      ROOT_DIR,
    ],
    { cwd, encoding: "utf8", maxBuffer: 1 << 30 }
  );
  // Biome exits 1 on any finding; only its report tells a run that could not read the tree.
  if (run.error || !run.stdout.startsWith("{")) {
    throw new Error(`biome did not finish: ${run.error?.message ?? run.stderr}`);
  }
  return JSON.parse(run.stdout) as Report;
}

function sourceFiles(root: string, dir: string, out: string[]): string[] {
  for (const name of readdirSync(join(root, dir)).sort()) {
    const path = `${dir}/${name}`;
    if (statSync(join(root, path)).isDirectory()) sourceFiles(root, path, out);
    else if (/\.(ts|tsx)$/.test(name)) out.push(path);
  }
  return out;
}

// The findings of the files at paths with every "biome-ignore" renamed to "biome-ignorX", which
// keeps each line's length, in a copy under a temporary directory.
function lintUnsuppressed(biome: string, root: string, paths: string[]): List {
  if (paths.length === 0) return {};
  const dir = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "check-limits-"));
  try {
    copyFileSync(join(root, "biome.limits.jsonc"), join(dir, "biome.limits.jsonc"));
    for (const path of paths) {
      mkdirSync(join(dir, dirname(path)), { recursive: true });
      const text = readFileSync(join(root, path), "utf8");
      writeFileSync(join(dir, path), text.replaceAll("biome-ignore", "biome-ignorX"));
    }
    return findings(lint(biome, dir).diagnostics);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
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

function main(): number {
  const root = join(import.meta.dir, "..", "..", "..", "..");
  const biome = join(root, "node_modules", "@biomejs", "biome", "bin", "biome");
  const report = lint(biome, root);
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
  const listed = existsSync(listPath) ? parseList(readFileSync(listPath, "utf8"), LIST) : {};
  const listBase = changeBase("CHANGE_BASE_STATE");
  const treeBase = changeBase("TREE_BASE_STATE");
  const baseListPath = listBase?.files === undefined ? undefined : join(listBase.files, LIST);
  const base =
    baseListPath !== undefined && existsSync(baseListPath)
      ? parseList(readFileSync(baseListPath, "utf8"), `the change base's ${LIST}`)
      : undefined;
  // Under a base tree, only the files the change touches must match the list.
  const touched =
    treeBase?.files === undefined ? undefined : touchedFiles(root, treeBase.files, [ROOT_DIR]);
  const { problems, drift, report: lines } = compare(found, listed, base, touched);
  // A suppression of a limit in a file the change touches (in every file, with no base tree).
  const scan =
    touched === undefined
      ? sourceFiles(root, ROOT_DIR, [])
      : [...touched]
          .filter((path) => /\.(ts|tsx)$/.test(path) && existsSync(join(root, path)))
          .sort();
  problems.push(...hiddenFindings(found, lintUnsuppressed(biome, root, scan)));
  if (report.summary.skipped > 0) problems.push(`biome skipped ${report.summary.skipped} file(s)`);
  for (const u of unlinted(report.diagnostics)) problems.push(`biome did not lint ${u}`);
  console.log(`check:limits: biome read ${read} files`);
  for (const line of lines) console.log(`  ${line}`);
  console.log(
    `check:limits: ${
      touched === undefined
        ? "no base tree: every file checked"
        : `this change touches ${touched.size} file(s) under ${ROOT_DIR}`
    }; ${
      base === undefined
        ? `no list at a change base (state ${listBase?.state ?? "unset"}): no shrink-only comparison`
        : "compared with the list at the change base"
    }`
  );
  if (drift.length > 0) {
    console.log(
      `check:limits: ${drift.length} difference(s) in files this change does not touch, from main (drift); --write records them:`
    );
    for (const d of drift.slice(0, 20)) console.log(`  ${d}`);
  }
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
