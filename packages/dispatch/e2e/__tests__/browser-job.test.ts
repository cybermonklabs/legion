/** `e2e/tools/browser-job.sh`'s argument handling and its reading of the browser image from
 *  `.github/workflows/ci.yaml` (`e2e/tools/job/ci-anchor.sh`). Nothing here reaches a cluster, the
 *  catalog or GitHub: a refused argument must stop before any of them, which a PATH of stand-ins
 *  that record their own run shows, and a control run that gets past the arguments shows that the
 *  same stand-ins do record a call. The image rows run `--dry-run` in a repository of the test's
 *  own, whose commits hold ci.yaml with the anchor, with it moved, and without it. */

import { afterAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

import { rowLimit, runBounded } from "./bounded-subprocess";

const tools = fileURLToPath(new URL("../tools/", import.meta.url));
const fixtures = fileURLToPath(new URL("./fixtures/browser-job/", import.meta.url));
/** browser-job.sh and each file of job/ that it runs, sources or reads, as paths from this file. A
 *  repository of the test's own holds each where the real one sits. They are named one by one, and
 *  job/ is not copied whole, so that the structure census (web/scripts/census/groups/scripts.ts)
 *  finds the test that runs each of them. */
const copiedTools = [
  "../tools/browser-job.sh",
  "../tools/job/catalog.sh",
  "../tools/job/ci-anchor.sh",
  "../tools/job/job.template.yaml",
  "../tools/job/pod.sh",
  "../tools/job/render.sh",
];
const anchorReader = fileURLToPath(new URL("../tools/job/ci-anchor.sh", import.meta.url));
const fixture = (name: string) => readFileSync(join(fixtures, name), "utf8");

const root = mkdtempSync(join(tmpdir(), "browser-job-test-"));
// The rows leave a few repositories of their own; on a loaded machine their removal outlasts the
// hook's default of five seconds, which would fail a run whose rows all passed.
afterAll(() => rmSync(root, { force: true, recursive: true }), 60_000);
let made = 0;
const scratch = () => {
  const dir = join(root, String(made++));
  mkdirSync(dir, { recursive: true });
  return dir;
};

const image =
  "ghcr.io:443/cybermonklabs/legion/ci@sha256:00afad01cb4d021602e558d1bc83bdfd3565a2289014e4adbb01333df01a67e4";
const movedImage =
  "ghcr.io:443/cybermonklabs/legion/ci@sha256:1111111111111111111111111111111111111111111111111111111111111111";
const options =
  "--user 1001 --ipc=host --init --security-opt seccomp=unconfined --security-opt apparmor=linux-sandbox --security-opt systempaths=unconfined";

/** Each named command records its arguments and fails instead of reaching an external service
 * or touching the host. */
function trapped(names = ["agent-secrets", "docker", "gcloud", "gh", "kubectl"]): {
  bin: string;
  called: string;
} {
  const dir = scratch();
  const bin = join(dir, "bin");
  const called = join(dir, "called");
  mkdirSync(bin);
  for (const name of names) {
    writeFileSync(join(bin, name), `#!/bin/sh\necho "${name} $*" >> '${called}'\nexit 97\n`);
    chmodSync(join(bin, name), 0o755);
  }
  return { bin, called };
}

/** A repository of the test's own holding `copiedTools`, with one commit per CI workflow.
 * A string names a commit that ships the helper; an object describes a pre-helper commit. */
function repository(
  ...ciTexts: readonly (string | { workflow: string; runtimeSource: string })[]
): {
  env: Record<string, string>;
  repo: string;
  shas: string[];
} {
  const dir = scratch();
  const repo = join(dir, "repo");
  const e2eCopy = join(repo, "packages", "dispatch", "e2e");
  mkdirSync(join(e2eCopy, "tools", "job"), { recursive: true });
  const runtimeInputs = join(repo, "tools", "bazelci", "cmd", "runtime-inputs");
  mkdirSync(runtimeInputs, { recursive: true });
  const helper = ".github/scripts/dispatch-browser-runtime-inputs.sh";
  const helperSource = fileURLToPath(new URL(`../../../../${helper}`, import.meta.url));
  mkdirSync(join(repo, ".github", "scripts"), { recursive: true });
  for (const tool of copiedTools) {
    cpSync(fileURLToPath(new URL(tool, import.meta.url)), join(e2eCopy, tool.slice("../".length)));
  }
  const env = { PATH: process.env.PATH ?? "", ...versionControlEnvironment(join(dir, "home")) };
  const git = (...args: string[]) => {
    const ran = Bun.spawnSync(["git", ...args], { cwd: repo, env, stderr: "pipe", stdout: "pipe" });
    if (!ran.success) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
    return ran.stdout.toString().trim();
  };
  git("init", "-q");
  const shas: string[] = [];
  for (const fixture of ciTexts) {
    mkdirSync(join(repo, ".github", "workflows"), { recursive: true });
    writeFileSync(
      join(repo, ".github", "workflows", "ci.yaml"),
      typeof fixture === "string" ? fixture : fixture.workflow
    );
    const main = join(runtimeInputs, "main.go");
    if (typeof fixture === "string") {
      cpSync(helperSource, join(repo, helper));
      rmSync(main, { force: true });
    } else {
      rmSync(join(repo, helper), { force: true });
      writeFileSync(main, fixture.runtimeSource);
    }
    git("add", "-A");
    git(
      "-c",
      "user.name=Legion Test",
      "-c",
      "user.email=legion-test@example.invalid",
      "commit",
      "-qm",
      "ci"
    );
    shas.push(git("rev-parse", "HEAD"));
  }
  // Run the current launcher, even when the selected commit predates its shared script.
  cpSync(helperSource, join(repo, helper));
  return { env, repo, shas };
}

async function browserJob(
  script: string,
  args: readonly string[],
  env: Readonly<Record<string, string>>,
  cwd?: string
) {
  return runBounded({
    argv: ["bash", script, ...args],
    bound: "short",
    cwd,
    env,
    from: import.meta.url,
  });
}

const sha = "0123456789abcdef0123456789abcdef01234567";

describe("browser-job.sh refuses a bad command line before it reaches anything", () => {
  const out = () => join(scratch(), "out");
  const cases: readonly [string, () => string[], RegExp][] = [
    ["no argument", () => [], /usage: .*browser-job\.sh --commit <sha> --targets <labels>/],
    ["no --commit", () => ["--targets", "//a:b", "--out", out()], /--commit is required/],
    [
      "a --commit that is no full sha",
      () => ["--commit", "abc123", "--targets", "//a:b", "--out", out()],
      /--commit abc123 is not a 40-hex commit/,
    ],
    ["no --targets", () => ["--commit", sha, "--out", out()], /--targets is required/],
    [
      "an empty --targets",
      () => ["--commit", sha, "--targets", " , ", "--out", out()],
      /--targets names no label/,
    ],
    [
      "a label of another shape",
      () => ["--commit", sha, "--targets", '//a:b"; x', "--out", out()],
      /is not a Bazel label/,
    ],
    ["no --out", () => ["--commit", sha, "--targets", "//a:b"], /--out is required/],
    [
      "an unknown argument",
      () => ["--commit", sha, "--targets", "//a:b", "--out", out(), "--frobnicate"],
      /unknown argument --frobnicate/,
    ],
    [
      "a --patch that is no file",
      () => [
        "--commit",
        sha,
        "--targets",
        "//a:b",
        "--out",
        out(),
        "--patch",
        join(root, "absent.diff"),
      ],
      /--patch .*absent\.diff is no readable file/,
    ],
    [
      "another --via",
      () => ["--commit", sha, "--targets", "//a:b", "--out", out(), "--via", "cloud"],
      /--via is job or local, not cloud/,
    ],
    [
      "--no-cache beside --cache-read-only",
      () => [
        "--commit",
        sha,
        "--targets",
        "//a:b",
        "--out",
        out(),
        "--no-cache",
        "--cache-read-only",
      ],
      /--no-cache reads no cache, so it takes no --cache or --cache-read-only/,
    ],
    [
      "a --cache name of another shape",
      () => ["--commit", sha, "--targets", "//a:b", "--out", out(), "--cache", "a b"],
      /--cache 'a b' is not a cache name/,
    ],
    [
      "a --build that is no label",
      () => ["--commit", sha, "--targets", "//a:b", "--out", out(), "--build", "x y"],
      /--build 'x y' is not a Bazel label/,
    ],
  ];
  for (const [name, args, message] of cases) {
    test(
      name,
      async () => {
        const { bin, called } = trapped();
        const ran = await browserJob(join(tools, "browser-job.sh"), args(), {
          AGENT_INFRA_CATALOG_REPO: "example/catalog",
          HOME: scratch(),
          PATH: `${bin}:${process.env.PATH ?? ""}`,
        });
        expect(ran.stderr).toMatch(message);
        expect(ran.code).toBe(2);
        expect(existsSync(called)).toBe(false);
      },
      rowLimit("short")
    );
  }

  test(
    "control: a command line that passes goes on to the catalog, which the stand-ins record",
    async () => {
      const { env, repo, shas } = repository(fixture("ci.yaml"));
      const { bin, called } = trapped();
      const ran = await browserJob(
        join(repo, "packages/dispatch/e2e/tools/browser-job.sh"),
        [
          "--commit",
          shas[0],
          "--targets",
          "//packages/dispatch:e2e_all",
          "--out",
          out(),
          "--dry-run",
        ],
        { ...env, AGENT_INFRA_CATALOG_REPO: "example/catalog", PATH: `${bin}:${env.PATH}` }
      );
      expect(ran.code).toBe(2);
      expect(existsSync(called)).toBe(true);
      expect(readFileSync(called, "utf8")).toMatch(/^(gh|agent-secrets) /m);
    },
    rowLimit("short")
  );
});

describe("ci-anchor.sh reads the browser image from ci.yaml", () => {
  const read = (file: string, anchor: string) =>
    runBounded({
      argv: ["bash", anchorReader, file, anchor],
      bound: "short",
      from: import.meta.url,
    });

  test(
    "the image and the options of the test-browser job's anchors",
    async () => {
      const imageRead = await read(join(fixtures, "ci.yaml"), "browser-image");
      expect(imageRead).toMatchObject({ code: 0, stdout: `${image}\n` });
      const optionsRead = await read(join(fixtures, "ci.yaml"), "browser-options");
      expect(optionsRead).toMatchObject({ code: 0, stdout: `${options}\n` });
    },
    rowLimit({ atOnce: ["short"] }, "short")
  );

  test(
    "a moved anchor moves what it reads",
    async () => {
      const ran = await read(join(fixtures, "ci-image-moved.yaml"), "browser-image");
      expect(ran).toMatchObject({ code: 0, stdout: `${movedImage}\n` });
    },
    rowLimit("short")
  );

  test(
    "a ci.yaml with no &browser-image fails and names the anchor and the file",
    async () => {
      const file = join(fixtures, "ci-no-anchor.yaml");
      const ran = await read(file, "browser-image");
      expect(ran.code).toBe(1);
      expect(ran.stdout).toBe("");
      expect(ran.stderr).toContain(`defines no &browser-image`);
      expect(ran.stderr).toContain(file);
    },
    rowLimit("short")
  );

  test(
    "an anchor defined on two lines fails",
    async () => {
      const ran = await read(join(fixtures, "ci-two-anchors.yaml"), "browser-image");
      expect(ran.code).toBe(1);
      expect(ran.stdout).toBe("");
      expect(ran.stderr).toContain("defines &browser-image on 2 lines");
    },
    rowLimit("short")
  );

  test(
    "an unreadable file fails",
    async () => {
      const ran = await read(join(root, "absent.yaml"), "browser-image");
      expect(ran.code).toBe(1);
      expect(ran.stderr).toContain("cannot read");
    },
    rowLimit("short")
  );
});

describe("browser-job.sh runs the image ci.yaml names at the commit it runs", () => {
  /** The manifest's lines that set the container's image and the image runtime-inputs keys. */
  const imagesOf = (manifest: string) => ({
    browserImage: /- \{name: BROWSER_IMAGE, value: "([^"]*)"\}/.exec(manifest)?.[1],
    container: /^ {8}image: (\S+)$/m.exec(manifest)?.[1],
  });

  test(
    "the anchor at each commit is the Job's image, and a commit with none is refused",
    async () => {
      const { env, repo, shas } = repository(
        fixture("ci.yaml"),
        fixture("ci-image-moved.yaml"),
        fixture("ci-no-anchor.yaml")
      );
      const script = join(repo, "packages/dispatch/e2e/tools/browser-job.sh");
      const { bin, called } = trapped();
      const runEnv = {
        ...env,
        BROWSER_JOB_CATALOG_VALUES: join(fixtures, "catalog-values.txt"),
        PATH: `${bin}:${env.PATH}`,
      };
      const dryRun = (commit: string, ...more: string[]) =>
        browserJob(
          script,
          [
            "--commit",
            commit,
            "--targets",
            "//packages/dispatch:e2e_all",
            "--out",
            join(scratch(), "out"),
            "--dry-run",
            ...more,
          ],
          runEnv
        );

      const first = await dryRun(shas[0]);
      expect(first.code).toBe(0);
      expect(imagesOf(first.stdout)).toEqual({ browserImage: image, container: image });
      expect(first.stdout).toContain(`- {name: BJ_COMMIT, value: "${shas[0]}"}`);
      expect(first.stdout).toContain(`- {name: BROWSER_CONTAINER_OPTIONS, value: "${options}"}`);
      expect(first.stdout).toContain("namespace: example-builds");
      // A real-stack suite starts its file store under /tmp, which must be the claim, not the
      // container's small root (the store then grows no volume and never gets ready).
      expect(first.stdout).toContain("- {name: work, mountPath: /tmp}");

      const moved = await dryRun(shas[1]);
      expect(moved.code).toBe(0);
      expect(imagesOf(moved.stdout)).toEqual({ browserImage: movedImage, container: movedImage });

      const none = await dryRun(shas[2]);
      expect(none.code).toBe(2);
      expect(none.stdout).toBe("");
      expect(none.stderr).toContain("defines no &browser-image");

      // A patch that moves the anchor moves the image too, since CI runs the patched tree's.
      const patch = join(scratch(), "move.diff");
      const diff = Bun.spawnSync(
        ["git", "diff", shas[0], shas[1], "--", ".github/workflows/ci.yaml"],
        {
          cwd: repo,
          env,
          stdout: "pipe",
        }
      );
      writeFileSync(patch, diff.stdout);
      const patched = await dryRun(shas[0], "--patch", patch);
      expect(patched.code).toBe(0);
      expect(imagesOf(patched.stdout)).toEqual({ browserImage: movedImage, container: movedImage });

      expect(existsSync(called)).toBe(false);
    },
    rowLimit("short", "short", "short", "short", "short")
  );

  for (const [name, runtimeSource, accepted] of [
    [
      "a pre-helper commit with a lane-free browser command renders a Job",
      "func browser() {}\n",
      true,
    ],
    [
      "refuses a commit whose runtime-inputs needs a browser lane",
      "func browser(lane string) {}\n",
      false,
    ],
    [
      "refuses a commit whose runtime-inputs has no browser command",
      "func identities() {}\n",
      false,
    ],
  ] as const) {
    test(
      name,
      async () => {
        const { env, repo, shas } = repository({ workflow: fixture("ci.yaml"), runtimeSource });
        const { bin, called } = trapped();
        const ran = await browserJob(
          join(repo, "packages/dispatch/e2e/tools/browser-job.sh"),
          ["--commit", shas[0], "--targets", "//a:b", "--out", join(scratch(), "out"), "--dry-run"],
          {
            ...env,
            PATH: `${bin}:${env.PATH}`,
            BROWSER_JOB_CATALOG_VALUES: join(fixtures, "catalog-values.txt"),
          }
        );
        if (accepted) {
          expect(ran.code).toBe(0);
          const manifest = Bun.YAML.parse(ran.stdout) as {
            spec: { template: { spec: { containers: { args: string[] }[] } } };
          };
          const args = manifest.spec.template.spec.containers[0].args;
          expect(args).toHaveLength(4);
          expect(args[3]).toBe(
            readFileSync(join(repo, ".github/scripts/dispatch-browser-runtime-inputs.sh"), "utf8")
          );
        } else {
          expect(ran.code).toBe(2);
          expect(ran.stderr).toContain(
            `${shas[0]} does not support runtime-inputs browser without a lane`
          );
          expect(ran.stderr).toContain("688f1614");
          expect(ran.stdout).toBe("");
        }
        expect(existsSync(called)).toBe(false);
      },
      rowLimit("short")
    );
  }

  test(
    "a commit this clone does not hold is refused by name",
    async () => {
      const { env, repo } = repository(fixture("ci.yaml"));
      const ran = await browserJob(
        join(repo, "packages/dispatch/e2e/tools/browser-job.sh"),
        ["--commit", sha, "--targets", "//a:b", "--out", join(scratch(), "out"), "--dry-run"],
        { ...env, BROWSER_JOB_CATALOG_VALUES: join(fixtures, "catalog-values.txt") }
      );
      expect(ran.code).toBe(2);
      expect(ran.stderr).toContain(`${sha} is not a commit of this clone`);
    },
    rowLimit("short")
  );
});

test(
  "pod.sh refuses an empty runtime script before creating its work directories",
  async () => {
    const { bin, called } = trapped(["mkdir"]);
    const ran = await runBounded({
      argv: ["bash", join(tools, "job/pod.sh"), "https://example.invalid/legion.git", ""],
      bound: "short",
      env: { PATH: `${bin}:${process.env.PATH ?? ""}` },
      from: import.meta.url,
    });
    expect(ran.code).toBe(0);
    expect(ran.stdout).toContain("BJ-SETUP-FAILED the launcher supplied no browser runtime script");
    expect(ran.stdout.trimEnd()).toEndWith("BJ-DONE");
    expect(existsSync(called)).toBe(false);
  },
  rowLimit("short")
);

describe("browser-job.sh on a cluster of stand-ins: a Job is deleted on every end but an unread one", () => {
  /** A run of browser-job.sh at a commit of a repository of the test's own, against the stand-ins
   *  of fixtures/browser-job/fake-cluster.sh for kubectl, gcloud and gh, with `extra` in its
   *  environment; answers the running child and the file each stand-in's call is written to. */
  function clusterRun(extra: Readonly<Record<string, string>>) {
    const { env, repo, shas } = repository(fixture("ci.yaml"));
    const dir = scratch();
    const bin = join(dir, "bin");
    const state = join(dir, "state");
    mkdirSync(bin);
    mkdirSync(state);
    for (const name of ["kubectl", "gcloud", "gh"]) {
      writeFileSync(
        join(bin, name),
        `#!/bin/sh\nFAKE_NAME=${name} exec bash '${join(fixtures, "fake-cluster.sh")}' "$@"\n`
      );
      chmodSync(join(bin, name), 0o755);
    }
    const called = join(dir, "called");
    const proc = Bun.spawn(
      [
        "bash",
        join(repo, "packages/dispatch/e2e/tools/browser-job.sh"),
        "--commit",
        shas[0],
        "--targets",
        "//packages/dispatch:e2e_all",
        "--out",
        join(dir, "out"),
      ],
      {
        env: {
          ...env,
          AGENT_INFRA_CATALOG_REPO: "example/catalog",
          BROWSER_JOB_CATALOG_VALUES: join(fixtures, "catalog-values.txt"),
          BROWSER_JOB_POLL_SECONDS: "0",
          FAKE_CALLED: called,
          FAKE_STATE: state,
          PATH: `${bin}:${env.PATH}`,
          ...extra,
        },
        stderr: "pipe",
        stdout: "pipe",
      }
    );
    return { called, proc };
  }

  /** The calls the stand-ins wrote so far. */
  const calls = (called: string) => (existsSync(called) ? readFileSync(called, "utf8") : "");

  /** Waits until a stand-in's call matches `pattern`: the stand-ins are processes of the run's,
   *  and the file each writes is the only sign of where the run is, so the test reads for it. */
  async function until(called: string, pattern: RegExp): Promise<void> {
    const deadline = performance.now() + 30_000;
    while (!pattern.test(calls(called)) && performance.now() < deadline) await Bun.sleep(50);
    expect(calls(called)).toMatch(pattern);
  }

  const deleted = /^kubectl .* delete job -l example\.invalid\/browser-job-run=bj-[0-9a-z-]+ /m;

  test(
    "a failed read of the Job is read again, and only a condition or the manager's NotFound ends the follow",
    async () => {
      const { called, proc } = clusterRun({ FAKE_JOB_STATES: "fail fail Complete" });
      await proc.exited;
      const stderr = await new Response(proc.stderr).text();
      expect(stderr).toContain(
        "could not read Job legion-browser-job-t1 (1 of 20): Unable to connect to the server"
      );
      expect(stderr).toContain("could not read Job legion-browser-job-t1 (2 of 20)");
      expect(stderr).toMatch(/Job legion-browser-job-t1 ended: Complete=True, queued/);
      expect(calls(called)).toMatch(deleted);
    },
    rowLimit("short")
  );

  test(
    "a Job whose state cannot be read stops the run UNKNOWN and is left to its deadline, not deleted",
    async () => {
      const { called, proc } = clusterRun({
        BROWSER_JOB_STATE_TRIES: "3",
        FAKE_JOB_STATES: "fail",
      });
      expect(await proc.exited).toBe(2);
      const stderr = await new Response(proc.stderr).text();
      expect(stderr).toContain(
        "UNKNOWN: the state of Job legion-browser-job-t1 could not be read 3 times in a row"
      );
      expect(stderr).toContain("left Job legion-browser-job-t1 on the manager");
      expect(calls(called)).not.toMatch(/^kubectl .* delete /m);
    },
    rowLimit("short")
  );

  test(
    "a SIGTERM while kubectl creates the Job deletes it by the run's label, though the run never read its name",
    async () => {
      const { called, proc } = clusterRun({ FAKE_CREATE_SLEEP: "3" });
      await until(called, /^kubectl .* create -f /m);
      proc.kill("SIGTERM");
      expect(await proc.exited).toBe(2);
      expect(calls(called)).toMatch(deleted);
    },
    rowLimit("short")
  );

  test(
    "a SIGTERM while the pod's log is followed ends the run at once and deletes the Job",
    async () => {
      const { called, proc } = clusterRun({ FAKE_LOGS_SLEEP: "30" });
      await until(called, /^kubectl .* logs -f pod\/pod-1 /m);
      const signalled = performance.now();
      proc.kill("SIGTERM");
      expect(await proc.exited).toBe(2);
      expect(performance.now() - signalled).toBeLessThan(15_000);
      expect(calls(called)).toMatch(deleted);
    },
    rowLimit("short")
  );
});
