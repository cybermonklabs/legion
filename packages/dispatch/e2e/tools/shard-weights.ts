/** `bun e2e/tools/shard-weights.ts --main <count> [--run <id>]... [--cache <dir>]`: reads the
 *  newest <count> merged reports of main's full-lane runs, and that of each run `--run` names,
 *  and writes `e2e/shard-weights.json`, the row times `e2e/shard-split.ts` places a sharded run's
 *  rows by.
 *
 * Run it from packages/dispatch, with `gh` signed in to a token that reads this repository's
 * Actions artifacts. Two steps upload a run's merged report, whose report.json holds each row of
 * the shard and alone legs whose blob report the run has, with its time: the `browser-report` job
 * of .github/workflows/ci.yaml, in a run that requested the full lane, and the merge job of
 * .github/workflows/dispatch-browser.yaml, which the nightly calls. Each uploads report.json and
 * report-html of one directory, and actions/upload-artifact roots a zip of several paths at their
 * common directory, so report.json is at the root of either zip. The tool reads each step's
 * artifact name on a run's first attempt from the workflow files as they stand (`reportUploads`
 * says how it finds each step), and refuses where a step is missing or its name holds an
 * expression it does not read. It lists the artifacts of both names, newest first, a hundred to a
 * call, until it has <count> of main's, and downloads each report it reads: about <count> + 4
 * calls of the repository's shared hourly budget, and three more for each run `--run` names. It
 * keeps the reports of a merge group's run (branch `gh-readonly-queue/main/...`) and of main's
 * own (the nightly, and ci.yaml's daily run), which run the full lane; a pull request's run is
 * passed over unless `--run` names it, since it times the pull request's code and not main's.
 * `--cache <dir>` keeps each extracted report as <dir>/<run id>.json and reads it from there next
 * time instead of downloading it again; each zip it downloads is deleted once extracted, so only
 * <run id>.json is kept. Without `--cache` the tool works in a temporary directory, which it
 * removes when it ends, whether it succeeded or failed.
 *
 * `--run <id>`, which may be given more than once, is for a pull request that adds or grows
 * files. Main's reports hold none of their new rows until the files land, so until then the split
 * places those by their project's median row, however long they take. The pull request's own
 * full-lane run - a run under the `lane:dispatch_browser` label, which uploads the same merged
 * report - has measured them: named with `--run`, its
 * report joins main's, each row's median is over every report that holds it, and the new files'
 * rows are placed by their measured time before main's reports hold them. The next read from main
 * alone replaces those numbers once the files land. A named run's artifact is found by the run's
 * id under each name (`actions/runs/<id>/artifacts?name=<name>`), and whichever it has is read; a
 * run with neither, or whose artifact has expired, ends the tool, naming both names, and a run
 * named twice, or one that is also among main's newest <count>, is read once.
 *
 * What it writes, for each row that ran: the seconds every attempt of it took, summed, since a
 * retry is time its leg spent; the median of that over the reports, so one slow runner, which
 * slows every row of its leg alike, moves no row's number - the row's own weight; then the mean
 * of those medians over each file of each project, which is what a row the table does not hold
 * in a file it does is placed by, and the median over each project's rows, which is what a row
 * of a file the table has no entry for is placed by. Seconds are rounded to the hundredth.
 *
 * When to run it: each sharded leg prints how many of its rows were placed by their project's
 * median because their file has no entry here (`e2e/shard-reporter.ts`). Read on 2026-11-27 over
 * the 28 full-lane merge-group runs of 2026-11-26, the row-by-row placement at six legs put the
 * heaviest leg at 1.10 times the mean under a table four days old (at most 1.115) and
 * 1.04 under one seven days old (at most 1.05), against 1.04 for a fresh one; at four legs the
 * same tables gave 1.03 and 1.04, and placed by file 1.20 and 1.22, since each lacked files that
 * had landed since. The browser step's guard holds up to that 1.115, so each leg warns when the
 * table is more than 7 days old or a tenth of its rows are estimated (`tableWarnings`,
 * e2e/shard-split.ts): read it again then.
 */
import { type SpawnSyncReturns, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { titleSeparator } from "../configurations";
import { median, type ShardWeights } from "../shard-split";

const usage =
  "usage: bun e2e/tools/shard-weights.ts --main <count> [--run <id>]... [--cache <dir>]\n" +
  "  --main   how many of the newest merged reports of main's full-lane runs to read\n" +
  "  --run    the id of a full-lane run whose merged report to read as well, repeatable: a pull\n" +
  "           request's own, so the files it adds or grows are placed by their measured time\n" +
  "           before main's reports hold them; a pull request's run is read only when named\n" +
  "  --cache  a directory that keeps each report as <run id>.json between runs";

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

/** One report's rows that ran, each keyed by `project`, `file`, its `describe` titles and its own
 *  title as one JSON array, to the seconds all its attempts took. JSON is the separator-free way
 *  to key strings: a title may hold a newline, which Playwright allows, and it stays one title. */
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
    for (const child of suite.suites ?? []) walk(child, [...path, child.title ?? ""]);
  };
  // A report's top-level suites are its files, whose title is the file: no part of a row's title.
  for (const file of report.suites ?? []) walk(file, []);
  return rows;
}

/** The table of the reports given, each with the run and commit it came from. */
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
  // Each row's median, by project, then file, then the row's titles below its file.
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
  // A map's entries by key, in the order `.sort()` gives strings: by UTF-16 code unit.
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

/** What ends the tool before it writes the table: the message it prints to stderr, and the status
 *  it exits with, 1 for a failed call or read and 2 for a usage error. */
class Stop extends Error {
  readonly status: number;

  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

/** What one `gh` call gives back, in the fields the tool reads: its exit status, null when it
 *  did not exit, its stdout and its stderr, as `spawnSync` gives them. */
export type GhResult = Pick<SpawnSyncReturns<Buffer>, "status" | "stderr" | "stdout">;

/** The parts of the tool's reach a caller replaces: how it runs `gh`, the directory of the
 *  workflow files it reads the merged report's artifact names from, and the file it writes the
 *  table to. */
export type Reach = {
  readonly gh: (args: readonly string[]) => GhResult;
  readonly table: URL | string;
  readonly workflows: string;
};

/** The tool's own reach: the `gh` on PATH, the repository's .github/workflows, and
 *  e2e/shard-weights.json. */
const hostReach: Reach = {
  gh: (args) => spawnSync("gh", args, { maxBuffer: 1 << 30 }),
  table: new URL("../shard-weights.json", import.meta.url),
  workflows: fileURLToPath(new URL("../../../../.github/workflows", import.meta.url)),
};

/** `gh` with these arguments, run as `reach` runs it, its stdout as bytes; a failed call stops the
 *  tool with its stderr. */
function gh(reach: Reach, args: readonly string[]): Buffer {
  const result = reach.gh(args);
  if (result.status !== 0) {
    throw new Stop(`gh ${args.join(" ")} exited ${result.status}:\n${result.stderr}`, 1);
  }
  return result.stdout;
}

/** A step that uploads a run's merged report, found by keys its workflow already gives it: its
 *  file under .github/workflows, its job's id and its own `id:`, which carries a comment that this
 *  tool reads it. A workflow that runs only when another calls it names that `caller` too, whose
 *  `with:` gives the inputs its step's name reads. */
type ReportUpload = {
  readonly caller?: string;
  readonly file: string;
  readonly job: string;
  readonly step: string;
};

/** Every step that uploads a run's merged report. Their names are read from the steps as they
 *  stand (`reportArtifactNames`), so none is written here a second time. */
const reportUploads: readonly ReportUpload[] = [
  // A run that requested the full lane: a merge group's, a pull request's under a lane label or a
  // trusted approval of a large one, a full dispatch's, and the daily run on main.
  { file: "ci.yaml", job: "browser-report", step: "merged-report" },
  // The nightly's run of the full lane.
  {
    caller: "dispatch-browser-nightly.yaml",
    file: "dispatch-browser.yaml",
    job: "merge",
    step: "merged-report",
  },
];

/** The value of `key` in `value` where `value` is a mapping, else undefined: a YAML document read
 *  only as far as it holds the shape the tool reads. */
function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)[key]
    : undefined;
}

/** The workflow file `file` of the directory `workflows`: its path and its YAML, parsed; a file
 *  that cannot be read or parsed ends the tool. */
function workflowOf(workflows: string, file: string): { path: string; workflow: unknown } {
  const path = join(workflows, file);
  try {
    return { path, workflow: Bun.YAML.parse(readFileSync(path, "utf8")) };
  } catch (error) {
    throw new Stop(`cannot read ${path}: ${error instanceof Error ? error.message : error}`, 1);
  }
}

/** The one job of a workflow that calls another: the inputs it passes in its `with:`, its id and
 *  the path of the calling workflow. */
type WorkflowCall = { readonly inputs: unknown; readonly job: string; readonly path: string };

/** The job of `caller` that calls `file`; a caller with no such job, or more than one, ends the
 *  tool, which could not tell whose inputs name the artifact. */
function callOf(workflows: string, caller: string, file: string): WorkflowCall {
  const { path, workflow } = workflowOf(workflows, caller);
  const uses = `./.github/workflows/${file}`;
  const jobs = field(workflow, "jobs");
  const calls = (typeof jobs === "object" && jobs !== null ? Object.entries(jobs) : []).filter(
    ([, job]) => field(job, "uses") === uses
  );
  const [call] = calls;
  if (call === undefined || calls.length > 1) {
    throw new Stop(
      `${path} has ${calls.length} jobs whose uses is ${uses}: the tool reads the inputs of the ` +
        `one job that calls ${file}`,
      1
    );
  }
  return { inputs: field(call[1], "with"), job: call[0], path };
}

/** The artifact name the step `upload` names gives on a run's first attempt, read from the step
 *  itself: its `with:` `name`, each `${{ github.run_attempt }}` in it read as 1, and each
 *  `${{ inputs.<input> }}` as the caller of its workflow passes that input. A step that is
 *  missing, that is no actions/upload-artifact step with a name, or whose name holds any other
 *  expression ends the tool, naming the file and the step. */
function reportArtifactName(workflows: string, upload: ReportUpload): string {
  const { path, workflow } = workflowOf(workflows, upload.file);
  const steps = field(field(field(workflow, "jobs"), upload.job), "steps");
  const step = Array.isArray(steps)
    ? steps.find((listed) => field(listed, "id") === upload.step)
    : undefined;
  if (step === undefined) {
    throw new Stop(
      `${path} has no step with the id ${upload.step} in its job ${upload.job}: the upload of ` +
        "the merged report, whose artifact name the tool reads",
      1
    );
  }
  const at = `${path}, job ${upload.job}, step ${upload.step}`;
  const uses = field(step, "uses");
  const name = field(field(step, "with"), "name");
  if (
    typeof uses !== "string" ||
    !uses.startsWith("actions/upload-artifact@") ||
    typeof name !== "string"
  ) {
    throw new Stop(`${at} is no actions/upload-artifact step with a name: it names no artifact`, 1);
  }
  const known =
    upload.caller === undefined
      ? `\${{ github.run_attempt }}`
      : `\${{ github.run_attempt }} and \${{ inputs.<input> }} as ${upload.caller} passes it`;
  let call: WorkflowCall | undefined;
  const read = name.replace(/\$\{\{(.*?)\}\}/g, (expression, inner: string) => {
    const said = inner.trim();
    if (said === "github.run_attempt") return "1";
    const input = /^inputs\.([A-Za-z_][\w-]*)$/.exec(said)?.[1];
    if (input !== undefined && upload.caller !== undefined) {
      const passed = (call ??= callOf(workflows, upload.caller, upload.file));
      const value = field(passed.inputs, input);
      if (typeof value === "string" && !value.includes("${{")) return value;
      throw new Stop(
        `${at}: its name ${name} reads the input ${input}, which the job ${passed.job} of ` +
          `${passed.path} does not pass as a string with no expression`,
        1
      );
    }
    throw new Stop(
      `${at}: its name ${name} holds ${expression}, an expression the tool does not read ` +
        `(it reads ${known})`,
      1
    );
  });
  if (read.includes("${{")) {
    throw new Stop(`${at}: its name ${name} holds an expression with no end the tool can find`, 1);
  }
  return read;
}

/** The artifact names a run's merged report is uploaded under on its first attempt, one for each
 *  of `reportUploads` in its order, read from the workflow files in the directory `workflows`. */
export function reportArtifactNames(workflows: string): string[] {
  return reportUploads.map((upload) => reportArtifactName(workflows, upload));
}

/** An artifact as GitHub's API lists it, in the fields the tool reads; the API documents its
 *  `workflow_run` as nullable. */
type Artifact = {
  readonly id: number;
  readonly expired: boolean;
  readonly workflow_run?: {
    readonly id: number;
    readonly head_branch: string;
    readonly head_sha: string;
  } | null;
};

/** GitHub's answer to a listing of artifacts, in the field the tool reads. */
type ArtifactsAnswer = { readonly artifacts: readonly Artifact[] };

/** How many pages of a hundred artifacts the tool reads of each name's listing at most before it
 *  gives up: a pull request's run uploads the same artifact as main's do, and those are most of a
 *  listing - on 2026-11-22 the newest hundred of the one name the tool then read held eleven of
 *  main's runs. */
const pagesAtMost = 10;

/** A run's merged report artifact: its id, the run that uploaded it and the commit that run ran. */
type RunArtifact = { readonly commit: string; readonly id: number; readonly run: number };

/** One name's listing of artifacts as the tool reads it, a page at a time: the pages read, the
 *  artifacts of those not yet taken, newest first, and whether the last page read was its end. */
type Listing = { ended: boolean; readonly name: string; pages: number; unread: Artifact[] };

/** The artifacts of the newest `count` merged reports of main's full-lane runs under any of
 *  `names`, listed through `reach`, newest first. GitHub lists a name's artifacts newest first by
 *  id - read on 2026-12-07: a hundred in id order, whose `created_at` was not in order - so the
 *  tool merges the names' listings by id, reads a listing's next page only when the merge needs
 *  it, and takes a run listed more than once by its newest artifact alone. */
function mainArtifacts(names: readonly string[], count: number, reach: Reach): RunArtifact[] {
  const runs: RunArtifact[] = [];
  const listings: Listing[] = names.map((name) => ({ ended: false, name, pages: 0, unread: [] }));
  // The listing's newest artifact not yet taken, read from its next page where it holds none;
  // undefined once the listing has ended.
  const head = (listing: Listing): Artifact | undefined => {
    while (listing.unread.length === 0 && !listing.ended) {
      if (listing.pages === pagesAtMost) {
        const others = names.filter((name) => name !== listing.name);
        throw new Stop(
          `the newest ${pagesAtMost * 100} ${listing.name} artifacts` +
            (others.length > 0 ? `, and the ${others.join(" and ")} artifacts as new,` : "") +
            ` hold ${runs.length} of main's full-lane runs, fewer than the ${count} asked for: ` +
            "ask for fewer",
          1
        );
      }
      listing.pages += 1;
      const listed = JSON.parse(
        gh(reach, [
          "api",
          `repos/{owner}/{repo}/actions/artifacts?name=${listing.name}&per_page=100&page=${listing.pages}`,
        ]).toString()
      ) as ArtifactsAnswer;
      listing.unread = [...listed.artifacts];
      listing.ended = listed.artifacts.length < 100;
    }
    return listing.unread[0];
  };
  while (runs.length < count) {
    let newest: { readonly artifact: Artifact; readonly listing: Listing } | undefined;
    for (const listing of listings) {
      const artifact = head(listing);
      if (artifact !== undefined && (newest === undefined || artifact.id > newest.artifact.id)) {
        newest = { artifact, listing };
      }
    }
    if (newest === undefined) break;
    newest.listing.unread.shift();
    const { artifact } = newest;
    const run = artifact.workflow_run;
    if (
      !artifact.expired &&
      run != null &&
      (run.head_branch === "main" || run.head_branch.startsWith("gh-readonly-queue/main/")) &&
      !runs.some((taken) => taken.run === run.id)
    ) {
      runs.push({ commit: run.head_sha, id: artifact.id, run: run.id });
    }
  }
  if (runs.length < count) {
    throw new Stop(
      `the ${names.join(" and ")} artifacts hold ${runs.length} of main's full-lane runs, fewer ` +
        `than the ${count} asked for: ask for fewer`,
      1
    );
  }
  return runs;
}

/** The choice `namedArtifact` makes over GitHub's answers for run `run`, one for each name its
 *  merged report may be uploaded under, each paired with that name: the first artifact they list
 *  that has not expired, with the commit that artifact's `workflow_run` names, else the commit of
 *  `runAnswer()`, the run's own answer, which is asked for only then; or, when no answer lists an
 *  artifact or every one listed has expired, why the run is refused. */
export function namedArtifactOf(
  run: number,
  answers: readonly (readonly [name: string, answer: ArtifactsAnswer])[],
  runAnswer: () => { readonly head_sha: string }
): RunArtifact | { readonly refusal: string } {
  const listed = answers.flatMap(([, { artifacts }]) => artifacts);
  const artifact = listed.find((each) => !each.expired);
  if (artifact === undefined) {
    const expired = answers.filter(([, { artifacts }]) => artifacts.length > 0);
    return {
      refusal:
        listed.length === 0
          ? `run ${run} has no ${answers.map(([name]) => name).join(" or ")} artifact: name a ` +
            "full-lane run whose first attempt uploaded its merged report"
          : `run ${run}'s ${expired.map(([name]) => name).join(" and ")} artifact has expired: ` +
            "name a newer full-lane run",
    };
  }
  if (artifact.workflow_run) {
    return { commit: artifact.workflow_run.head_sha, id: artifact.id, run };
  }
  return { commit: runAnswer().head_sha, id: artifact.id, run };
}

/** The artifact of the merged report of run `run`, which `--run` named, found through `reach`
 *  under each of `names`; a run that has none, or whose artifact has expired, ends the tool. */
function namedArtifact(run: number, names: readonly string[], reach: Reach): RunArtifact {
  const answers = names.map((name): readonly [string, ArtifactsAnswer] => [
    name,
    JSON.parse(
      gh(reach, [
        "api",
        `repos/{owner}/{repo}/actions/runs/${run}/artifacts?name=${name}`,
      ]).toString()
    ) as ArtifactsAnswer,
  ]);
  const chosen = namedArtifactOf(run, answers, () =>
    JSON.parse(gh(reach, ["api", `repos/{owner}/{repo}/actions/runs/${run}`]).toString()) as {
      head_sha: string;
    }
  );
  if ("refusal" in chosen) throw new Stop(chosen.refusal, 1);
  return chosen;
}

/** The rows of the merged report `id` holds, read from `<cache>/<run id>.json` when an earlier
 *  read left it there, else downloaded through `reach` as `<cache>/<run id>.zip` and extracted
 *  into it. The zip is deleted once `unzip` has run, whether it succeeded or not, and so is a
 *  `<run id>.zip` already beside `<run id>.json`. */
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
      const unzip = spawnSync("unzip", ["-p", zip, "report.json"], { maxBuffer: 1 << 30 });
      if (unzip.status !== 0) {
        throw new Stop(`unzip -p ${zip} report.json exited ${unzip.status}:\n${unzip.stderr}`, 1);
      }
      writeFileSync(file, unzip.stdout);
    }
  } finally {
    rmSync(zip, { force: true });
  }
  const rows = rowTimes(JSON.parse(readFileSync(file, "utf8")));
  console.error(`run ${run} at ${commit.slice(0, 10)}: ${rows.size} rows`);
  return { commit, rows, run };
}

/** The arguments of the tool's command line in `args`: the directory `--cache` names, if any, the
 *  count `--main` gives and each run `--run` names, once; arguments the usage does not take stop
 *  the tool with it. */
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
    // A run named twice is read, and named in the command, once.
    return { cache: values.cache, count, runs: [...new Set(named)] };
  } catch {
    throw new Stop(usage, 2);
  }
}

/** Runs the tool with `args`, the arguments its command line takes, through `reach`, and returns
 *  the status it exits with: 0 once it wrote the table, 1 when a call or a read failed, 2 for a
 *  usage error, each failure's message printed to stderr. The temporary directory it makes when
 *  `--cache` is not given is removed before it returns or throws. */
export function shardWeights(args: readonly string[], reach: Reach = hostReach): number {
  // The directory the tool made, removed when it ends; none when `--cache` named one.
  let made: string | undefined;
  try {
    const { cache: named, count, runs } = parseArguments(args);
    // Read before anything is made or asked of GitHub, so a workflow the tool refuses costs
    // neither.
    const names = reportArtifactNames(reach.workflows);
    console.error(`merged reports: the artifacts named ${names.join(" and ")}`);
    // Made after the arguments are read, so a directory that cannot be made is that error and not
    // a usage error.
    let cache: string;
    if (named === undefined) {
      made = mkdtempSync(join(tmpdir(), "shard-weights-"));
      cache = made;
    } else {
      cache = named;
      mkdirSync(cache, { recursive: true });
    }
    // Every artifact is found before any is downloaded, so a named run the tool refuses costs no
    // download; a named run that is also among main's newest is read once, as main's.
    const artifacts = mainArtifacts(names, count, reach);
    for (const run of runs) {
      if (!artifacts.some((artifact) => artifact.run === run)) {
        artifacts.push(namedArtifact(run, names, reach));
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
