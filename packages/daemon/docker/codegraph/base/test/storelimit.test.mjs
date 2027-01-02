// c-r19's tool arms (R19): a test index with bases A and B of 100 MiB raw and C of 80 MiB, C the newest; the store
// limit is 200 MiB over all engines.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run, tmpdir } from "./helpers.mjs";
import {
  E2_ENV,
  ENGINE2,
  generationsIn,
  holdBase,
  MiB,
  newest,
  pad,
  sampler,
  seedDirect,
  stagingIn,
  start,
  storeBytes,
  withdraw,
} from "./store-helpers.mjs";

// One pair of test buckets for both arms: A, B and C of the first engine, and a 50 MiB base of a second engine.
const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
const { dir, commits } = repo(HISTORY);
const bases = (async () => {
  const built = (extra, commit) => {
    const result = publish({ ...e, ...extra }, dir, commit);
    assert.equal(result.code, 0, result.stderr);
    return result.json.generation;
  };
  const E2 = built(E2_ENV, commits[0]);
  const A = built({}, commits[0]);
  const B = built({}, commits[1]);
  const C = built({}, commits[2]);
  const raw = {
    E2: await pad(e, E2, 50 * MiB, E2_ENV),
    A: await pad(e, A, 100 * MiB),
    B: await pad(e, B, 100 * MiB),
    C: await pad(e, C, 80 * MiB),
  };
  return { E2, A, B, C, raw, limit: 2 * Math.max(raw.A, raw.B, raw.C) };
})();

function storeOf(name) {
  return path.join(tmpdir(`cgb-${name}.`), "store");
}

test("c-r19: the pod step for C evicts the bases C leaves unused, counts the second engine's base, and the store never holds more than the limit", async () => {
  const { E2, A, B, C, limit } = await bases;
  assert.ok(Math.abs(limit - 200 * MiB) < 64 * 1024, `the store limit is 200 MiB (${limit})`);
  assert.equal((await newest(e)).generation, C, "C is the newest");
  const store = storeOf("arm1");
  await seedDirect(e, A, store);
  await seedDirect(e, B, store);
  await seedDirect(e, E2, store, E2_ENV);
  // The seed itself is over the limit (250 MiB, before the step). The store is read from C's first byte on.
  const cHere = () =>
    stagingIn(store).some((name) => name.startsWith(`.staging-${C}-`)) ||
    generationsIn(store).includes(C);
  const reading = sampler(store, { when: cHere });
  const step = start(["prepare", checkoutAt(dir, commits[3])], {
    ...e,
    CODEGRAPH_BASES_STORE: store,
  });
  const done = await step.done;
  const readings = await reading.stop();
  readings.push(storeBytes(store));
  assert.equal(done.code, 0, `${done.stdout}${done.stderr}`);
  assert.deepEqual([done.json.generation, done.json.source], [C, "bucket"]);
  assert.ok(readings.length > 1, "the sampler read the store while it held C");
  const peak = Math.max(...readings);
  assert.ok(
    peak <= limit,
    `the store held ${(peak / MiB).toFixed(1)} MiB, over the ${(limit / MiB).toFixed(1)} MiB limit: ${generationsIn(store)} and ${generationsIn(store, ENGINE2)}`
  );
  assert.deepEqual(generationsIn(store, ENGINE2), [E2], "the second engine's newest base stays");
  assert.deepEqual(generationsIn(store), [C]);
});

test("c-r19: with A and B withdrawn and read, the pod step still downloads C, and gc brings the store within the limit when the reads end", async () => {
  const { A, B, C, limit } = await bases;
  const store = storeOf("arm2");
  await seedDirect(e, A, store);
  await seedDirect(e, B, store);
  await withdraw(e, [A, B]);
  const reads = [await holdBase(store, A), await holdBase(store, B)];
  try {
    const step = start(["prepare", checkoutAt(dir, commits[3])], {
      ...e,
      CODEGRAPH_BASES_STORE: store,
    });
    const done = await step.done;
    assert.equal(
      done.code,
      0,
      `no usable base is left, so C downloads: ${done.stdout}${done.stderr}`
    );
    assert.deepEqual([done.json.generation, done.json.source], [C, "bucket"]);
    assert.deepEqual(generationsIn(store), [A, B, C].sort(), "the reads keep A and B");
    assert.ok(storeBytes(store) > limit, "one download above the limit (R19's exception)");
  } finally {
    for (const r of reads) r.child.kill("SIGTERM");
    await Promise.all(reads.map((r) => r.ended));
  }
  // The loop runs gc every 30 minutes (gcloop.test.mjs), so its next pass is within the hour; this is that pass.
  const gc = run(["gc"], { ...e, CODEGRAPH_BASES_STORE: store });
  assert.equal(gc.code, 0, gc.stderr);
  assert.deepEqual(generationsIn(store), [C]);
  assert.ok(storeBytes(store) <= limit, `the store is within the limit (${storeBytes(store)})`);
  assert.ok(fs.existsSync(store));
});
