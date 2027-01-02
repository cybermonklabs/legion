// The service end to end on a volume that stays full: eviction runs after every ready tree, and the commit just built
// for a waiting caller still answers it (within the eviction grace time), rather than being removed and rebuilt forever.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { EVICT_GRACE_MS } from "../src/store.mjs";
import { answerOf, assertCleanLogs, ID, LEGION, startService } from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
  s.freeRatio = 0; // the store's volume is full from the start, and stays full
  s.clockOffset = 2 * EVICT_GRACE_MS;
});
after(() => s.stop());

test("on a volume that stays full, a commit built for a caller answers it, not a rebuild of it forever", async () => {
  const { c2 } = s.up.commits;
  assert.equal(s.service.store.readReady(ID, c2), null);
  const reference = s.reference(c2);
  const r = await s.until({ repo: LEGION, ref: c2, argv: ["files"] }, undefined, 90_000);
  assert.equal(r.body.commit, c2);
  assert.deepEqual(answerOf(r.body), (await reference).get(JSON.stringify(["files"])));
  const builds = s.logs
    .map((l) => JSON.parse(l))
    .filter((l) => l.event === "ready" && l.commit === c2);
  assert.equal(builds.length, 1, "c2 was built once");
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
