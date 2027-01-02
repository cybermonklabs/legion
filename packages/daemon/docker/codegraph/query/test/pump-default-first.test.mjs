// A free build slot goes first to the default branch's head of a repository once any default-ref request asked for it,
// before queued explicit builds (a pull request, a branch, a commit). Here the request was told `preparing`;
// pump-default-ancestor.test.mjs has one answered from an ancestor.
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

test("with both slots on explicit builds, the next free slot goes to the default head a default request asked for", async (t) => {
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
