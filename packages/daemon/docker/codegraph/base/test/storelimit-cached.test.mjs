// Room for a base in the store limit (R19): when the newest candidate does not fit and no eviction makes room, a
// cached candidate is used before any download above the limit; with no cached candidate usable, the newest is
// downloaded above the limit. The bases are 10 MiB: the arms check the accounting.
import assert from "node:assert/strict";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run } from "./helpers.mjs";
import {
  E2_ENV,
  generationsIn,
  holdBase,
  MiB,
  pad,
  seedDirect,
  stagingIn,
  storeBytes,
  withdraw,
} from "./store-helpers.mjs";

function built(e, dir, extra, commit) {
  const result = publish({ ...e, ...extra }, dir, commit);
  assert.equal(result.code, 0, result.stderr);
  return result.json.generation;
}

test("a cached candidate is used when the newest does not fit the store limit and no eviction makes room", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  const { dir, commits } = repo(HISTORY);
  const P = built(e, dir, E2_ENV, commits[0]);
  const H = built(e, dir, {}, commits[0]);
  const A = built(e, dir, {}, commits[1]);
  const C = built(e, dir, {}, commits[2]);
  await pad(e, P, 10 * MiB, E2_ENV);
  await pad(e, H, 10 * MiB);
  await pad(e, C, 10 * MiB);
  await seedDirect(e, P, store, E2_ENV);
  await seedDirect(e, H, store);
  await seedDirect(e, A, store);
  // H is withdrawn, so it is no candidate, and read, so it stays: with P, 20 MiB that nothing may evict.
  await withdraw(e, [H]);
  const read = await holdBase(store, H);
  try {
    const result = run(["prepare", checkoutAt(dir, commits[3])], e);
    assert.equal(result.code, 0, `${result.stdout}${result.stderr}`);
    assert.deepEqual([result.json.generation, result.json.source], [A, "store"]);
    assert.ok(!generationsIn(store).includes(C), "C did not download");
    assert.deepEqual(stagingIn(store), []);
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
});

test("with no cached candidate usable, the candidate skipped for the store limit is downloaded above it", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off", CODEGRAPH_BASES_RESERVE_BYTES: "0" });
  const store = e.CODEGRAPH_BASES_STORE;
  const { dir, commits } = repo(HISTORY);
  const P = built(e, dir, E2_ENV, commits[0]);
  const H = built(e, dir, {}, commits[0]);
  const A = built(e, dir, {}, commits[1]);
  const C = built(e, dir, {}, commits[2]);
  for (const [g, extra] of [[P, E2_ENV], [H], [A], [C]]) await pad(e, g, 10 * MiB, extra);
  await seedDirect(e, P, store, E2_ENV);
  await seedDirect(e, H, store);
  await seedDirect(e, A, store);
  // As in the row above, C does not fit the 20 MiB limit beside P and the read H, so the cached A goes first; but the
  // volume has 5 MiB free, too few for A's copy, and 15 MiB once C's download evicts A.
  await withdraw(e, [H]);
  const read = await holdBase(store, H);
  try {
    const result = run(["prepare", checkoutAt(dir, commits[3])], {
      ...e,
      CODEGRAPH_BASES_TEST_VOLUME_BYTES: String(storeBytes(store) + 5 * MiB),
    });
    assert.equal(result.code, 0, `${result.stdout}${result.stderr}`);
    assert.deepEqual([result.json.generation, result.json.source], [C, "bucket"]);
    assert.deepEqual(generationsIn(store).sort(), [C, H].sort(), "C's download evicted A");
    assert.deepEqual(stagingIn(store), []);
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
  const gc = run(["gc"], e);
  assert.equal(gc.code, 0, gc.stderr);
  assert.deepEqual(generationsIn(store), [C], "gc deletes H, not the newest, once its read ends");
});
