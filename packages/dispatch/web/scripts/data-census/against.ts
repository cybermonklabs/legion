import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { setImmediate as yieldToEventLoop } from "node:timers/promises";

import { armsStopListener } from "../../../scripts/signal-ignores";
import { withoutGitVariables } from "../census/git";
import { type CensusGroup, type CensusResult, kindsForGroup, runCensus } from "./kinds";
import { buildCensusTree, DEFAULT_PACKAGE_DIR, readTextFile } from "./program";

export interface BaselineFile {
  readonly "//": string;
  readonly wire: Readonly<Record<string, number>>;
  readonly reads: Readonly<Record<string, number>>;
}

export interface BaselineDiffEntry {
  readonly kind: string;
  readonly count: number;
  /** The kind's value in the baseline file, or undefined when the file has no value for it. */
  readonly baseline: number | undefined;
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
}

const BASELINE_REL_PATH = "web/src/api/data-census-baseline.json";

export function baselineFilePath(packageDir = DEFAULT_PACKAGE_DIR): string {
  return join(resolve(packageDir), BASELINE_REL_PATH);
}

export function readBaselineFile(path = baselineFilePath()): BaselineFile {
  return parseBaselineFile(readFileSync(path, "utf8"), path);
}

function parseBaselineFile(raw: string, path: string): BaselineFile {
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

/** Compares a census run's counts for `group` against the baseline file. A kind the file has no
 *  value for is above its baseline, whatever its count. */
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
    if (base === undefined || count > base) {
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
 * Compares each value of the head's baseline file with the same kind's value in the ref's
 * baseline file where that file has one, else with the census's count at the ref: a kind the
 * ref's baseline file lacks falls back to the ref's count on its own.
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

  return { group, raised, source };
}

export interface AgainstRunResult {
  readonly ref: string;
  readonly refCensus: CensusResult;
  readonly comparison: AgainstComparison;
}

/** Throws unless git resolves `ref` to a tree that `git archive` can export, so a bad `--against`
 *  is refused before the census builds anything. */
export function verifyRef(ref: string, packageDir = DEFAULT_PACKAGE_DIR): void {
  const result = Bun.spawnSync(
    ["git", "rev-parse", "--verify", "--quiet", "--end-of-options", `${ref}^{tree}`],
    { cwd: packageDir, env: withoutGitVariables(process.env), stderr: "pipe", stdout: "ignore" }
  );
  if (result.exitCode !== 0) {
    const detail = result.stderr.toString().trim();
    throw new Error(`--against: git cannot resolve "${ref}"${detail === "" ? "" : `: ${detail}`}`);
  }
}

/** The signals whose default action would end this process before `runAgainstRef` removes its
 *  checkout. */
const END_SIGNALS = ["SIGINT", "SIGTERM"] as const;

/**
 * Checks out `<ref>` with `git archive <ref> | tar -x` under a fresh directory of `$TMPDIR`, runs
 * `bun install --frozen-lockfile` there (whose postinstall generates the API types from that
 * ref's OpenAPI documents), runs the head's census code against that checkout, compares it with
 * `compareAgainstRef`, and removes the checkout by its exact path.
 */
export async function runAgainstRef(
  ref: string,
  group: CensusGroup,
  headBaseline: BaselineFile,
  packageDir = DEFAULT_PACKAGE_DIR
): Promise<AgainstRunResult> {
  const repoRoot = execFileSync("git", ["rev-parse", "--show-toplevel"], {
    cwd: packageDir,
    encoding: "utf8",
    env: withoutGitVariables(process.env),
  }).trim();

  // A signal's default action ends this process short of the `finally` below, and leaves the
  // checkout (a whole repository and its `node_modules`) in `$TMPDIR`. So while the checkout
  // exists, SIGINT and SIGTERM only kill the running child's process group; the `finally` removes
  // the checkout and then sends the signal again, which then finds no listener and ends this
  // process. A signal this process was started with ignored gets no listener
  // (`scripts/signal-ignores.ts`).
  let childGroup: number | undefined;
  let stoppedBy: NodeJS.Signals | undefined;
  const onSignal = (signal: NodeJS.Signals): void => {
    stoppedBy ??= signal;
    if (childGroup === undefined) return;
    try {
      process.kill(-childGroup, "SIGKILL");
    } catch {
      // The group has already ended.
    }
  };
  const armed = END_SIGNALS.filter((signal) => armsStopListener(signal));
  for (const signal of armed) process.on(signal, onSignal);

  // Each child leads a process group of its own, so the listener's kill also reaches what it
  // started: `tar` beside `git archive`, and `bun install`'s postinstall scripts.
  const run = async (
    label: string,
    argv: string[],
    cwd: string,
    extraEnv: Readonly<Record<string, string>> = {}
  ) => {
    if (stoppedBy !== undefined) throw new Error(`stopped by ${stoppedBy}`);
    const child = Bun.spawn(argv, {
      cwd,
      detached: true,
      env: { ...withoutGitVariables(process.env), ...extraEnv },
      stderr: "pipe",
      stdin: "ignore",
      stdout: "ignore",
    });
    childGroup = child.pid;
    const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    childGroup = undefined;
    if (code !== 0) throw new Error(`${label} failed (exit ${code}): ${stderr.trim()}`);
  };

  const checkoutDir = mkdtempSync(join(tmpdir(), "data-census-against-"));
  try {
    await run(
      `git archive ${ref}`,
      ["sh", "-c", 'git archive --format=tar "$1" | tar -x -C "$2"', "--", ref, checkoutDir],
      repoRoot
    );
    await run(
      "bun install --frozen-lockfile",
      ["bun", "install", "--frozen-lockfile"],
      checkoutDir,
      { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" }
    );

    const refPackageDir = join(checkoutDir, "packages/dispatch");
    const refCensus = runCensus(buildCensusTree(refPackageDir), group);
    // A signal that came during the synchronous census above reaches its listener only at the
    // event loop: let it run while the checkout still exists.
    await yieldToEventLoop();

    const refBasePath = baselineFilePath(refPackageDir);
    const refBaselineText = readTextFile(refBasePath);
    const refBaseline =
      refBaselineText === undefined ? undefined : parseBaselineFile(refBaselineText, refBasePath);
    const comparison = compareAgainstRef(group, headBaseline, refBaseline, refCensus.counts);

    return { comparison, ref, refCensus };
  } finally {
    rmSync(checkoutDir, { force: true, recursive: true });
    for (const signal of armed) process.off(signal, onSignal);
    if (stoppedBy !== undefined) process.kill(process.pid, stoppedBy);
  }
}
