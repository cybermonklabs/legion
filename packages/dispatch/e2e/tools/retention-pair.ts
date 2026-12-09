/** `bun e2e/tools/retention-pair.ts --a <A's web dist> --b <B's web dist> --out <dir> [--builder <script>]`:
 *  the verdict on the pair the two-builds rows were given, and, where that pair lacks a witness in
 *  either direction, the retention pair: the newest earlier release whose web dist, paired with
 *  A's, holds witnesses both ways (`e2e/two-builds-pair.ts` says what a witness is).
 *
 *  A is this tree's dist. B is the other build's; where `build-dispatch-build.sh` wrote it, the
 *  `COMMIT` beside its `web/` names its commit (`distCommit`), and otherwise its provenance is
 *  unknown, and the tool says so.
 *
 *  Where the given pair holds witnesses both ways, the tool prints both lists, builds nothing,
 *  writes nothing, and exits 0. Otherwise it walks the candidates: the `legion-envoy-v*` tags in
 *  the history of `git merge-base HEAD origin/main`, newest version first by semantic version
 *  (v35.10.0 above v35.9.0), down to `legion-envoy-v30.11.0`, the oldest release either side of a
 *  two-build pair may be. Where B names its commit, the walk starts below B's own release: it
 *  takes only the tags in the history of B's commit, at another commit. Where B names none and
 *  equals A, B is this tree, and the walk starts at the newest tag whose commit is not HEAD. Where
 *  B names none and differs from A, the walk cannot tell where B's release is, and the tool fails
 *  rather than guess. It builds each candidate from the `git archive` of its commit, a gzipped tar
 *  with one top directory as GitHub's archive of a commit is, with `<builder> --archive
 *  <out>/<commit>.tar.gz --commit-file <out>/<commit>.commit --out <out>/<commit>`, removes those
 *  two inputs once the builder ends, and takes the first candidate whose web dist holds witnesses
 *  both ways with A's. It walks every candidate down to the floor and counts none: the bound on it
 *  is the wall-clock budget of whoever runs it.
 *
 *  A candidate whose build fails ends the walk, printing UNKNOWN with that candidate and the
 *  build's last lines, even where an older candidate would qualify: a failed build says nothing of
 *  that release's lazy files, and a release taken past it may not be the newest that qualifies.
 *
 *  The taken build's directory is written to `<out>/retention` as a symlink to `<commit>`, its
 *  sibling, rather than a copy: the build is complete where the builder left it, a copy would
 *  double a build that holds a server binary, and the link keeps `COMMIT` beside `web/`, so
 *  `distCommit` reads the release through it. The link is relative, so `<out>` can be moved or
 *  cached whole.
 *
 *  Stdout is the report, and its last line is the contract a CI step reads with `tail -n 1`:
 *
 *  - exit 0, a retention pair taken: the last line is the absolute path of `<out>/retention`,
 *    and nothing else;
 *  - exit 0, no retention pair needed: the last line is empty;
 *  - exit 1: the walk could not finish (UNKNOWN), or no candidate down to the floor qualifies;
 *    each candidate tried is named on stderr, and `<out>/retention` is not written;
 *  - exit 2: the arguments were not understood.
 *
 *  The lines above the last name A's and B's dists, the given pair's verdict and both witness
 *  lists, each candidate built and each passed over with its reason (one build, no witness from
 *  A, no witness to A), and the release taken with its commit and both witness lists. The
 *  builder's own output goes to stderr as it runs, so it never reaches the last line.
 *
 *  The builder is `packages/envoy/scripts/build-dispatch-build.sh` unless `--builder` names
 *  another, which takes the same three arguments and lays out `<out>/<commit>` the same way; the
 *  tests of `e2e/__tests__/retention-pair.test.ts` hand it a stand-in. Git runs in the working
 *  directory's repository.
 */

import { mkdirSync, renameSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { type Dist, distCommit, type PairVerdict, pairVerdict, readDist } from "../two-builds-pair";

const usage =
  "usage: bun e2e/tools/retention-pair.ts --a <A's web dist> --b <B's web dist> --out <dir> [--builder <script>]\n" +
  "  --a        this tree's web dist (web/dist)\n" +
  "  --b        the other build's web dist, the web/ of a build-dispatch-build.sh build where it has one\n" +
  "  --out      the directory each candidate is built in, and where <out>/retention is written\n" +
  "  --builder  the build script, packages/envoy/scripts/build-dispatch-build.sh unless given";

const defaultBuilder = fileURLToPath(
  new URL("../../../envoy/scripts/build-dispatch-build.sh", import.meta.url)
);

/** The oldest release either side of a two-build pair may be (packages/envoy/scripts/
 *  build-dispatch-build.sh's header says why). */
const floorTag = "legion-envoy-v30.11.0";

/** How many of the build's last lines an UNKNOWN repeats. */
const lastLineCount = 40;

/** A failure that ends the tool with exit 1 and its message on stderr. */
class Stop extends Error {}

interface Release {
  readonly tag: string;
  readonly commit: string;
  readonly version: readonly [number, number, number];
}

function versionOf(tag: string): [number, number, number] | undefined {
  const parts = /^legion-envoy-v(\d+)\.(\d+)\.(\d+)$/.exec(tag);
  return parts === null ? undefined : [Number(parts[1]), Number(parts[2]), Number(parts[3])];
}

/** Orders two versions newest first. */
function newerFirst(one: Release["version"], other: Release["version"]): number {
  return other[0] - one[0] || other[1] - one[1] || other[2] - one[2];
}

/** A git command's stdout, trimmed, or undefined where it failed. */
function git(...args: string[]): string | undefined {
  const ran = Bun.spawnSync(["git", ...args], { stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  return ran.success ? ran.stdout.toString().trim() : undefined;
}

/** Every `legion-envoy-vX.Y.Z` tag in the history of `revision`, with its commit (an annotated
 *  tag's own object is not one). */
function releasesIn(revision: string): Release[] {
  const listed = git(
    "tag",
    "--list",
    "--merged",
    revision,
    "--format=%(refname:strip=2) %(objectname) %(*objectname)",
    "legion-envoy-v*"
  );
  if (listed === undefined) throw new Stop(`UNKNOWN: git could not list the tags in ${revision}`);
  const releases: Release[] = [];
  for (const line of listed.split("\n")) {
    const [tag = "", object = "", peeled = ""] = line.split(" ");
    const version = versionOf(tag);
    if (version !== undefined) releases.push({ tag, commit: peeled || object, version });
  }
  return releases;
}

function witnessLine(direction: string, witnesses: readonly string[]): string {
  return `  ${direction} witnesses (${witnesses.length}): ${witnesses.join(", ") || "none"}`;
}

/** Why a candidate whose pair with A needs a retention pair of its own is passed over. */
function passedOverBecause(verdict: PairVerdict): string {
  if (verdict.verdict === "one build") return "one build: its web dist equals A's";
  if (verdict.lacking.length === 2) {
    return "no witness from A and none to A: neither holds a lazy file the other lacks";
  }
  return verdict.lacking[0] === "A→B"
    ? "no witness from A: it holds every lazy file of A with the same bytes"
    : "no witness to A: A holds every lazy file of it with the same bytes";
}

interface Build {
  /** Why the build failed, or undefined where it exited 0. */
  readonly failure?: string;
  readonly lastLines: readonly string[];
}

/** Builds `release` into `dir` with the builder: writes the `git archive` of its commit and the
 *  file whose line is that commit beside `dir`, runs the builder over them, and removes both once
 *  it ends. */
async function build(builder: string, release: Release, dir: string): Promise<Build> {
  const archive = `${dir}.tar.gz`;
  const commitFile = `${dir}.commit`;
  try {
    const archived = Bun.spawnSync(
      [
        "git",
        "archive",
        "--format=tar.gz",
        `--prefix=${release.commit}/`,
        `--output=${archive}`,
        release.commit,
      ],
      { stdin: "ignore", stdout: "pipe", stderr: "pipe" }
    );
    if (!archived.success) {
      return {
        failure: `git archive of ${release.commit} exited ${archived.exitCode}`,
        lastLines: archived.stderr.toString().trim().split("\n").slice(-lastLineCount),
      };
    }
    writeFileSync(commitFile, `${release.commit}\n`);
    return await runBuilder([
      builder,
      "--archive",
      archive,
      "--commit-file",
      commitFile,
      "--out",
      dir,
    ]);
  } finally {
    rmSync(archive, { force: true });
    rmSync(commitFile, { force: true });
  }
}

/** Runs the builder's `argv`, relaying what it prints to stderr as it runs and keeping its last
 *  lines, both pipes in the order they came. */
async function runBuilder(argv: readonly string[]): Promise<Build> {
  const lastLines: string[] = [];
  let child: Bun.Subprocess<"ignore", "pipe", "pipe">;
  try {
    child = Bun.spawn([...argv], {
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
  } catch (error) {
    return { failure: `${argv[0]} did not start: ${String(error)}`, lastLines };
  }
  const relay = async (stream: ReadableStream<Uint8Array>) => {
    const reader = stream.getReader();
    const decoder = new TextDecoder();
    let partial = "";
    for (let read = await reader.read(); !read.done; read = await reader.read()) {
      process.stderr.write(read.value);
      const lines = (partial + decoder.decode(read.value, { stream: true })).split("\n");
      partial = lines.pop() ?? "";
      lastLines.push(...lines);
      lastLines.splice(0, Math.max(0, lastLines.length - lastLineCount));
    }
    partial += decoder.decode();
    if (partial !== "") lastLines.push(partial);
    lastLines.splice(0, Math.max(0, lastLines.length - lastLineCount));
  };
  await Promise.all([relay(child.stdout), relay(child.stderr), child.exited]);
  if (child.exitCode === 0) return { lastLines };
  const failure =
    child.signalCode === null
      ? `it exited ${child.exitCode}`
      : `it was killed by ${child.signalCode}`;
  return { failure, lastLines };
}

/** The candidates of the walk, newest first, once it has said where it starts. */
function candidatesFor(given: PairVerdict, bCommit: string | undefined): Release[] {
  if (git("rev-parse", "--verify", "--quiet", "origin/main") === undefined) {
    throw new Stop(
      "UNKNOWN: this repository has no origin/main, so the walk has no history to read. Fetch origin/main and the legion-envoy-v* tags, then run this again."
    );
  }
  const base = git("merge-base", "HEAD", "origin/main");
  if (base === undefined) throw new Stop("UNKNOWN: HEAD and origin/main have no merge base.");
  const released = releasesIn(base);
  if (released.length === 0) {
    throw new Stop(
      `UNKNOWN: no legion-envoy-v* tag is in the history of ${base}, the merge base of HEAD and origin/main. Fetch the tags, then run this again.`
    );
  }
  let below: Release[];
  if (bCommit !== undefined) {
    if (git("cat-file", "-e", `${bCommit}^{commit}`) === undefined) {
      throw new Stop(
        `UNKNOWN: B names its commit ${bCommit}, which this repository does not hold, so the walk cannot start below B's own release. Fetch it, then run this again.`
      );
    }
    const inB = new Set(releasesIn(bCommit).map((release) => release.tag));
    below = released.filter((release) => inB.has(release.tag) && release.commit !== bCommit);
    console.log(
      `the walk starts below B's own release: the releases in the history of ${bCommit} at another commit`
    );
  } else if (given.verdict === "one build") {
    const head = git("rev-parse", "HEAD");
    below = released.filter((release) => release.commit !== head);
    console.log(
      `B names no commit and equals A, so B is this tree: the walk starts at the newest release whose commit is not HEAD (${head})`
    );
  } else {
    throw new Stop(
      "UNKNOWN: B names no commit (no COMMIT beside a web/ that build-dispatch-build.sh wrote) and differs from A, so the walk cannot tell B's own release to start below. Give B as the web/ of a build-dispatch-build.sh build."
    );
  }
  const floor = versionOf(floorTag) ?? [0, 0, 0];
  return below
    .filter((release) => newerFirst(release.version, floor) <= 0)
    .sort((one, other) => newerFirst(one.version, other.version));
}

/** The walk: builds each candidate in turn, links the first that qualifies and prints it, or
 *  stops naming every candidate it tried. */
async function walk(
  a: Dist,
  candidates: readonly Release[],
  out: string,
  builder: string
): Promise<void> {
  const tried: string[] = [];
  mkdirSync(out, { recursive: true });
  for (const release of candidates) {
    const name = `${release.tag} (${release.commit})`;
    const dir = join(out, release.commit);
    console.log(`building ${name} into ${dir}`);
    const built = await build(builder, release, dir);
    let r: Dist | undefined;
    let failure = built.failure;
    if (failure === undefined) {
      try {
        r = readDist(join(dir, "web"));
      } catch (error) {
        failure = `its web dist is refused: ${error instanceof Error ? error.message : String(error)}`;
      }
    }
    if (r === undefined) {
      tried.push(`${name}: its build failed`);
      throw new Stop(
        [
          `UNKNOWN: the build of ${name} failed (${failure}), so the walk ends there: a failed build says nothing of that release's lazy files, and a release taken past it may not be the newest with witnesses both ways.`,
          "Candidates tried:",
          ...tried.map((line) => `  ${line}`),
          `The build's last lines (${dir}):`,
          ...built.lastLines.map((line) => `  ${line}`),
        ].join("\n")
      );
    }
    const verdict = pairVerdict(a, r);
    if (verdict.needsRetention) {
      const reason = passedOverBecause(verdict);
      tried.push(`${name}: ${reason}`);
      console.log(`passed over ${name}: ${reason}`);
      continue;
    }
    const link = join(out, "retention");
    const staged = join(out, `.retention-${process.pid}`);
    rmSync(staged, { force: true });
    symlinkSync(release.commit, staged);
    renameSync(staged, link);
    console.log(`retention pair: ${name}, built in ${dir}`);
    console.log(witnessLine("A→R", verdict.aToB));
    console.log(witnessLine("R→A", verdict.bToA));
    console.log(link);
    return;
  }
  throw new Stop(
    [
      `no retention pair: no release down to ${floorTag} holds witnesses both ways with A.`,
      "Candidates tried:",
      ...(tried.length === 0 ? ["  none: no release is below where the walk starts"] : []),
      ...tried.map((line) => `  ${line}`),
    ].join("\n")
  );
}

async function main(argv: readonly string[]): Promise<number> {
  const given: Record<string, string> = {};
  for (let at = 0; at < argv.length; at += 2) {
    const flag = argv[at] ?? "";
    const value = argv[at + 1];
    if (!["--a", "--b", "--out", "--builder"].includes(flag) || value === undefined) {
      console.error(usage);
      return 2;
    }
    given[flag] = value;
  }
  const aDir = given["--a"];
  const bDir = given["--b"];
  const outArgument = given["--out"];
  if (aDir === undefined || bDir === undefined || outArgument === undefined) {
    console.error(usage);
    return 2;
  }
  const out = resolve(outArgument);
  const builder = given["--builder"] === undefined ? defaultBuilder : resolve(given["--builder"]);

  try {
    let a: Dist;
    let b: Dist;
    let bCommit: string | undefined;
    try {
      a = readDist(aDir);
      b = readDist(bDir);
      bCommit = distCommit(bDir);
    } catch (error) {
      throw new Stop(error instanceof Error ? error.message : String(error));
    }
    const verdict = pairVerdict(a, b);
    console.log(`A: ${aDir} (this tree), entry ${a.entry}`);
    console.log(`B: ${bDir} (${bCommit ?? "provenance unknown"}), entry ${b.entry}`);
    console.log(`the given pair: ${verdict.verdict}`);
    console.log(witnessLine("A→B", verdict.aToB));
    console.log(witnessLine("B→A", verdict.bToA));
    if (!verdict.needsRetention) {
      console.log(
        "the given pair holds witnesses both ways, so it needs no retention pair; nothing was built"
      );
      console.log("");
      return 0;
    }
    console.log(
      `the given pair needs a retention pair: no ${verdict.lacking.join(" witness, no ")} witness`
    );
    await walk(a, candidatesFor(verdict, bCommit), out, builder);
    return 0;
  } catch (error) {
    if (!(error instanceof Stop)) throw error;
    console.error(error.message);
    return 1;
  }
}

process.exitCode = await main(process.argv.slice(2));
