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
# layout of <out>, and the dist its row planned for the tag in place of a real build.
set -euo pipefail
commit=
out=
while (($# > 0)); do
  case "$1" in
  --commit) commit=$2; shift 2 ;;
  --out) out=$2; shift 2 ;;
  *) printf 'stand-in builder: unknown argument %s\\n' "$1" >&2; exit 2 ;;
  esac
done
printf '%s\\n' "$commit" >>"$RETENTION_STAND_IN_LOG"
planned=$RETENTION_STAND_IN_DISTS/$commit
if [[ -f "$planned.fails" ]]; then
  cat "$planned.fails" >&2
  exit 1
fi
[[ -d "$planned" ]] || { printf 'stand-in builder: no dist is planned for %s\\n' "$commit" >&2; exit 1; }
mkdir -p "$out"
cp -R "$planned" "$out/web"
git rev-parse "$commit^{commit}" >"$out/COMMIT"
`,
    { mode: 0o755 }
  );
});

interface Synthetic {
  readonly entry: string;
  readonly lazy: Readonly<Record<string, string>>;
}

interface Fails {
  readonly fails: string;
}

const a: Synthetic = {
  entry: "index-a.js",
  lazy: { "Shared-1.js": "in both", "OnlyA-1.js": "in A alone" },
};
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

interface History {
  readonly main: readonly (readonly string[])[];
  readonly head: "origin/main" | "branch";
  readonly unmerged?: readonly string[];
  readonly annotated?: boolean;
}

type GivenB = Synthetic | { readonly dist: Synthetic; readonly release: string };

interface Walk {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly built: readonly string[];
  readonly out: string;
  readonly commits: ReadonlyMap<string, string>;
}

async function walk(scene: {
  readonly history?: History;
  readonly b: GivenB;
  readonly candidates?: Readonly<Record<string, Synthetic | Fails>>;
}): Promise<Walk> {
  const repository = makeDirectory("repository");
  const commits = scene.history === undefined ? new Map() : await tagged(repository, scene.history);

  const dists = makeDirectory("planned");
  for (const [tag, planned] of Object.entries(scene.candidates ?? {})) {
    if ("fails" in planned) writeFileSync(join(dists, `${tag}.fails`), planned.fails);
    else writeDist(join(dists, tag), planned);
  }
  const aDist = join(makeDirectory("a"), "dist");
  writeDist(aDist, a);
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
  const built = existsSync(log) ? readFileSync(log, "utf8").split("\n").filter(Boolean) : [];
  return { code, stdout, stderr, built, out, commits };
}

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

function lastLine(stdout: string): string | undefined {
  return stdout.replace(/\n$/, "").split("\n").at(-1);
}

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
    expect(lastLine(run.stdout)).toBe("");
  },
  rowLimit("short")
);

test(
  "the walk takes the newest earlier release with witnesses both ways and names each candidate it passed over",
  async () => {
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
