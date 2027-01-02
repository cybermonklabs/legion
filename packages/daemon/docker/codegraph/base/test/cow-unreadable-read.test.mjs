// gc's removal of a bases-directory entry that is no base (#22265 review 3-4) keeps one that a path-mode checkout
// reads by its reader record, as it keeps a base (PRCReview at 633fb11b).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { pathEnv, query, repositoryStore } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";

test("GC keeps the database of a live path-mode reader when only its store metadata is unavailable", () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const prepared = run(["prepare", checkout], env);
  assert.equal(prepared.code, 0, prepared.stdout + prepared.stderr);
  assert.equal(prepared.json.baseRef, "path");
  const repoDir = repositoryStore(env, ENGINE, ID);
  const base = path.join(repoDir, "bases", prepared.json.generation);
  fs.unlinkSync(path.join(base, "entry.json"));
  assert.equal(
    query(checkout).code,
    0,
    "control: the path-mode container still reads its SQLite base"
  );
  const collect = run(["gc"], env);
  assert.equal(collect.code, 0, collect.stdout + collect.stderr);
  const after = query(checkout);
  assert.equal(
    after.code,
    0,
    `unreadable entries deleted: ${collect.json.repositories[0].unreadableDeleted}; query: ${after.out.trim()}`
  );
});
