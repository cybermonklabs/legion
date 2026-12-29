import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { endedHow } from "@legion/test-fixtures/child-ending";

import { titleSeparator } from "../configurations";
import { median, type ShardWeights } from "../shard-split";

const usage =
  "usage: bun e2e/tools/shard-weights.ts --main <count> [--run <id>]... [--cache <dir>]\n" +
  "  --main   how many of the newest merged reports of main's full-lane runs to read\n" +
  "  --run    the id of a full-lane run whose merged report to read as well, repeatable: one\n" +
  "           on a pull request's branch, so the files it adds or grows are placed by their\n" +
  "           measured time before main's reports hold them; a run on another branch is read\n" +
  "           only when named\n" +
  "  --cache  a directory that keeps each report as <run id>.json between runs";

const artifactName = "dispatch-browser-report-1";

interface ReportSuite {
  readonly title?: string;
  readonly specs?: readonly ReportSpec[];
  readonly suites?: readonly ReportSuite[];
}

interface ReportSpec {
  readonly file?: string;
  readonly title?: string;
  readonly tests?: readonly {
    readonly projectName?: string;
    readonly results?: readonly { readonly duration?: number; readonly status?: string }[];
  }[];
}

export function rowTimes(report: {
  readonly suites?: readonly ReportSuite[];
}): Map<string, number> {
  const rows = new Map<string, number>();
  const walk = (suite: ReportSuite, path: readonly string[]): void => {
    for (const spec of suite.specs ?? []) {
      for (const test of spec.tests ?? []) {
        const ran = (test.results ?? []).filter((result) => result.status !== "skipped");
        if (ran.length === 0) continue;
        const seconds = ran.reduce((sum, result) => sum + (result.duration ?? 0), 0) / 1000;
        rows.set(
          JSON.stringify([test.projectName ?? "", spec.file ?? "", ...path, spec.title ?? ""]),
          seconds
        );
      }
    }
    for (const child of suite.suites ?? []) {
      walk(child, child.title ? [...path, child.title] : path);
    }
  };
  for (const file of report.suites ?? []) walk(file, []);
  return rows;
}

export function weightsOf(
  reports: readonly { run: number; commit: string; rows: Map<string, number> }[],
  read: string,
  command: string
): ShardWeights {
  const byRow = new Map<string, number[]>();
  for (const report of reports) {
    for (const [row, seconds] of report.rows) {
      const times = byRow.get(row);
      if (times) times.push(seconds);
      else byRow.set(row, [seconds]);
    }
  }
  const medians = new Map<string, Map<string, Map<string, number>>>();
  for (const [row, times] of byRow) {
    const [project = "", file = "", ...titles] = JSON.parse(row) as string[];
    const files = medians.get(project) ?? new Map<string, Map<string, number>>();
    medians.set(project, files);
    const ofFile = files.get(file) ?? new Map<string, number>();
    files.set(file, ofFile);
    ofFile.set(titles.join(titleSeparator), median(times));
  }
  const hundredths = (seconds: number) => Math.round(seconds * 100) / 100;
  const sortedEntries = <V>(map: ReadonlyMap<string, V>) =>
    [...map].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  const projects: Record<string, number> = {};
  const files: Record<string, Record<string, number>> = {};
  const rows: Record<string, Record<string, Record<string, number>>> = {};
  for (const [project, fileRows] of sortedEntries(medians)) {
    projects[project] = hundredths(median([...fileRows.values()].flatMap((r) => [...r.values()])));
    const perFile: Record<string, number> = {};
    const perRow: Record<string, Record<string, number>> = {};
    for (const [file, ofFile] of sortedEntries(fileRows)) {
      const seconds = [...ofFile.values()];
      perFile[file] = hundredths(seconds.reduce((sum, s) => sum + s, 0) / seconds.length);
      perRow[file] = Object.fromEntries(
        sortedEntries(ofFile).map(([title, rowMedian]) => [title, hundredths(rowMedian)])
      );
    }
    files[project] = perFile;
    rows[project] = perRow;
  }
  return {
    files,
    projects,
    rows,
    source: {
      command,
      read,
      runs: reports.map(({ commit, run }) => ({ commit, run })),
    },
  };
}

class Stop extends Error {
  readonly status: number;

  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

export interface GhResult {
  readonly status: number | null;
  readonly signal?: number | string | undefined;
  readonly stderr: Buffer;
  readonly stdout: Buffer;
}

export type Reach = {
  readonly gh: (args: readonly string[]) => GhResult;
  readonly table: URL | string;
};

const hostReach: Reach = {
  gh: (args) => runTool("gh", args),
  table: new URL("../shard-weights.json", import.meta.url),
};

function runTool(file: string, args: readonly string[]): GhResult {
  const cmd = [file, ...args];
  let child: Bun.SyncSubprocess<"pipe", "pipe">;
  try {
    child = Bun.spawnSync(cmd, { maxBuffer: 1 << 30, stdin: "ignore" });
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    throw new Stop(`${cmd.join(" ")} could not start: ${reason}`, 1);
  }
  if (child.exitedDueToMaxBuffer) {
    throw new Stop(`${cmd.join(" ")} exceeded its output limit:\n${child.stderr}`, 1);
  }
  return {
    status: child.exitCode,
    signal: child.signalCode,
    stderr: child.stderr,
    stdout: child.stdout,
  };
}

function outputOf(result: GhResult, cmd: readonly string[]): Buffer {
  if (result.status !== 0) {
    const ending = endedHow({ exitCode: result.status, signalCode: result.signal ?? null });
    throw new Stop(`${cmd.join(" ")} ${ending}:\n${result.stderr}`, 1);
  }
  return result.stdout;
}

function gh(reach: Reach, args: readonly string[]): Buffer {
  return outputOf(reach.gh(args), ["gh", ...args]);
}

type Artifact = {
  readonly id: number;
  readonly expired: boolean;
  readonly workflow_run?: {
    readonly id: number;
    readonly head_branch: string;
    readonly head_sha: string;
  } | null;
};

const pagesAtMost = 10;

type RunArtifact = { readonly commit: string; readonly id: number; readonly run: number };

function mainArtifacts(count: number, reach: Reach): RunArtifact[] {
  const runs: Artifact[] = [];
  for (let page = 1; page <= pagesAtMost && runs.length < count; page += 1) {
    const listed = JSON.parse(
      gh(reach, [
        "api",
        `repos/{owner}/{repo}/actions/artifacts?name=${artifactName}&per_page=100&page=${page}`,
      ]).toString()
    ) as { artifacts: readonly Artifact[] };
    runs.push(
      ...listed.artifacts.filter(
        (artifact) =>
          !artifact.expired &&
          artifact.workflow_run != null &&
          (artifact.workflow_run.head_branch === "main" ||
            artifact.workflow_run.head_branch.startsWith("gh-readonly-queue/main/"))
      )
    );
    if (listed.artifacts.length < 100) break;
  }
  if (runs.length < count) {
    throw new Stop(
      `the newest ${pagesAtMost * 100} ${artifactName} artifacts hold ${runs.length} of main's ` +
        `full-lane runs, fewer than the ${count} asked for: ask for fewer`,
      1
    );
  }
  return runs.slice(0, count).map((artifact) => {
    const run = artifact.workflow_run as NonNullable<Artifact["workflow_run"]>;
    return { commit: run.head_sha, id: artifact.id, run: run.id };
  });
}

export function namedArtifactOf(
  run: number,
  { artifacts }: { readonly artifacts: readonly Artifact[] },
  runAnswer: () => { readonly head_sha: string }
): RunArtifact | { readonly refusal: string } {
  const artifact = artifacts.find((listed) => !listed.expired);
  if (artifact === undefined) {
    return {
      refusal:
        artifacts.length === 0
          ? `run ${run} has no ${artifactName} artifact: name a full-lane run whose first attempt ` +
            "uploaded its merged report"
          : `run ${run}'s ${artifactName} artifact has expired: name a newer full-lane run`,
    };
  }
  if (artifact.workflow_run) {
    return { commit: artifact.workflow_run.head_sha, id: artifact.id, run };
  }
  return { commit: runAnswer().head_sha, id: artifact.id, run };
}

function namedArtifact(run: number, reach: Reach): RunArtifact {
  const chosen = namedArtifactOf(
    run,
    JSON.parse(
      gh(reach, [
        "api",
        `repos/{owner}/{repo}/actions/runs/${run}/artifacts?name=${artifactName}`,
      ]).toString()
    ) as { artifacts: readonly Artifact[] },
    () =>
      JSON.parse(gh(reach, ["api", `repos/{owner}/{repo}/actions/runs/${run}`]).toString()) as {
        head_sha: string;
      }
  );
  if ("refusal" in chosen) throw new Stop(chosen.refusal, 1);
  return chosen;
}

function readReport(
  { commit, id, run }: RunArtifact,
  cache: string,
  reach: Reach
): Parameters<typeof weightsOf>[0][number] {
  const file = join(cache, `${run}.json`);
  const zip = join(cache, `${run}.zip`);
  try {
    if (!existsSync(file)) {
      writeFileSync(zip, gh(reach, ["api", `repos/{owner}/{repo}/actions/artifacts/${id}/zip`]));
      const args = ["-p", zip, "report.json"];
      writeFileSync(file, outputOf(runTool("unzip", args), ["unzip", ...args]));
    }
  } finally {
    rmSync(zip, { force: true });
  }
  const rows = rowTimes(JSON.parse(readFileSync(file, "utf8")));
  console.error(`run ${run} at ${commit.slice(0, 10)}: ${rows.size} rows`);
  return { commit, rows, run };
}

function parseArguments(args: readonly string[]): {
  readonly cache: string | undefined;
  readonly count: number;
  readonly runs: number[];
} {
  try {
    const { positionals, values } = parseArgs({
      allowPositionals: true,
      args: [...args],
      options: {
        cache: { type: "string" },
        main: { type: "string" },
        run: { multiple: true, type: "string" },
      },
      strict: true,
    });
    const count = Number(values.main);
    if (positionals.length > 0 || !Number.isInteger(count) || count < 1) throw new Error(usage);
    const named = (values.run ?? []).map(Number);
    if (named.some((run) => !Number.isSafeInteger(run) || run < 1)) throw new Error(usage);
    return { cache: values.cache, count, runs: [...new Set(named)] };
  } catch {
    throw new Stop(usage, 2);
  }
}

export function shardWeights(args: readonly string[], reach: Reach = hostReach): number {
  let made: string | undefined;
  try {
    const { cache: named, count, runs } = parseArguments(args);
    let cache: string;
    if (named === undefined) {
      made = mkdtempSync(join(tmpdir(), "shard-weights-"));
      cache = made;
    } else {
      cache = named;
      mkdirSync(cache, { recursive: true });
    }
    const artifacts = mainArtifacts(count, reach);
    for (const run of runs) {
      if (!artifacts.some((artifact) => artifact.run === run)) {
        artifacts.push(namedArtifact(run, reach));
      }
    }
    const weights = weightsOf(
      artifacts.map((artifact) => readReport(artifact, cache, reach)),
      new Date().toISOString(),
      `bun e2e/tools/shard-weights.ts --main ${count}${runs.map((run) => ` --run ${run}`).join("")}`
    );
    const out = reach.table;
    writeFileSync(out, `${JSON.stringify(weights, null, 2)}\n`);
    const files = Object.values(weights.files).reduce(
      (sum, perFile) => sum + Object.keys(perFile).length,
      0
    );
    console.error(
      `wrote ${out instanceof URL ? out.pathname : out}: ` +
        `${Object.keys(weights.projects).length} projects, ${files} files`
    );
    return 0;
  } catch (error) {
    if (!(error instanceof Stop)) throw error;
    console.error(error.message);
    return error.status;
  } finally {
    if (made !== undefined) rmSync(made, { force: true, recursive: true });
  }
}

if (import.meta.main) process.exit(shardWeights(process.argv.slice(2)));
