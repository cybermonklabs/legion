// R19 counts the bases of every engine. R5 binds gc, not the pod step, so a pod step evicts the bases of other engines
// that no read holds, oldest first, before it takes R19's exception: else the newest base of each engine, which gc keeps,
// holds the store above the limit for good.
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run, tmpdir } from "./helpers.mjs";
import {
  fakeBase,
  gen,
  generationsIn,
  holdBase,
  MiB,
  pad,
  sampler,
  seedDirect,
  stagingIn,
  start,
  storeBytes,
} from "./store-helpers.mjs";

// Two more engines, as images with other engine settings leave them in a store that outlives them.
const OLD = "e2".repeat(32);
const OLDER = "e3".repeat(32);

const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
const { dir, commits } = repo(HISTORY);
const bases = (async () => {
  const built = (commit) => {
    const result = publish(e, dir, commit);
    assert.equal(result.code, 0, result.stderr);
    return result.json.generation;
  };
  const A = built(commits[0]);
  const C = built(commits[1]);
  return { A, C, raw: { A: await pad(e, A, 10 * MiB), C: await pad(e, C, 10 * MiB) } };
})();

function storeOf(name) {
  return path.join(tmpdir(`cgb-${name}.`), "store");
}

const mib = (bytes) => `${(bytes / MiB).toFixed(1)} MiB`;

// Runs the pod step for a checkout whose best candidate is C, reading the store from C's first byte on: the step's
// result and the largest reading.
async function stepForC(store, C) {
  const cHere = () =>
    stagingIn(store).some((name) => name.startsWith(`.staging-${C}-`)) ||
    generationsIn(store).includes(C);
  const reading = sampler(store, { when: cHere });
  const done = await start(["prepare", checkoutAt(dir, commits[2])], {
    ...e,
    CODEGRAPH_BASES_STORE: store,
  }).done;
  const readings = await reading.stop();
  readings.push(storeBytes(store));
  return { done, peak: Math.max(...readings) };
}

test("three engines' newest bases over the limit: the pod step evicts its own older base, then the oldest base of another engine, and the store stays within the limit", async () => {
  const { A, C, raw } = await bases;
  const store = storeOf("engines-cached");
  await seedDirect(e, A, store);
  fakeBase(store, gen(1), 1, 6 * MiB, OLDER);
  fakeBase(store, gen(2), 2, 6 * MiB, OLD);
  const limit = 2 * Math.max(raw.A, raw.C);
  assert.ok(storeBytes(store) > limit, `the seed is over the limit (${mib(storeBytes(store))})`);
  const { done, peak } = await stepForC(store, C);
  assert.equal(done.code, 0, `${done.stdout}${done.stderr}`);
  assert.deepEqual(
    [done.json.generation, done.json.source],
    [C, "bucket"],
    "the pod step installs C, its newest candidate"
  );
  assert.ok(peak <= limit, `the store held ${mib(peak)}, over the ${mib(limit)} limit`);
  assert.deepEqual(generationsIn(store), [C], "the pod step evicts its engine's older base A");
  assert.deepEqual(generationsIn(store, OLDER), [], "the oldest base of another engine goes");
  assert.deepEqual(generationsIn(store, OLD), [gen(2)], "the newer one fits, and stays");
});

test("no base of its engine and two other engines' bases at the limit: the pod step evicts them rather than take R19's exception, and the store stays within the limit", async () => {
  const { C, raw } = await bases;
  const store = storeOf("engines-exception");
  fakeBase(store, gen(3), 3, 10 * MiB, OLDER);
  fakeBase(store, gen(4), 4, 10 * MiB, OLD);
  const limit = 2 * raw.C;
  const { done, peak } = await stepForC(store, C);
  assert.equal(done.code, 0, `${done.stdout}${done.stderr}`);
  assert.deepEqual([done.json.generation, done.json.source], [C, "bucket"]);
  assert.ok(peak <= limit, `the store held ${mib(peak)}, over the ${mib(limit)} limit`);
  const gc = run(["gc"], { ...e, CODEGRAPH_BASES_STORE: store });
  assert.equal(gc.code, 0, gc.stderr);
  assert.ok(
    storeBytes(store) <= limit,
    `after gc the store holds ${mib(storeBytes(store))}, over the ${mib(limit)} limit`
  );
  assert.deepEqual(generationsIn(store), [C]);
});

test("the limit is read again after each eviction: evicting the base that set it lowers it, and with a cached base left the pod step uses that one", async () => {
  const { A, C, raw } = await bases;
  const store = storeOf("engines-lowered");
  await seedDirect(e, A, store);
  // L, the largest base, sets the limit before eviction (2 x 20 MiB); it is the oldest of another engine, so the pod
  // step evicts it first. A command reads A, which the step cannot evict and may still use.
  fakeBase(store, gen(5), 5, 20 * MiB, OLDER);
  fakeBase(store, gen(6), 6, 6 * MiB, OLD);
  const read = await holdBase(store, A);
  let done;
  try {
    ({ done } = await stepForC(store, C));
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
  assert.equal(done.code, 0, `${done.stdout}${done.stderr}`);
  // Without L, R19's limit is twice the largest base left or downloaded: 2 x 10 MiB. A (10 MiB and its files) and C's
  // 10 MiB raw copy do not fit it, so C is not downloaded while the cached A is usable.
  assert.ok(Math.max(raw.A, raw.C) < 20 * MiB, "CONTROL: A and C are smaller than L");
  assert.deepEqual(
    [done.json.generation, done.json.source],
    [A, "store"],
    "the pod step uses its cached base A rather than download C above the lowered limit"
  );
  assert.deepEqual(generationsIn(store), [A], "C is not in the store");
});
