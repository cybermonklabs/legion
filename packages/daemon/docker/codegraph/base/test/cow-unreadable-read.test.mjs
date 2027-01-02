// gc's removal of a bases-directory entry that is no base (#22265 review 3-4) keeps one that a path-mode checkout
// reads by its reader record, as it keeps a base (PRCReview at 633fb11b). A re-download of that generation refuses it
// while the reader reads it (generation-conflict); with no reader, gc removes the entry and the download goes on
// (PRCReview at 7225c75f).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { pathEnv, query, repositoryStore } from "./cow.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";
import { seedDirect } from "./store-helpers.mjs";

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

for (const live of [false, true])
  test(`a store record that does not parse, at a re-download with ${live ? "a live reader" : "no reader"}`, async () => {
    const env = pathEnv();
    const { dir, commits } = repo(HISTORY);
    const published = publish(env, dir, commits[0]);
    assert.equal(published.code, 0, published.stderr);
    const checkout = checkoutAt(dir, commits[3]);
    if (live) {
      const first = run(["prepare", checkout], env);
      assert.equal(first.code, 0, first.stdout + first.stderr);
      assert.equal(first.json.baseRef, "path");
    } else await seedDirect(env, published.json.generation, env.CODEGRAPH_BASES_STORE);
    const base = path.join(repositoryStore(env, ENGINE, ID), "bases", published.json.generation);
    const marker = path.join(base, "old-entry");
    fs.writeFileSync(marker, "");
    fs.writeFileSync(path.join(base, "entry.json"), "{");
    const west = path.join(bucketsOf(env), "west");
    fs.renameSync(west, `${west}.off`);
    if (live) assert.equal(query(checkout).code, 0, "CONTROL: the reader reads its base");
    const other = checkoutAt(dir, commits[3]);
    const result = run(["prepare", other], env);
    if (live) {
      assert.equal(
        result.json.refused[0]?.reason,
        "generation-conflict",
        result.stdout + result.stderr
      );
      assert.ok(fs.existsSync(marker), "the entry stays");
      assert.equal(query(checkout).code, 0, "the reader still reads its base");
    } else {
      assert.equal(result.code, 0, result.stdout + result.stderr);
      assert.equal(result.json.source, "bucket");
      assert.equal(result.json.bucket, "central");
      assert.ok(!fs.existsSync(marker), "gc removed the entry before the download");
      assert.equal(query(other).code, 0);
    }
  });
