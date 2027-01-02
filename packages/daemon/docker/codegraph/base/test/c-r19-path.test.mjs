// c-r19, the path-mode arms (spec v48 R19, verification v26): a base that only checkout indexes read, through the
// shared-page layer, never counts toward the store limit, also when it is its engine's newest base. The store is on
// another filesystem than the checkouts, so a container names its base by the store path and prepare writes a reader
// record. A pod step that counts such a base takes an older stored copy and fails both arms.
import assert from "node:assert/strict";
import { test } from "node:test";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";
import { cowEnv, readerRecords, seedNewest, storedGenerations, storeElsewhere } from "./cow.mjs";

// A checkout whose index reads base A (commits[0]) through the store path, with A read only by its reader record.
function readerOfA() {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const reader = checkoutAt(dir, commits[3]);
  const a = run(["prepare", reader], e);
  assert.equal(a.code, 0, a.stderr);
  assert.equal(a.json.baseRef, "path", "A is read through the store path");
  assert.deepEqual(
    readerRecords(e, ENGINE, ID).map((r) => r.generation),
    [a.json.generation],
    "only a reader record reads A"
  );
  return { e, dir, commits, reader, a: a.json.generation };
}

test("c-r19 path arm 1 (v25): A read only by a record, B newest in the store; the pod step downloads C, not B", async () => {
  const { e, dir, commits, reader, a } = readerOfA();
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const b = await seedNewest(e);
  assert.equal(publish(e, dir, commits[2]).code, 0);
  const c = run(["prepare", checkoutAt(dir, commits[3])], e);
  assert.equal(c.code, 0, c.stderr);
  assert.equal(c.json.baseCommit, commits[2], "the pod step takes C, not B");
  assert.equal(c.json.source, "bucket", "C is downloaded");
  assert.ok(storedGenerations(e, ENGINE, ID).includes(a), "A stays for its reader");
  assert.ok(!storedGenerations(e, ENGINE, ID).includes(b), "B made room for C");
  const check = run(["check", reader], e);
  assert.equal(check.code, 0, `A's checkout still reads: ${check.stdout}`);
});

test("c-r19 path arm 2: A is the newest base and read only by a record; the next pod step downloads C, not A", () => {
  const { e, dir, commits, reader, a } = readerOfA();
  assert.equal(publish(e, dir, commits[2]).code, 0);
  const c = run(["prepare", checkoutAt(dir, commits[3])], e);
  assert.equal(c.code, 0, c.stderr);
  assert.equal(c.json.baseCommit, commits[2], "the pod step takes C, not A");
  assert.equal(c.json.source, "bucket", "C is downloaded");
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID),
    [a, c.json.generation].sort(),
    "A stays beside C for its reader"
  );
  const check = run(["check", reader], e);
  assert.equal(check.code, 0, `A's checkout still reads: ${check.stdout}`);
});
