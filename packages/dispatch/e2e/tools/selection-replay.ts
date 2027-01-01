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
import { dirname, join, normalize, resolve } from "node:path";
import { parseArgs } from "node:util";
import type { Subprocess } from "bun";

import { readBep as readEvents } from "./bep";
import { type PopulationTarget, readPopulation } from "./population-index";
import { reportRows } from "./row-identity";

export interface Change {
  readonly set: string;
  readonly sha: string;
  readonly parents: readonly string[];
  readonly subject: string;
  readonly number: number | undefined;
}

const fullSha = /^[0-9a-f]{40}$/;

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

export interface BepTarget {
  readonly attempts: number;
  readonly executed: number;
}

export function readBep(text: string): Map<string, BepTarget> {
  const targets = new Map<string, BepTarget>();
  for (const { cached, label } of readEvents(text, "the BEP").attempts) {
    const seen = targets.get(label) ?? { attempts: 0, executed: 0 };
    targets.set(label, { attempts: seen.attempts + 1, executed: seen.executed + (cached ? 0 : 1) });
  }
  return targets;
}

export function unreusableTargets(text: string): Set<string> {
  return new Set(readEvents(text, "the BEP").unreusable);
}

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

export function reportRowSeconds(report: unknown): number | undefined {
  if (!isPlaywrightReport(report)) return undefined;
  let milliseconds = 0;
  let ran = false;
  try {
    for (const row of reportRows(report)) {
      if (row.results.length === 0 && row.status !== "skipped") return undefined;
      for (const attempt of row.results) {
        if (attempt.status === "skipped") continue;
        if (!attempt.status || !Number.isFinite(attempt.duration) || attempt.duration < 0)
          return undefined;
        ran = true;
        milliseconds += attempt.duration;
      }
    }
  } catch {
    return undefined;
  }
  return ran ? milliseconds / 1000 : undefined;
}

function hasPositiveDuration(seconds: number | undefined): seconds is number {
  return seconds !== undefined && Number.isFinite(seconds) && seconds > 0;
}

const importPattern =
  /\b(?:import|export)\b[^"'`;]*?\bfrom\s*["']([^"']+)["']|\bimport\s*\(\s*["']([^"']+)["']\s*\)|\bimport\s*["']([^"']+)["']|\brequire\s*\(\s*["']([^"']+)["']\s*\)/g;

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

export interface RunRecord {
  readonly applyError?: string;
  readonly jobExit: number;
  readonly jobCause?: string;
  readonly selectExit?: number;
  readonly selectCause?: string;
  readonly selected?: readonly string[];
  readonly bep?: string;
  readonly bazelExit?: string;
  readonly reports: Readonly<Record<string, unknown>>;
  readonly universeBase?: readonly string[];
  readonly universeHead?: readonly string[];
  readonly unrunnable?: readonly string[];
}

export type ChangeResult =
  | { readonly kind: "unknown"; readonly cause: string }
  | {
      readonly kind: "resolved";
      readonly selected: readonly string[];
      readonly reused: readonly string[];
      readonly executed: readonly string[];
      readonly rowSeconds: Readonly<Record<string, number>>;
      readonly noRows: readonly string[];
      readonly unrunnable?: readonly string[];
      readonly executedSeconds: number;
      readonly onlyBase: readonly string[];
      readonly onlyHead: readonly string[];
    };

const without = (from: readonly string[] = [], drop: readonly string[] = []) =>
  from.filter((label) => !drop.includes(label));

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
  const rowSeconds: Record<string, number> = {};
  const unmeasured: string[] = [];
  for (const label of executed) {
    const seconds = reportRowSeconds(run.reports[label.slice(label.indexOf(":") + 1)]);
    if (seconds === undefined) unmeasured.push(label);
    else rowSeconds[label] = seconds;
  }
  if (unmeasured.length > 0) {
    return unknown(
      `the run executed ${unmeasured.length} target${unmeasured.length === 1 ? "" : "s"} without a readable timed Playwright attempt: ${unmeasured.join(" ")}`
    );
  }
  const executedSeconds = Object.values(rowSeconds).reduce((sum, seconds) => sum + seconds, 0);
  return {
    executed,
    executedSeconds,
    kind: "resolved",
    noRows: [],
    onlyBase,
    onlyHead,
    reused,
    rowSeconds,
    selected,
    ...named,
  };
}

export interface ControlExpectation {
  readonly executed: readonly string[] | "all";
  readonly selected?: readonly string[];
  readonly unreusable?: readonly string[];
}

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
  readonly executedShare: number | undefined;
  readonly revert: number;
  readonly forward: number;
  readonly changesWithAddedOrDeletedTargets: number;
  readonly targetsWithNoRows: number;
  readonly unrunnable: readonly string[];
  readonly changesWithUnrunnable: number;
}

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
        hasPositiveDuration(laneSeconds) && resolved.length > 0
          ? executedSeconds / (resolved.length * laneSeconds)
          : undefined,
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
  readonly patch?: string;
  readonly error?: string;
}

type Environment = Readonly<Record<string, string | undefined>>;

interface GitRun {
  readonly code: number;
  readonly stderr: string;
  readonly stdout: string;
}
type Git = (args: readonly string[], stdin?: string) => GitRun;

function gitIn(dir: string, env: Environment): Git {
  return (args, stdin) => {
    const run = Bun.spawnSync(
      [
        "git",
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

export function prepareChange(
  worktree: string,
  base: string,
  change: Change,
  env: Environment = process.env
): PreparedChange {
  const git = gitIn(worktree, env);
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

export function controlEdit(
  worktree: string,
  base: string,
  path: string,
  env: Environment = process.env
): string {
  const git = gitIn(worktree, env);
  resetTo(git, base);
  const file = join(worktree, path);
  writeFileSync(file, readFileSync(file, "utf8") + controlLine);
  const patch = git(["diff", "--binary"]).stdout;
  resetTo(git, base);
  return patch;
}

const usage =
  "usage: bun e2e/tools/selection-replay.ts --base <sha> --changes <json> --driver <path> [--via job|local] [--suite <label>]\n" +
  "  [--population <json>] [--control-spec <spec>] [--set <name>]... [--first <n>] [--parallel <n>]\n" +
  "  [--deadline <seconds>] [--change-deadline <seconds>] [--out <dir>]";

interface Runs {
  readonly running: Set<Subprocess>;
  stopped: NodeJS.Signals | undefined;
}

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
        reports[file.slice(0, -".json".length)] = null;
      }
    }
  }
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
        driver: { type: "string" },
        first: { type: "string" },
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
  const driver = option("driver");
  if (base === undefined || changesPath === undefined || driver === undefined) {
    console.error(usage);
    return 2;
  }
  if (!fullSha.test(base)) return refuse(`--base ${base} is not a 40-hex commit`);
  const script = resolve(driver);
  if (!existsSync(script) || !statSync(script).isFile())
    return refuse(`--driver ${driver}: not a file`);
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
  const repo = Bun.spawnSync(["git", "-C", tools, "rev-parse", "--show-toplevel"], {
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
    ["git", "-C", repo, "worktree", "add", "-q", "--detach", worktree, base],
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

    const dispatchRoot = join(worktree, "packages", "dispatch");
    const controls = [
      {
        cacheFlags: ["--cache", cache, "--cache-read-only"],
        name: "witness",
        path: "e2e/witness/shadow.ts",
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
        writeFileSync(patch, controlEdit(worktree, base, `packages/dispatch/${control.path}`));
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
      importersOf(dispatchRoot, "e2e/witness/shadow.ts", runSpecs)
    );
    const specTargets = targetsHolding([controlSpec]);
    const judged: [string, ChangeResult, string[]][] = [
      [
        "the e2e/witness/shadow.ts edit",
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
      const lane = testSelected.map((label) => reportRowSeconds(fillRecord.reports[short(label)]));
      if (lane.every((seconds): seconds is number => seconds !== undefined)) {
        const seconds = lane.reduce((sum, value) => sum + value, 0);
        if (hasPositiveDuration(seconds)) laneSeconds = seconds;
        else say("lane: UNKNOWN: the fill did not measure a positive duration");
      } else {
        const missing = testSelected.filter((_, index) => lane[index] === undefined);
        say(
          `lane: UNKNOWN: the fill has no readable timed Playwright attempt for ${missing.map(short).join(" ")}`
        );
      }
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
        const prepared = prepareChange(worktree, base, change);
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
    Bun.spawnSync(["git", "-C", repo, "worktree", "remove", "--force", worktree]);
    rmSync(scratch, { force: true, recursive: true });
  }
}

if (import.meta.main) {
  process.exit(await main(process.argv.slice(2)));
}
