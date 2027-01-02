// The service, eviction during a query: a bucket tree evicted while the service reads both buckets' withdrawal marks
// just before its answer (spec R20: a read when the chain's last read is over an hour old) is never run on; the request
// resolves again and replies 202. service-race.test.mjs holds the same race during the ancestor search.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { EVICT_GRACE_MS } from "../src/store.mjs";
import { quickService, sharedGitHub, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

test("a bucket tree evicted while the service reads the withdrawal marks before its answer is not run on: 202", async (t) => {
  const q = await quickService({ shared, gcs: true });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  q.writeIndex("bucket-a", [q.publish("bucket-a", c3, "bucket-c3")]);
  assert.equal((await q.until(c3)).body.source, "bucket");
  q.clock.offset += 2 * EVICT_GRACE_MS + 60_000; // the marks are over an hour old, and c3 is past the grace time
  let release;
  const gate = new Promise((resolve) => {
    release = resolve;
  });
  let held = 0;
  q.gcs.hold = (_bucket, name) => {
    if (!name.endsWith("/index.json")) return null;
    held++;
    return gate;
  };
  const pending = q.ask(c3);
  pending.catch(() => {});
  try {
    await waitFor("the marks read before the answer", () => held > 0, 30_000);
    q.free.ratio = 0;
    assert.ok(
      (await q.service.store.evict({})).some((e) => e.commit === c3),
      "c3 goes while the service reads the marks"
    );
    release();
    const r = await pending;
    assert.deepEqual(
      [r.status, r.body.state, r.body.requestedCommit],
      [202, "preparing", c3],
      JSON.stringify(r.body)
    );
    assert.ok(
      !q.lines().some((l) => l.event === "query" && l.requestedCommit === c3 && l.status >= 500),
      "no failed run on the removed tree"
    );
  } finally {
    release();
    q.gcs.hold = null;
    await pending.catch(() => {});
    q.free.ratio = 1;
  }
});
