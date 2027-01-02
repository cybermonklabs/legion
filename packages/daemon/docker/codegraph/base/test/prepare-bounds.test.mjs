// R16's five minutes: prepare tries the base of HEAD first with no Git fetch, and bounds each fetch, all fetches
// together and its wait for the store's lock (reviews M2 and 11). The environment shortens each bound for these rows.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { env, git, repo, TOOL, tmpdir } from "./helpers.mjs";
import { mutant } from "./mutant.mjs";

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

// A git first on PATH that writes to log, for each fetch, "start <pid> <ms> <commit>" as it starts and "exit <pid> <ms>"
// once its process has ended, however it ends: a watcher beside it notes the exit, as a SIGKILL leaves the fetch no last
// step. With mode "hang" each fetch hangs, with "fail" each fails at once, else each runs.
function countingGit(log, { mode = "run" } = {}) {
  const bin = tmpdir("cgb-gitbin.");
  const real = execFileSync("sh", ["-c", "command -v git"], { encoding: "utf8" }).trim();
  const then = { hang: "exec sleep 120", fail: "exit 128", run: "" }[mode];
  fs.writeFileSync(
    path.join(bin, "git"),
    `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = fetch ]; then
    for commit in "$@"; do :; done
    echo "start $$ $(date +%s%3N) $commit" >> '${log}'
    (while kill -0 $$ 2>/dev/null; do sleep 0.01; done; echo "exit $$ $(date +%s%3N)" >> '${log}') &
    ${then}
    break
  fi
done
exec '${real}' "$@"
`,
    { mode: 0o755 }
  );
  return { PATH: `${bin}:${process.env.PATH}` };
}

function logLines(log) {
  return fs.existsSync(log) ? fs.readFileSync(log, "utf8").trim().split("\n").filter(Boolean) : [];
}

function fetches(log) {
  return logLines(log).filter((line) => line.startsWith("start ")).length;
}

// The fetches in log, in the order they started: [{ commit, start, exit }] (ms). Waits for each to have its exit.
async function fetchRecords(log) {
  const deadline = Date.now() + 10_000;
  for (;;) {
    const records = [];
    for (const line of logLines(log)) {
      const [kind, pid, ms, commit] = line.split(" ");
      if (kind === "start") records.push({ pid, commit, start: Number(ms) });
      else {
        const r = records.findLast((x) => x.pid === pid && x.exit === undefined);
        if (r) r.exit = Number(ms);
      }
    }
    records.sort((a, b) => a.start - b.start);
    if (records.every((r) => r.exit !== undefined)) return records;
    if (Date.now() > deadline) assert.fail(`a fetch never ended: ${JSON.stringify(records)}`);
    await sleep(20);
  }
}

// Runs prepare; fails the row when it runs past deadlineMs (and kills it). { code, json, ms }.
async function prepareWithin(checkout, environment, deadlineMs, tool = TOOL) {
  const started = Date.now();
  const child = spawn(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", tool, "prepare", checkout],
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

// The bounds the fetch rows set: each fetch at most FETCH_MS, all fetches of a prepare together at most BUDGET_MS.
// MARGIN_MS covers the stub's clock reads, its watcher's 10 ms polls and a loaded machine (a kill seen 170 ms late); it
// is less than what either missing bound adds (a first fetch of BUDGET_MS, or a fetch for each of MISSING past the
// budget).
const FETCH_MS = 1000;
const BUDGET_MS = 2500;
const MARGIN_MS = 500;
// Distinct commits of candidates that the shallow checkout lacks: more than the budget has room to fetch.
const MISSING = 7;

// A source with a base of commits[1] in both buckets, MISSING - 1 more entries there at distinct commits that no
// repository holds, and main at commits[3]: { e, dir, missing } with the MISSING commits. Made once for these rows.
let made;
function missingCommits() {
  made ??= (async () => {
    const e = env();
    const { dir, commits } = repo(HISTORY);
    assert.equal(publish(e, dir, commits[1]).code, 0);
    git(dir, "update-ref", "refs/heads/main", commits[3]);
    const extra = Array.from({ length: MISSING - 1 }, (_, i) => ({
      generation: crypto.randomUUID(),
      commit: crypto.createHash("sha1").update(`missing ${i}`).digest("hex"),
    }));
    const backend = createFileBackend(bucketsOf(e));
    const name = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
    for (const bucket of ["west", "central"]) {
      const current = await backend.read(bucket, name);
      const idx = JSON.parse(current.data);
      const entry = idx.entries.at(-1);
      for (const x of extra) idx.entries.push({ ...entry, ...x });
      await backend.upload(
        bucket,
        name,
        { data: Buffer.from(JSON.stringify(idx)) },
        { ifGenerationMatch: current.generation }
      );
    }
    return { e, dir, missing: [commits[1], ...extra.map((x) => x.commit)] };
  })();
  return made;
}

// prepare by tool in a new shallow checkout and store, each fetch hanging: { result, records } (fetchRecords').
async function hangingFetches(tool = TOOL) {
  const { e, dir } = await missingCommits();
  const log = path.join(tmpdir(), "fetch.log");
  const result = await prepareWithin(
    shallow(dir),
    {
      ...e,
      CODEGRAPH_BASES_STORE: path.join(tmpdir("cgb-store."), "store"),
      ...countingGit(log, { mode: "hang" }),
      CODEGRAPH_BASES_FETCH_TIMEOUT_MS: String(FETCH_MS),
      CODEGRAPH_BASES_FETCH_BUDGET_MS: String(BUDGET_MS),
    },
    60_000,
    tool
  );
  return { result, records: await fetchRecords(log) };
}

// The two bounds over the fetches' start and exit times. As each fetch hangs, each runs until its bound cuts it, so at
// most ceil(BUDGET_MS / FETCH_MS) of them fit in the budget.
function checkBounds(records) {
  for (const r of records)
    assert.ok(
      r.exit - r.start <= FETCH_MS + MARGIN_MS,
      `a fetch ran ${r.exit - r.start} ms, past the per-fetch bound of ${FETCH_MS} ms`
    );
  const room = Math.ceil(BUDGET_MS / FETCH_MS);
  const spent = records.reduce((sum, r) => sum + r.exit - r.start, 0);
  assert.ok(
    records.length <= room && spent <= BUDGET_MS + MARGIN_MS,
    `fetching went on after the budget was spent: ${records.length} fetches (room for ${room}) ran ${spent} ms, budget ${BUDGET_MS} ms`
  );
}

test("each hanging git fetch is cut at the per-fetch bound, and fetching stops once the budget is spent", async () => {
  const { result, records } = await hangingFetches();
  checkBounds(records);
  assert.ok(records.length >= 2, `CONTROL: prepare fetched more than once: ${records.length}`);
  const spent = records.reduce((sum, r) => sum + r.exit - r.start, 0);
  assert.ok(spent >= BUDGET_MS - MARGIN_MS, `CONTROL: the fetches spent the budget: ${spent} ms`);
  assert.equal(result.json.state, "check-failed", JSON.stringify(result.json));
  assert.equal(result.json.refused.length, MISSING, JSON.stringify(result.json.refused));
  assert.ok(result.json.refused.every((r) => r.reason === "commit-missing"));
});

test("CONTROL: the bound check fails for a prepare without the per-fetch bound", async () => {
  const tool = mutant({
    file: "lib/prepare.mjs",
    from: "timeout: Math.min(timeout, left)",
    to: "timeout: left",
  }).tool;
  const { records } = await hangingFetches(tool);
  assert.throws(
    () => checkBounds(records),
    new RegExp(`past the per-fetch bound of ${FETCH_MS} ms`)
  );
});

test("CONTROL: the bound check fails for a prepare without the budget", async () => {
  const tool = mutant({
    file: "lib/prepare.mjs",
    from: "left -= Date.now() - started;",
    to: "",
  }).tool;
  const { records } = await hangingFetches(tool);
  assert.throws(() => checkBounds(records), /fetching went on after the budget was spent/);
});

test("a commit whose fetch failed is not fetched again in the same prepare", async () => {
  const { e, dir, missing } = await missingCommits();
  const log = path.join(tmpdir(), "fetch.log");
  const result = await prepareWithin(
    shallow(dir),
    {
      ...e,
      CODEGRAPH_BASES_STORE: path.join(tmpdir("cgb-store."), "store"),
      ...countingGit(log, { mode: "fail" }),
    },
    60_000
  );
  assert.equal(result.json.state, "check-failed", JSON.stringify(result.json));
  const times = new Map();
  for (const r of await fetchRecords(log)) times.set(r.commit, (times.get(r.commit) ?? 0) + 1);
  assert.deepEqual(
    [...times.keys()].sort(),
    [...missing].sort(),
    "CONTROL: prepare fetched each missing commit"
  );
  for (const [commit, n] of times) assert.equal(n, 1, `commit ${commit} was fetched ${n} times`);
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
    assert.ok(
      !result.json.reason.includes(lock),
      `the reason names the lock's path: ${result.json.reason}`
    );
    assert.ok(result.ms < 20_000, `prepare took ${result.ms} ms`);
    assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
  } finally {
    holder.kill("SIGKILL");
  }
});
