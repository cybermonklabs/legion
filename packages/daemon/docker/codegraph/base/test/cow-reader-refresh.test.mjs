// The reader refresh after a move (codegraph-base reader), PRCReview at 23523518: it keeps the base a gc pass may run
// beside it, and it registers the container the pointer names against that container's own base, not the receipt's.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { pathEnv, query, readerRecords } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, TOOL, tmpdir } from "./helpers.mjs";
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

test("moving an index after an interrupted pointer replacement retains the generation the pointer actually reads", async () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  const second = publish(env, dir, commits[1]);
  assert.equal(second.code, 0, second.stderr);
  const index = path.join(checkout, ".codegraph");
  const script = path.join(tmpdir(), "kill-before-receipt.cjs");
  fs.writeFileSync(
    script,
    `
    const fs = require('node:fs');
    const rename = fs.renameSync;
    fs.renameSync = (from, to) => {
      rename(from, to);
      if (to === ${JSON.stringify(path.join(index, "codegraph.db"))})
        process.kill(process.pid, 'SIGKILL');
    };
  `
  );
  const replacement = await start(["prepare", checkout], {
    ...env,
    NODE_OPTIONS: `--require="${script}"`,
  }).done;
  assert.equal(replacement.signal, "SIGKILL", replacement.stdout + replacement.stderr);
  assert.equal(
    JSON.parse(fs.readFileSync(path.join(index, "base-receipt.json"), "utf8")).generation,
    first.json.generation,
    "control: the receipt still names the original base"
  );
  const newReader = readerRecords(env, ENGINE, ID).find(
    (record) => record.generation === second.json.generation
  );
  assert.ok(newReader);
  assert.ok(
    fs
      .readFileSync(path.join(index, "codegraph.db"), "latin1")
      .includes(path.basename(newReader.container))
  );

  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  const reader = run(["reader", path.join(moved, ".codegraph")], env);
  assert.equal(reader.code, 0, reader.stdout + reader.stderr);
  assert.equal(query(moved).code, 0, "control: the moved checkout reads before GC");
  const third = publish(env, dir, commits[2]);
  assert.equal(third.code, 0, third.stderr);
  await seedDirect(env, third.json.generation, env.CODEGRAPH_BASES_STORE);
  const gc = run(["gc"], env);
  assert.equal(gc.code, 0, gc.stdout + gc.stderr);
  const result = query(moved);
  const records = readerRecords(env, ENGINE, ID).map((record) => ({
    base: record.generation === second.json.generation ? "replacement" : "original",
    moved: record.container.startsWith(`${moved}/`),
  }));
  assert.equal(
    result.code,
    0,
    `reader records: ${JSON.stringify(records)}; collected: ${gc.json.deleted}; query: ${result.out.trim()}`
  );
});
