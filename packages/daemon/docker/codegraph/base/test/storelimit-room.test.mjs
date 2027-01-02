// Room for a base on the volume (R7): a cached candidate that fits is tried before disk-low, and R7's free-space test
// comes after gc. CODEGRAPH_BASES_TEST_VOLUME_BYTES makes the volume one of that capacity that holds only the store.
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run, tmpdir } from "./helpers.mjs";
import { generationsIn, MiB, pad, seedDirect, storeBytes } from "./store-helpers.mjs";

function built(e, dir, extra, commit) {
  const result = publish({ ...e, ...extra }, dir, commit);
  assert.equal(result.code, 0, result.stderr);
  return result.json.generation;
}

function storeOf(name) {
  return path.join(tmpdir(`cgb-${name}.`), "store");
}

test("a cached candidate that fits the free space is used before disk-low", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off", CODEGRAPH_BASES_RESERVE_BYTES: "0" });
  const { dir, commits } = repo(HISTORY);
  const A = built(e, dir, {}, commits[0]);
  const C = built(e, dir, {}, commits[1]);
  await pad(e, C, 10 * MiB);
  const low = storeOf("low");
  await seedDirect(e, A, low);
  const control = run(["prepare", checkoutAt(dir, commits[2])], {
    ...e,
    CODEGRAPH_BASES_STORE: low,
    CODEGRAPH_BASES_TEST_VOLUME_BYTES: String(storeBytes(low) + 1024),
  });
  assert.equal(control.code, 4, `CONTROL: no room for either base: ${control.stdout}`);
  assert.equal(control.json.state, "disk-low");

  const store = storeOf("room");
  await seedDirect(e, A, store);
  const result = run(["prepare", checkoutAt(dir, commits[2])], {
    ...e,
    CODEGRAPH_BASES_STORE: store,
    CODEGRAPH_BASES_TEST_VOLUME_BYTES: String(storeBytes(store) + MiB),
  });
  assert.equal(result.code, 0, `${result.stdout}${result.stderr}`);
  assert.deepEqual([result.json.generation, result.json.source], [A, "store"]);
});

test("R7's free-space test comes after gc: the bytes of an unused base make room for a download", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off", CODEGRAPH_BASES_RESERVE_BYTES: "0" });
  const { dir, commits } = repo(HISTORY);
  const U = built(e, dir, {}, commits[0]);
  const N = built(e, dir, {}, commits[1]);
  const C = built(e, dir, {}, commits[2]);
  await pad(e, U, 10 * MiB);
  await pad(e, C, 10 * MiB);
  const seeded = async (name) => {
    const store = storeOf(name);
    await seedDirect(e, U, store);
    await seedDirect(e, N, store);
    return store;
  };
  const tight = await seeded("tight");
  const control = run(["prepare", checkoutAt(dir, commits[3])], {
    ...e,
    CODEGRAPH_BASES_STORE: tight,
    CODEGRAPH_BASES_TEST_VOLUME_BYTES: String(storeBytes(tight) - 10 * MiB + 5 * MiB),
  });
  assert.equal(control.code, 0, control.stdout);
  assert.deepEqual(
    [control.json.generation, control.json.source],
    [N, "store"],
    "CONTROL: with 5 MiB free after gc, C does not fit, and the cached N is used"
  );

  const store = await seeded("room");
  const result = run(["prepare", checkoutAt(dir, commits[3])], {
    ...e,
    CODEGRAPH_BASES_STORE: store,
    CODEGRAPH_BASES_TEST_VOLUME_BYTES: String(storeBytes(store) + 5 * MiB),
  });
  assert.equal(result.code, 0, `5 MiB free, and 10 more once gc deletes U: ${result.stdout}`);
  assert.deepEqual([result.json.generation, result.json.source], [C, "bucket"]);
  assert.ok(!generationsIn(store).includes(U), "gc deleted the unused base");
});
