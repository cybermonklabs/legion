// R16's five minutes: prepare tries the base of HEAD first with no Git fetch, and bounds each fetch, all fetches
// together and its wait for the store's lock (review M2). The environment shortens each bound for these rows.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { env, git, repo, TOOL, tmpdir } from "./helpers.mjs";

const ORIGIN = "https://github.com/cybermonklabs/legion.git";

// A depth-1 clone of source's main, whose origin is the listed URL and whose fetches go to source (insteadOf).
function shallow(source) {
  const dir = tmpdir("cgb-shallow.");
  execFileSync(
    "git",
    ["clone", "--quiet", "--depth", "1", "--branch", "main", `file://${source}`, dir],
    {
      env: { ...process.env, GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null" },
      stdio: "ignore",
    }
  );
  git(dir, "remote", "set-url", "origin", ORIGIN);
  git(dir, "config", `url.file://${source}.insteadOf`, ORIGIN);
  return dir;
}

// A git first on PATH that appends "fetch" to log for each fetch, and with hang set lets each fetch hang.
function countingGit(log, { hang = false } = {}) {
  const bin = tmpdir("cgb-gitbin.");
  const real = execFileSync("sh", ["-c", "command -v git"], { encoding: "utf8" }).trim();
  fs.writeFileSync(
    path.join(bin, "git"),
    `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = fetch ]; then
    echo fetch >> '${log}'
    ${hang ? "exec sleep 120" : ""}
    break
  fi
done
exec '${real}' "$@"
`,
    { mode: 0o755 }
  );
  return { PATH: `${bin}:${process.env.PATH}` };
}

function fetches(log) {
  return fs.existsSync(log) ? fs.readFileSync(log, "utf8").trim().split("\n").length : 0;
}

// Runs prepare; fails the row when it runs past deadlineMs (and kills it). { code, json, ms }.
async function prepareWithin(checkout, environment, deadlineMs) {
  const started = Date.now();
  const child = spawn(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", TOOL, "prepare", checkout],
    {
      env: environment,
      stdio: ["ignore", "pipe", "pipe"],
    }
  );
  let stdout = "";
  child.stdout.on("data", (c) => {
    stdout += c;
  });
  const done = new Promise((resolve) => child.on("close", (code) => resolve(code)));
  let timer;
  const late = new Promise((resolve) => {
    timer = setTimeout(() => resolve("late"), deadlineMs);
  });
  const code = await Promise.race([done, late]);
  clearTimeout(timer);
  if (code === "late") {
    child.kill("SIGKILL");
    await done;
    assert.fail(`prepare ran past ${deadlineMs} ms`);
  }
  let json = null;
  try {
    json = JSON.parse(stdout.trim().split("\n").at(-1));
  } catch {}
  return { code, json, ms: Date.now() - started };
}

test("a shallow checkout with a base at HEAD installs it with no git fetch", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  assert.equal(publish(e, dir, commits[2]).code, 0);
  const checkout = shallow(dir);
  assert.equal(git(checkout, "rev-parse", "HEAD"), commits[2]);
  const log = path.join(tmpdir(), "fetch.log");
  const result = await prepareWithin(checkout, { ...e, ...countingGit(log) }, 50_000);
  assert.equal(result.code, 0, JSON.stringify(result.json));
  assert.equal(result.json.baseCommit, commits[2]);
  assert.equal(
    fetches(log),
    0,
    "prepare fetched older candidates before it installed the base of HEAD"
  );
});

test("a git fetch that hangs is cut at the fetch bound, and all fetches end within their budget", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  git(dir, "update-ref", "refs/heads/main", commits[3]);
  const checkout = shallow(dir);
  const log = path.join(tmpdir(), "fetch.log");
  const result = await prepareWithin(
    checkout,
    {
      ...e,
      ...countingGit(log, { hang: true }),
      CODEGRAPH_BASES_FETCH_TIMEOUT_MS: "500",
      CODEGRAPH_BASES_FETCH_BUDGET_MS: "1200",
    },
    40_000
  );
  assert.ok(fetches(log) >= 1, "CONTROL: prepare fetched the base's commit");
  assert.ok(result.ms < 20_000, `prepare took ${result.ms} ms`);
  assert.equal(result.json.state, "check-failed", JSON.stringify(result.json));
  assert.ok(result.json.refused.every((r) => r.reason === "commit-missing"));
});

test("prepare waits for the store's lock at most the lock bound", async () => {
  const e = env({ CODEGRAPH_BASES_LOCK_WAIT_S: "1" });
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = shallow(dir);
  const lock = path.join(
    e.CODEGRAPH_BASES_STORE,
    ENGINE,
    "github.com",
    "cybermonklabs",
    "legion",
    String(ID),
    ".lock"
  );
  fs.mkdirSync(path.dirname(lock), { recursive: true });
  const holder = spawn(
    "sh",
    ["-c", 'exec 9>"$1" && flock 9 && echo held && exec sleep 120', "sh", lock],
    {
      stdio: ["ignore", "pipe", "ignore"],
    }
  );
  try {
    await new Promise((resolve) => holder.stdout.once("data", resolve));
    const result = await prepareWithin(checkout, e, 40_000);
    assert.equal(result.json.state, "error", JSON.stringify(result.json));
    assert.match(result.json.reason, /lock/);
    assert.ok(result.ms < 20_000, `prepare took ${result.ms} ms`);
    assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
  } finally {
    holder.kill("SIGKILL");
  }
});
