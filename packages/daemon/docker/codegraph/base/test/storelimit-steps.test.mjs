// c-r19's tool arms with pod steps at once (R19): reservations keep two downloads within the store limit. The bases are
// 10 MiB and less: the arms check the accounting, which does not depend on the size.
import assert from "node:assert/strict";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import {
  E2_ENV,
  ENGINE2,
  generationsIn,
  MiB,
  pad,
  sampler,
  seedDirect,
  start,
  storeBytes,
} from "./store-helpers.mjs";

function built(e, dir, extra, commit) {
  const result = publish({ ...e, ...extra }, dir, commit);
  assert.equal(result.code, 0, result.stderr);
  return result.json.generation;
}

test("c-r19: two pod steps for two new bases at once keep the store within the limit (one engine)", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  const { dir, commits } = repo(HISTORY);
  const A = built(e, dir, {}, commits[0]);
  const C = built(e, dir, {}, commits[1]);
  const D = built(e, dir, {}, commits[2]);
  const raw = [await pad(e, A, 10 * MiB), await pad(e, C, 8 * MiB), await pad(e, D, 9 * MiB)];
  const limit = 2 * Math.max(...raw);
  await seedDirect(e, A, store);
  // One worktree at C's commit (D is not an ancestor) and one at a descendant of D.
  const reading = sampler(store);
  const steps = [
    start(["prepare", checkoutAt(dir, commits[1])], e),
    start(["prepare", checkoutAt(dir, commits[3])], e),
  ];
  const done = await Promise.all(steps.map((s) => s.done));
  const readings = await reading.stop();
  readings.push(storeBytes(store));
  for (const d of done) assert.equal(d.code, 0, `${d.stdout}${d.stderr}`);
  assert.deepEqual(
    done.map((d) => d.json.generation),
    [C, D]
  );
  assert.ok(readings.length > 1);
  const peak = Math.max(...readings);
  assert.ok(
    peak <= limit,
    `the store held ${(peak / MiB).toFixed(1)} MiB over ${(limit / MiB).toFixed(1)} MiB`
  );
});

test("c-r19: a download of one engine counts the reservation of another engine's download in progress", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  const { dir, commits } = repo(HISTORY);
  const P = built(e, dir, E2_ENV, commits[0]);
  const A = built(e, dir, {}, commits[0]);
  const Q = built(e, dir, E2_ENV, commits[1]);
  const C = built(e, dir, {}, commits[1]);
  const raw = [
    await pad(e, A, 10 * MiB),
    await pad(e, C, 8 * MiB),
    await pad(e, P, 5 * MiB, E2_ENV),
    await pad(e, Q, 9 * MiB, E2_ENV),
  ];
  const limit = 2 * Math.max(...raw);
  await seedDirect(e, A, store);
  await seedDirect(e, P, store, E2_ENV);
  const pause = pauseAt("reserved");
  const first = start(["prepare", checkoutAt(dir, commits[1])], { ...e, ...pause.env });
  const reading = sampler(store);
  try {
    // The first engine's step has reserved C's bytes and has not yet written any.
    await reached(pause.dir, "reserved");
    const second = await start(["prepare", checkoutAt(dir, commits[1])], { ...e, ...E2_ENV }).done;
    release(pause.dir, "reserved");
    const firstDone = await first.done;
    const readings = await reading.stop();
    readings.push(storeBytes(store));
    assert.equal(second.code, 0, `${second.stdout}${second.stderr}`);
    assert.equal(firstDone.code, 0, `${firstDone.stdout}${firstDone.stderr}`);
    assert.deepEqual([firstDone.json.generation, second.json.generation], [C, Q]);
    const peak = Math.max(...readings);
    assert.ok(
      peak <= limit,
      `the store held ${(peak / MiB).toFixed(1)} MiB over ${(limit / MiB).toFixed(1)} MiB: ${generationsIn(store)} and ${generationsIn(store, ENGINE2)}`
    );
  } finally {
    release(pause.dir, "reserved");
    first.child.kill("SIGKILL");
    await reading.stop();
  }
});
