// An older default build holds back a newer head of its repository for min(B, max(0, D − 2B)), where B is the full
// build time and D is CODEGRAPH_QUERY_DEFAULT_ANSWER_S (5400 s), the time within which the service answers a default
// ask. So an older build that stalls (it neither uploads nor ends) leaves the newer head one B for a slot to free and
// one B for its build within D of the ask. With B = 40 min the hold is 10 min; with B = 50 min (2B > D) it is 0. Past
// its hold, the stalled build's slot counts as lost, not as the default builds' share: the slots left follow the rules
// of their number, so with two slots one serves both queues, as with CODEGRAPH_QUERY_MAX_BUILDS 1.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { pushCommit } from "./helpers.mjs";
import { askQueued, askStarted, end, started, stateOf } from "./pump-setup.mjs";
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
    settings: { maxBuilds: 2, initialBuildSeconds: 40 * 60 },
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

  // 9 min after c2's build started, inside D − 2B = 10 min: c2's build still holds c3 back, though a slot is free.
  q.clock.offset = olderStarted + 9 * MIN - Date.now();
  await sleep(500); // five Job polls
  assert.ok(!started(q, c3), "c3 started beside c2's default build inside D − 2B");

  // Past D − 2B = 10 min (a hold of B = 40 min would leave no time for a slot to free): c3 takes the free slot at the
  // next Job poll.
  q.clock.offset = olderStarted + 11 * MIN - Date.now();
  await waitFor("c3's build at the free slot", () => started(q, c3));
  assert.ok(started(q, c3));
  assert.equal(q.service.status().builds.running, 2, "c2's Job is still there");

  // c3's build takes 39 min: the default ask is answered at c3 within 90 min of the first ask.
  q.clock.offset += 39 * MIN;
  await q.upload(c3, "db-c3");
  const answered = await q.ask("");
  assert.equal(answered.status, 200, JSON.stringify(answered.body));
  assert.equal(answered.body.commit, c3);
  assert.ok(
    clock() - askedAt <= 90 * MIN,
    `answered ${(clock() - askedAt) / MIN} min after the ask`
  );
});

test("a stalled default build leaves the first slot freed after its hold to the newer head, though an explicit build waits at each release", async (t) => {
  const q = await quickService({
    shared,
    settings: { maxBuilds: 2, initialBuildSeconds: 40 * 60 },
  });
  t.after(() => q.stop());
  const clock = () => Date.now() + q.clock.offset;
  const { c1, c2, c3, feature, pr } = q.up.commits;
  const extra = pushCommit(q.up, { "src/stall-extra.ts": "export const extra = 1;\n" }, "extra");
  q.setMain(c2);
  await askStarted(q, "", c2);
  await askStarted(q, feature, feature);

  // Main moves to c3, which has no ready ancestor: the ask is told preparing. Minute 0 is just before it.
  q.setMain(c3);
  const askedAt = clock();
  await askQueued(q, "", c3);
  const at = (minute) => {
    q.clock.offset = askedAt + minute * MIN - Date.now();
  };

  // c2's build never ends. At minutes 41, 62 and 83 the running explicit Job ends with the next explicit ref queued.
  // Past c2's hold (10 min), the slot freed at minute 41 goes to c3, not to the explicit ref that waits.
  const releases = [];
  let running = feature;
  for (const [minute, next] of [
    [41, pr],
    [62, c1],
    [83, extra],
  ]) {
    await askQueued(q, next, next);
    at(minute);
    end(q, running);
    await waitFor(
      `a build at the slot freed at minute ${minute}`,
      () => started(q, next) || started(q, c3)
    );
    releases.push({ minute, took: started(q, c3) ? "c3" : "explicit" });
    if (started(q, c3)) break;
    running = next;
  }
  assert.deepEqual(
    releases,
    [{ minute: 41, took: "c3" }],
    `the slots freed after c2's hold went to explicit builds; c3 is ${stateOf(q, c3)}`
  );

  // c3's build takes 39 min: the default ask is answered at c3 within 90 min of the ask.
  at(80);
  assert.equal((await q.ask(pr)).status, 202, "pr is asked for again, so it stays queued");
  await q.upload(c3, "db-c3");
  const answered = await q.ask("");
  assert.equal(answered.status, 200, JSON.stringify(answered.body));
  assert.equal(answered.body.commit, c3);
  assert.ok(
    clock() - askedAt <= 90 * MIN,
    `answered ${(clock() - askedAt) / MIN} min after the ask`
  );

  // The explicit queue is not starved: the slot c3's build frees goes to pr, beside the stalled c2.
  await waitFor("pr's build at the slot c3's build freed", () => started(q, pr));
  assert.equal(q.service.status().builds.running, 2, "c2's Job is still there");
});

test("beside a stalled default build, a head answered from an ancestor leaves the free slot to a waiting explicit build", async (t) => {
  const q = await quickService({
    shared,
    settings: { maxBuilds: 2, initialBuildSeconds: 40 * 60 },
  });
  t.after(() => q.stop());
  const clock = () => Date.now() + q.clock.offset;
  const { c1, c2, c3, feature, pr } = q.up.commits;
  q.install(c1, "db-c1");
  q.setMain(c1);
  assert.equal((await q.ask("")).status, 200, "c1, ready, is seen as the head");

  // c2 and then c3 answer from the ancestor c1; c2's default build starts, and never ends.
  q.setMain(c2);
  assert.equal((await q.ask("")).body.commit, c1);
  await waitFor("c2's default build", () => started(q, c2));
  await askStarted(q, feature, feature);
  q.setMain(c3);
  const askedAt = clock();
  const asked = await q.ask("");
  assert.equal(asked.status, 200, JSON.stringify(asked.body));
  assert.equal(asked.body.commit, c1, "answered from the ancestor c1");
  await waitFor("c3 to be queued", () => stateOf(q, c3) === "queued");
  await askQueued(q, "pr:1", pr);

  // Minute 41: c2's build is past its hold. One slot serves both queues, so c3, never told preparing, waits for pr.
  q.clock.offset = askedAt + 41 * MIN - Date.now();
  end(q, feature);
  await waitFor("a build at the free slot", () => started(q, pr) || started(q, c3));
  assert.ok(started(q, pr), "the pull request took the free slot");
  assert.ok(
    !started(q, c3),
    "the default head, answered from an ancestor, went before the pull request"
  );
  assert.equal((await q.ask("")).body.commit, c1, "the default ask still answers from c1");

  // Once no explicit build waits, c3 takes the next free slot.
  end(q, pr);
  await waitFor("c3 once no explicit build waits", () => started(q, c3));
});

test("with B = 50 min no hold: the newer head takes the first free slot beside the older default build, ahead of a waiting explicit build, and answers within D", async (t) => {
  const q = await quickService({
    shared,
    settings: { maxBuilds: 2, initialBuildSeconds: 50 * 60 },
  });
  t.after(() => q.stop());
  const clock = () => Date.now() + q.clock.offset;
  const { c2, c3, feature, pr } = q.up.commits;
  q.setMain(c2);
  await askStarted(q, "", c2);
  await askStarted(q, feature, feature);

  // Main moves to c3, which has no ready ancestor: the ask is told preparing. Minute 0 is just before it. Both slots
  // are taken, so c3 and the explicit commit pr wait.
  q.setMain(c3);
  const askedAt = clock();
  await askQueued(q, "", c3);
  await askQueued(q, pr, pr);

  // 2B > D: c2's build holds nothing back, and its slot counts as lost. The slot freed at minute 5 goes to c3. (With a
  // 40-min hold pr took it, and c3 waited for pr's build: 50 more min.)
  q.clock.offset = askedAt + 5 * MIN - Date.now();
  end(q, feature);
  await waitFor("a build at the slot freed at minute 5", () => started(q, pr) || started(q, c3));
  assert.ok(started(q, c3), "c2's build held c3 back; pr took the slot freed at minute 5");
  assert.ok(!started(q, pr));

  // c3's build takes 50 min: the default ask is answered at c3 within 90 min of the ask.
  q.clock.offset = askedAt + 55 * MIN - Date.now();
  await q.upload(c3, "db-c3");
  const answered = await q.ask("");
  assert.equal(answered.status, 200, JSON.stringify(answered.body));
  assert.equal(answered.body.commit, c3);
  assert.ok(
    clock() - askedAt <= 90 * MIN,
    `answered ${(clock() - askedAt) / MIN} min after the ask`
  );
});
