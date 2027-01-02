// Spec v45 R35's cutoff for the default branch is decided at the request: from the head sightings and the longest full
// build as they stand when the request reads the head, and the request's start time. A build recorded, or time that
// passes, while the request fetches the head and searches its ancestors changes nothing for that request; the next
// request decides by the new state (review finding H09).
import assert from "node:assert/strict";
import fs from "node:fs";
import { after, before, test } from "node:test";
import { ID, quickService, sharedGitHub, waitFor } from "./quick-service.mjs";

let shared; // one upstream and fake GitHub for the file's services
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

// Asks for the default branch and runs act while the request waits in its ancestor search; the request's reply.
async function askDuringSearch(q, act) {
  fs.writeFileSync(q.gitGate.armed, "");
  const pending = q.ask("");
  await waitFor("the ancestor search", () => fs.existsSync(q.gitGate.waiting), 30_000);
  fs.rmSync(q.gitGate.armed);
  act();
  fs.writeFileSync(q.gitGate.go, "");
  const r = await pending;
  fs.rmSync(q.gitGate.waiting);
  fs.rmSync(q.gitGate.go);
  return r;
}

// c2 is the ready default head, then main moves to c3, which is not ready; the clock then moves on by advanceMs.
async function movedHead(t, advanceMs) {
  const q = await quickService({ shared, gateGit: true });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  q.install(c2, "tree-c2");
  assert.equal((await q.ask("")).body.commit, c2, "c2 is seen as the default head");
  q.setMain(c3);
  q.clock.offset += advanceMs;
  return { q, c2, c3 };
}

test("a longer build recorded during the request does not let an ancestor outside the bound at the request answer", async (t) => {
  // 1,900 s after c2's last sight: outside 2 x 900 s (the initial build time) when the request reads the head.
  const { q, c2, c3 } = await movedHead(t, 1_900_000);
  const r = await askDuringSearch(q, () =>
    q.service.store.noteBuild(ID, { commit: c3, ms: 2_000_000 })
  );
  assert.deepEqual(
    [r.status, r.body.state, r.body.requestedCommit],
    [202, "preparing", c3],
    JSON.stringify(r.body)
  );
  // The next request reads the head after the longer build: c2 is within 2 x 2,000 s for it.
  const next = await q.ask("");
  assert.deepEqual(
    [next.status, next.body.commit, next.body.requestedCommit],
    [200, c2, c3],
    JSON.stringify(next.body)
  );
});

test("time that passes during the request does not expire an ancestor that was within the bound at the request", async (t) => {
  // 1,000 s after c2's last sight: within 2 x 900 s when the request reads the head; 2,000 s by the search's end.
  const { q, c2, c3 } = await movedHead(t, 1_000_000);
  const r = await askDuringSearch(q, () => {
    q.clock.offset += 1_000_000;
  });
  assert.deepEqual(
    [r.status, r.body.commit, r.body.requestedCommit],
    [200, c2, c3],
    JSON.stringify(r.body)
  );
  // The next request starts 2,000 s after c2's last sight: outside the bound.
  const next = await q.ask("");
  assert.deepEqual([next.status, next.body.requestedCommit], [202, c3], JSON.stringify(next.body));
});
