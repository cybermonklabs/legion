// Store gc with shared pages: a second prepare of one checkout replaces its container, and gc deletes the record of the
// old container and the base it kept.
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { collectRepository } from "../lib/podstore.mjs";
import { ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";
import { containers, cowEnv, readerRecords, seedNewest, storedGenerations, storeElsewhere } from "./cow.mjs";

test("after a second prepare of one checkout, gc leaves one record and deletes the base of the container it replaced", async () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], e);
  assert.equal(first.code, 0, first.stderr);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  await seedNewest(e);
  const second = run(["prepare", checkout], e);
  assert.equal(second.code, 0, second.stderr);
  assert.notEqual(second.json.generation, first.json.generation);
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  const records = readerRecords(e, ENGINE, ID);
  assert.equal(records.length, 1, JSON.stringify(records));
  assert.equal(records[0].generation, second.json.generation);
  assert.equal(records[0].container, path.join(checkout, ".codegraph", containers(path.join(checkout, ".codegraph"))[0]));
  assert.deepEqual(storedGenerations(e, ENGINE, ID), [second.json.generation]);
});
