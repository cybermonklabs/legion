import { readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { parseArgs } from "node:util";
import * as ts from "typescript";

import { stripComments } from "../../web/src/__tests__/strip-comments";

const usage =
  "usage: bun e2e/tools/check-slow-rows.ts <report.json> [--slow-ms <n>] [--dir <e2e>] [--seed-cost <json>]\n" +
  "  <report.json>  a Playwright JSON report (--reporter=json, PLAYWRIGHT_JSON_OUTPUT_NAME)\n" +
  "  --slow-ms      the threshold a row carries a marker for (default 2000)\n" +
  "  --dir          the directory whose *.e2e.ts hold the markers (default e2e)\n" +
  "  --seed-cost    lane-cost.ts --requests <dir> --json output for the same run";

const markerPattern = /^\s*\/\/\s*SLOW\(>=2s\):\s*(?<reason>.+?)\s*$/u;
const describePattern = /^\s*test\.describe[.(]/u;
const testPattern = /^\s*test[.(]/u;
const titlePattern = /^\s*test(?:\.[A-Za-z]+)*\(\s*(?<title>"(?:[^"\\]|\\.)*")/u;
const aliasPattern = /^\s*const\s+(?<name>\w+)\s*=\s*(?:test\.extend|stubbed)\s*[<(]/u;
const seedLimitMs = 2000;
const calleePattern = /^\s*(?<name>\w+)[.(]/u;
const pushImportPattern = /^\s*import\s*\{([^}]+)\}\s*from\s*["']\.\/push-rig["']/gmu;
const pushBindingPattern = /^\s*pushTest(?:\s+as\s+(?<name>\w+))?\s*$/u;

export interface Row {
  readonly project: string;
  readonly file: string;
  readonly line: number;
  readonly title: string;
  readonly ms: number;
}

export interface Marker {
  readonly file: string;
  readonly line: number;
  readonly reason: string;
  readonly target: number;
  readonly targetEnd: number;
  readonly kind: "test" | "describe";
  readonly title?: string;
}

export interface Verdict {
  readonly rowsRun: number;
  readonly rowsSlow: number;
  readonly markersFound: number;
  readonly markersUsed: number;
  readonly markersInBand: number;
  readonly unmarked: readonly Row[];
  readonly stale: readonly Marker[];
  readonly notRun: readonly Marker[];
}

interface ReportSuite {
  readonly specs?: readonly ReportSpec[];
  readonly suites?: readonly ReportSuite[];
}

interface ReportSpec {
  readonly file?: string;
  readonly line?: number;
  readonly title?: string;
  readonly tests?: readonly ReportTest[];
}

interface ReportTest {
  readonly projectName?: string;
  readonly results?: readonly { readonly duration?: number; readonly status?: string }[];
}

export function reportRows(report: { readonly suites?: readonly ReportSuite[] }): readonly Row[] {
  const rows: Row[] = [];
  const walk = (suite: ReportSuite): void => {
    for (const spec of suite.specs ?? []) {
      for (const test of spec.tests ?? []) {
        const last = test.results?.at(-1);
        if (last === undefined || last.status === "skipped") continue;
        rows.push({
          file: spec.file ?? "",
          line: spec.line ?? 0,
          ms: last.duration ?? 0,
          project: test.projectName ?? "",
          title: spec.title ?? "",
        });
      }
    }
    for (const child of suite.suites ?? []) walk(child);
  };
  for (const suite of report.suites ?? []) walk(suite);
  return rows;
}

function blockEnd(source: ts.SourceFile, start: number): number | undefined {
  const visit = (node: ts.Node): number | undefined => {
    if (start < node.pos || start >= node.end) return undefined;
    if (ts.isCallExpression(node) && node.getStart(source) === start) {
      return source.getLineAndCharacterOfPosition(node.getEnd() - 1).line + 1;
    }
    return ts.forEachChild(node, visit);
  };
  return visit(source);
}

function asTestCall(line: string, aliases: ReadonlySet<string>): string {
  const name = calleePattern.exec(line)?.groups?.name;
  return name !== undefined && aliases.has(name) ? line.replace(name, "test") : line;
}

export function markersIn(file: string, source: string): readonly Marker[] {
  const lines = source.split("\n");
  if (!lines.some((line) => markerPattern.test(line))) return [];
  const stripped = stripComments(source, file);
  const code = stripped.split("\n");
  const parsed = ts.createSourceFile(file, source, {
    jsDocParsingMode: ts.JSDocParsingMode.ParseNone,
    languageVersion: ts.ScriptTarget.Latest,
  });
  const aliases = new Set(code.flatMap((line) => aliasPattern.exec(line)?.groups?.name ?? []));
  for (const [, bindings] of stripped.matchAll(pushImportPattern)) {
    for (const binding of bindings.split(",")) {
      const imported = pushBindingPattern.exec(binding);
      if (imported !== null) aliases.add(imported.groups?.name ?? "pushTest");
    }
  }
  const markers: Marker[] = [];
  for (let index = 0; index < lines.length; index += 1) {
    const reason = markerPattern.exec(lines[index])?.groups?.reason;
    if (reason === undefined || code[index].trim() !== "") continue;
    let next = index + 1;
    while (next < code.length && code[next].trim() === "") next += 1;
    if (next >= code.length) continue;
    const call = asTestCall(code[next], aliases);
    if (describePattern.test(call)) {
      const end = blockEnd(
        parsed,
        parsed.getPositionOfLineAndCharacter(next, code[next].search(/\S/u))
      );
      if (end === undefined) continue;
      markers.push({
        file,
        kind: "describe",
        line: index + 1,
        reason,
        target: next + 1,
        targetEnd: end,
      });
      continue;
    }
    if (testPattern.test(call)) {
      const title = titlePattern.exec(call)?.groups?.title;
      markers.push({
        file,
        kind: "test",
        line: index + 1,
        reason,
        target: next + 1,
        targetEnd: next + 1,
        ...(title === undefined ? {} : { title: JSON.parse(title) as string }),
      });
    }
  }
  return markers;
}

function covers(marker: Marker, row: Row): boolean {
  if (basename(marker.file) !== basename(row.file)) return false;
  if (row.line > 0) return row.line >= marker.target && row.line <= marker.targetEnd;
  return marker.title !== undefined && marker.title === row.title;
}

export const STALE_BAND_SHARE = 0.75;

export function judge(rows: readonly Row[], markers: readonly Marker[], slowMs: number): Verdict {
  const ran = new Set(rows.map((row) => basename(row.file)));
  const slow = rows.filter((row) => row.ms >= slowMs);
  const nearlySlow = rows.filter((row) => row.ms >= slowMs * STALE_BAND_SHARE);
  const unmarked = slow.filter((row) => !markers.some((marker) => covers(marker, row)));
  const overBar = markers.filter((marker) => slow.some((row) => covers(marker, row)));
  const earned = markers.filter((marker) => nearlySlow.some((row) => covers(marker, row)));
  const judged = markers.filter((marker) => ran.has(basename(marker.file)));
  return {
    markersFound: markers.length,
    markersInBand: earned.length - overBar.length,
    markersUsed: earned.length,
    notRun: markers.filter((marker) => !ran.has(basename(marker.file))),
    rowsRun: rows.length,
    rowsSlow: slow.length,
    stale: judged.filter((marker) => !earned.includes(marker)),
    unmarked,
  };
}

interface SeedAttempt {
  readonly identity: string;
  readonly retry: number;
  readonly seedPhaseMs: number;
  readonly blockState: boolean;
}

function readSeedAttempts(path: string): readonly SeedAttempt[] {
  const { seed } = JSON.parse(readFileSync(path, "utf8")) as {
    seed?: { attempts?: SeedAttempt[] };
  };
  const attempts = seed?.attempts;
  if (
    !Array.isArray(attempts) ||
    attempts.length === 0 ||
    attempts.some(
      (attempt) =>
        typeof attempt?.identity !== "string" ||
        !Number.isFinite(attempt.retry) ||
        !Number.isFinite(attempt.seedPhaseMs) ||
        typeof attempt.blockState !== "boolean"
    )
  ) {
    throw new Error(`${path} has no seed-phase evidence with blockState steps`);
  }
  return attempts;
}

function readArguments(): { report: string; slowMs: number; dir: string; seedCost?: string } {
  try {
    const { positionals, values } = parseArgs({
      allowPositionals: true,
      options: {
        dir: { type: "string" },
        "seed-cost": { type: "string" },
        "slow-ms": { type: "string" },
      },
      strict: true,
    });
    const slowMs = Number(values["slow-ms"] ?? 2000);
    const dir = values.dir ?? "e2e";
    if (positionals.length !== 1 || !Number.isFinite(slowMs) || slowMs <= 0 || dir === "") {
      throw new Error(usage);
    }
    return { dir, report: positionals[0], seedCost: values["seed-cost"], slowMs };
  } catch {
    console.error(usage);
    process.exit(2);
  }
}

if (import.meta.main) {
  const { dir, report, seedCost, slowMs } = readArguments();
  const rows = reportRows(JSON.parse(readFileSync(report, "utf8")));
  const markers = readdirSync(dir)
    .filter((name) => name.endsWith(".e2e.ts"))
    .sort()
    .flatMap((name) => markersIn(name, readFileSync(join(dir, name), "utf8")));
  const verdict = judge(rows, markers, slowMs);
  let slowSeeds: readonly SeedAttempt[] = [];
  if (seedCost !== undefined) {
    try {
      slowSeeds = readSeedAttempts(seedCost).filter(
        ({ blockState, seedPhaseMs }) => !blockState && seedPhaseMs > seedLimitMs
      );
    } catch (error) {
      console.error(error instanceof Error ? error.message : error);
      process.exit(2);
    }
  }
  if (slowSeeds.length > 0) {
    console.error(`rows over ${seedLimitMs} ms of seeding without blockState:`);
    for (const { identity, retry, seedPhaseMs } of slowSeeds) {
      console.error(`  ${identity} (attempt ${retry + 1}, ${seedPhaseMs} ms)`);
    }
  }

  if (verdict.unmarked.length > 0) {
    console.error(`rows at or above ${slowMs} ms with no // SLOW(>=2s) comment:`);
    for (const row of [...verdict.unmarked].sort((a, b) => b.ms - a.ms)) {
      console.error(`  ${row.project} ${row.file}:${row.line} ${row.title} (${row.ms} ms)`);
    }
  }
  if (verdict.stale.length > 0) {
    const band = Math.round(slowMs * STALE_BAND_SHARE);
    console.error(`// SLOW(>=2s) comments whose every row came in under ${band} ms:`);
    for (const marker of verdict.stale) {
      console.error(`  ${marker.file}:${marker.line} ${marker.reason}`);
    }
  }
  console.error(
    `rows run ${verdict.rowsRun}, rows >= ${slowMs} ms ${verdict.rowsSlow}, ` +
      `markers found ${verdict.markersFound} (${verdict.notRun.length} in files this report did ` +
      `not run), markers earned ${verdict.markersUsed} (${verdict.markersInBand} by a row inside ` +
      `the band below ${slowMs} ms rather than at or over it)`
  );
  if (verdict.unmarked.length > 0 || verdict.stale.length > 0 || slowSeeds.length > 0)
    process.exit(1);
}
