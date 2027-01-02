// publishIndex in a checkout that moved with no read since (PRCReview at 5ac387ad): the replaced container's record
// still names the old path and keeps the base only for the grace period, so prepare rewrites it at this path before the
// commit. When the grace period runs out between the publish's read of the replaced container and the commit, a gc
// pass there keeps the base that the pointer in place still reads, and a kill there leaves a readable index. (Past the
// grace period before the prepare starts, the base may go as README.md says, and the next read reinstalls the index.)
// When that rewrite fails, the publish goes on with a base-reader file that names no path, so a kill before the commit
// leaves the launcher a refresh to run (PagesLead's rule B). After the checkout's origin changed to another listed
// repository, with no receipt beside the index, the publish holds both repositories' store locks while it reads the
// replaced header again and moves its record (PagesLead, PRCReview at b94886c7).
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { collectRepository, storeLockPath } from "../lib/podstore.mjs";
import { expireReaders, pathEnv, query, storedGenerations } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, git, repo, run, tmpdir } from "./helpers.mjs";
import { launcherQuery, MIRROR, MIRROR_ID, world } from "./kill-points.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import { seedDirect, start } from "./store-helpers.mjs";

// A checkout with a path-mode index of the base at commits[0], the newer base at commits[1] published, HEAD at
// commits[3], moved with no read since: { env, moved, next }.
function movedWorld() {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[0]);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const next = publish(env, dir, commits[1]);
  assert.equal(next.code, 0, next.stderr);
  git(checkout, "checkout", "--quiet", "--detach", commits[3]);
  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  return { env, moved, next };
}

test("gc before the commit of a publish in a moved checkout keeps the base the replaced pointer reads", async () => {
  const { env, moved, next } = movedWorld();
  const pause = pauseAt("between-renames");
  const replacing = start(["prepare", moved], { ...env, ...pause.env });
  const pid = await reached(pause.dir, "between-renames");
  expireReaders(env);
  const gc = run(["gc"], env);
  assert.equal(gc.code, 0, gc.stdout + gc.stderr);
  process.kill(pid, "SIGKILL");
  const killed = await replacing.done;
  assert.equal(killed.signal, "SIGKILL", killed.stdout + killed.stderr);
  const receipt = JSON.parse(
    fs.readFileSync(path.join(moved, ".codegraph", "base-receipt.json"), "utf8")
  );
  assert.equal(
    receipt.generation,
    next.json.generation,
    "control: killed after the receipt's rename"
  );
  const after = query(moved);
  assert.equal(after.code, 0, `gc: ${gc.stdout.trim()}; query: ${after.out.trim()}`);
});

test("a publish whose rewrite of the replaced record fails leaves a refresh pending, also when killed before the commit", async () => {
  const { env, moved } = movedWorld();
  const index = path.join(moved, ".codegraph");
  const target = path.join(index, "codegraph.db");
  // From the publish's stop on, the first open of the pointer fails with EIO: keepBase's first read under the lock.
  const pause = pauseAt("publish", "between-renames");
  const armed = path.join(pause.dir, "publish.reached");
  const witness = path.join(pause.dir, "failed");
  const preload = path.join(tmpdir(), "pointer-eio.cjs");
  fs.writeFileSync(
    preload,
    `const fs = require("node:fs");
if (process.argv.slice(2).includes("prepare")) {
  const open = fs.openSync;
  let done = false;
  fs.openSync = function (file, ...args) {
    if (!done && file === ${JSON.stringify(target)} && fs.existsSync(${JSON.stringify(armed)})) {
      done = true;
      fs.writeFileSync(${JSON.stringify(witness)}, "");
      throw Object.assign(new Error("injected EIO"), { code: "EIO" });
    }
    return open.call(this, file, ...args);
  };
}
`
  );
  const replacing = start(["prepare", moved], {
    ...env,
    ...pause.env,
    NODE_OPTIONS: `--require="${preload}"`,
  });
  await reached(pause.dir, "publish");
  fs.writeFileSync(path.join(pause.dir, "publish.go"), "");
  const pid = await reached(pause.dir, "between-renames");
  assert.ok(fs.existsSync(witness), "control: the pointer's read failed");
  process.kill(pid, "SIGKILL");
  assert.equal((await replacing.done).signal, "SIGKILL");
  assert.equal(
    fs.readFileSync(path.join(index, "base-reader"), "utf8"),
    "\n",
    "a refresh is pending"
  );
  assert.equal(query(moved).code, 0, "control: the old pointer reads");
  const read = launcherQuery(env, moved);
  assert.equal(read.code, 0, read.out);
  assert.equal(fs.readFileSync(path.join(index, "base-reader"), "utf8"), `${index}\n`);
  expireReaders(env);
  const gc = await collectRepository(env.CODEGRAPH_BASES_STORE, REPO, ID);
  const after = query(moved);
  assert.equal(after.code, 0, `deleted: ${gc.deleted.length}; query: ${after.out.trim()}`);
});

test("a publish after a switch to another repository, with no receipt, holds both store locks while it reads the replaced header", async () => {
  const w = world();
  const env = w.e;
  const store = env.CODEGRAPH_BASES_STORE;
  const checkout = checkoutAt(w.dir, w.commits[3]);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  assert.equal(first.json.generation, w.older, "control: REPO's base");
  // A newer base of REPO in the store, so only the reader record keeps the replaced one from gc.
  const newer = publish(env, w.dir, w.commits[1]);
  assert.equal(newer.code, 0, newer.stderr);
  await seedDirect(env, newer.json.generation, store);
  git(checkout, "remote", "set-url", "origin", `https://${MIRROR}.git`);
  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  fs.unlinkSync(path.join(moved, ".codegraph", "base-receipt.json"));
  assert.equal(query(moved).code, 0, "control: the replaced index reads with no receipt");
  const held = (repository, id) =>
    spawnSync("flock", ["-n", "-E", "75", storeLockPath(store, repository, id), "true"]).status ===
    75;
  const pause = pauseAt("reader-read", "between-renames");
  const replacing = start(["prepare", moved], { ...env, ...pause.env });
  try {
    await reached(pause.dir, "reader-read");
    // The grace period runs out at the header's read under the locks, and gc runs: REPO's lock keeps it off the base.
    expireReaders(env);
    const gc = run(["gc"], { ...env, CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS: "0.5" });
    assert.deepEqual(
      {
        locks: [held(REPO, ID), held(MIRROR, MIRROR_ID)],
        kept: storedGenerations(env, ENGINE, ID).includes(w.older),
      },
      { locks: [true, true], kept: true },
      `gc: ${gc.stdout.trim()}`
    );
    release(pause.dir, "reader-read");
    const pid = await reached(pause.dir, "between-renames");
    process.kill(pid, "SIGKILL");
  } finally {
    replacing.child.kill("SIGKILL");
    await replacing.done;
  }
  const after = query(moved);
  assert.equal(after.code, 0, after.out);
});
