// A reader refresh that runs while a gc pass reads the reader records (after it listed them, before it opened one) keeps
// the base: the refresh takes the repository's store lock, which gc holds (PRCReview at 23523518).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { pathEnv, query, repositoryStore } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, TOOL, tmpdir } from "./helpers.mjs";
import { seedDirect } from "./store-helpers.mjs";

test("GC retains the base when refresh changes a filename after GC lists reader records", async () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const newer = publish(env, dir, commits[1]);
  assert.equal(newer.code, 0, newer.stderr);
  await seedDirect(env, newer.json.generation, env.CODEGRAPH_BASES_STORE);
  const moved = path.join(tmpdir(), "moved");
  fs.renameSync(checkout, moved);
  const readers = path.join(repositoryStore(env, ENGINE, ID), "readers");
  const before = run(["gc"], env);
  assert.equal(before.code, 0, before.stdout + before.stderr);
  assert.equal(before.json.deleted, 0);
  assert.equal(query(moved).code, 0);

  const marker = path.join(tmpdir(), "refresh.json");
  const preload = `${marker}.cjs`;
  fs.writeFileSync(
    preload,
    `
    const fs = require('node:fs');
    const { spawnSync } = require('node:child_process');
    const readdir = fs.readdirSync;
    let scans = 0;
    fs.readdirSync = (directory, options) => {
      const names = readdir(directory, options);
      // repositoryState examines the newest base before the base held by this record.
      if (directory === ${JSON.stringify(readers)} && ++scans === 2) {
        const refresh = spawnSync(process.execPath, [${JSON.stringify(TOOL)}, 'reader', ${JSON.stringify(path.join(moved, ".codegraph"))}], {
          encoding: 'utf8', timeout: 3000, killSignal: 'SIGKILL',
          env: { ...process.env, NODE_OPTIONS: '', CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS: '0.1' },
        });
        fs.writeFileSync(${JSON.stringify(marker)}, JSON.stringify({ names, after: readdir(directory), code: refresh.status, stderr: refresh.stderr }));
      }
      return names;
    };
  `
  );
  const gc = run(["gc"], { ...env, NODE_OPTIONS: `--require="${preload}"` });
  assert.equal(gc.code, 0, gc.stdout + gc.stderr);
  assert.ok(
    fs.existsSync(marker),
    "control: refresh was invoked after GC read the directory listing"
  );
  const result = query(moved);
  assert.equal(
    result.code,
    0,
    `deleted: ${gc.json.deleted}; refresh: ${fs.readFileSync(marker, "utf8")}; query: ${result.out.trim()}`
  );
});
