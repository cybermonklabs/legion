// The gc loop of the pod store (R29, c-r5-loop's tool side): a detached singleton that keeps running gc.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";
import { loopStatePath } from "../lib/gc.mjs";
import { processAlive, procStat } from "../lib/holds.mjs";
import { env, FAKE_CLI, HERE, run, tmpdir } from "./helpers.mjs";
import { fakeBase, gen, generationsIn } from "./store-helpers.mjs";

const GC = path.join(HERE, "..", "lib", "gc.mjs");

async function until(predicate, ms = 10_000) {
  const deadline = Date.now() + ms;
  for (;;) {
    const value = predicate();
    if (value) return value;
    if (Date.now() > deadline) return null;
    await sleep(25);
  }
}

function state(store) {
  try {
    return JSON.parse(fs.readFileSync(loopStatePath(store), "utf8"));
  } catch {
    return null;
  }
}

// The PIDs of the processes in process group pgid.
function groupMembers(pgid) {
  return fs
    .readdirSync("/proc")
    .filter((name) => /^[0-9]+$/.test(name))
    .filter((pid) => {
      const stat = procStat(Number(pid));
      return stat && stat.pgrp === pgid && stat.state !== "Z";
    });
}

// The loop processes of store, by their command lines.
function loopsOf(store) {
  return fs
    .readdirSync("/proc")
    .filter((name) => /^[0-9]+$/.test(name))
    .filter((pid) => {
      try {
        const argv = fs.readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0");
        return argv.includes("--run") &&
          argv.includes("gc-loop") &&
          procStat(Number(pid))?.state !== "Z"
          ? fs
              .readFileSync(`/proc/${pid}/environ`, "utf8")
              .includes(`CODEGRAPH_BASES_STORE=${store}\0`)
          : false;
      } catch {
        return false;
      }
    })
    .filter((pid) => !fs.readFileSync(`/proc/${pid}/cmdline`, "utf8").startsWith("flock"));
}

// Stops the loop of store. Its group is killed only when it is not the test's own, so a loop that failed to leave the
// group of its starter cannot take the test runner with it.
function stopLoop(store) {
  const s = state(store);
  if (s?.pgrp && s.pgrp !== procStat(process.pid).pgrp) {
    try {
      process.kill(-s.pgrp, "SIGKILL");
    } catch {}
  }
  for (const pid of loopsOf(store))
    try {
      process.kill(Number(pid), "SIGKILL");
    } catch {}
}

test("the gc loop runs in a session and process group of its own, outlives a kill of the group that started it, and keeps running gc", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "", CODEGRAPH_BASES_GC_INTERVAL_MS: "300" });
  const store = e.CODEGRAPH_BASES_STORE;
  fs.mkdirSync(store, { recursive: true });
  // The starter stands for a pod step: a process group of its own, which starts the loop as prepare does.
  const starter = spawn(
    process.execPath,
    [
      "--input-type=module",
      "-e",
      `const { ensureGcLoop } = await import(${JSON.stringify(GC)});
       process.stdout.write(JSON.stringify(ensureGcLoop(process.env)) + "\\n"); setInterval(() => {}, 1000);`,
    ],
    { env: e, detached: true, stdio: ["ignore", "pipe", "inherit"] }
  );
  try {
    const started = await new Promise((resolve) =>
      starter.stdout.on("data", (d) => resolve(JSON.parse(String(d))))
    );
    assert.equal(started.state, "started");
    const loop = await until(() => state(store));
    assert.ok(loop, "the loop writes its state file");
    const mine = procStat(starter.pid);
    const its = procStat(loop.pid);
    assert.notEqual(its.session, mine.session, "the loop is in a session of its own");
    assert.notEqual(its.pgrp, mine.pgrp, "and in a process group of its own");
    assert.equal(its.pgrp, its.session, "its group is its session's (setsid)");

    process.kill(-mine.pgrp, "SIGKILL");
    assert.ok(
      await until(() => groupMembers(mine.pgrp).length === 0),
      "the starter's process group is gone"
    );
    assert.ok(processAlive(loop.pid, loop.startTicks), "the loop still runs");

    fakeBase(store, gen(1), 1);
    fakeBase(store, gen(2), 2);
    const passes = state(store).passes;
    assert.ok(
      await until(() => generationsIn(store).length === 1),
      `the loop deletes the base that is unused (${generationsIn(store).length} left)`
    );
    assert.deepEqual(generationsIn(store), [gen(2)]);
    assert.ok(await until(() => state(store).passes > passes), "and its passes go on");
    assert.ok(Date.parse(state(store).lastRunAt) >= Date.parse(loop.startedAt));
  } finally {
    try {
      process.kill(-starter.pid, "SIGKILL");
    } catch {}
    stopLoop(store);
  }
});

test("one loop per store: starts at once find it running, and its state names its PID, start time, last pass and 30-minute period", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "" });
  const store = e.CODEGRAPH_BASES_STORE;
  fs.mkdirSync(store, { recursive: true });
  try {
    // Three starts at the same moment, before any loop has written its state.
    const starts = [1, 2, 3].map(() =>
      spawnSync(
        process.execPath,
        [path.join(HERE, "..", "codegraph-base.mjs"), "gc-loop", "--ensure"],
        {
          env: e,
          encoding: "utf8",
        }
      )
    );
    for (const s of starts) assert.equal(s.status, 0, s.stderr);
    const loop = await until(() => state(store)?.lastRunAt && state(store));
    assert.ok(loop, "the loop ran its first pass");
    await sleep(500);
    assert.deepEqual(loopsOf(store), [String(loop.pid)], "one loop runs");
    assert.equal(loop.intervalMs, 30 * 60 * 1000, "a pass every 30 minutes");
    assert.ok(loop.startTicks && loop.passes >= 1 && loop.lastRun);
    const status = run(["gc-loop"], e);
    assert.equal(status.code, 0);
    assert.equal(status.json.state, "running");
    assert.equal(status.json.pid, loop.pid);
    const again = run(["gc-loop", "--ensure"], e);
    assert.deepEqual([again.json.state, again.json.pid], ["running", loop.pid]);
  } finally {
    stopLoop(store);
  }
  const stopped = run(["gc-loop"], e);
  assert.equal(stopped.code, 3, "a dead loop reads as stopped");
});

test("with the loop turned off an unused base stays, and --ensure starts nothing where no store exists", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off", CODEGRAPH_BASES_GC_INTERVAL_MS: "200" });
  const store = e.CODEGRAPH_BASES_STORE;
  const idle = run(["gc-loop", "--ensure"], { ...e, CODEGRAPH_BASES_GC_LOOP: "" });
  assert.equal(idle.json.state, "idle", "no store, no loop");
  fakeBase(store, gen(1), 1);
  fakeBase(store, gen(2), 2);
  assert.equal(run(["gc-loop", "--ensure"], e).json.state, "off");
  await sleep(1000);
  assert.equal(generationsIn(store).length, 2, "nothing collects an unused base");
  assert.deepEqual(loopsOf(store), []);
});

test("the image's codegraph starts the loop for any command when the store exists", async () => {
  const image = tmpdir("cgb-image.");
  const bin = path.join(image, "bin");
  const libexec = path.join(image, "libexec");
  fs.mkdirSync(path.join(libexec, "codegraph-base"), { recursive: true });
  fs.mkdirSync(bin);
  const launcher = path.join(HERE, "..", "..", "codegraph-launcher.sh");
  fs.copyFileSync(launcher, path.join(bin, "codegraph"));
  fs.chmodSync(path.join(bin, "codegraph"), 0o755);
  fs.symlinkSync(FAKE_CLI, path.join(libexec, "codegraph"));
  for (const name of ["codegraph-base", "intercept"])
    fs.symlinkSync(path.join(HERE, "..", name), path.join(libexec, "codegraph-base", name));
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "", CODEGRAPH_BASE_NODE: process.execPath });
  const store = e.CODEGRAPH_BASES_STORE;
  try {
    const none = spawnSync(path.join(bin, "codegraph"), ["--version"], {
      env: e,
      encoding: "utf8",
    });
    assert.equal(none.stdout.trim(), "1.6.4");
    await sleep(1500);
    assert.equal(state(store), null, "CONTROL: no store, no loop");
    fs.mkdirSync(store, { recursive: true });
    const version = spawnSync(path.join(bin, "codegraph"), ["--version"], {
      env: e,
      encoding: "utf8",
    });
    assert.equal(version.stdout.trim(), "1.6.4", "the command runs as before");
    const loop = await until(() => state(store));
    assert.ok(loop, "the launcher started the loop");
    assert.equal(procStat(loop.pid).session, procStat(loop.pid).pgrp);
    assert.notEqual(procStat(loop.pid).session, procStat(process.pid).session);
  } finally {
    stopLoop(store);
  }
});
