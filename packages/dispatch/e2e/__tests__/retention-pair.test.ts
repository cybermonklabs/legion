/** `e2e/tools/retention-pair.ts`: the walk that finds the newest earlier release whose web dist,
 *  paired with A's, holds witnesses both ways, where the given pair lacks them.
 *
 *  Each row runs the tool in a git repository of its own, made by a real git with real tags and a
 *  real `origin/main`, because the tool reads git's tag list and ancestry and archives each
 *  candidate's commit with git. The builder is the tool's `--builder` seam: a stand-in that checks
 *  its archive is a gzipped tar, records the commit its commit file names, then copies the dist the
 *  row planned for that commit into `<out>/web` and writes `COMMIT` beside it, as
 *  `build-dispatch-build.sh` lays out a build, or prints the lines the row planned and exits 1.
 *  The dists are synthetic: an `index.html` that names an entry chunk, and lazy files whose bytes
 *  the row sets, so each candidate pairs with A the way its row needs.
 */

import { beforeAll, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, readlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import {
  versionControlEnvironment,
  versionControlIdentity,
} from "@legion/test-fixtures/version-control-environment";

import { rowLimit, runBounded } from "./bounded-subprocess";

const tool = fileURLToPath(new URL("../tools/retention-pair.ts", import.meta.url));
const home = temporaryDirectory("retention-pair-home");
const standIns = temporaryDirectory("retention-pair-builder");
const builder = join(standIns, "build-dispatch-build.sh");
const makeDirectory = temporaryDirectories("retention-pair");

/** The environment of every git and every tool run below: the suite's own home and no git
 *  configuration of the host's, with the identity a commit and an annotated tag need. */
let gitEnvironment: Record<string, string> = {};

beforeAll(() => {
  gitEnvironment = {
    PATH: process.env.PATH ?? "",
    ...versionControlEnvironment(home),
    GIT_AUTHOR_NAME: versionControlIdentity.JJ_USER,
    GIT_AUTHOR_EMAIL: versionControlIdentity.JJ_EMAIL,
    GIT_COMMITTER_NAME: versionControlIdentity.JJ_USER,
    GIT_COMMITTER_EMAIL: versionControlIdentity.JJ_EMAIL,
  };
  writeFileSync(
    builder,
    `#!/usr/bin/env bash
# A stand-in for packages/envoy/scripts/build-dispatch-build.sh: the same arguments, the same
# layout of <out>, and the dist its row planned for the commit in place of a real build.
set -euo pipefail
archive=
commit_file=
out=
while (($# > 0)); do
  case "$1" in
  --archive) archive=$2; shift 2 ;;
  --commit-file) commit_file=$2; shift 2 ;;
  --out) out=$2; shift 2 ;;
  *) printf 'stand-in builder: unknown argument %s\\n' "$1" >&2; exit 2 ;;
  esac
done
tar -tzf "$archive" >/dev/null || { printf 'stand-in builder: %s is no gzipped tar\\n' "$archive" >&2; exit 1; }
read -r commit <"$commit_file"
printf '%s\\n' "$commit" >>"$RETENTION_STAND_IN_LOG"
planned=$RETENTION_STAND_IN_DISTS/$commit
if [[ -f "$planned.fails" ]]; then
  cat "$planned.fails" >&2
  exit 1
fi
[[ -d "$planned" ]] || { printf 'stand-in builder: no dist is planned for %s\\n' "$commit" >&2; exit 1; }
mkdir -p "$out"
cp -R "$planned" "$out/web"
printf '%s\\n' "$commit" >"$out/COMMIT"
`,
    { mode: 0o755 }
  );
});

/** A synthetic web dist: the entry chunk its `index.html` names, and its lazy files with their
 *  bytes, each under `assets/`. */
interface Synthetic {
  readonly entry: string;
  readonly lazy: Readonly<Record<string, string>>;
}

/** A candidate's build that fails, printing these lines. */
interface Fails {
  readonly fails: string;
}

const a: Synthetic = {
  entry: "index-a.js",
  lazy: { "Shared-1.js": "in both", "OnlyA-1.js": "in A alone" },
};
/** The candidates, each named for how it pairs with A. */
const oneBuild = a;
const entryOnly: Synthetic = { entry: "index-r.js", lazy: a.lazy };
const noWitnessFromA: Synthetic = {
  entry: "index-r.js",
  lazy: { ...a.lazy, "OnlyR-1.js": "in R alone" },
};
const noWitnessToA: Synthetic = { entry: "index-r.js", lazy: { "Shared-1.js": "in both" } };
const bothWays: Synthetic = {
  entry: "index-r.js",
  lazy: { "Shared-1.js": "in both", "OnlyR-1.js": "in R alone" },
};

function writeDist(dir: string, dist: Synthetic): void {
  mkdirSync(join(dir, "assets"), { recursive: true });
  writeFileSync(
    join(dir, "index.html"),
    `<!doctype html>\n<html>\n  <head>\n    <script type="module" crossorigin src="/assets/${dist.entry}"></script>\n  </head>\n  <body><div id="root"></div></body>\n</html>\n`
  );
  writeFileSync(join(dir, "assets", dist.entry), dist.entry);
  for (const [name, bytes] of Object.entries(dist.lazy)) {
    writeFileSync(join(dir, "assets", name), bytes);
  }
}

/** The history a row's repository holds. */
interface History {
  /** main's commits, oldest first, each with the tags it carries; `origin/main` is the last. */
  readonly main: readonly (readonly string[])[];
  /** HEAD is `origin/main` itself, or a commit of a branch one past it. */
  readonly head: "origin/main" | "branch";
  /** Tags on a commit of a side branch that main never merged. */
  readonly unmerged?: readonly string[];
  /** Whether the tags are annotated, whose own object is not their commit, or lightweight. */
  readonly annotated?: boolean;
}

/** B as a row gives it: a dist alone, which names no commit, or a build directory that
 *  `build-dispatch-build.sh` would have written for the release `release`. */
type GivenB = Synthetic | { readonly dist: Synthetic; readonly release: string };

interface Walk {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  /** The tags the builder was asked for, in order. */
  readonly built: readonly string[];
  readonly out: string;
  /** Each tag's commit. */
  readonly commits: ReadonlyMap<string, string>;
}

/** Makes the row's repository (none where `history` is undefined), its dists and the plan of each
 *  candidate's build, then runs the tool once and answers what it did. */
async function walk(scene: {
  readonly history?: History;
  readonly b: GivenB;
  readonly candidates?: Readonly<Record<string, Synthetic | Fails>>;
}): Promise<Walk> {
  const repository = makeDirectory("repository");
  const commits = scene.history === undefined ? new Map() : await tagged(repository, scene.history);

  // The stand-in finds a candidate's plan by the commit its commit file names.
  const dists = makeDirectory("planned");
  for (const [tag, planned] of Object.entries(scene.candidates ?? {})) {
    const commit = commits.get(tag) ?? tag;
    if ("fails" in planned) writeFileSync(join(dists, `${commit}.fails`), planned.fails);
    else writeDist(join(dists, commit), planned);
  }
  const aDist = join(makeDirectory("a"), "dist");
  writeDist(aDist, a);
  // A build directory holds its dist as `web/` with `COMMIT` beside it; a bare dist is `dist/`.
  const bRoot = makeDirectory("b");
  const bDist = join(bRoot, "release" in scene.b ? "web" : "dist");
  writeDist(bDist, "release" in scene.b ? scene.b.dist : scene.b);
  if ("release" in scene.b) {
    writeFileSync(join(bRoot, "COMMIT"), `${commits.get(scene.b.release)}\n`);
  }
  const out = join(makeDirectory("out"), "builds");
  const log = join(makeDirectory("log"), "builder.log");

  const { code, stdout, stderr } = await runBounded({
    argv: [process.execPath, tool, "--a", aDist, "--b", bDist, "--out", out, "--builder", builder],
    bound: "short",
    cwd: repository,
    env: { ...gitEnvironment, RETENTION_STAND_IN_DISTS: dists, RETENTION_STAND_IN_LOG: log },
    from: import.meta.url,
  });
  // Each built commit, named by its tag (every row's tags are at commits of their own).
  const tagOf = new Map([...commits].map(([tag, commit]) => [commit, tag]));
  const built = existsSync(log)
    ? readFileSync(log, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((commit) => tagOf.get(commit) ?? commit)
    : [];
  return { code, stdout, stderr, built, out, commits };
}

/** Writes `history` into a new repository at `dir` with one bounded git script, and answers each
 *  tag's commit. */
async function tagged(dir: string, history: History): Promise<Map<string, string>> {
  const tag = (name: string) =>
    history.annotated === true ? `git tag -a -m ${name} ${name}` : `git tag ${name}`;
  const script = ["set -euo pipefail", "git init --quiet --initial-branch=main ."];
  history.main.forEach((tags, index) => {
    script.push(`git commit --quiet --allow-empty -m 'main ${index + 1}'`, ...tags.map(tag));
  });
  script.push("git update-ref refs/remotes/origin/main HEAD");
  if (history.unmerged !== undefined) {
    script.push(
      "git checkout --quiet -b side",
      "git commit --quiet --allow-empty -m side",
      ...history.unmerged.map(tag),
      "git checkout --quiet main"
    );
  }
  if (history.head === "branch") {
    script.push("git checkout --quiet -b work", "git commit --quiet --allow-empty -m work");
  }
  script.push("git tag --list --format='%(refname:strip=2) %(objectname) %(*objectname)'");
  const run = await runBounded({
    argv: ["bash", "-c", script.join("\n")],
    bound: "short",
    cwd: dir,
    env: gitEnvironment,
    from: import.meta.url,
  });
  if (run.code !== 0) throw new Error(`${run.named} exited ${run.code}:\n${run.stderr}`);
  const commits = new Map<string, string>();
  for (const line of run.stdout.trim().split("\n")) {
    const [name, object, peeled] = line.split(" ");
    if (name !== undefined && object !== undefined) commits.set(name, peeled || object);
  }
  return commits;
}

/** The line `tail -n 1` reads from the tool's stdout, which is what a CI step takes. */
function lastLine(stdout: string): string | undefined {
  return stdout.replace(/\n$/, "").split("\n").at(-1);
}

/** The line of `stdout` that passes over `tag`. */
function passedOver(stdout: string, tag: string): string | undefined {
  return stdout.split("\n").find((line) => line.startsWith(`passed over ${tag} (`));
}

test(
  "a pair with witnesses both ways builds nothing",
  async () => {
    const run = await walk({ b: bothWays });

    expect(run.stderr).toBe("");
    expect(run.code).toBe(0);
    expect(run.stdout).toContain("the given pair: two builds");
    expect(run.stdout).toContain("A→B witnesses (1): /assets/OnlyA-1.js");
    expect(run.stdout).toContain("B→A witnesses (1): /assets/OnlyR-1.js");
    expect(run.built).toEqual([]);
    expect(existsSync(run.out)).toBe(false);
    // The CI step reads an empty last line as "no retention pair is needed".
    expect(lastLine(run.stdout)).toBe("");
  },
  rowLimit("short")
);

test(
  "the walk takes the newest earlier release with witnesses both ways and names each candidate it passed over",
  async () => {
    // B equals A and names no commit, so the walk starts at the newest release whose commit is
    // not HEAD. Read as text, v35.9.0 and v35.8.0 would sort above v35.11.0 and v35.10.1.
    const run = await walk({
      history: {
        main: [
          ["legion-envoy-v30.10.0"],
          ["legion-envoy-v30.11.0"],
          ["legion-envoy-v35.8.0"],
          ["legion-envoy-v35.9.0"],
          ["legion-envoy-v35.10.0"],
          ["legion-envoy-v35.10.1"],
          ["legion-envoy-v35.11.0"],
        ],
        head: "origin/main",
        unmerged: ["legion-envoy-v35.12.0"],
      },
      b: a,
      candidates: {
        "legion-envoy-v35.12.0": bothWays,
        "legion-envoy-v35.11.0": bothWays,
        "legion-envoy-v35.10.1": oneBuild,
        "legion-envoy-v35.10.0": noWitnessFromA,
        "legion-envoy-v35.9.0": noWitnessToA,
        "legion-envoy-v35.8.0": bothWays,
        "legion-envoy-v30.11.0": bothWays,
      },
    });

    expect(run.stderr).toBe("");
    expect(run.code).toBe(0);
    expect(run.stdout).toContain("the given pair: one build");
    expect(run.built).toEqual([
      "legion-envoy-v35.10.1",
      "legion-envoy-v35.10.0",
      "legion-envoy-v35.9.0",
      "legion-envoy-v35.8.0",
    ]);
    expect(passedOver(run.stdout, "legion-envoy-v35.10.1")).toContain("one build");
    expect(passedOver(run.stdout, "legion-envoy-v35.10.0")).toContain("no witness from A");
    expect(passedOver(run.stdout, "legion-envoy-v35.9.0")).toContain("no witness to A");
    const taken = run.commits.get("legion-envoy-v35.8.0");
    expect(run.stdout).toContain(`retention pair: legion-envoy-v35.8.0 (${taken})`);
    expect(run.stdout).toContain("A→R witnesses (1): /assets/OnlyA-1.js");
    expect(run.stdout).toContain("R→A witnesses (1): /assets/OnlyR-1.js");
    expect(lastLine(run.stdout)).toBe(join(run.out, "retention"));
    expect(readlinkSync(join(run.out, "retention"))).toBe(`${taken}`);
    expect(readFileSync(join(run.out, "retention", "COMMIT"), "utf8")).toBe(`${taken}\n`);
  },
  rowLimit("short", "short")
);

test(
  "a walk starts below B's own release when B names its commit",
  async () => {
    // B is the build of v35.10.0, and differs from A in its entry chunk alone. The newer release
    // and B's own would each qualify, so a walk that started above B would take one of them.
    const run = await walk({
      history: {
        main: [
          ["legion-envoy-v35.8.0"],
          ["legion-envoy-v35.9.0"],
          ["legion-envoy-v35.10.0"],
          ["legion-envoy-v35.11.0"],
        ],
        head: "branch",
        annotated: true,
      },
      b: { dist: entryOnly, release: "legion-envoy-v35.10.0" },
      candidates: {
        "legion-envoy-v35.11.0": bothWays,
        "legion-envoy-v35.10.0": bothWays,
        "legion-envoy-v35.9.0": bothWays,
        "legion-envoy-v35.8.0": bothWays,
      },
    });

    expect(run.stderr).toBe("");
    expect(run.code).toBe(0);
    expect(run.stdout).toContain(`(${run.commits.get("legion-envoy-v35.10.0")})`);
    expect(run.built).toEqual(["legion-envoy-v35.9.0"]);
    const taken = run.commits.get("legion-envoy-v35.9.0");
    expect(run.stdout).toContain(`retention pair: legion-envoy-v35.9.0 (${taken})`);
    expect(readlinkSync(join(run.out, "retention"))).toBe(`${taken}`);
    expect(lastLine(run.stdout)).toBe(join(run.out, "retention"));
  },
  rowLimit("short", "short")
);

test(
  "a newer candidate whose build fails ends the walk as UNKNOWN, naming it, even where an older candidate holds witnesses both ways",
  async () => {
    const run = await walk({
      history: {
        main: [["legion-envoy-v35.9.0"], ["legion-envoy-v35.10.0"], []],
        head: "origin/main",
      },
      b: a,
      candidates: {
        "legion-envoy-v35.10.0": {
          fails:
            "bun install: resolved 1200 packages\nthe web build of v35.10.0 failed: out of memory\n",
        },
        "legion-envoy-v35.9.0": bothWays,
      },
    });

    expect(run.code).toBe(1);
    expect(run.built).toEqual(["legion-envoy-v35.10.0"]);
    // The builder's own output reaches stderr as it runs, so the build's last lines are read
    // from the UNKNOWN verdict onward, where the tool repeats them.
    const verdict = run.stderr.slice(run.stderr.indexOf("UNKNOWN"));
    expect(run.stderr).toContain("UNKNOWN");
    expect(verdict).toContain(
      `legion-envoy-v35.10.0 (${run.commits.get("legion-envoy-v35.10.0")})`
    );
    expect(verdict).toContain("the web build of v35.10.0 failed: out of memory");
    expect(run.stdout).not.toMatch(/^retention pair:/m);
    expect(existsSync(join(run.out, "retention"))).toBe(false);
  },
  rowLimit("short", "short")
);

test(
  "a walk whose first qualifying release is the sixth candidate takes the sixth",
  async () => {
    const run = await walk({
      history: {
        main: [
          ["legion-envoy-v35.6.0"],
          ["legion-envoy-v35.7.0"],
          ["legion-envoy-v35.8.0"],
          ["legion-envoy-v35.9.0"],
          ["legion-envoy-v35.10.0"],
          ["legion-envoy-v35.11.0"],
          ["legion-envoy-v35.12.0"],
          [],
        ],
        head: "origin/main",
      },
      b: a,
      candidates: {
        "legion-envoy-v35.12.0": oneBuild,
        "legion-envoy-v35.11.0": entryOnly,
        "legion-envoy-v35.10.0": noWitnessFromA,
        "legion-envoy-v35.9.0": noWitnessToA,
        "legion-envoy-v35.8.0": entryOnly,
        "legion-envoy-v35.7.0": bothWays,
        "legion-envoy-v35.6.0": bothWays,
      },
    });

    expect(run.stderr).toBe("");
    expect(run.code).toBe(0);
    expect(run.built).toEqual([
      "legion-envoy-v35.12.0",
      "legion-envoy-v35.11.0",
      "legion-envoy-v35.10.0",
      "legion-envoy-v35.9.0",
      "legion-envoy-v35.8.0",
      "legion-envoy-v35.7.0",
    ]);
    expect(passedOver(run.stdout, "legion-envoy-v35.11.0")).toContain(
      "no witness from A and none to A"
    );
    const taken = run.commits.get("legion-envoy-v35.7.0");
    expect(run.stdout).toContain(`retention pair: legion-envoy-v35.7.0 (${taken})`);
    expect(readlinkSync(join(run.out, "retention"))).toBe(`${taken}`);
    expect(lastLine(run.stdout)).toBe(join(run.out, "retention"));
  },
  rowLimit("short", "short")
);

test(
  "a walk that finds none down to the floor fails, naming every candidate",
  async () => {
    // v30.10.0 would qualify, but it is below the floor, legion-envoy-v30.11.0, so it is never
    // built.
    const run = await walk({
      history: {
        main: [
          ["legion-envoy-v30.10.0"],
          ["legion-envoy-v30.11.0"],
          ["legion-envoy-v31.0.0"],
          ["legion-envoy-v32.0.0"],
          [],
        ],
        head: "branch",
      },
      b: a,
      candidates: {
        "legion-envoy-v32.0.0": noWitnessToA,
        "legion-envoy-v31.0.0": oneBuild,
        "legion-envoy-v30.11.0": noWitnessFromA,
        "legion-envoy-v30.10.0": bothWays,
      },
    });

    expect(run.code).toBe(1);
    expect(run.built).toEqual([
      "legion-envoy-v32.0.0",
      "legion-envoy-v31.0.0",
      "legion-envoy-v30.11.0",
    ]);
    for (const tag of run.built) {
      expect(run.stderr).toContain(`${tag} (${run.commits.get(tag)})`);
    }
    expect(`${run.stdout}${run.stderr}`).not.toContain("legion-envoy-v30.10.0");
    expect(run.stdout).not.toMatch(/^retention pair:/m);
    expect(existsSync(join(run.out, "retention"))).toBe(false);
  },
  rowLimit("short", "short")
);
