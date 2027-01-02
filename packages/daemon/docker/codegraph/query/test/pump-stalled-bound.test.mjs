// An older default build holds back a newer head of its repository for at most D − B, where B is the full build time
// and D is CODEGRAPH_QUERY_DEFAULT_ANSWER_S (5400 s), the time within which the service answers a default ask. So an
// older build that stalls (it neither uploads nor ends) leaves the newer head one full build time to be ready within
// D of the ask. With B = 50 min the older build holds the newer head back for 40 min, not 50.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { askStarted, started, stateOf } from "./pump-setup.mjs";
import { quickService, sharedGitHub, sleep, waitFor } from "./quick-service.mjs";

const MIN = 60_000;

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

test("a newer default head starts beside a stalled default build in time to answer within D", async (t) => {
  const q = await quickService({
    shared,
    settings: { maxBuilds: 2, initialBuildSeconds: 50 * 60 },
  });
  t.after(() => q.stop());
  const clock = () => Date.now() + q.clock.offset;
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  await askStarted(q, "", c2);
  const olderStarted = clock();

  // Main moves 5 min later. c3 has no ready ancestor: the ask is told preparing.
  q.clock.offset += 5 * MIN;
  q.setMain(c3);
  const asked = await q.ask("");
  const askedAt = clock();
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.requestedCommit, c3);
  await waitFor("c3 to be queued", () => stateOf(q, c3) === "queued");

  // 39 min after c2's build started, inside D − B: c2's build still holds c3 back, though a slot is free.
  q.clock.offset = olderStarted + 39 * MIN - Date.now();
  await sleep(500); // five Job polls
  assert.ok(!started(q, c3), "c3 started beside c2's default build inside D − B");

  // Past D − B = 40 min (B = 50 min would be 10 min too late): c3 takes the free slot at the next Job poll.
  q.clock.offset = olderStarted + 41 * MIN - Date.now();
  await waitFor("c3's build at the free slot", () => started(q, c3));
  assert.ok(started(q, c3));
  assert.equal(q.service.status().builds.running, 2, "c2's Job is still there");

  // c3's build takes 49 min: the default ask is answered at c3 within 90 min of the first ask.
  q.clock.offset += 49 * MIN;
  await q.upload(c3, "db-c3");
  const answered = await q.ask("");
  assert.equal(answered.status, 200, JSON.stringify(answered.body));
  assert.equal(answered.body.commit, c3);
  assert.ok(
    clock() - askedAt <= 90 * MIN,
    `answered ${(clock() - askedAt) / MIN} min after the ask`
  );
});
