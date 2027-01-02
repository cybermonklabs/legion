import { mkdirSync, renameSync, rmSync, symlinkSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { type Dist, distCommit, type PairVerdict, pairVerdict, readDist } from "../two-builds-pair";

const usage =
  "usage: bun e2e/tools/retention-pair.ts --a <A's web dist> --b <B's web dist> --out <dir> [--builder <script>] [--declared-only]\n" +
  "  --a        this tree's web dist (web/dist)\n" +
  "  --b        the other build's web dist, the web/ of a build-dispatch-build.sh build where it has one\n" +
  "  --out      the directory each candidate is built in, and where <out>/retention is written\n" +
  "  --builder  the build script, packages/envoy/scripts/build-dispatch-build.sh unless given";

const defaultBuilder = fileURLToPath(
  new URL("../../../envoy/scripts/build-dispatch-build.sh", import.meta.url)
);

const newestPublicRelease = fileURLToPath(
  new URL("../../../envoy/scripts/newest-public-release.sh", import.meta.url)
);

const floorTag = "legion-envoy-v9990.0.0";

const lastLineCount = 40;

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

function newerFirst(one: Release["version"], other: Release["version"]): number {
  return other[0] - one[0] || other[1] - one[1] || other[2] - one[2];
}

function git(...args: string[]): string | undefined {
  const ran = Bun.spawnSync(["git", ...args], { stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  return ran.success ? ran.stdout.toString().trim() : undefined;
}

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

function isPublicRelease(tag: string): boolean {
  const ran = Bun.spawnSync([newestPublicRelease], {
    stdin: Buffer.from(`${tag}\n`),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (!ran.success) {
    throw new Stop(
      `UNKNOWN: whether ${tag} is a public release could not be read, so the walk ends there:\n${ran.stderr.toString().trim()}`
    );
  }
  return ran.stdout.toString().trim() === tag;
}

function witnessLine(direction: string, witnesses: readonly string[]): string {
  return `  ${direction} witnesses (${witnesses.length}): ${witnesses.join(", ") || "none"}`;
}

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
  readonly failure?: string;
  readonly lastLines: readonly string[];
}

async function build(builder: string, tag: string, dir: string): Promise<Build> {
  const lastLines: string[] = [];
  let child: Bun.Subprocess<"ignore", "pipe", "pipe">;
  try {
    child = Bun.spawn([builder, "--commit", tag, "--out", dir], {
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
  } catch (error) {
    return { failure: `${builder} did not start: ${String(error)}`, lastLines };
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
    if (!isPublicRelease(release.tag)) {
      const reason = "it is not a public release";
      tried.push(`${name}: ${reason}`);
      console.log(`passed over ${name}: ${reason}`);
      continue;
    }
    const dir = join(out, release.commit);
    console.log(`building ${name} into ${dir}`);
    const built = await build(builder, release.tag, dir);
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
  let declaredOnly = false;
  for (let at = 0; at < argv.length; ) {
    const flag = argv[at++] ?? "";
    if (flag === "--declared-only") {
      declaredOnly = true;
      continue;
    }
    const value = argv[at++];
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
    const missing = `the given pair needs a retention pair: no ${verdict.lacking.join(" witness, no ")} witness`;
    if (declaredOnly) throw new Stop(missing);
    console.log(missing);
    await walk(a, candidatesFor(verdict, bCommit), out, builder);
    return 0;
  } catch (error) {
    if (!(error instanceof Stop)) throw error;
    console.error(error.message);
    return 1;
  }
}

process.exitCode = await main(process.argv.slice(2));
