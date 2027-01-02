// /v1/status classifies each queued build once, by one clock reading: a status read during which the clock crosses the
// time when an older default build stops holding back its repository's newer head still lists that head exactly once.
// The head here was asked for by its commit and by the default ref, so it is in the explicit queue before that time and
// first after it.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { askQueued, askStarted, pumpService, stateOf } from "./pump-setup.mjs";
import { sharedGitHub } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

test("a status read across the hold's end lists the default head exactly once", async (t) => {
  const q = await pumpService(t, shared, 3);
  const { c2, c3, feature, pr } = q.up.commits;
  // The service's clock reads `at`, or `later` from the read after the first `flipAfter` reads of a status.
  const T0 = Date.now() + 1_000_000;
  let at = T0;
  let flipAfter = Number.POSITIVE_INFINITY;
  let reads = 0;
  const later = () => at + 20;
  Object.defineProperty(q.clock, "offset", {
    get: () => (reads++ >= flipAfter ? later() : at) - Date.now(),
  });

  await askStarted(q, "pr:1", pr);
  await askStarted(q, feature, feature);
  q.setMain(c2);
  await askStarted(q, "", c2); // c2's default build starts at T0 (B: 900 s, the initial estimate)
  q.setMain(c3);
  await askQueued(q, c3, c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.requestedCommit, c3);
  assert.equal(stateOf(q, c3), "queued");

  const listed = () => {
    const { queued, queues } = q.service.status().builds;
    const all = [...queues.defaultFirst, ...queues.explicit, ...queues.default];
    return { queued, c3: all.filter((p) => p.commit === c3).length, all: all.length };
  };
  // On each side of the hold's end (T0 + 900 s), with no crossing: c3 once.
  at = T0 + 900_000 - 10;
  assert.deepEqual(listed(), { queued: 1, c3: 1, all: 1 }, "just before the hold ends");
  at = T0 + 900_000 + 10;
  assert.deepEqual(listed(), { queued: 1, c3: 1, all: 1 }, "just after the hold ends");
  // The clock crosses the hold's end after each number of reads within one status read: c3 once each time.
  at = T0 + 900_000 - 10;
  for (let n = 0; n < 12; n++) {
    reads = 0;
    flipAfter = n;
    const seen = listed();
    flipAfter = Number.POSITIVE_INFINITY;
    assert.deepEqual(seen, { queued: 1, c3: 1, all: 1 }, `the clock crossed after ${n} reads`);
  }
});
