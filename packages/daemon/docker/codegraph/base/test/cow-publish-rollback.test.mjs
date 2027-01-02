// publishIndex's rollback (#22265 review 3-8 and 4) with shared pages: a gc pass between the receipt's rename and a
// failed rename of the pointer, the commit, leaves the index in place readable, since its pointer never left and names
// its container (PRCReview at 633fb11b).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { pathEnv, query } from "./cow.mjs";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, TOOL, tmpdir } from "./helpers.mjs";

test("a failed pointer rename leaves a queryable path-mode index and its receipt when GC ran during publication", () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const prepared = run(["prepare", checkout], env);
  assert.equal(prepared.code, 0, prepared.stdout + prepared.stderr);
  assert.equal(prepared.json.baseRef, "path");
  assert.equal(query(checkout).code, 0, "control: the original index works");
  assert.equal(publish(env, dir, commits[1]).code, 0);
  const index = path.join(checkout, ".codegraph");
  const target = path.join(index, "codegraph.db");
  const receipt = path.join(index, "base-receipt.json");
  const marker = path.join(tmpdir(), "gc.json");
  const injector = `${marker}.cjs`;
  const original = fs.readFileSync(target);
  const originalReceipt = fs.readFileSync(receipt, "utf8");
  fs.writeFileSync(
    injector,
    `
    const fs = require('node:fs');
    const { spawnSync } = require('node:child_process');
    const rename = fs.renameSync;
    let installed = false;
    fs.renameSync = (from, to) => {
      if (to === ${JSON.stringify(target)} && installed) {
        throw Object.assign(new Error('injected pointer rename error'), { code: 'EIO' });
      }
      rename(from, to);
      if (to === ${JSON.stringify(receipt)} && !installed) {
        installed = true;
        const gc = spawnSync(process.execPath, [${JSON.stringify(TOOL)}, 'gc'], {
          encoding: 'utf8', env: { ...process.env, NODE_OPTIONS: '', CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS: '0.1' },
        });
        fs.writeFileSync(${JSON.stringify(marker)}, JSON.stringify({ code: gc.status, stdout: gc.stdout }));
      }
    };
  `
  );
  const failed = run(["prepare", checkout], { ...env, NODE_OPTIONS: `--require="${injector}"` });
  assert.equal(failed.code, 2, failed.stdout + failed.stderr);
  assert.ok(fs.existsSync(marker), "control: GC ran after the receipt's rename");
  assert.deepEqual(fs.readFileSync(target), original, "control: the original pointer stayed");
  assert.equal(fs.readFileSync(receipt, "utf8"), originalReceipt, "rollback restored the receipt");
  const after = query(checkout);
  assert.equal(
    after.code,
    0,
    `interleaved GC: ${fs.readFileSync(marker, "utf8")}; query: ${after.out.trim()}`
  );
});
