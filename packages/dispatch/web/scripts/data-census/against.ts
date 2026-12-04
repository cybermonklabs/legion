import { execFileSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

import { type CensusGroup, type CensusResult, kindsForGroup, runCensus } from "./kinds";
import { buildCensusTree, DEFAULT_PACKAGE_DIR } from "./program";

export interface BaselineFile {
  readonly "//": string;
  readonly wire: Readonly<Record<string, number>>;
  readonly reads: Readonly<Record<string, number>>;
}

export interface BaselineDiffEntry {
  readonly kind: string;
  readonly count: number;
  readonly baseline: number;
}

export interface BaselineComparison {
  readonly group: CensusGroup;
  readonly above: readonly BaselineDiffEntry[];
  readonly below: readonly BaselineDiffEntry[];
  readonly passesBaselineFlag: boolean;
  readonly passesStrictRow: boolean;
}

export interface RaisedBaselineEntry {
  readonly kind: string;
  readonly headBaseline: number;
  readonly refValue: number;
}

export interface AgainstComparison {
  readonly group: CensusGroup;
  readonly source: "ref-baseline" | "ref-census";
  readonly raised: readonly RaisedBaselineEntry[];
  readonly refCounts: Readonly<Record<string, number>>;
}

export const BASELINE_REL_PATH = "web/src/api/data-census-baseline.json";

export function baselineFilePath(packageDir = DEFAULT_PACKAGE_DIR): string {
  return join(resolve(packageDir), BASELINE_REL_PATH);
}

export function readBaselineFile(path = baselineFilePath()): BaselineFile {
  const raw = readFileSync(path, "utf8");
  const parsed = JSON.parse(raw) as unknown;
  if (
    parsed === null ||
    typeof parsed !== "object" ||
    typeof (parsed as Record<string, unknown>)["//"] !== "string" ||
    typeof (parsed as Record<string, unknown>).wire !== "object" ||
    (parsed as Record<string, unknown>).wire === null ||
    typeof (parsed as Record<string, unknown>).reads !== "object" ||
    (parsed as Record<string, unknown>).reads === null
  ) {
    throw new Error(`invalid baseline file shape at ${path}`);
  }
  return parsed as BaselineFile;
}

/** Validates that a baseline file holds the exact kinds of both groups and states the
 *  only-goes-down rule in its `//` header. */
export function validateBaselineFile(baseline: BaselineFile): string[] {
  const errors: string[] = [];
  const header = baseline["//"];
  if (!/only goes down/i.test(header)) {
    errors.push('baseline header ("//") must state that a value only goes down');
  }
  for (const group of ["wire", "reads"] as const) {
    const expected = new Set(kindsForGroup(group).map((k) => k.id));
    const table = baseline[group];
    for (const id of expected) {
      if (!(id in table)) {
        errors.push(`baseline.${group} is missing kind "${id}"`);
      } else if (typeof table[id] !== "number" || !Number.isInteger(table[id]) || table[id] < 0) {
        errors.push(`baseline.${group}.${id} must be a non-negative integer`);
      }
    }
    for (const key of Object.keys(table)) {
      if (!expected.has(key)) {
        errors.push(`baseline.${group} has unknown kind "${key}"`);
      }
    }
  }
  return errors;
}

/** Compares a census run's counts for `group` against the baseline file. */
export function compareWithBaseline(
  group: CensusGroup,
  counts: Readonly<Record<string, number>>,
  baseline: BaselineFile
): BaselineComparison {
  const table = baseline[group];
  const above: BaselineDiffEntry[] = [];
  const below: BaselineDiffEntry[] = [];
  for (const kind of kindsForGroup(group)) {
    const count = counts[kind.id] ?? 0;
    const base = table[kind.id];
    if (base === undefined) {
      above.push({ baseline: -1, count, kind: kind.id });
    } else if (count > base) {
      above.push({ baseline: base, count, kind: kind.id });
    } else if (count < base) {
      below.push({ baseline: base, count, kind: kind.id });
    }
  }
  return {
    above,
    below,
    group,
    passesBaselineFlag: above.length === 0,
    passesStrictRow: above.length === 0 && below.length === 0,
  };
}

/**
 * Departure D4: compare each value of the head's baseline file with the same kind's value in the
 * ref's baseline file where the ref has one, else with the census's count at the ref.
 */
export function compareAgainstRef(
  group: CensusGroup,
  headBaseline: BaselineFile,
  refBaseline: BaselineFile | undefined,
  refCounts: Readonly<Record<string, number>>
): AgainstComparison {
  const headTable = headBaseline[group];
  const refTable = refBaseline?.[group];
  const source: AgainstComparison["source"] =
    refTable !== undefined ? "ref-baseline" : "ref-census";
  const raised: RaisedBaselineEntry[] = [];

  for (const kind of kindsForGroup(group)) {
    const headVal = headTable[kind.id] ?? 0;
    const refVal =
      refTable !== undefined && typeof refTable[kind.id] === "number"
        ? refTable[kind.id]
        : (refCounts[kind.id] ?? 0);
    if (headVal > refVal) {
      raised.push({ headBaseline: headVal, kind: kind.id, refValue: refVal });
    }
  }

  return { group, raised, refCounts, source };
}

export interface AgainstRunResult {
  readonly ref: string;
  readonly refCensus: CensusResult;
  readonly comparison: AgainstComparison;
}

/**
 * Checks out `<ref>` with `git archive <ref> | tar -x` under a fresh `mktemp -d` of `$TMPDIR`,
 * runs `bun install --frozen-lockfile` there (whose postinstall generates the API types from that
 * ref's OpenAPI documents), runs the head's census code against that checkout, compares under D4,
 * and removes the checkout by its exact path.
 */
export function runAgainstRef(
  ref: string,
  group: CensusGroup,
  headBaseline: BaselineFile,
  packageDir = DEFAULT_PACKAGE_DIR
): AgainstRunResult {
  const repoRoot = execFileSync("git", ["rev-parse", "--show-toplevel"], {
    cwd: packageDir,
    encoding: "utf8",
  }).trim();
  const baseTmp =
    process.env.TMPDIR && process.env.TMPDIR.length > 0 ? process.env.TMPDIR : tmpdir();
  const checkoutDir = mkdtempSync(join(baseTmp, "data-census-against-"));

  try {
    // Archive `<ref>` into `checkoutDir`.
    execFileSync(
      "sh",
      ["-c", 'git archive --format=tar "$1" | tar -x -C "$2"', "--", ref, checkoutDir],
      { cwd: repoRoot, stdio: ["ignore", "ignore", "pipe"] }
    );

    // Install dependencies and run postinstall (which generates contracts' API types for that ref).
    execFileSync("bun", ["install", "--frozen-lockfile"], {
      cwd: checkoutDir,
      env: { ...process.env, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" },
      stdio: ["ignore", "ignore", "pipe"],
    });

    const refPackageDir = join(checkoutDir, "packages/dispatch");
    const refTree = buildCensusTree(refPackageDir);
    const refCensus = runCensus(refTree, group);

    const refBasePath = baselineFilePath(refPackageDir);
    const refBaseline = existsSync(refBasePath) ? readBaselineFile(refBasePath) : undefined;
    const comparison = compareAgainstRef(group, headBaseline, refBaseline, refCensus.counts);

    return { comparison, ref, refCensus };
  } finally {
    rmSync(checkoutDir, { force: true, recursive: true });
  }
}
