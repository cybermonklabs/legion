// Store retention with shared pages: a base that a live container reads stays, however old it is. In link mode the
// stored database has a second link (the container's .base); in path mode the container names the store path, and
// prepare records that reference in the store.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { retainNewest } from "../lib/podstore.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";
import { containers, cowEnv, readerRecords, repositoryStore, storedGenerations, storeElsewhere } from "./cow.mjs";

// Three bases, one checkout of each; the first two prepares keep their bases, the third would retire the oldest.
function world(e) {
  const { dir, commits } = repo(HISTORY);
  const generations = [];
  const checkouts = [];
  for (const at of [0, 1, 2]) {
    assert.equal(publish(e, dir, commits[at]).code, 0);
    const checkout = checkoutAt(dir, commits[3]);
    const result = run(["prepare", checkout], e);
    assert.equal(result.code, 0, result.stderr);
    assert.equal(result.json.baseCommit, commits[at]);
    generations.push(result.json.generation);
    checkouts.push(checkout);
  }
  return { generations, checkouts, repoDir: repositoryStore(e, ENGINE, ID) };
}

test("retention keeps a base a live container reads (link mode) and retires it when the checkout is gone", () => {
  const e = cowEnv();
  const { generations, checkouts, repoDir } = world(e);
  assert.deepEqual(storedGenerations(e, ENGINE, ID).sort(), [...generations].sort(), "all three stay");
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    [...generations].sort(),
    "every base a container reads stays, past the keep count"
  );
  assert.equal(run(["check", checkouts[0]], e).code, 0, "the oldest index still reads");
  fs.rmSync(checkouts[0], { recursive: true, force: true });
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    generations.slice(1).sort(),
    "CONTROL: with no container left, the base is retired"
  );
});

test("retention keeps a base a live container names by path, and drops the record with the container", () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { generations, checkouts, repoDir } = world(e);
  assert.equal(readerRecords(e, ENGINE, ID).length, 3);
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(storedGenerations(e, ENGINE, ID).sort(), [...generations].sort());
  assert.equal(run(["check", checkouts[0]], e).code, 0, "the oldest index still reads");
  fs.rmSync(path.join(checkouts[0], ".codegraph"), { recursive: true, force: true });
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    generations.slice(1).sort(),
    "CONTROL: the record of a container that is gone keeps nothing"
  );
  assert.equal(readerRecords(e, ENGINE, ID).length, 2);
});

test("a second prepare of one checkout leaves one record, and the base of the container it replaced can retire", () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], e);
  assert.equal(first.code, 0, first.stderr);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const second = run(["prepare", checkout], e);
  assert.equal(second.code, 0, second.stderr);
  assert.notEqual(second.json.generation, first.json.generation);
  const records = readerRecords(e, ENGINE, ID);
  assert.equal(records.length, 1, JSON.stringify(records));
  assert.equal(records[0].generation, second.json.generation);
  assert.equal(records[0].container, path.join(checkout, ".codegraph", containers(path.join(checkout, ".codegraph"))[0]));
  retainNewest(repositoryStore(e, ENGINE, ID), { keep: 1 });
  assert.deepEqual(storedGenerations(e, ENGINE, ID), [second.json.generation]);
});
