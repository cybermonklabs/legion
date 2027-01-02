// Store retention with shared pages: a second prepare of one checkout replaces its container, and the record of the
// old container goes with it.
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { retainNewest } from "../lib/podstore.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";
import { containers, cowEnv, readerRecords, repositoryStore, storedGenerations, storeElsewhere } from "./cow.mjs";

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
