// gc and the gc loop of the pod store (R5, R29).
//
//   codegraph-base gc                 one pass over every repository in the store; prints one JSON line
//   codegraph-base gc-loop --ensure   starts the loop when none runs, making the store directory if it is absent;
//                                     returns at once
//   codegraph-base gc-loop --run      the loop itself (what --ensure starts)
//
// The loop is a singleton per store: flock(1) holds <root>/gc-loop.lock for as long as the loop runs, and --ensure
// starts it as `flock -n <lock> node codegraph-base.mjs gc-loop --run` in a session and process group of its own
// (setsid), so the memory guard killing the process group of a pod step leaves it running. Every consumer pod starts
// it: the image's codegraph launcher on each command, the pod step, and the Legion launcher at the pod's start; an
// idle loop costs one Node process. It runs at the lowest CPU and IO priority the pod allows (nice 19, ionice idle). It
// runs a pass at start and every 30 minutes (CODEGRAPH_BASES_GC_INTERVAL_MS for tests), and writes <root>/gc-loop.json:
// its PID and start time (/proc/<pid>/stat field 22), its session and group, its priority, and the time and result of
// its last pass. After each pass it writes the pod's census lines to the container log (reportPass, lib/census.mjs).
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { censusLines, formatLine, writeReport } from "./census.mjs";
import { loadConfig } from "./config.mjs";
import { engineRoot, readEngine } from "./engine.mjs";
import { isHeld, processAlive, procStat } from "./holds.mjs";
import { bucketNames, isWithdrawn, knownChains, readChains } from "./marks.mjs";
import {
  collectRepository,
  localSources,
  storeRepositories,
  storeRoot,
  storeState,
} from "./podstore.mjs";
import { errorReason } from "./reason.mjs";
import { openBackend } from "./store.mjs";

export const INTERVAL_MS = 30 * 60 * 1000;
const SLICE_MS = 5000;
const TOOL = fileURLToPath(new URL("../codegraph-base.mjs", import.meta.url));

export function loopStatePath(root) {
  return path.join(root, "gc-loop.json");
}

export function loopLockPath(root) {
  return path.join(root, "gc-loop.lock");
}

// R20's read of the withdrawal marks: both buckets' index of every chain the store knows (its engine and repository
// directories and marks.json), recorded in <root>/marks.json. A bucket it cannot read counts in failed; any other fault
// throws with the code marks-<the fault's reason>, so the loop's pass record names the marks read (errorReason).
export async function readMarks({ root, env }) {
  try {
    const keys = knownChains(root);
    if (keys.length === 0) return { state: "nothing-to-read", chains: 0 };
    const backend = openBackend(env.CODEGRAPH_BASES_BACKEND || "gcs", env);
    const counts = await readChains({
      backend,
      buckets: bucketNames(env),
      root,
      keys,
      now: Date.now,
    });
    return { state: counts.failed ? "partial" : "read", chains: keys.length, ...counts };
  } catch (error) {
    throw Object.assign(new Error("the marks read failed"), {
      code: `marks-${errorReason(error)}`,
    });
  }
}

// What each pass of the loop runs before gc: async ({ root, env }) => a JSON summary. The marks read runs first, so gc
// deletes the bases it marks in the same pass.
export function loopHooks(_env) {
  return [readMarks];
}

// Whether a stored generation is withdrawn: (root, repo, repositoryId, engineHash, generation) => boolean, from what
// the pod read of the marks (lib/marks.mjs). gc deletes a withdrawn base that no hold covers, the newest too.
export function withdrawalMarks(_env) {
  return isWithdrawn;
}

// gc's own engine (spec v46 R5's exception): the engine of the pod's CodeGraph under this environment, as the pod step
// reads it. null when it cannot be read; gc then applies R5 alone.
function ownEngine(env) {
  try {
    return readEngine(engineRoot(env), env).hash;
  } catch {
    return null;
  }
}

function lockWaitSeconds(env) {
  return Number(env?.CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS) || undefined;
}

// One gc pass over every repository of the store at root. A repository whose pass fails (its lock, the filesystem) is
// listed in failed, and the pass goes on to the next one. engineHash: gc's own engine.
export async function collectStore(root, { isWithdrawn, waitSeconds, engineHash } = {}) {
  const repositories = [];
  const failed = [];
  const discovery = [];
  for (const { repo, repositoryId } of storeRepositories(root, { errors: discovery }))
    try {
      repositories.push(
        await collectRepository(root, repo, repositoryId, { isWithdrawn, waitSeconds, engineHash })
      );
    } catch (error) {
      failed.push({ repo, repositoryId, error: errorReason(error) });
    }
  // A store directory discovery could not read: repositories there may be missing from this pass.
  for (const error of discovery) failed.push({ repo: null, repositoryId: null, error });
  return {
    state: failed.length > 0 ? "partial" : "ok",
    repositories,
    failed,
    deleted: repositories.reduce((n, r) => n + r.deleted.length, 0),
    stagingDeleted: repositories.reduce((n, r) => n + r.stagingDeleted, 0),
  };
}

// One pass of the loop: the hooks, each on its own (a failing hook stops neither the others nor gc), then gc.
export async function loopPass({
  root,
  env,
  hooks = loopHooks(env),
  isWithdrawn = withdrawalMarks(env),
}) {
  const hookResults = [];
  for (const hook of hooks) {
    try {
      hookResults.push({ ok: true, result: await hook({ root, env }) });
    } catch (error) {
      hookResults.push({ ok: false, error: errorReason(error) });
    }
  }
  return {
    ...(await collectStore(root, {
      isWithdrawn,
      waitSeconds: lockWaitSeconds(env),
      engineHash: ownEngine(env),
    })),
    hooks: hookResults,
  };
}

// The census report of one pass (lib/census.mjs): the store's census and the checkouts' counts, one line per repository
// to the container log. Its summary goes into the loop's state file; a failure here never stops the loop.
export async function reportPass({ root, env, isWithdrawn = withdrawalMarks(env) }) {
  try {
    let store = null;
    try {
      store = await storeState(root, { isWithdrawn, waitSeconds: lockWaitSeconds(env) });
    } catch {}
    const lines = await censusLines({
      env,
      store,
      engineHash: ownEngine(env),
      sources: localSources(env, loadConfig(env)),
    });
    return { ...writeReport(lines, env), repositories: lines.length, lines };
  } catch (error) {
    return { route: "none", error: errorReason(error) };
  }
}

function readState(root) {
  try {
    return JSON.parse(fs.readFileSync(loopStatePath(root), "utf8"));
  } catch {
    return null;
  }
}

function writeState(root, state) {
  const file = loopStatePath(root);
  fs.writeFileSync(`${file}.${process.pid}.tmp`, `${JSON.stringify(state)}\n`);
  fs.renameSync(`${file}.${process.pid}.tmp`, file);
}

// The loop that runs now, by its state file: { pid, startTicks, ... } when that process still runs, else null.
export function runningLoop(root) {
  const state = readState(root);
  if (state && processAlive(state.pid, state.startTicks)) return state;
  return null;
}

// Starts the loop of the store when none runs, and makes the store directory first: every consumer pod runs a loop,
// so each one writes its census lines (lib/census.mjs) whether or not a pod step ran in it. CODEGRAPH_BASES_GC_LOOP=off
// starts none: the setting of c-r5-loop's control pod, and of test rows that run prepare and no loop.
export function ensureGcLoop(env = process.env) {
  const root = storeRoot(env);
  if (env.CODEGRAPH_BASES_GC_LOOP === "off") return { state: "off" };
  const running = runningLoop(root);
  if (running) return { state: "running", pid: running.pid };
  fs.mkdirSync(root, { recursive: true });
  const child = spawn(
    "flock",
    [
      "-n",
      loopLockPath(root),
      process.execPath,
      "--disable-warning=ExperimentalWarning",
      TOOL,
      "gc-loop",
      "--run",
    ],
    { detached: true, stdio: "ignore", cwd: "/", env }
  );
  child.on("error", () => {});
  child.unref();
  return { state: "started", pid: child.pid };
}

// Lowers this process to the lowest CPU priority (nice 19) and, where util-linux's ionice runs and the pod allows it,
// the idle IO class, so the loop's gc and its census walk give way to the pod's work. Never throws: { nice, io }.
function lowerPriority() {
  let nice = null;
  try {
    os.setPriority(19);
    nice = os.getPriority();
  } catch {}
  let io = "unavailable";
  try {
    const r = spawnSync("ionice", ["-c", "3", "-p", String(process.pid)], {
      stdio: "ignore",
      timeout: 5000,
    });
    if (r.status === 0) io = "idle";
  } catch {}
  return { nice, io };
}

async function runLoop(env) {
  const root = storeRoot(env);
  // Started through flock(1), which holds the lock: a second loop exits here.
  if (!isHeld(loopLockPath(root))) return 75;
  const priority = lowerPriority();
  const intervalMs = Number(env.CODEGRAPH_BASES_GC_INTERVAL_MS) || INTERVAL_MS;
  const stat = procStat(process.pid);
  const state = {
    pid: process.pid,
    startTicks: stat?.startTicks,
    session: stat?.session,
    pgrp: stat?.pgrp,
    startedAt: new Date().toISOString(),
    intervalMs,
    priority,
    passes: 0,
    lastRunAt: null,
    lastRun: null,
    lastError: null,
  };
  writeState(root, state);
  for (;;) {
    try {
      const result = await loopPass({ root, env });
      state.lastRun = {
        deleted: result.deleted,
        stagingDeleted: result.stagingDeleted,
        repositories: result.repositories.map((r) => ({
          repo: r.repo,
          repositoryId: r.repositoryId,
          bytes: r.bytes,
          limitBytes: r.limitBytes,
          kept: r.kept,
        })),
        hooks: result.hooks,
        failed: result.failed,
      };
      state.lastError = null;
    } catch (error) {
      state.lastError = errorReason(error);
    }
    state.passes++;
    state.lastRunAt = new Date().toISOString();
    try {
      writeState(root, state);
    } catch {}
    // The census report after the pass is recorded: its walk may take minutes in a large pod. With the report off (the
    // control pod, and the test rows) it computes nothing.
    if (env.CODEGRAPH_BASES_CENSUS_LOG === "off") state.lastReport = { route: "off" };
    else {
      const { lines: _lines, ...report } = await reportPass({ root, env });
      state.lastReport = report;
    }
    try {
      writeState(root, state);
    } catch {}
    // The loop ends when its store is gone (a test's store, or one an operator removed); the next prepare starts one.
    for (let waited = 0; waited < intervalMs; waited += SLICE_MS) {
      await new Promise((resolve) => setTimeout(resolve, Math.min(SLICE_MS, intervalMs - waited)));
      if (!fs.existsSync(root)) return 0;
    }
  }
}

export async function main(args, env) {
  const [command, ...rest] = args;
  if (command === "gc") {
    const result = await collectStore(storeRoot(env), {
      isWithdrawn: withdrawalMarks(env),
      waitSeconds: lockWaitSeconds(env),
      engineHash: ownEngine(env),
    });
    process.stdout.write(`${JSON.stringify(result)}\n`);
    return result.failed.length > 0 ? 1 : 0;
  }
  if (command === "store-state") {
    // One JSON line whatever the flags; --json names that form for the census scripts.
    const result = await storeState(storeRoot(env), {
      isWithdrawn: withdrawalMarks(env),
      waitSeconds: lockWaitSeconds(env),
    });
    process.stdout.write(`${JSON.stringify(result)}\n`);
    return { ok: 0, partial: 1 }[result.state] ?? 3;
  }
  if (command === "census-report") {
    // The lines on stdout; with --log, where the loop writes them, and their summary on stdout.
    const log = rest.includes("--log");
    const report = await reportPass({
      root: storeRoot(env),
      env: log ? env : { ...env, CODEGRAPH_BASES_CENSUS_LOG: "off" },
    });
    const { lines = [], ...summary } = report;
    if (log) process.stdout.write(`${JSON.stringify(summary)}\n`);
    else for (const fields of lines) process.stdout.write(`${formatLine(fields)}\n`);
    return report.error ? 2 : 0;
  }
  if (rest.includes("--run")) return runLoop(env);
  if (rest.includes("--ensure")) {
    process.stdout.write(`${JSON.stringify(ensureGcLoop(env))}\n`);
    return 0;
  }
  const running = runningLoop(storeRoot(env));
  process.stdout.write(
    `${JSON.stringify(running ? { state: "running", ...running } : { state: "stopped" })}\n`
  );
  return running ? 0 : 3;
}
