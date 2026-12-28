import { type SpawnSyncReturns, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";

import { titleSeparator } from "../configurations";
import { median, type ShardWeights } from "../shard-split";

const usage =
  "usage: bun e2e/tools/shard-weights.ts --main <count> [--run <id>]... [--cache <dir>]\n" +
  "  --main   how many of Main cache's newest runs on main whose Bazel results hold a browser\n" +
  "           shard's report to read\n" +
  "  --run    the id of a run whose Bazel results to read as well, repeatable: one on a pull\n" +
  "           request's branch, so the rows it adds or slows are placed by their measured time\n" +
  "           before main's runs hold them; a run on another branch is read only when named\n" +
  "  --cache  a directory that keeps each artifact's rows as <artifact id>.json between runs\n" +
  "A project's file that no report read holds keeps its rows from the table this one replaces.";

// ci.yaml's job uploads its Bazel results as bazel-bep, and main-cache.yaml's part that tests
// packages/dispatch as bazel-bep-web. Each holds the JUnit report Playwright wrote for each browser
// shard it ran, under test-reports/packages/dispatch/e2e_full_shard_<n>/test.xml.
const ciArtifact = "bazel-bep";
const mainCacheArtifact = "bazel-bep-web";
const shardReport = /^test-reports\/packages\/dispatch\/e2e_full_shard_\d+\/test\.xml$/;

const entities: Readonly<Record<string, string>> = {
  amp: "&",
  apos: "'",
  gt: ">",
  lt: "<",
  quot: '"',
};

function attributes(tag: string): Map<string, string> {
  const found = new Map<string, string>();
  for (const [, name = "", value = ""] of tag.matchAll(/(\w+)="([^"]*)"/g)) {
    found.set(
      name,
      value.replace(/&(amp|apos|gt|lt|quot);/g, (_, entity: string) => entities[entity] ?? "")
    );
  }
  return found;
}

// Playwright's JUnit reporter writes one testsuite per project and file (hostname is the project,
// name the file) and one testcase per row: its name is "[project] " and the row's titles joined by
// titleSeparator, and its time the seconds of every attempt the row ran, summed. A skipped row has
// no time. Text is CDATA, which the scan drops first, so a row's output cannot read as a tag.
export function junitRows(xml: string): Map<string, number> {
  const rows = new Map<string, number>();
  let project: string | undefined;
  const tags = xml.replace(/<!\[CDATA\[[\s\S]*?\]\]>/g, "");
  for (const [, element, tag = ""] of tags.matchAll(/<(testsuite|testcase)\s([^>]*)>/g)) {
    const found = attributes(tag);
    if (element === "testsuite") {
      project = found.get("hostname");
      continue;
    }
    const name = found.get("name");
    const file = found.get("classname");
    const time = found.get("time");
    if (project === undefined || name === undefined || file === undefined || time === undefined) {
      continue;
    }
    const prefix = `[${project}] `;
    const title = name.startsWith(prefix) ? name.slice(prefix.length) : name;
    rows.set(JSON.stringify([project, file, title]), Number(time));
  }
  return rows;
}

type Report = { readonly run: number; readonly commit: string; readonly rows: Map<string, number> };

export function weightsOf(
  previous: ShardWeights,
  reports: readonly Report[],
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
  let carried = false;
  for (const [project, fileRows] of Object.entries(previous.rows)) {
    const files = medians.get(project) ?? new Map<string, Map<string, number>>();
    medians.set(project, files);
    for (const [file, titles] of Object.entries(fileRows)) {
      if (files.has(file)) continue;
      files.set(file, new Map(Object.entries(titles)));
      carried = true;
    }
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
  const runs = reports.map(({ commit, run }) => ({ commit, run }));
  if (carried) {
    runs.push(...previous.source.runs.filter(({ run }) => !runs.some((kept) => kept.run === run)));
  }
  return { files, projects, rows, source: { command, read, runs } };
}

class Stop extends Error {
  readonly status: number;

  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

export type GhResult = Pick<SpawnSyncReturns<Buffer>, "status" | "stderr" | "stdout">;

export type Reach = {
  readonly gh: (args: readonly string[]) => GhResult;
  readonly table: URL | string;
};

const hostReach: Reach = {
  gh: (args) => spawnSync("gh", args, { maxBuffer: 1 << 30 }),
  table: new URL("../shard-weights.json", import.meta.url),
};

function gh(reach: Reach, args: readonly string[]): Buffer {
  const result = reach.gh(args);
  if (result.status !== 0) {
    throw new Stop(`gh ${args.join(" ")} exited ${result.status}:\n${result.stderr}`, 1);
  }
  return result.stdout;
}

type Artifact = {
  readonly id: number;
  readonly name: string;
  readonly expired: boolean;
  readonly workflow_run?: {
    readonly id: number;
    readonly head_branch: string;
    readonly head_sha: string;
  } | null;
};

const pagesAtMost = 10;

type RunArtifact = { readonly commit: string; readonly id: number; readonly run: number };

// main-cache.yaml's runs of pushes to main, the newest first.
function mainArtifacts(reach: Reach): RunArtifact[] {
  const kept: Artifact[] = [];
  for (let page = 1; page <= pagesAtMost; page += 1) {
    const listed = JSON.parse(
      gh(reach, [
        "api",
        `repos/{owner}/{repo}/actions/artifacts?name=${mainCacheArtifact}&per_page=100&page=${page}`,
      ]).toString()
    ) as { artifacts: readonly Artifact[] };
    kept.push(
      ...listed.artifacts.filter(
        (artifact) =>
          !artifact.expired &&
          artifact.workflow_run != null &&
          artifact.workflow_run.head_branch === "main"
      )
    );
    if (listed.artifacts.length < 100) break;
  }
  return kept.map((artifact) => {
    const run = artifact.workflow_run as NonNullable<Artifact["workflow_run"]>;
    return { commit: run.head_sha, id: artifact.id, run: run.id };
  });
}

function namedArtifact(run: number, reach: Reach): RunArtifact {
  const { artifacts } = JSON.parse(
    gh(reach, ["api", `repos/{owner}/{repo}/actions/runs/${run}/artifacts?per_page=100`]).toString()
  ) as { readonly artifacts: readonly Artifact[] };
  const named = artifacts.filter(
    (artifact) => artifact.name === ciArtifact || artifact.name === mainCacheArtifact
  );
  const artifact = named.find((listed) => !listed.expired);
  if (artifact === undefined) {
    throw new Stop(
      named.length === 0
        ? `run ${run} has no ${ciArtifact} or ${mainCacheArtifact} artifact: name a run of ci or ` +
            "of Main cache"
        : `run ${run}'s Bazel results have expired: name a newer run`,
      1
    );
  }
  if (artifact.workflow_run) {
    return { commit: artifact.workflow_run.head_sha, id: artifact.id, run };
  }
  const answer = JSON.parse(
    gh(reach, ["api", `repos/{owner}/{repo}/actions/runs/${run}`]).toString()
  ) as { readonly head_sha: string };
  return { commit: answer.head_sha, id: artifact.id, run };
}

type ShardRows = { readonly digest: string; readonly rows: [string, number][] };

function unzip(args: readonly string[]): string {
  const result = spawnSync("unzip", args, { maxBuffer: 1 << 30 });
  if (result.status !== 0) {
    throw new Stop(`unzip ${args.join(" ")} exited ${result.status}:\n${result.stderr}`, 1);
  }
  return result.stdout.toString();
}

function shardRowsOf({ id }: RunArtifact, cache: string, reach: Reach): ShardRows[] {
  const file = join(cache, `${id}.json`);
  if (!existsSync(file)) {
    const zip = join(cache, `${id}.zip`);
    try {
      writeFileSync(zip, gh(reach, ["api", `repos/{owner}/{repo}/actions/artifacts/${id}/zip`]));
      const shards = unzip(["-Z1", zip])
        .split("\n")
        .filter((name) => shardReport.test(name))
        .map((name) => {
          const xml = unzip(["-p", zip, name]);
          return {
            digest: createHash("sha256").update(xml).digest("hex"),
            rows: [...junitRows(xml)],
          };
        });
      writeFileSync(file, `${JSON.stringify(shards)}\n`);
    } finally {
      rmSync(zip, { force: true });
    }
  }
  return JSON.parse(readFileSync(file, "utf8")) as ShardRows[];
}

// A shard whose result Bazel took from its cache reports the run that measured it, byte for byte,
// so a report read once is not counted again.
function reportOf(
  artifact: RunArtifact,
  cache: string,
  reach: Reach,
  read: Set<string>
): Report | undefined {
  const fresh = shardRowsOf(artifact, cache, reach).filter(({ digest }) => !read.has(digest));
  if (fresh.length === 0) return undefined;
  const rows = new Map<string, number>();
  for (const { digest, rows: shardRows } of fresh) {
    read.add(digest);
    for (const [row, seconds] of shardRows) rows.set(row, seconds);
  }
  console.error(
    `run ${artifact.run} at ${artifact.commit.slice(0, 10)}: ${rows.size} rows from ` +
      `${fresh.length} shard reports`
  );
  return { commit: artifact.commit, rows, run: artifact.run };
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
    const previous = JSON.parse(readFileSync(reach.table, "utf8")) as ShardWeights;
    const read = new Set<string>();
    const reports: Report[] = [];
    const candidates = mainArtifacts(reach);
    for (const artifact of candidates) {
      if (reports.length === count) break;
      const report = reportOf(artifact, cache, reach, read);
      if (report) reports.push(report);
    }
    if (reports.length < count) {
      throw new Stop(
        `${reports.length} of Main cache's ${candidates.length} runs on main with Bazel results ` +
          `hold a browser shard's report, fewer than the ${count} asked for: ask for fewer`,
        1
      );
    }
    for (const run of runs) {
      if (reports.some((report) => report.run === run)) continue;
      const report = reportOf(namedArtifact(run, reach), cache, reach, read);
      if (report === undefined) {
        throw new Stop(
          `run ${run}'s Bazel results hold no browser shard's report, or only reports another ` +
            "run read already gave",
          1
        );
      }
      reports.push(report);
    }
    const weights = weightsOf(
      previous,
      reports,
      new Date().toISOString(),
      `bun e2e/tools/shard-weights.ts --main ${count}${runs.map((run) => ` --run ${run}`).join("")}`
    );
    const out = reach.table;
    writeFileSync(out, `${JSON.stringify(weights, null, 2)}\n`);
    const measured = new Set<string>();
    for (const report of reports) {
      for (const row of report.rows.keys()) {
        const [project, file] = JSON.parse(row) as string[];
        measured.add(JSON.stringify([project, file]));
      }
    }
    const files = Object.values(weights.files).reduce(
      (sum, perFile) => sum + Object.keys(perFile).length,
      0
    );
    console.error(
      `wrote ${out instanceof URL ? out.pathname : out}: ` +
        `${Object.keys(weights.projects).length} projects, ${files} files, ` +
        `${measured.size} of them measured by the runs read and the rest kept from the table`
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
