// Shared scaffolding for codegraph-base's rows: private temporary directories, Git repositories built from a map of
// files, the fake engine in ./fake-engine, and a runner for the tool's own entry point.
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const HERE = path.dirname(fileURLToPath(import.meta.url));
export const TOOL = path.join(HERE, "..", "codegraph-base.mjs");
export const FAKE_ENGINE = path.join(HERE, "fake-engine");
export const FAKE_CLI = path.join(FAKE_ENGINE, "libexec", "codegraph");

const made = [];
process.on("exit", () => {
  for (const dir of made) fs.rmSync(dir, { recursive: true, force: true });
});

export function tmpdir(prefix = "cgb-test.") {
  const dir = fs.mkdtempSync(path.join(process.env.TEST_TMPDIR || os.tmpdir(), prefix));
  made.push(dir);
  return fs.realpathSync(dir);
}

const GIT_ENV = {
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_AUTHOR_NAME: "t",
  GIT_AUTHOR_EMAIL: "t@example.invalid",
  GIT_COMMITTER_NAME: "t",
  GIT_COMMITTER_EMAIL: "t@example.invalid",
};

export function git(dir, ...args) {
  return execFileSync("git", ["-C", dir, ...args], {
    encoding: "utf8",
    env: { ...process.env, ...GIT_ENV },
    stdio: ["ignore", "pipe", "pipe"],
  }).trim();
}

export function write(dir, files) {
  for (const [name, body] of Object.entries(files)) {
    const file = path.join(dir, name);
    if (body === null) {
      fs.rmSync(file, { force: true });
      continue;
    }
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, body);
  }
}

// A repository whose history is one commit per map in commits; returns { dir, commits } with the full commit IDs.
export function repo(commits, { origin = "https://github.com/cybermonklabs/legion.git" } = {}) {
  const dir = tmpdir("cgb-repo.");
  git(dir, "init", "--quiet", "--initial-branch=main", "--template=");
  if (origin) git(dir, "remote", "add", "origin", origin);
  const ids = [];
  for (const [i, files] of commits.entries()) {
    write(dir, files);
    git(dir, "add", "-A");
    // Each commit a minute after the one before: the builder orders entries by committer time.
    const date = `@${1767225600 + i * 60} +0000`;
    execFileSync("git", ["-C", dir, "commit", "--quiet", "--allow-empty", "-m", `c${i}`], {
      env: { ...process.env, ...GIT_ENV, GIT_AUTHOR_DATE: date, GIT_COMMITTER_DATE: date },
      stdio: "ignore",
    });
    ids.push(git(dir, "rev-parse", "HEAD"));
  }
  return { dir, commits: ids };
}

// A clone of source at commit in a new directory, with source's origin URL as its own.
export function checkoutAt(source, commit) {
  const dir = tmpdir("cgb-checkout.");
  execFileSync("git", ["clone", "--quiet", "--no-checkout", source, dir], {
    env: { ...process.env, ...GIT_ENV },
    stdio: "ignore",
  });
  git(dir, "checkout", "--quiet", "--detach", commit);
  const origin = git(source, "config", "--get", "remote.origin.url");
  git(dir, "remote", "set-url", "origin", origin);
  return dir;
}

export const LISTED = {
  revision: 1,
  sources: [
    { repositoryId: 1146927990, repo: "github.com/cybermonklabs/legion", defaultBranch: "main" },
    {
      repositoryId: 1418087578,
      repo: "github.com/theorem-labs/agent-infra",
      defaultBranch: "main",
    },
  ],
};

// The environment of a row: the fake engine, a file:// backend and a pod store of its own, and no metadata server.
export function env(extra = {}) {
  const home = tmpdir("cgb-home.");
  return {
    PATH: process.env.PATH,
    HOME: home,
    TMPDIR: home,
    CODEGRAPH_BASE_ENGINE_ROOT: FAKE_ENGINE,
    CODEGRAPH_BASE_CLI: FAKE_CLI,
    CODEGRAPH_BASES_STORE: path.join(home, "store"),
    CODEGRAPH_BASES_BACKEND: `file://${path.join(home, "buckets")}`,
    CODEGRAPH_BASES_BUCKETS: "us-west1=west,us-central1=central",
    CODEGRAPH_BASES_METADATA: "off",
    // No detached gc loop per row; the gc rows turn it on where they test it.
    CODEGRAPH_BASES_GC_LOOP: "off",
    // The census lines go to no container log; the census rows name a file of their own.
    CODEGRAPH_BASES_CENSUS_LOG: "off",
    CODEGRAPH_BASE_CONFIG: writeConfig(home, LISTED),
    ...GIT_ENV,
    ...extra,
  };
}

export function writeConfig(dir, sources) {
  const file = path.join(dir, "config.json");
  fs.writeFileSync(
    file,
    JSON.stringify({
      buckets: {
        "us-west1": "theorem-codegraph-bases",
        "us-central1": "theorem-codegraph-bases-us-central1",
      },
      sources,
    })
  );
  return file;
}

// Runs the tool: { code, stdout, stderr, json } where json is the last stdout line parsed, when it parses.
export function run(args, environment, { cwd } = {}) {
  const result = spawnSync(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", TOOL, ...args],
    { env: environment, cwd, encoding: "utf8" }
  );
  let json = null;
  const lines = result.stdout.trim().split("\n").filter(Boolean);
  try {
    json = JSON.parse(lines.at(-1));
  } catch {}
  return { code: result.status, stdout: result.stdout, stderr: result.stderr, json };
}
