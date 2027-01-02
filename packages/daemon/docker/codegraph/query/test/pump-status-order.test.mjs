// /v1/status lists the queued builds in the order a free slot takes them: defaultFirst (a default branch's head whose
// default request was told preparing, where a default build can start), then explicit, then default. A head that was
// also asked for by its commit is in defaultFirst, ahead of an explicit build asked for after it.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { askQueued, askStarted, end, pumpService, started, stateOf } from "./pump-setup.mjs";
import { sharedGitHub, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

test("a default head asked for by its commit and told preparing is listed and started before a later explicit build", async (t) => {
  const q = await pumpService(t, shared, 1);
  const { c2, c3, pr } = q.up.commits;
  await askStarted(q, "pr:1", pr);
  await askQueued(q, c3, c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.state, "preparing");
  assert.equal(asked.body.requestedCommit, c3);
  await askQueued(q, c2, c2);
  assert.equal(stateOf(q, c3), "queued");

  const { queues } = q.service.status().builds;
  const commits = (list) => list?.map((p) => p.commit);
  assert.deepEqual(commits(queues.explicit), [c2], "the explicit queue as /v1/status lists it");
  assert.deepEqual(commits(queues.defaultFirst), [c3]);
  assert.deepEqual(commits(queues.default), []);

  end(q, pr);
  await waitFor("a build at the free slot", () => started(q, c3) || started(q, c2));
  assert.ok(started(q, c3), "c3, listed first, started first");
  assert.ok(!started(q, c2));
});
