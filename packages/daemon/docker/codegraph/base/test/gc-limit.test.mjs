// Spec v46 R5's exception: while the store is over R19's limit, gc also deletes the bases of engines other than its own
// that no checkout index or running command reads, oldest first, until the store is within the limit. It never deletes
// the newest base of its own engine. gc's own engine is the one the pod's CodeGraph runs with (the fake engine here).
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { env, run, tmpdir } from "./helpers.mjs";
import { fakeBase, gen, generationsIn, holdBase, MiB, storeBytes } from "./store-helpers.mjs";

// Two more engines, as images with other engine settings leave them in a store that outlives them.
const OLD = "e2".repeat(32);
const OLDER = "e3".repeat(32);

function gcIn(store) {
  const result = run(["gc"], env({ CODEGRAPH_BASES_STORE: store }));
  assert.equal(result.code, 0, result.stderr);
  return result.json;
}

const mib = (bytes) => `${(bytes / MiB).toFixed(1)} MiB`;

test("over the limit, gc deletes the oldest base of another engine first, stops within the limit, and keeps its own engine's newest", () => {
  const store = path.join(tmpdir("cgb-gc-limit."), "store");
  // Each base is the newest of its engine, so R5 alone keeps all three: 10 MiB against the 8 MiB limit. gc's own
  // base is the oldest in time.
  fakeBase(store, gen(1), 1, 4 * MiB);
  fakeBase(store, gen(2), 2, 4 * MiB, OLDER);
  fakeBase(store, gen(3), 3, 2 * MiB, OLD);
  const limit = 8 * MiB;
  assert.ok(
    storeBytes(store) > limit,
    `CONTROL: the store is over the limit (${mib(storeBytes(store))})`
  );
  gcIn(store);
  assert.ok(
    storeBytes(store) <= limit,
    `after gc the store holds ${mib(storeBytes(store))}, over the ${mib(limit)} limit`
  );
  assert.deepEqual(generationsIn(store), [gen(1)], "gc keeps its own engine's newest base");
  assert.deepEqual(generationsIn(store, OLDER), [], "the oldest base of another engine goes first");
  assert.deepEqual(
    generationsIn(store, OLD),
    [gen(3)],
    "gc stops once the store is within the limit"
  );
});

test("over the limit, gc keeps another engine's base that a running command reads", async () => {
  const store = path.join(tmpdir("cgb-gc-limit-read."), "store");
  fakeBase(store, gen(1), 1, 4 * MiB);
  fakeBase(store, gen(2), 2, 4 * MiB, OLDER);
  fakeBase(store, gen(3), 3, 4 * MiB, OLD);
  const limit = 8 * MiB;
  const reads = [await holdBase(store, gen(2), OLDER), await holdBase(store, gen(3), OLD)];
  try {
    gcIn(store);
    assert.deepEqual(generationsIn(store, OLDER), [gen(2)], "the read base of OLDER stays");
    assert.deepEqual(generationsIn(store, OLD), [gen(3)], "the read base of OLD stays");
    assert.ok(storeBytes(store) > limit, "also while the store stays over the limit");
  } finally {
    for (const r of reads) r.child.kill("SIGTERM");
    await Promise.all(reads.map((r) => r.ended));
  }
  // CONTROL: the same store with no read is one the exception acts on.
  gcIn(store);
  assert.deepEqual(generationsIn(store, OLDER), [], "CONTROL: unread, OLDER's base goes");
  assert.ok(storeBytes(store) <= limit, `CONTROL: within the limit (${mib(storeBytes(store))})`);
  assert.deepEqual(generationsIn(store), [gen(1)]);
});
