import { type SpawnSyncReturns, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";

import { titleSeparator } from "../configurations";
import { median, type ShardWeights } from "../shard-split";

const cacheFormat = 2;

const usage =
  "usage: bun e2e/tools/shard-weights.ts --main <count> [--run <id>]... [--cache <dir>]\n" +
  "  --main   how many of Main cache's newest runs on main whose Bazel results hold a browser\n" +
  "           shard's report to read\n" +
  "  --run    the id of a run whose Bazel results to read as well, repeatable: one on a pull\n" +
  "           request's branch, so the rows it adds are placed by their measured time\n" +
  "           before main's runs hold them; a run on another branch is read only when named\n" +
  "  --cache  a directory that keeps what each artifact's reports and record say, as\n" +
  `           <artifact id>.v${cacheFormat}.json, between runs\n` +
  "A project's file that no report read holds keeps its rows from the table this one replaces,\n" +
  "and so does a row a report holds with no time, one Playwright skipped, stopped or did not run.\n" +
  "A row no report holds goes only when a run holds its file whose record says Bazel judged\n" +
  "every browser shard target it ran and each left Playwright's own report; otherwise it keeps\n" +
  "its earlier time too.";

const ciArtifact = "bazel-bep";
const mainCacheArtifact = "bazel-bep-web";
const shardReport =
  /^(?:test-reports|failed-tests)\/packages\/dispatch\/(e2e_(?:full|layout)_shard_\d+)\/test\.xml$/;
const shardLabel = /^\/\/packages\/dispatch:(e2e_(?:full|layout)_shard_\d+)$/;
const record = "ci-failed-targets.json";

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
    rows.set(JSON.stringify([project, file, title]), time === undefined ? null : Number(time));
  }
  return rows;
}

type Labels = readonly { readonly label?: unknown }[] | undefined;

type FailedTargets = {
  readonly version?: unknown;
  readonly command?: unknown;
  readonly termination?: unknown;
  readonly event_file?: unknown;
  readonly test_summaries?: Labels;
  readonly unjudged_targets?: Labels;
};

function incomplete(
  text: string | undefined,
  playwright: ReadonlyMap<string, boolean>
): string | null {
  if (text === undefined) return `the artifact holds no ${record}`;
  let found: FailedTargets;
  try {
    found = JSON.parse(text) as FailedTargets;
  } catch {
    return `${record} is not JSON`;
  }
  if (found.version !== 1 || found.command !== "test") {
    return `${record} is not a version 1 record of a bazel test command`;
  }
  if (found.termination !== "exited") return `bazel test ended ${String(found.termination)}`;
  if (found.event_file !== "complete") return `its event file is ${String(found.event_file)}`;
  const targets = (labels: Labels) =>
    new Set(
      (labels ?? []).flatMap(({ label }) => {
        const target = typeof label === "string" ? shardLabel.exec(label)?.[1] : undefined;
        return target === undefined ? [] : [target];
      })
    );
  const unjudged = targets(found.unjudged_targets);
  if (unjudged.size > 0) return `${unjudged.size} browser shard targets have no verdict`;
  const judged = [...targets(found.test_summaries)];
  if (judged.length === 0) return "it judged no browser shard target";
  const without = judged.filter((target) => playwright.get(target) !== true).sort();
  if (without.length > 0) return `${without.join(", ")} left no Playwright report`;
  return null;
}

type Report = {
  readonly run: number;
  readonly commit: string;
  readonly rows: Map<string, number | null>;
  readonly whole: ReadonlySet<string>;
};

export function weightsOf(
  previous: ShardWeights,
  reports: readonly Report[],
  read: string,
  command: string
): ShardWeights {
  const byRow = new Map<string, number[]>();
  for (const report of reports) {
    for (const [row, seconds] of report.rows) {
      const times = byRow.get(row) ?? [];
      byRow.set(row, times);
      if (seconds !== null) times.push(seconds);
    }
  }
  const settled = new Set(reports.flatMap(({ whole }) => [...whole]));
  let carried = false;
  const medians = new Map<string, Map<string, Map<string, number>>>();
  const rowsOf = (project: string, file: string) => {
    const files = medians.get(project) ?? new Map<string, Map<string, number>>();
    medians.set(project, files);
    const ofFile = files.get(file) ?? new Map<string, number>();
    files.set(file, ofFile);
    return ofFile;
  };
  for (const [row, times] of byRow) {
    const [project = "", file = "", ...titles] = JSON.parse(row) as string[];
    const title = titles.join(titleSeparator);
    const ofFile = rowsOf(project, file);
    const seconds = times.length > 0 ? median(times) : previous.rows[project]?.[file]?.[title];
    if (seconds === undefined) continue;
    if (times.length === 0) carried = true;
    ofFile.set(title, seconds);
  }
  for (const [project, fileRows] of Object.entries(previous.rows)) {
    for (const [file, titles] of Object.entries(fileRows)) {
      if (settled.has(JSON.stringify([project, file]))) continue;
      const ofFile = rowsOf(project, file);
      for (const [title, seconds] of Object.entries(titles)) {
        if (ofFile.has(title)) continue;
        ofFile.set(title, seconds);
        carried = true;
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
    const kept = sortedEntries(fileRows).filter(([, ofFile]) => ofFile.size > 0);
    if (kept.length === 0) continue;
    projects[project] = hundredths(median(kept.flatMap(([, ofFile]) => [...ofFile.values()])));
    const perFile: Record<string, number> = {};
    const perRow: Record<string, Record<string, number>> = {};
    for (const [file, ofFile] of kept) {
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

type ArtifactRows = { readonly incomplete: string | null; readonly shards: ShardRows[] };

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
      const names = unzip(["-Z1", zip]).split("\n");
      const playwright = new Map<string, boolean>();
      const shards = names.flatMap((name) => {
        const target = shardReport.exec(name)?.[1];
        if (target === undefined) return [];
        const xml = unzip(["-p", zip, name]);
        const tags = xml.replace(/<!\[CDATA\[[\s\S]*?\]\]>/g, "");
        playwright.set(
          target,
          playwright.get(target) === true || /<testsuite\s[^>]*\bhostname="/.test(tags)
        );
        return [
          { digest: createHash("sha256").update(xml).digest("hex"), rows: [...junitRows(xml)] },
        ];
      });
      const verdict = incomplete(
        names.includes(record) ? unzip(["-p", zip, record]) : undefined,
        playwright
      );
      writeFileSync(file, `${JSON.stringify({ incomplete: verdict, shards })}\n`);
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
  read: Set<string>
): Report | undefined {
  const { incomplete: why, shards } = artifactRowsOf(artifact, cache, reach);
  const fresh = shards.filter(({ digest }) => !read.has(digest));
  if (fresh.length === 0) return undefined;
  const rows = new Map<string, number | null>();
  for (const { digest, rows: shardRows } of fresh) {
    read.add(digest);
    for (const [row, seconds] of shardRows) rows.set(row, seconds);
  }
  const whole = new Set<string>();
  if (why === null) {
    for (const { rows: shardRows } of shards) {
      for (const [row] of shardRows) {
        const [project, file] = JSON.parse(row) as string[];
        whole.add(JSON.stringify([project, file]));
      }
    }
  }
  console.error(
    `run ${artifact.run} at ${artifact.commit.slice(0, 10)}: ${rows.size} rows from ` +
      `${fresh.length} shard reports; ` +
      (why === null
        ? "every browser shard target it judged left Playwright's report"
        : `${why}, so a row it does not hold keeps its earlier time`)
  );
  return { commit: artifact.commit, rows, run: artifact.run, whole };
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
      for (const [row, seconds] of report.rows) {
        if (seconds === null) continue;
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
