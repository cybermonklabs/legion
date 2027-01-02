// The reader refresh after a move (codegraph-base reader), PRCReview at 23523518: it keeps the base a gc pass may run
// beside it. That it registers the container against the base its header names, not the receipt's, at every kill
// point of prepare, is kill-points.mjs. And a prepare that commits in the same checkout while the refresh runs
// (PRCReview): the refresh leaves no record of the container the prepare replaced, and does not remove the base-reader
// file the prepare wrote. A refresh whose read of the container fails leaves the file, so the next read tries again
// (PRCReview at 5ac387ad).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { cowInfo } from "../lib/cow.mjs";
import { pointedContainer } from "../lib/pointer.mjs";
import { pathEnv, query, readerRecords } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, git, repo, run, TOOL, tmpdir } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import { seedDirect, start } from "./store-helpers.mjs";

test("GC during a moved reader refresh keeps the base while the record changes path", async () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const next = publish(env, dir, commits[1]);
  assert.equal(next.code, 0, next.stderr);
  await seedDirect(env, next.json.generation, env.CODEGRAPH_BASES_STORE);
  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  assert.equal(query(moved).code, 0, "control: the original record still protects a usable base");
  const before = run(["gc"], env);
  assert.equal(before.code, 0, before.stdout + before.stderr);
  assert.equal(before.json.deleted, 0, "control: GC keeps the base during the grace period");

  const script = path.join(tmpdir(), "during-record-removal.cjs");
  const marker = `${script}.json`;
  fs.writeFileSync(
    script,
    `
    const fs = require('node:fs');
    const { spawnSync } = require('node:child_process');
    const rm = fs.rmSync;
    fs.rmSync = (target, options) => {
      rm(target, options);
      if (typeof target === 'string' && /[/]readers[/][a-f0-9]{64}\\.json$/.test(target)) {
        const result = spawnSync(process.execPath, [${JSON.stringify(TOOL)}, 'gc'], {
          encoding: 'utf8', env: { ...process.env, NODE_OPTIONS: '', CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS: '0.1' },
        });
        fs.writeFileSync(${JSON.stringify(marker)}, JSON.stringify({ code: result.status, stdout: result.stdout, stderr: result.stderr }));
      }
    };
  `
  );
  const refresh = run(["reader", path.join(moved, ".codegraph")], {
    ...env,
    NODE_OPTIONS: `--require="${script}"`,
  });
  assert.equal(refresh.code, 0, refresh.stdout + refresh.stderr);
  assert.ok(fs.existsSync(marker), "control: GC ran at the old record removal");
  assert.equal(readerRecords(env, ENGINE, ID).length, 1, "refresh wrote a new record");
  const after = query(moved);
  assert.equal(
    after.code,
    0,
    `interleaved GC: ${fs.readFileSync(marker, "utf8")}; query: ${after.out.trim()}`
  );
});

// A prepare of moved that stops before its pointer's rename, a refresh of index that stops at point, then the prepare
// commits and ends, then the refresh goes on: { refresh, published }. The prepare's store lock (keepBase) comes before
// its stop, and the refresh's point is under that lock ("reader-read") or after it ("reader-marking"), so the prepare's
// commit falls between the refresh's read and its writes.
async function refreshDuringPrepare(env, moved, index, point) {
  const commit = pauseAt("between-renames");
  const preparing = start(["prepare", moved], { ...env, ...commit.env });
  await reached(commit.dir, "between-renames");
  const pause = pauseAt(point);
  const refresh = start(["reader", index], { ...env, ...pause.env });
  await reached(pause.dir, point);
  release(commit.dir, "between-renames");
  const published = await preparing.done;
  release(pause.dir, point);
  return { refresh: await refresh.done, published };
}

test("a prepare that replaces the pointer during a moved refresh leaves no record of the replaced container", async () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[0]);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const replaced = pointedContainer(path.join(checkout, ".codegraph", "codegraph.db"));
  const next = publish(env, dir, commits[1]);
  assert.equal(next.code, 0, next.stderr);
  git(checkout, "checkout", "--quiet", "--detach", commits[3]);
  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  const index = path.join(moved, ".codegraph");
  const { refresh, published } = await refreshDuringPrepare(env, moved, index, "reader-read");
  assert.equal(published.code, 0, published.stdout + published.stderr);
  assert.equal(
    published.json.generation,
    next.json.generation,
    "control: prepare replaced the base"
  );
  assert.notEqual(pointedContainer(path.join(index, "codegraph.db")), replaced);
  assert.equal(refresh.code, 0, refresh.stdout + refresh.stderr);
  const records = readerRecords(env, ENGINE, ID);
  assert.deepEqual(
    records.filter((record) => path.basename(record.container) === replaced),
    [],
    "no record names the replaced container"
  );
  assert.ok(
    records.some((record) => record.container.startsWith(`${index}/`)),
    "a record names the new container"
  );
  assert.equal(fs.readFileSync(path.join(index, "base-reader"), "utf8"), `${index}\n`);
  assert.equal(query(moved).code, 0);
});

test("a refresh that found no path-mode index keeps the base-reader file that a prepare publishing beside it wrote", async () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const index = path.join(checkout, ".codegraph");
  // A first publish killed between its receipt's rename and its pointer's: the base-reader file and no pointer.
  const kill = pauseAt("between-renames");
  const killed = start(["prepare", checkout], { ...env, ...kill.env });
  process.kill(await reached(kill.dir, "between-renames"), "SIGKILL");
  assert.equal((await killed.done).signal, "SIGKILL");
  assert.ok(
    fs.existsSync(path.join(index, "base-reader")),
    "control: the killed prepare wrote the file"
  );
  assert.equal(pointedContainer(path.join(index, "codegraph.db")), null, "control: no pointer");
  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  const movedIndex = path.join(moved, ".codegraph");
  const { refresh, published } = await refreshDuringPrepare(
    env,
    moved,
    movedIndex,
    "reader-marking"
  );
  assert.equal(published.code, 0, published.stdout + published.stderr);
  assert.equal(published.json.baseRef, "path", "control: a path-mode publish");
  assert.equal(refresh.code, 0, refresh.stdout + refresh.stderr);
  assert.equal(
    fs.readFileSync(path.join(movedIndex, "base-reader"), "utf8"),
    `${movedIndex}\n`,
    "the base-reader file stays"
  );
});

test("a refresh whose read of the container fails keeps the old path in base-reader, so the next read retries", () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  const index = path.join(moved, ".codegraph");
  const file = path.join(index, "base-reader");
  const old = `${path.join(checkout, ".codegraph")}\n`;
  assert.equal(fs.readFileSync(file, "utf8"), old, "control: base-reader names the old path");
  // A layer directory whose files exist but do not load: cgcow_info fails, and the pointer stays.
  const broken = tmpdir("cgb-broken-layer.");
  for (const name of ["cgcow.so", "preload.cjs"]) fs.writeFileSync(path.join(broken, name), "");
  assert.throws(
    () => cowInfo(path.join(index, "codegraph.db"), { ...env, CODEGRAPH_BASE_CGCOW_DIR: broken }),
    "control: the layer cannot read the container"
  );
  const failed = run(["reader", index], { ...env, CODEGRAPH_BASE_CGCOW_DIR: broken });
  assert.equal(failed.code, 0, failed.stdout + failed.stderr);
  assert.equal(fs.readFileSync(file, "utf8"), old, "base-reader still names the old path");
  const retried = run(["reader", index], env);
  assert.equal(retried.code, 0, retried.stdout + retried.stderr);
  assert.equal(fs.readFileSync(file, "utf8"), `${index}\n`);
  assert.ok(
    readerRecords(env, ENGINE, ID).some((record) => record.container.startsWith(`${index}/`)),
    "the retry wrote the record at the new path"
  );
});
