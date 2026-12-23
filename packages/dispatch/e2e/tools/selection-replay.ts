/** `bun e2e/tools/selection-replay.ts --base <sha> --changes <json> [--via job|local]
 *     [--suite <label>] [--population <json>] [--control-spec <spec>] [--set <name>]...
 *     [--first <n>] [--parallel <n>] [--deadline <seconds>] [--change-deadline <seconds>]
 *     [--out <dir>] [--git <path>]`
 *
 *  What CI's own selection and Bazel's test cache would execute of the browser lane for each
 *  change of `changes.json` (BrowserSelect's `replay/changes.json`: the commits of a day and the
 *  last 100 merged pull requests), at `--base`. Every run goes through `e2e/tools/browser-job.sh`
 *  (`--via job`, a build Job each, the default; `--via local`, a container of the browser image).
 *
 *  1. The fill: one run of `--suite` (default `//packages/dispatch:e2e_all`) at `--base`, with a
 *     fresh output base and a fresh disk cache of its own name, which it keeps; it also builds
 *     `//packages/dispatch:e2e_population`, the population index the controls read, unless
 *     `--population` names one. Its Job's deadline is `--deadline` (default 43200 s).
 *  2. The content-edit controls, before any change, each judged from its BEP and stopping the run
 *     where one fails: a one-line edit of `e2e/witness/run.ts` (every target the e2e/test.ts edit
 *     selects is selected, and only the targets holding a spec whose imports reach it execute); of
 *     `e2e/test.ts` (every selected target executes); of `--control-spec` (default
 *     `e2e/inbox-threads.e2e.ts`; only that spec's targets execute); and the e2e/test.ts edit
 *     against an emptied cache (every selected target executes). A selected target the fill's
 *     cache cannot serve executes whenever it is selected, so the witness and spec controls expect
 *     it to: one tagged `external` or `no-cache` (the alone and bus step targets), or one that did
 *     not pass in the fill.
 *  3. Each change, in the order of the file: its patch against `--base`, made in a private
 *     worktree. A change in `--base`'s history is replayed as its revert (`git revert --no-commit -X
 *     theirs`, a path still unmerged set to its state at the change's parent, or removed where
 *     `--base` no longer holds it): the plan's forward apply assumes a base the change is not in,
 *     and base -> reverted tree differs in exactly the change's files, so it reaches the same
 *     targets. Any other change is applied forward, `git diff <c>^1 <c>` with `git apply --3way`.
 *     Then `browser-job.sh --select`: CI's `targets.py select --route pull_request` between the two
 *     trees, and `bazel test` of the targets it selects in any leg among the suite's, against a
 *     copy of the fill's cache that it does not write to. A `TestResult` that is `cachedLocally` or
 *     `cachedRemotely` was reused; any other executed, with the row-seconds its own Playwright
 *     report gives (every attempt but a skipped one), a failed one included. A control's or a
 *     change's Job has the deadline `--change-deadline` (default 14400 s, a Spot pod's). A
 *     selected test tagged `leg-prepare:dispatch-host` needs the host's Docker, which the pod
 *     lacks: the pod leaves it out and names it (unrunnable.txt), and the lane leaves it out. A
 *     change that selected one has no result for it, so the change is UNKNOWN for its set's
 *     figures, the target named, and the set partial; the run never counts it toward its stop
 *     after 10 UNKNOWN changes. A control resolves over the targets the pod runs.
 *
 *  Per change it prints the selected, reused and executed targets, the executed row-seconds, and
 *  which targets the patch adds or takes away (for a revert: the change's added targets, absent
 *  and uncounted, and its deleted ones, back and counted). A change whose patch cannot be made,
 *  whose run fails, whose bazel test exits other than 0 or 3, whose tree does not load, whose
 *  selection fails, whose run leaves a selected target with no result, or that executed a target
 *  with no readable Playwright report (none written, one that does not parse, or one the pod's
 *  merge reported failed with BJ-REPORT-FAILED) is UNKNOWN with its cause, never zero. Then for
 *  each set: the zero-row count, the UNKNOWN count and the changes, and the executed share
 *  (executed row-seconds over the resolved changes times the lane, the fill's row-seconds of the
 *  targets the e2e/test.ts control selected). More than 10 UNKNOWN changes stop the run. Partial
 *  figures are diagnostic only: a set is complete when every one of its changes resolved and the
 *  lane is known. `--set` keeps only the named sets and `--first` the first n changes, for a
 *  diagnostic run. The run's records stay under `--out` (default a new directory under TMPDIR),
 *  with summary.json. Each git command the tool itself runs is `--git`, the git binary the caller
 *  names (default the first `git` on PATH); browser-job.sh runs its own. A SIGINT or SIGTERM stops
 *  every browser-job.sh run it started, whose own traps delete their Jobs, before it exits.
 *
 *  Exit 0: the controls passed, every planned change resolved and the lane is known. 1: the fill
 *  or a control failed, a change or the lane is UNKNOWN, or the run stopped. 2: a bad command line
 *  or unreadable inputs. */

import {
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
import { dirname, join, normalize, resolve as resolvePath } from "node:path";
import { parseArgs } from "node:util";
import type { Subprocess } from "bun";

import { readBep as readEvents } from "./bep";
import { type PopulationTarget, readPopulation } from "./population-index";

export interface Change {
  readonly set: string;
  readonly sha: string;
  readonly parents: readonly string[];
  readonly subject: string;
  readonly number: number | undefined;
}

const fullSha = /^[0-9a-f]{40}$/;

/** Every change of every set of a changes.json, the sets in the file's order. */
export function readChanges(text: string): Change[] {
  const data: unknown = JSON.parse(text);
  if (typeof data !== "object" || data === null || Array.isArray(data)) {
    throw new Error("changes.json is no object of change lists");
  }
  const changes: Change[] = [];
  for (const [set, list] of Object.entries(data)) {
    if (!Array.isArray(list)) throw new Error(`changes.json's ${set} is no list`);
    list.forEach((entry: Record<string, unknown>, index) => {
      const where = `${set}[${index}]`;
      if (typeof entry.sha !== "string" || !fullSha.test(entry.sha)) {
        throw new Error(`${where}.sha ${JSON.stringify(entry.sha)} is not a 40-hex commit`);
      }
      const parents = entry.parents;
      if (
        !Array.isArray(parents) ||
        parents.length === 0 ||
        !parents.every((p) => typeof p === "string" && fullSha.test(p))
      ) {
        throw new Error(`${where}.parents is no list of 40-hex commits`);
      }
      changes.push({
        number: typeof entry.number === "number" ? entry.number : undefined,
        parents,
        set,
        sha: entry.sha,
        subject: typeof entry.subject === "string" ? entry.subject : "",
      });
    });
  }
  return changes;
}

/** A target's `TestResult` events in a BEP: how many, and how many executed rather than came
 *  from a cache. */
export interface BepTarget {
  readonly attempts: number;
  readonly executed: number;
}

/** Each label's results in a `--build_event_json_file`, read by e2e/tools/bep.ts: a result is
 *  reused where a cache served it, and an aborted test that never ran is no attempt, so a target
 *  with only such events has no result. */
export function readBep(text: string): Map<string, BepTarget> {
  const targets = new Map<string, BepTarget>();
  for (const { cached, label } of readEvents(text, "the BEP").attempts) {
    const seen = targets.get(label) ?? { attempts: 0, executed: 0 };
    targets.set(label, { attempts: seen.attempts + 1, executed: seen.executed + (cached ? 0 : 1) });
  }
  return targets;
}

/** The targets of a BEP that Bazel never takes from a cache: those whose `targetConfigured` tags
 *  hold `external` or `no-cache` (the alone and bus step targets are `external`). */
export function unreusableTargets(text: string): Set<string> {
  return new Set(readEvents(text, "the BEP").unreusable);
}

/** Whether a parsed report is a Playwright JSON report: an object with its `suites` and `stats`. */
function isPlaywrightReport(report: unknown): boolean {
  if (typeof report !== "object" || report === null) return false;
  const fields = report as Record<string, unknown>;
  return Array.isArray(fields.suites) && typeof fields.stats === "object" && fields.stats !== null;
}

export interface Classification {
  readonly reused: readonly string[];
  readonly executed: readonly string[];
  readonly missing: readonly string[];
}

/** The selected targets by what the BEP says of them, in the selection's order: reused where
 *  every result came from a cache, executed where one did not, missing where it has none. */
export function classify(
  bep: ReadonlyMap<string, BepTarget>,
  selected: readonly string[]
): Classification {
  const reused: string[] = [];
  const executed: string[] = [];
  const missing: string[] = [];
  for (const label of selected) {
    const target = bep.get(label);
    if (target === undefined) missing.push(label);
    else if (target.executed > 0) executed.push(label);
    else reused.push(label);
  }
  return { executed, missing, reused };
}

/** A merged Playwright JSON report's row-seconds: each row's attempts summed, a skipped attempt
 *  counting nothing, as docs/testing/what-a-spec-costs-the-browser-lane.md counts them. */
export function reportRowSeconds(report: unknown): number {
  let milliseconds = 0;
  const walk = (value: unknown): void => {
    if (Array.isArray(value)) {
      for (const item of value) walk(item);
      return;
    }
    if (typeof value !== "object" || value === null) return;
    const node = value as Record<string, unknown>;
    if (Array.isArray(node.tests) && typeof node.file === "string") {
      for (const row of node.tests as { results?: { status?: string; duration?: number }[] }[]) {
        for (const attempt of row.results ?? []) {
          if (attempt.status !== "skipped") milliseconds += attempt.duration ?? 0;
        }
      }
      return;
    }
    for (const child of Object.values(node)) walk(child);
  };
  walk(report);
  return milliseconds / 1000;
}

const importPattern =
  /\b(?:import|export)\b[^"'`;]*?\bfrom\s*["']([^"']+)["']|\bimport\s*\(\s*["']([^"']+)["']\s*\)|\bimport\s*["']([^"']+)["']|\brequire\s*\(\s*["']([^"']+)["']\s*\)/g;

/** The specs, of `specs`, whose relative imports reach `target` through any chain, each path
 *  under `root` (packages/dispatch). It reads the imports itself, so a control's expectation does
 *  not rest on the import closure the graph computes and the control tests. */
export function importersOf(root: string, target: string, specs: readonly string[]): string[] {
  const imports = new Map<string, string[]>();
  const resolve = (from: string, specifier: string): string | undefined => {
    if (!specifier.startsWith(".")) return undefined;
    const base = normalize(join(dirname(from), specifier));
    const candidates = [
      base,
      `${base}.ts`,
      `${base}.tsx`,
      base.replace(/\.js$/, ".ts"),
      base.replace(/\.js$/, ".tsx"),
      join(base, "index.ts"),
    ];
    return candidates.find(
      (path) => existsSync(join(root, path)) && statSync(join(root, path)).isFile()
    );
  };
  const importsOf = (file: string): string[] => {
    let found = imports.get(file);
    if (found === undefined) {
      // A spec the index names and the tree does not hold imports nothing here.
      const text = existsSync(join(root, file)) ? readFileSync(join(root, file), "utf8") : "";
      found = [];
      for (const match of text.matchAll(importPattern)) {
        const resolved = resolve(file, match[1] ?? match[2] ?? match[3] ?? match[4]);
        if (resolved !== undefined) found.push(resolved);
      }
      imports.set(file, found);
    }
    return found;
  };
  return specs.filter((spec) => {
    const seen = new Set<string>([spec]);
    const stack = [spec];
    while (stack.length > 0) {
      const file = stack.pop() as string;
      if (file === target) return true;
      for (const next of importsOf(file)) {
        if (!seen.has(next)) {
          seen.add(next);
          stack.push(next);
        }
      }
    }
    return false;
  });
}

/** What one change's run left: the patch's failure, browser-job.sh's exit and cause, and the
 *  files the run wrote (each undefined where it wrote none). `reports` is keyed by target name. */
export interface RunRecord {
  readonly applyError?: string;
  readonly jobExit: number;
  readonly jobCause?: string;
  readonly selectExit?: number;
  readonly selectCause?: string;
  readonly selected?: readonly string[];
  readonly bep?: string;
  /** `bazel test`'s exit, as the run's bazel-exit file holds it. */
  readonly bazelExit?: string;
  /** Each report by target name; null where the file does not parse. */
  readonly reports: Readonly<Record<string, unknown>>;
  readonly universeBase?: readonly string[];
  readonly universeHead?: readonly string[];
  /** The tests the run left out because they need the host's Docker (unrunnable.txt). */
  readonly unrunnable?: readonly string[];
}

export type ChangeResult =
  | { readonly kind: "unknown"; readonly cause: string }
  | {
      readonly kind: "resolved";
      readonly selected: readonly string[];
      readonly reused: readonly string[];
      readonly executed: readonly string[];
      /** Each executed target's row-seconds, from its own Playwright report. */
      readonly rowSeconds: Readonly<Record<string, number>>;
      /** Executed targets whose report holds no row-seconds (every row skipped, or none ran). */
      readonly noRows: readonly string[];
      /** Selected tests the pod cannot run (tagged leg-prepare:dispatch-host, which need the
       *  host's Docker): UNKNOWN by name, in no figure and no other list. Absent where none. */
      readonly unrunnable?: readonly string[];
      readonly executedSeconds: number;
      /** Tests of the suite only in the base's tree, and only in the patched one. */
      readonly onlyBase: readonly string[];
      readonly onlyHead: readonly string[];
    };

const without = (from: readonly string[] = [], drop: readonly string[] = []) =>
  from.filter((label) => !drop.includes(label));

/** A change's figure from its run, or UNKNOWN with the cause. */
export function resolveChange(run: RunRecord): ChangeResult {
  const unknown = (cause: string): ChangeResult => ({ cause, kind: "unknown" });
  if (run.applyError !== undefined)
    return unknown(`the change does not apply onto the base: ${run.applyError}`);
  if (run.jobExit !== 0) {
    return unknown(
      `the run failed (browser-job.sh exit ${run.jobExit})${run.jobCause ? `: ${run.jobCause}` : ""}`
    );
  }
  if (run.selectExit === undefined) return unknown("the run wrote no selection result");
  if (run.selectExit !== 0) {
    return unknown(
      `the selection failed (exit ${run.selectExit})${run.selectCause ? `: ${run.selectCause}` : ""}`
    );
  }
  if (run.selected === undefined)
    return unknown("the selection passed and the run wrote no selected.txt");
  const onlyBase = without(run.universeBase, run.universeHead);
  const onlyHead = without(run.universeHead, run.universeBase);
  const unrunnable = run.selected.filter((label) => run.unrunnable?.includes(label) === true);
  const named = unrunnable.length > 0 ? { unrunnable } : {};
  const selected = without(run.selected, unrunnable);
  if (selected.length === 0) {
    return {
      executed: [],
      executedSeconds: 0,
      kind: "resolved",
      noRows: [],
      onlyBase,
      onlyHead,
      reused: [],
      rowSeconds: {},
      selected: [],
      ...named,
    };
  }
  if (run.bazelExit !== "0" && run.bazelExit !== "3") {
    return unknown(
      run.bazelExit === undefined
        ? `the selection named ${run.selected.length} targets and the run wrote no bazel exit`
        : `bazel test exited ${run.bazelExit}, so the selected targets were not all tested`
    );
  }
  if (run.bep === undefined)
    return unknown(`the selection named ${run.selected.length} targets and the run wrote no BEP`);
  let bep: Map<string, BepTarget>;
  try {
    bep = readBep(run.bep);
  } catch (error) {
    return unknown(`the BEP does not parse: ${(error as Error).message}`);
  }
  const { executed, missing, reused } = classify(bep, selected);
  if (missing.length > 0) {
    return unknown(
      `the run left ${missing.length} selected target${missing.length === 1 ? "" : "s"} with no result: ${missing.join(" ")}`
    );
  }
  const unreported = executed.filter(
    (label) => !isPlaywrightReport(run.reports[label.slice(label.indexOf(":") + 1)])
  );
  if (unreported.length > 0) {
    return unknown(
      `the run executed ${unreported.length} target${unreported.length === 1 ? "" : "s"} and left no Playwright report for ${unreported.length === 1 ? "it" : "them"}, so ${unreported.length === 1 ? "its" : "their"} row-seconds are unknown: ${unreported.join(" ")}`
    );
  }
  const rowSeconds: Record<string, number> = {};
  const noRows: string[] = [];
  for (const label of executed) {
    rowSeconds[label] = reportRowSeconds(run.reports[label.slice(label.indexOf(":") + 1)]);
    if (rowSeconds[label] === 0) noRows.push(label);
  }
  const executedSeconds = Object.values(rowSeconds).reduce((sum, seconds) => sum + seconds, 0);
  return {
    executed,
    executedSeconds,
    kind: "resolved",
    noRows,
    onlyBase,
    onlyHead,
    reused,
    rowSeconds,
    selected,
    ...named,
  };
}

/** What a control expects: the targets that must execute ("all": every selected one), the
 *  targets that must be selected, where it says, and the targets Bazel cannot take from the fill's
 *  cache (tagged external or no-cache, or not passed in the fill), which execute whenever they are
 *  selected. */
export interface ControlExpectation {
  readonly executed: readonly string[] | "all";
  readonly selected?: readonly string[];
  readonly unreusable?: readonly string[];
}

/** Why a control's run fails its expectation, one reason a line; none where it passes. An
 *  expectation that no target executes is a reason of its own: it would pass whatever ran. */
export function judgeControl(result: ChangeResult, expected: ControlExpectation): string[] {
  if (result.kind === "unknown") return [`UNKNOWN: ${result.cause}`];
  const reasons: string[] = [];
  if (result.selected.length === 0) reasons.push("selected no target");
  if (expected.selected !== undefined) {
    for (const label of without(expected.selected, result.selected))
      reasons.push(`did not select ${label}`);
    for (const label of without(result.selected, expected.selected))
      reasons.push(`selected ${label}, which the e2e/test.ts edit does not`);
  }
  const executed =
    expected.executed === "all"
      ? result.selected
      : [
          ...expected.executed,
          ...result.selected.filter(
            (label) =>
              expected.unreusable?.includes(label) === true &&
              !(expected.executed as readonly string[]).includes(label)
          ),
        ];
  // The control's own expectation, before the targets that execute whenever they are selected:
  // with none of its own, only those would run, and the control would pass whatever the edit
  // reached.
  if (executed.length === 0 || (expected.executed !== "all" && expected.executed.length === 0)) {
    reasons.push("expects no executed target, so it shows nothing");
    return reasons;
  }
  for (const label of without(result.executed, executed))
    reasons.push(`executed ${label}, which the edit does not reach`);
  for (const label of without(executed, result.executed))
    reasons.push(`did not execute ${label}, which the edit reaches`);
  return reasons;
}

export interface Outcome {
  readonly change: Change;
  readonly mode: "revert" | "forward";
  readonly result: ChangeResult;
}

export interface SetSummary {
  readonly set: string;
  readonly planned: number;
  readonly resolved: number;
  readonly unknown: readonly { readonly sha: string; readonly cause: string }[];
  readonly zeroRow: number;
  readonly executedSeconds: number;
  /** Executed row-seconds over the resolved changes times the lane; undefined where no lane was
   *  measured or nothing resolved. */
  readonly executedShare: number | undefined;
  readonly revert: number;
  readonly forward: number;
  readonly changesWithAddedOrDeletedTargets: number;
  readonly targetsWithNoRows: number;
  /** The tests the pod cannot run that the changes selected, and how many changes did: each such
   *  change is UNKNOWN in `unknown`, since a selected target has no result of its own. */
  readonly unrunnable: readonly string[];
  readonly changesWithUnrunnable: number;
}

/** Each set's figures over the outcomes it has, in the order of `planned` (each set's planned
 *  count). `laneSeconds` is one whole lane's row-seconds. A change that selected a target the pod
 *  cannot run has no result for that target, so it is UNKNOWN for these figures, by name, and in
 *  no sum; the run does not count it toward its stop after 10 UNKNOWN changes. */
export function summarize(
  outcomes: readonly Outcome[],
  planned: Readonly<Record<string, number>>,
  laneSeconds: number | undefined
): SetSummary[] {
  return Object.entries(planned).map(([set, count]) => {
    const mine = outcomes.filter((outcome) => outcome.change.set === set);
    const partial = mine.flatMap(({ change, result }) =>
      result.kind === "resolved" && result.unrunnable !== undefined
        ? [{ change, unrunnable: result.unrunnable }]
        : []
    );
    const resolved = mine.flatMap(({ result }) =>
      result.kind === "resolved" && result.unrunnable === undefined ? [result] : []
    );
    const executedSeconds = resolved.reduce((sum, result) => sum + result.executedSeconds, 0);
    return {
      changesWithAddedOrDeletedTargets: resolved.filter(
        (result) => result.onlyBase.length > 0 || result.onlyHead.length > 0
      ).length,
      executedSeconds,
      executedShare:
        laneSeconds === undefined || resolved.length === 0
          ? undefined
          : executedSeconds / (resolved.length * laneSeconds),
      forward: mine.filter((outcome) => outcome.mode === "forward").length,
      planned: count,
      resolved: resolved.length,
      revert: mine.filter((outcome) => outcome.mode === "revert").length,
      set,
      targetsWithNoRows: resolved.reduce((sum, result) => sum + result.noRows.length, 0),
      unrunnable: [...new Set(partial.flatMap(({ unrunnable }) => unrunnable))].sort(),
      changesWithUnrunnable: partial.length,
      unknown: [
        ...mine.flatMap(({ change, result }) =>
          result.kind === "unknown" ? [{ cause: result.cause, sha: change.sha }] : []
        ),
        ...partial.map(({ change, unrunnable }) => ({
          cause: `selected ${unrunnable.length} target${unrunnable.length === 1 ? "" : "s"} the pod cannot run (each needs the host's Docker), so its cost is unknown: ${unrunnable.join(" ")}`,
          sha: change.sha,
        })),
      ],
      zeroRow: resolved.filter((result) => result.executed.length === 0).length,
    };
  });
}

export interface PreparedChange {
  readonly mode: "revert" | "forward";
  /** The change's patch against the base, absent where it could not be made. */
  readonly patch?: string;
  readonly error?: string;
}

type Environment = Readonly<Record<string, string | undefined>>;

/** One git command's exit and output. */
interface GitRun {
  readonly code: number;
  readonly stderr: string;
  readonly stdout: string;
}
type Git = (args: readonly string[], stdin?: string) => GitRun;

/** git in `dir`, run as `program`, with an identity of the tool's own for the commands that need
 *  one. */
function gitIn(dir: string, program: string, env: Environment): Git {
  return (args, stdin) => {
    const run = Bun.spawnSync(
      [
        program,
        "-c",
        "user.name=selection-replay",
        "-c",
        "user.email=selection-replay@example.invalid",
        ...args,
      ],
      {
        cwd: dir,
        env,
        stderr: "pipe",
        stdin: stdin === undefined ? "ignore" : Buffer.from(stdin),
        stdout: "pipe",
      }
    );
    return {
      code: run.exitCode,
      stderr: run.stderr.toString().trim(),
      stdout: run.stdout.toString(),
    };
  };
}

/** `worktree` at `base`, clean: a private worktree this tool owns, whose state it discards. */
function resetTo(git: Git, base: string): void {
  for (const args of [
    ["checkout", "-q", "--detach", "--force", base],
    ["reset", "-q", "--hard", base],
    ["clean", "-fdq"],
  ]) {
    const run = git(args);
    if (run.code !== 0) throw new Error(`git ${args.join(" ")}: ${run.stderr}`);
  }
}

/** The change's patch against `base`, made in `worktree` (a private worktree, left at `base`) with
 *  `program` as git: its revert where `base` holds it, its own diff applied forward where it does
 *  not. */
export function prepareChange(
  worktree: string,
  base: string,
  change: Change,
  program: string,
  env: Environment = process.env
): PreparedChange {
  const git = gitIn(worktree, program, env);
  resetTo(git, base);
  const parent = change.parents[0];
  const mode =
    git(["merge-base", "--is-ancestor", change.sha, base]).code === 0 ? "revert" : "forward";
  try {
    if (mode === "revert") {
      const reverted = git([
        "revert",
        "--no-commit",
        ...(change.parents.length > 1 ? ["-m", "1"] : []),
        "-X",
        "theirs",
        change.sha,
      ]);
      if (reverted.code !== 0) {
        const unmerged = git(["diff", "--name-only", "--diff-filter=U"])
          .stdout.split("\n")
          .filter(Boolean);
        if (unmerged.length === 0)
          return { error: `the revert of ${change.sha} does not apply: ${reverted.stderr}`, mode };
        for (const path of unmerged) {
          // Still unmerged after -X theirs: a path the change added, deleted or modified that a
          // later commit edited or deleted. Where the base no longer holds it, a later commit
          // deleted it, and the revert leaves it deleted: the parent's copy would add back a whole
          // file the change only edited. Otherwise the parent's state of it, which is what the
          // change undoes.
          const atBase = git(["cat-file", "-e", `${base}:${path}`]).code === 0;
          const atParent = git(["cat-file", "-e", `${parent}:${path}`]).code === 0;
          const settled =
            atBase && atParent
              ? git(["checkout", parent, "--", path])
              : git(["rm", "-q", "-f", "--", path]);
          if (settled.code !== 0)
            return {
              error: `the revert of ${change.sha} leaves ${path} unmerged: ${settled.stderr}`,
              mode,
            };
        }
      }
    } else {
      const diff = git(["diff", "--binary", parent, change.sha]);
      if (diff.code !== 0)
        return { error: `git diff ${parent} ${change.sha}: ${diff.stderr}`, mode };
      const applied = git(["apply", "--3way", "--index"], diff.stdout);
      const unmerged = git(["diff", "--name-only", "--diff-filter=U"]).stdout.trim();
      if (applied.code !== 0 || unmerged !== "")
        return { error: `the change's diff does not apply onto the base: ${applied.stderr}`, mode };
    }
    const added = git(["add", "-A"]);
    if (added.code !== 0) return { error: `git add: ${added.stderr}`, mode };
    return { mode, patch: git(["diff", "--binary", "--cached", base]).stdout };
  } finally {
    git(["revert", "--quit"]);
    resetTo(git, base);
  }
}

const controlLine = "// selection-replay control: a one-line edit\n";

/** The patch of a control: one line appended to `path` (from the repository's root) at `base`,
 *  made with `program` as git. */
export function controlEdit(
  worktree: string,
  base: string,
  path: string,
  program: string,
  env: Environment = process.env
): string {
  const git = gitIn(worktree, program, env);
  resetTo(git, base);
  const file = join(worktree, path);
  writeFileSync(file, readFileSync(file, "utf8") + controlLine);
  const patch = git(["diff", "--binary"]).stdout;
  resetTo(git, base);
  return patch;
}

const usage =
  "usage: bun e2e/tools/selection-replay.ts --base <sha> --changes <json> [--via job|local] [--suite <label>]\n" +
  "  [--population <json>] [--control-spec <spec>] [--set <name>]... [--first <n>] [--parallel <n>]\n" +
  "  [--deadline <seconds>] [--change-deadline <seconds>] [--out <dir>] [--git <path>]";

/** The browser-job.sh runs going, and the signal that stopped this tool, if one did. */
interface Runs {
  readonly running: Set<Subprocess>;
  stopped: NodeJS.Signals | undefined;
}

/** One browser-job.sh run, its records in `dir`: its exit and, where it failed, its last line.
 *  The run is in `runs` while it lasts, so a signal to this tool can end it; once a signal
 *  stopped this tool, no run starts. */
async function browserJob(
  script: string,
  args: readonly string[],
  dir: string,
  deadline: number,
  runs: Runs
) {
  if (runs.stopped !== undefined) return { cause: `not started: ${runs.stopped}`, exit: 2 };
  mkdirSync(dir, { recursive: true });
  const proc = Bun.spawn(["bash", script, ...args, "--out", dir], {
    env: { ...process.env, BROWSER_JOB_DEADLINE: String(deadline) },
    stderr: Bun.file(join(dir, "browser-job.err")),
    stdout: Bun.file(join(dir, "browser-job.out")),
  });
  runs.running.add(proc);
  const exit = await proc.exited;
  runs.running.delete(proc);
  const said = readFileSync(join(dir, "browser-job.err"), "utf8")
    .split("\n")
    .filter((line) => line.startsWith("browser-job.sh"));
  return {
    cause: exit === 0 ? undefined : said.at(-1)?.replace(/^browser-job\.sh( [0-9:]+Z)?: /, ""),
    exit,
  };
}

/** What a run directory holds, as a RunRecord. */
function readRun(dir: string, run: { exit: number; cause?: string }): RunRecord {
  const text = (name: string) =>
    existsSync(join(dir, name)) ? readFileSync(join(dir, name), "utf8") : undefined;
  const lines = (name: string) => text(name)?.split("\n").filter(Boolean);
  const reports: Record<string, unknown> = {};
  if (existsSync(join(dir, "reports"))) {
    for (const file of readdirSync(join(dir, "reports")).filter((name) => name.endsWith(".json"))) {
      try {
        reports[file.slice(0, -".json".length)] = JSON.parse(
          readFileSync(join(dir, "reports", file), "utf8")
        );
      } catch {
        // A report that does not parse is no report: an executed target with it is UNKNOWN.
        reports[file.slice(0, -".json".length)] = null;
      }
    }
  }
  // The pod's merge of a target's blob reports failed (job/pod.sh prints BJ-REPORT-FAILED
  // <name>): whatever file is there is no report of that target.
  for (const line of lines("job.log") ?? []) {
    const failed = /^BJ-REPORT-FAILED ([^:\s]+):/.exec(line)?.[1];
    if (failed !== undefined && failed !== "all") reports[failed] = null;
  }
  const selectExit = text("select-exit")?.trim();
  return {
    bazelExit: text("bazel-exit")?.trim(),
    bep: text("bep.json"),
    jobCause: run.cause,
    jobExit: run.exit,
    reports,
    selectCause: text("select-cause")?.trim().replaceAll("\n", " | "),
    selectExit: selectExit === undefined ? undefined : Number(selectExit),
    selected: lines("selected.txt"),
    universeBase: lines("universe-base.txt"),
    universeHead: lines("universe.txt"),
    unrunnable: lines("unrunnable.txt"),
  };
}

const short = (label: string) => label.slice(label.indexOf(":") + 1);

/** The lines a change's figure prints. */
function describe(
  heading: string,
  mode: Outcome["mode"],
  result: ChangeResult,
  stub: ReadonlySet<string>
): string[] {
  if (result.kind === "unknown") return [`${heading} ${mode}: UNKNOWN: ${result.cause}`];
  const parts = [
    `selected ${result.selected.length}`,
    `reused ${result.reused.length}`,
    `executed ${result.executed.length}`,
    `executed row-seconds ${result.executedSeconds.toFixed(1)}`,
    `executed stubbed targets ${result.executed.filter((label) => stub.has(label)).length}`,
  ];
  const [absent, back] =
    mode === "revert"
      ? ["added by the change, absent and uncounted", "deleted by the change, back and counted"]
      : ["removed by the change", "added by the change"];
  const lines = [`${heading} ${mode}: ${parts.join(", ")}`];
  const list = (name: string, labels: readonly string[]) => {
    if (labels.length > 0) lines.push(`  ${name}: ${labels.map(short).join(" ")}`);
  };
  list("selected", result.selected);
  list("reused", result.reused);
  list("executed", result.executed);
  list("executed with no row reported", result.noRows);
  list("selected and not run, since the pod cannot run them: UNKNOWN", result.unrunnable ?? []);
  list(absent, result.onlyBase);
  list(back, result.onlyHead);
  return lines;
}

async function main(argv: readonly string[]): Promise<number> {
  let values: Record<string, string | boolean | string[] | undefined>;
  try {
    ({ values } = parseArgs({
      args: [...argv],
      options: {
        base: { type: "string" },
        changes: { type: "string" },
        "control-spec": { type: "string" },
        "change-deadline": { type: "string" },
        deadline: { type: "string" },
        first: { type: "string" },
        git: { type: "string" },
        out: { type: "string" },
        parallel: { type: "string" },
        population: { type: "string" },
        set: { multiple: true, type: "string" },
        suite: { type: "string" },
        via: { type: "string" },
      },
      strict: true,
    }));
  } catch (error) {
    console.error(`selection-replay: ${(error as Error).message}\n${usage}`);
    return 2;
  }
  const option = (name: string) => values[name] as string | undefined;
  const refuse = (message: string) => {
    console.error(`selection-replay: ${message}`);
    return 2;
  };
  const base = option("base");
  const changesPath = option("changes");
  if (base === undefined || changesPath === undefined) {
    console.error(usage);
    return 2;
  }
  if (!fullSha.test(base)) return refuse(`--base ${base} is not a 40-hex commit`);
  const via = option("via") ?? "job";
  if (via !== "job" && via !== "local") return refuse(`--via is job or local, not ${via}`);
  const suite = option("suite") ?? "//packages/dispatch:e2e_all";
  const controlSpec = option("control-spec") ?? "e2e/inbox-threads.e2e.ts";
  const number = (name: string, fallback: number) => {
    const raw = option(name);
    return raw === undefined ? fallback : /^[1-9][0-9]*$/.test(raw) ? Number(raw) : Number.NaN;
  };
  const parallel = number("parallel", via === "job" ? 16 : 1);
  const deadline = number("deadline", 43200);
  const changeDeadline = number("change-deadline", 14400);
  const first = number("first", Number.POSITIVE_INFINITY);
  if ([parallel, deadline, changeDeadline, first].some(Number.isNaN))
    return refuse(
      "--parallel, --deadline, --change-deadline and --first are positive whole numbers"
    );
  let changes: Change[];
  try {
    changes = readChanges(readFileSync(changesPath, "utf8"));
  } catch (error) {
    return refuse(`--changes ${changesPath}: ${(error as Error).message}`);
  }
  const sets = (values.set as string[] | undefined) ?? [
    ...new Set(changes.map((change) => change.set)),
  ];
  for (const set of sets)
    if (!changes.some((change) => change.set === set))
      return refuse(`--set ${set}: changes.json has no such set`);
  const planned = changes.filter((change) => sets.includes(change.set)).slice(0, first);
  const plannedBySet: Record<string, number> = {};
  for (const set of sets) plannedBySet[set] = planned.filter((change) => change.set === set).length;

  const tools = dirname(new URL(import.meta.url).pathname);
  const script = join(tools, "browser-job.sh");
  const gitName = option("git") ?? "git";
  // Absolute, since gitIn runs git in the worktree, where a relative --git names another file and
  // would fail only at the controls, after the fill's hours; a missing one is refused by name here
  // rather than by the rev-parse below.
  const gitProgram = gitName.includes("/") ? resolvePath(gitName) : Bun.which(gitName);
  if (gitProgram === null || !existsSync(gitProgram))
    return refuse(`--git ${gitName}: no such program`);
  const repo = Bun.spawnSync([gitProgram, "-C", tools, "rev-parse", "--show-toplevel"], {
    stdout: "pipe",
  })
    .stdout.toString()
    .trim();
  if (repo === "") return refuse(`${tools} is in no git checkout`);
  const out = option("out") ?? mkdtempSync(join(tmpdir(), "selection-replay-"));
  mkdirSync(out, { recursive: true });
  const scratch = mkdtempSync(join(tmpdir(), "selection-replay-worktree-"));
  const worktree = join(scratch, "base");
  const added = Bun.spawnSync(
    [gitProgram, "-C", repo, "worktree", "add", "-q", "--detach", worktree, base],
    { stderr: "pipe" }
  );
  if (!added.success)
    return refuse(`git worktree add of ${base}: ${added.stderr.toString().trim()}`);
  const say = (line: string) => console.log(line);
  const runs: Runs = { running: new Set(), stopped: undefined };
  const stop = (signal: NodeJS.Signals) => {
    if (runs.stopped !== undefined) return;
    runs.stopped = signal;
    say(
      `stopped by ${signal}: ending ${runs.running.size} browser-job.sh runs, whose traps delete their Jobs`
    );
    for (const run of runs.running) run.kill("SIGTERM");
  };
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
  try {
    const stamp = new Date().toISOString().replace(/[-:]/g, "").slice(0, 15).toLowerCase();
    const cache = `replay-${base.slice(0, 12)}-${stamp}-${Math.random().toString(16).slice(2, 6)}`;
    say(
      `selection-replay: base ${base}, suite ${suite}, ${planned.length} changes, via ${via}, records in ${out}, cache ${cache}`
    );

    // 1. The fill.
    const fillDir = join(out, "fill");
    const fill = await browserJob(
      script,
      [
        "--commit",
        base,
        "--targets",
        suite,
        "--cache",
        cache,
        "--via",
        via,
        ...(option("population") ? [] : ["--build", "//packages/dispatch:e2e_population"]),
      ],
      fillDir,
      deadline,
      runs
    );
    const fillRecord = readRun(fillDir, fill);
    const fillExit = existsSync(join(fillDir, "bazel-exit"))
      ? readFileSync(join(fillDir, "bazel-exit"), "utf8").trim()
      : "none";
    if (runs.stopped !== undefined) {
      say(`stopped by ${runs.stopped} during the fill; records in ${fillDir}`);
      return 1;
    }
    if (fill.exit !== 0 || fillRecord.bep === undefined || (fillExit !== "0" && fillExit !== "3")) {
      say(
        `fill: FAILED (browser-job.sh exit ${fill.exit}, bazel exit ${fillExit})${fill.cause ? `: ${fill.cause}` : ""}; records in ${fillDir}`
      );
      return 1;
    }
    const fillBep = readBep(fillRecord.bep);
    const failed = [...readEvents(fillRecord.bep, "the fill's BEP").summaries]
      .filter(([, status]) => status !== "PASSED")
      .map(([label]) => label);
    say(`fill: ${fillBep.size} targets ran (bazel exit ${fillExit})`);
    if (failed.length > 0)
      say(
        `fill: ${failed.length} targets did not pass and are not cached, so every change that selects them executes them: ${failed.map(short).join(" ")}`
      );
    const tagged = [...unreusableTargets(fillRecord.bep)];
    if (tagged.length > 0)
      say(
        `fill: ${tagged.length} targets are never taken from a cache (external or no-cache), so every change that selects them executes them: ${tagged.map(short).join(" ")}`
      );
    const unreusable = [...new Set([...tagged, ...failed])];

    const populationPath = option("population") ?? join(fillDir, "build", "e2e_population.json");
    let population: readonly PopulationTarget[];
    try {
      population = readPopulation(populationPath);
    } catch (error) {
      say(`population: UNKNOWN: ${(error as Error).message}`);
      return 1;
    }
    const stub = new Set(
      population.filter((target) => target.stack === "stub").map((target) => target.label)
    );

    // 2. The controls.
    const dispatchRoot = join(worktree, "packages", "dispatch");
    const controls = [
      {
        cacheFlags: ["--cache", cache, "--cache-read-only"],
        name: "witness",
        path: "e2e/witness/run.ts",
      },
      { cacheFlags: ["--cache", cache, "--cache-read-only"], name: "test", path: "e2e/test.ts" },
      { cacheFlags: ["--cache", cache, "--cache-read-only"], name: "spec", path: controlSpec },
      { cacheFlags: ["--no-cache"], name: "emptied", path: "e2e/test.ts" },
    ] as const;
    const controlRuns = await Promise.all(
      controls.map(async (control) => {
        const dir = join(out, "controls", control.name);
        mkdirSync(dir, { recursive: true });
        const patch = join(dir, "patch.diff");
        writeFileSync(
          patch,
          controlEdit(worktree, base, `packages/dispatch/${control.path}`, gitProgram)
        );
        const ran = await browserJob(
          script,
          [
            "--commit",
            base,
            "--targets",
            suite,
            "--patch",
            patch,
            "--select",
            "--via",
            via,
            ...control.cacheFlags,
          ],
          dir,
          changeDeadline,
          runs
        );
        return resolveChange(readRun(dir, ran));
      })
    );
    if (runs.stopped !== undefined) {
      say(`stopped by ${runs.stopped} during the controls; records in ${join(out, "controls")}`);
      return 1;
    }
    const [witness, testEdit, spec, emptied] = controlRuns;
    const testSelected = testEdit.kind === "resolved" ? testEdit.selected : undefined;
    const targetsHolding = (specs: readonly string[]) =>
      population
        .filter((target) => target.specs.some((path) => specs.includes(path)))
        .map((target) => target.label);
    const runSpecs = [...new Set(population.flatMap((target) => target.specs))];
    const witnessTargets = targetsHolding(
      importersOf(dispatchRoot, "e2e/witness/run.ts", runSpecs)
    );
    const specTargets = targetsHolding([controlSpec]);
    const judged: [string, ChangeResult, string[]][] = [
      [
        "the e2e/witness/run.ts edit",
        witness,
        testSelected === undefined
          ? [
              "the e2e/test.ts edit is UNKNOWN, so the targets every edit of the harness selects are unknown",
            ]
          : judgeControl(witness, {
              executed: witnessTargets.filter((label) => testSelected.includes(label)),
              selected: testSelected,
              unreusable,
            }),
      ],
      ["the e2e/test.ts edit", testEdit, judgeControl(testEdit, { executed: "all" })],
      [
        `the ${controlSpec} edit`,
        spec,
        testSelected === undefined
          ? [
              "the e2e/test.ts edit is UNKNOWN, so which of the spec's targets are selectable is unknown",
            ]
          : judgeControl(spec, {
              executed: specTargets.filter((label) => testSelected.includes(label)),
              unreusable,
            }),
      ],
      [
        "the e2e/test.ts edit against an emptied cache",
        emptied,
        testSelected === undefined
          ? ["the e2e/test.ts edit is UNKNOWN"]
          : judgeControl(emptied, { executed: "all", selected: testSelected }),
      ],
    ];
    let controlsPassed = true;
    for (const [name, result, reasons] of judged) {
      for (const line of describe(`control: ${name}`, "forward", result, stub)) say(line);
      if (reasons.length === 0) {
        say(`control: ${name}: PASS`);
      } else {
        say(`control: ${name}: FAIL: ${reasons.join("; ")}`);
        controlsPassed = false;
        break;
      }
    }
    if (testSelected !== undefined) {
      const unselected = population
        .map((target) => target.label)
        .filter(
          (label) =>
            !testSelected.includes(label) &&
            !(testEdit.kind === "resolved" && testEdit.unrunnable?.includes(label) === true)
        );
      if (unselected.length > 0)
        say(
          `control: the pull_request route selects none of these population targets: ${unselected.map(short).join(" ")}`
        );
    }
    let laneSeconds: number | undefined;
    if (testSelected !== undefined) {
      const lane = testSelected.map((label) => fillRecord.reports[short(label)]);
      const missing = testSelected.filter((_, index) => !isPlaywrightReport(lane[index]));
      if (missing.length > 0)
        say(
          `lane: UNKNOWN: the fill wrote no Playwright report for ${missing.map(short).join(" ")}`
        );
      else laneSeconds = lane.reduce((sum: number, report) => sum + reportRowSeconds(report), 0);
      if (laneSeconds !== undefined)
        say(
          `lane: ${laneSeconds.toFixed(1)} row-seconds, the fill's report of the ${testSelected.length} targets the e2e/test.ts edit selects${
            testEdit.kind === "resolved" && testEdit.unrunnable !== undefined
              ? `, and not of ${testEdit.unrunnable.map(short).join(" ")}, which the pod cannot run`
              : ""
          }`
        );
    }
    if (!controlsPassed) {
      say("stopped: a control failed, so no change's figure can be trusted");
      return 1;
    }

    // 3. The changes.
    const outcomes: (Outcome | undefined)[] = planned.map(() => undefined);
    let unknown = 0;
    let next = 0;
    const work = async () => {
      while (next < planned.length && unknown <= 10 && runs.stopped === undefined) {
        const index = next++;
        const change = planned[index];
        const dir = join(
          out,
          "changes",
          `${String(index + 1).padStart(3, "0")}-${change.sha.slice(0, 12)}`
        );
        mkdirSync(dir, { recursive: true });
        const heading = `change ${index + 1}/${planned.length} ${change.set} ${change.number === undefined ? "" : `#${change.number} `}${change.sha.slice(0, 12)}`;
        const prepared = prepareChange(worktree, base, change, gitProgram);
        let result: ChangeResult;
        if (prepared.patch === undefined) {
          result = resolveChange({
            applyError: prepared.error ?? "no patch",
            jobExit: 0,
            reports: {},
          });
        } else if (prepared.patch === "") {
          result = {
            cause: `the ${prepared.mode} differs from the base in no file, so what the change reaches is unknown`,
            kind: "unknown",
          };
        } else {
          writeFileSync(join(dir, "patch.diff"), prepared.patch);
          const ran = await browserJob(
            script,
            [
              "--commit",
              base,
              "--targets",
              suite,
              "--patch",
              join(dir, "patch.diff"),
              "--select",
              "--via",
              via,
              "--cache",
              cache,
              "--cache-read-only",
            ],
            dir,
            changeDeadline,
            runs
          );
          result = resolveChange(readRun(dir, ran));
        }
        if (result.kind === "unknown") unknown++;
        outcomes[index] = { change, mode: prepared.mode, result };
        for (const line of describe(heading, prepared.mode, result, stub)) say(line);
      }
    };
    await Promise.all(
      Array.from({ length: Math.min(parallel, Math.max(planned.length, 1)) }, work)
    );
    const done = outcomes.filter((outcome): outcome is Outcome => outcome !== undefined);
    const stopped = done.length < planned.length || runs.stopped !== undefined;
    if (stopped)
      say(
        runs.stopped === undefined
          ? `stopped: ${unknown} changes are UNKNOWN, more than 10; ${planned.length - done.length} changes did not run`
          : `stopped by ${runs.stopped}: ${planned.length - done.length} changes did not run`
      );

    const summary = summarize(done, plannedBySet, laneSeconds);
    for (const set of summary) {
      const share =
        set.executedShare === undefined ? "UNKNOWN" : `${(set.executedShare * 100).toFixed(1)}%`;
      say(
        `set ${set.set}: planned ${set.planned}, resolved ${set.resolved} (${set.revert} replayed as a revert, ${set.forward} applied forward), ` +
          `UNKNOWN ${set.unknown.length}, zero-row ${set.zeroRow}, executed row-seconds ${set.executedSeconds.toFixed(1)}, executed share ${share}, ` +
          `changes with added or deleted targets ${set.changesWithAddedOrDeletedTargets}, executed targets with no row reported ${set.targetsWithNoRows}`
      );
      for (const { cause, sha } of set.unknown) say(`  UNKNOWN ${sha.slice(0, 12)}: ${cause}`);
      if (set.unrunnable.length > 0)
        say(
          `  UNKNOWN in ${set.changesWithUnrunnable} changes, in no figure, since the pod cannot run them: ${set.unrunnable.map(short).join(" ")}`
        );
      // A share over an UNKNOWN lane is no figure, so no set is complete without the lane.
      const complete =
        set.resolved === set.planned &&
        set.planned === changes.filter((change) => change.set === set.set).length &&
        laneSeconds !== undefined;
      say(
        `set ${set.set}: ${complete ? "complete" : "partial: diagnostic only, not an acceptance figure"}`
      );
    }
    writeFileSync(
      join(out, "summary.json"),
      `${JSON.stringify({ base, cache, controls: judged.map(([name, , reasons]) => ({ name, reasons })), laneSeconds, outcomes: done, sets: summary, stopped, suite }, null, 2)}\n`
    );
    return !stopped &&
      laneSeconds !== undefined &&
      summary.every((set) => set.unknown.length === 0 && set.resolved === set.planned)
      ? 0
      : 1;
  } finally {
    Bun.spawnSync([gitProgram, "-C", repo, "worktree", "remove", "--force", worktree]);
    rmSync(scratch, { force: true, recursive: true });
  }
}

if (import.meta.main) {
  process.exit(await main(process.argv.slice(2)));
}
