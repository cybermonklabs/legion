// A default build that has run longer than its repository's full build time (the longest recorded build, else
// CODEGRAPH_QUERY_INITIAL_BUILD_S, 900 s) holds back no newer head of the default branch. A Job that neither uploads
// nor ends runs until its own two-hour deadline, and the newer head must not wait that long with a slot free.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { askStarted, pumpService, started, stateOf } from "./pump-setup.mjs";
import { sharedGitHub, sleep, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

test("a newer default head starts beside a default build that has run past the full build time", async (t) => {
  const q = await pumpService(t, shared, 2);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  await askStarted(q, "", c2);
  q.setMain(c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.requestedCommit, c3);
  await waitFor("c3 to be queued", () => stateOf(q, c3) === "queued");

  // 800 s after c2's build started (plus the real time since), inside the 900 s: c2's build holds c3 back, though a
  // slot is free.
  q.clock.offset += 800_000;
  await sleep(500); // five Job polls
  assert.ok(!started(q, c3), "c3 started beside c2's default build inside the full build time");
  assert.equal(stateOf(q, c3), "queued");

  // Past the 900 s, c2's build (no upload, no end) holds back nothing: c3 takes the free slot at the next Job poll.
  q.clock.offset += 110_000;
  await waitFor("c3's build at the free slot", () => started(q, c3));
  assert.ok(started(q, c2), "c2's Job is still there");
  assert.equal(q.service.status().builds.running, 2);
});
