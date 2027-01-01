import { type SpawnSyncReturns, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";

import type { ListedRow } from "../configurations";
import { median, type ShardWeights } from "../shard-split";
import { listedRows } from "./listed-rows";

const cacheFormat = 3;

const usage =
  "usage: bun e2e/tools/shard-weights.ts --main <count> [--run <id>]... [--cache <dir>]\n" +
  "  --main   how many of Main cache's newest runs on main whose Bazel results hold a browser\n" +
  "           shard's report to read\n" +
  "  --run    the id of a run whose Bazel results to read as well, repeatable: one on a pull\n" +
  "           request's branch, run from that branch, so the rows it adds are placed by their\n" +
  "           measured time before main's runs hold them; a run on another branch is read only\n" +
  "           when named\n" +
  "  --cache  a directory that keeps what each artifact's browser shard reports say, as\n" +
  `           <artifact id>.v${cacheFormat}.json, between runs\n` +
  "The table holds the rows `playwright test --list` lists in this checkout. A listed row takes\n" +
  "the median of the times the reports read give it; one they give no time keeps its time from\n" +
  "the table this one replaces, and has no row if that table has none. A row the list does not\n" +
  "hold leaves the table. Reports give times only: a missing, failed, cut-off or older report\n" +
  "adds no row and removes none.";

const ciArtifact = "bazel-bep";
const mainCacheArtifact = "bazel-bep-web";
const shardReport =
  /^(?:test-reports|failed-tests)\/packages\/dispatch\/(e2e_(?:full|layout)_shard_\d+)\/test\.xml$/;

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

function rowKey(project: string, file: string, title: string): string {
  return JSON.stringify([project, file, title]);
}

export function junitRows(xml: string): Map<string, number | null> {
  const rows = new Map<string, number | null>();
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
    if (project === undefined || name === undefined || file === undefined) continue;
    const prefix = `[${project}] `;
    const title = name.startsWith(prefix) ? name.slice(prefix.length) : name;
    const seconds = Number(time);
    rows.set(
      rowKey(project, file, title),
      time !== undefined && Number.isFinite(seconds) && seconds >= 0 ? seconds : null
    );
  }
  return rows;
}

type Report = {
  readonly run: number;
  readonly commit: string;
  readonly rows: Map<string, number | null>;
};

type Weighed = {
  readonly weights: ShardWeights;
  readonly timed: number;
  readonly kept: number;
  readonly untimed: number;
  readonly dropped: number;
  readonly unlisted: number;
};

export function weightsOf(
  previous: ShardWeights,
  listed: ReadonlySet<string>,
  reports: readonly Report[],
  read: string,
  command: string
): Weighed {
  const times = new Map<string, number[]>();
  const unlisted = new Set<string>();
  for (const report of reports) {
    for (const [row, seconds] of report.rows) {
      if (seconds === null) continue;
      if (!listed.has(row)) {
        unlisted.add(row);
        continue;
      }
      const measured = times.get(row) ?? [];
      times.set(row, measured);
      measured.push(seconds);
    }
  }
  let timed = 0;
  let kept = 0;
  const medians = new Map<string, Map<string, Map<string, number>>>();
  for (const row of listed) {
    const [project, file, title] = JSON.parse(row) as [string, string, string];
    const measured = times.get(row);
    const seconds =
      measured === undefined ? previous.rows[project]?.[file]?.[title] : median(measured);
    if (seconds === undefined) continue;
    if (measured === undefined) kept += 1;
    else timed += 1;
    const files = medians.get(project) ?? new Map<string, Map<string, number>>();
    medians.set(project, files);
    const ofFile = files.get(file) ?? new Map<string, number>();
    files.set(file, ofFile);
    ofFile.set(title, seconds);
  }
  let dropped = 0;
  for (const [project, fileRows] of Object.entries(previous.rows)) {
    for (const [file, titles] of Object.entries(fileRows)) {
      for (const title of Object.keys(titles)) {
        if (!listed.has(rowKey(project, file, title))) dropped += 1;
      }
    }
  }
  const hundredths = (seconds: number) => Math.round(seconds * 100) / 100;
  const sortedEntries = <V>(map: ReadonlyMap<string, V>) =>
    [...map].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  const projects: Record<string, number> = {};
  const files: Record<string, Record<string, number>> = {};
  const rows: Record<string, Record<string, Record<string, number>>> = {};
  for (const [project, fileRows] of sortedEntries(medians)) {
    const ofProject = sortedEntries(fileRows);
    projects[project] = hundredths(median(ofProject.flatMap(([, ofFile]) => [...ofFile.values()])));
    const perFile: Record<string, number> = {};
    const perRow: Record<string, Record<string, number>> = {};
    for (const [file, ofFile] of ofProject) {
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
  if (kept > 0) {
    runs.push(
      ...previous.source.runs.filter(({ run }) => !runs.some((ofRun) => ofRun.run === run))
    );
  }
  return {
    dropped,
    kept,
    timed,
    unlisted: unlisted.size,
    untimed: listed.size - timed - kept,
    weights: { files, projects, rows, source: { command, read, runs } },
  };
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
  readonly list: () => Promise<readonly ListedRow[]>;
  readonly table: URL | string;
};

const hostReach: Reach = {
  gh: (args) => spawnSync("gh", args, { maxBuffer: 1 << 30 }),
  list: listedRows,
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

type ShardRows = { readonly digest: string; readonly rows: [string, number | null][] };

type ArtifactRows = { readonly cut: string[]; readonly shards: ShardRows[] };

function unzip(args: readonly string[]): string {
  const result = spawnSync("unzip", args, { maxBuffer: 1 << 30 });
  if (result.status !== 0) {
    throw new Stop(`unzip ${args.join(" ")} exited ${result.status}:\n${result.stderr}`, 1);
  }
  return result.stdout.toString();
}

function artifactRowsOf({ id }: RunArtifact, cache: string, reach: Reach): ArtifactRows {
  const file = join(cache, `${id}.v${cacheFormat}.json`);
  if (!existsSync(file)) {
    const zip = join(cache, `${id}.zip`);
    try {
      writeFileSync(zip, gh(reach, ["api", `repos/{owner}/{repo}/actions/artifacts/${id}/zip`]));
      const cut: string[] = [];
      const shards = unzip(["-Z1", zip])
        .split("\n")
        .flatMap((name) => {
          const target = shardReport.exec(name)?.[1];
          if (target === undefined) return [];
          const xml = unzip(["-p", zip, name]);
          if (!/<\/testsuites>\s*$/.test(xml)) {
            cut.push(name);
            return [];
          }
          return [
            { digest: createHash("sha256").update(xml).digest("hex"), rows: [...junitRows(xml)] },
          ];
        });
      writeFileSync(file, `${JSON.stringify({ cut, shards })}\n`);
    } finally {
      rmSync(zip, { force: true });
    }
  }
  return JSON.parse(readFileSync(file, "utf8")) as ArtifactRows;
}

function reportOf(
  artifact: RunArtifact,
  cache: string,
  reach: Reach,
  read: Set<string>,
  listed: ReadonlySet<string>
): Report | undefined {
  const { cut, shards } = artifactRowsOf(artifact, cache, reach);
  const fresh = shards.filter(({ digest }) => !read.has(digest));
  if (fresh.length === 0) return undefined;
  const rows = new Map<string, number | null>();
  for (const { digest, rows: shardRows } of fresh) {
    read.add(digest);
    for (const [row, seconds] of shardRows) rows.set(row, seconds);
  }
  const timed = [...rows].filter(([, seconds]) => seconds !== null);
  const unlisted = timed.filter(([row]) => !listed.has(row)).length;
  console.error(
    `run ${artifact.run} at ${artifact.commit.slice(0, 10)}: ${timed.length} timed rows from ` +
      `${fresh.length} shard reports, ${unlisted} of them not listed in this checkout` +
      (cut.length === 0 ? "" : `; not read, as each ends before </testsuites>: ${cut.join(", ")}`)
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

export async function shardWeights(
  args: readonly string[],
  reach: Reach = hostReach
): Promise<number> {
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
    let listed: ReadonlySet<string>;
    try {
      listed = new Set(
        (await reach.list()).map(({ project, file, title }) => rowKey(project, file, title))
      );
    } catch (error) {
      throw new Stop(
        "this checkout's tests could not be listed, so the table is left as it is; the specs " +
          `import @legion/contracts, which \`bun run build:contracts\` builds:\n${String(error)}`,
        1
      );
    }
    if (listed.size === 0) {
      throw new Stop("playwright test --list lists no test in this checkout", 1);
    }
    const read = new Set<string>();
    const reports: Report[] = [];
    const candidates = mainArtifacts(reach);
    for (const artifact of candidates) {
      if (reports.length === count) break;
      const report = reportOf(artifact, cache, reach, read, listed);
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
      const report = reportOf(namedArtifact(run, reach), cache, reach, read, listed);
      if (report === undefined) {
        throw new Stop(
          `run ${run}'s Bazel results hold no browser shard's report, or only reports another ` +
            "run read already gave",
          1
        );
      }
      reports.push(report);
    }
    const { dropped, kept, timed, unlisted, untimed, weights } = weightsOf(
      previous,
      listed,
      reports,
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
        `${Object.keys(weights.projects).length} projects, ${files} files, ${timed + kept} rows: ` +
        `${timed} timed by the runs read, ${kept} kept from the table this one replaces; ` +
        `${dropped} rows of that table left as this checkout does not list them; ` +
        `${untimed} listed rows have no time; ${unlisted} rows the runs time are not listed here`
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

if (import.meta.main) process.exit(await shardWeights(process.argv.slice(2)));
