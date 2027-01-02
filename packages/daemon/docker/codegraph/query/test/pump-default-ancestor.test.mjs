// A default-ref request answered from a ready ancestor inside the bound (R35) still asks for the head: its build takes
// the next free slot before queued explicit builds, as after a `preparing` reply (pump-default-first.test.mjs), so the
// default branch never waits behind the explicit queue once the ancestor leaves the bound.
import assert from "node:assert/strict";
import { test } from "node:test";
import { askQueued, askStarted, end, pumpService, started, stateOf } from "./pump-setup.mjs";
import { waitFor } from "./quick-service.mjs";

test("a default request answered from an ancestor inside the bound also puts its head's build before the explicit builds", async (t) => {
  const q = await pumpService(t, undefined, 2);
  const { c1, c2, c3, feature, pr } = q.up.commits;
  q.install(c2, "db-c2");
  q.setMain(c2);
  assert.equal((await q.ask("")).status, 200, "c2, ready, is seen as the head");
  await askStarted(q, "pr:1", pr);
  await askStarted(q, feature, feature);
  await askQueued(q, c1, c1);
  q.setMain(c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 200, JSON.stringify(asked.body));
  assert.equal(asked.body.commit, c2, "answered from the ancestor c2");
  await waitFor("c3 to be queued", () => stateOf(q, c3) === "queued");

  end(q, pr);
  await waitFor("a build at the free slot", () => started(q, c1) || started(q, c3));
  assert.ok(started(q, c3), "the default head's build started at the free slot");
  assert.ok(!started(q, c1), "the queued explicit commit waits for the next slot");
  assert.equal(q.service.status().builds.running, 2);
});
