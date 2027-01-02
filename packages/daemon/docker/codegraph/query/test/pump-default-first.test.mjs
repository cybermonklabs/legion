// A free build slot goes first to the default branch's head of a repository whose default-ref request was told
// `preparing` for it, before queued explicit builds (a pull request, a branch, a commit). A head whose default request
// was answered from an ancestor inside the bound waits behind them.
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

test("with both slots on explicit builds, the next free slot goes to the default head a default request was told preparing for", async (t) => {
  const q = await pumpService(t, shared, 2);
  const { c2, c3, feature, pr } = q.up.commits;
  await askStarted(q, "pr:1", pr);
  await askStarted(q, feature, feature);
  await askQueued(q, c2, c2);
  const asked = await q.ask("");
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.state, "preparing");
  assert.equal(asked.body.requestedCommit, c3);
  await waitFor("c3 to be queued", () => stateOf(q, c3) === "queued");

  end(q, pr);
  await waitFor("a build at the free slot", () => started(q, c3) || started(q, c2));
  assert.ok(started(q, c3), "the default head's build started at the free slot");
  assert.ok(!started(q, c2), "the queued explicit commit waits for the next slot");
  assert.equal(q.service.status().builds.running, 2);
});

test("a default request answered from an ancestor inside the bound leaves its head's build behind the explicit builds", async (t) => {
  const q = await pumpService(t, shared, 2);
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
  assert.ok(started(q, c1), "the explicit commit's build started at the free slot");
  assert.ok(!started(q, c3), "the head's catch-up build waits");
});
