// publishIndex in a checkout that moved with no read since (PRCReview at 5ac387ad): the replaced container's record
// still names the old path and keeps the base only for the grace period, so prepare rewrites it at this path before the
// commit. When the grace period runs out between the publish's read of the replaced container and the commit, a gc
// pass there keeps the base that the pointer in place still reads, and a kill there leaves a readable index. (Past the
// grace period before the prepare starts, the base may go as README.md says, and the next read reinstalls the index.)
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { expireReaders, pathEnv, query } from "./cow.mjs";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, git, repo, run, tmpdir } from "./helpers.mjs";
import { pauseAt, reached } from "./pause.mjs";
import { start } from "./store-helpers.mjs";

test("gc before the commit of a publish in a moved checkout keeps the base the replaced pointer reads", async () => {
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
