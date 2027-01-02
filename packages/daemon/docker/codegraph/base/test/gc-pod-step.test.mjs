// c-r5 (R5): gc deletes each unused base and no other base; it keeps the newest base and each base that a running
// pod step reads.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import {
  basesPath,
  E2_ENV,
  ENGINE2,
  generationsIn,
  MiB,
  pad,
  seedDirect,
  start,
  storeBytes,
} from "./store-helpers.mjs";

function record(store, generation, engine) {
  return JSON.parse(
    fs.readFileSync(path.join(basesPath(store, engine), generation, "entry.json"), "utf8")
  ).entry;
}

// c-r5 (before merge). Three bases of one repository and engine: N the newest, O1 and O2 older. A pod step that copies
// O1, paused after it takes its hold on O1 and before its copy ends. The newest base of a second engine, older in time
// than O2. N is the largest base, so the store stays within R19's limit and spec v46 R5's over-limit exception does
// not apply (gc-limit.test.mjs covers it).
test("c-r5: gc keeps the newest base and the one a running pod step reads, deletes the unused one, keeps another engine's newest, and deletes the read one after the step", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  const { dir, commits } = repo(HISTORY);
  const built = (extra, commit) => {
    const result = publish({ ...e, ...extra }, dir, commit);
    assert.equal(result.code, 0, result.stderr);
    return result.json.generation;
  };
  const E2 = built(E2_ENV, commits[0]);
  const O2 = await seedDirect(e, built({}, commits[0]), store);
  const O1 = await seedDirect(e, built({}, commits[1]), store);
  const newest = built({}, commits[2]);
  const rawN = await pad(e, newest, 4 * MiB);
  const N = await seedDirect(e, newest, store);
  const o2Sequence = record(store, O2).runSequence;
  assert.deepEqual(generationsIn(store), [N, O1, O2].sort(), "the test store holds N, O1 and O2");
  assert.ok(record(store, N).runSequence > record(store, O1).runSequence, "N is the newest");

  // HEAD is O1's commit, so N (a descendant) is not an ancestor and the pod step picks O1.
  const checkout = checkoutAt(dir, commits[1]);
  const pause = pauseAt("held");
  const step = start(["prepare", checkout], { ...e, ...pause.env });
  try {
    await reached(pause.dir, "held");
    const first = run(["gc"], e);
    const afterFirst = generationsIn(store);

    await seedDirect(e, E2, store, E2_ENV);
    const e2Older = record(store, E2, ENGINE2).runSequence < o2Sequence;
    const second = run(["gc"], e);
    const withinLimit = storeBytes(store) <= 2 * rawN;
    const e2AfterSecond = generationsIn(store, ENGINE2);
    const afterSecond = generationsIn(store);

    release(pause.dir, "held");
    const done = await step.done;

    assert.equal(first.code, 0, first.stderr);
    assert.deepEqual(
      afterFirst,
      [N, O1].sort(),
      `gc keeps N and the held O1 and deletes O2; the paused pod step then ended ${JSON.stringify(done.json)}`
    );
    assert.ok(e2Older, "the E2 base is older in time than O2");
    assert.equal(second.code, 0, second.stderr);
    assert.ok(withinLimit, "CONTROL: the store is within R19's limit at the second gc");
    assert.deepEqual(e2AfterSecond, [E2], "gc keeps the newest base of the second engine");
    assert.deepEqual(afterSecond, [N, O1].sort(), "and still N and the held O1");

    assert.equal(done.code, 0, `${done.stdout}${done.stderr}`);
    assert.equal(done.json.state, "ready");
    assert.equal(done.json.generation, O1);
    assert.equal(done.json.source, "store");
    const db = new DatabaseSync(path.join(checkout, ".codegraph", "codegraph.db"), {
      readOnly: true,
    });
    try {
      assert.equal(db.prepare("PRAGMA integrity_check").get().integrity_check, "ok", "whole");
      assert.ok(db.prepare("SELECT COUNT(*) AS n FROM files").get().n > 0, "it answers a read");
    } finally {
      db.close();
    }
    assert.equal(run(["check", checkout], e).code, 0, "the copy matches the checkout");

    assert.ok(generationsIn(store).includes(O1), "O1 outlives the step until gc runs");
    const third = run(["gc"], e);
    assert.equal(third.code, 0, third.stderr);
    assert.deepEqual(generationsIn(store), [N], "gc deletes O1 once no step reads it");
    assert.deepEqual(generationsIn(store, ENGINE2), [E2]);
  } finally {
    release(pause.dir, "held");
    step.child.kill("SIGKILL");
  }
});
