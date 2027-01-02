// The service, a tree replaced at the same commit during a query: each ready record has its own install identity, and
// only the record the query selected may answer, and only it may be withdrawn. A bucket tree evicted and replaced by
// another install of the same commit while the marks read before its run is held is not run on with the old record's
// provenance: the request resolves again and answers from the replacement with the replacement's own source. A query
// whose bucket generation was withdrawn while it ran does not remove the service's rebuild of the same commit that was
// installed meanwhile. service-race-marks.test.mjs holds the same eviction with no replacement.
import assert from "node:assert/strict";
import fs from "node:fs";
import { after, before, test } from "node:test";
import { EVICT_GRACE_MS } from "../src/store.mjs";
import { ID, quickService, sharedGitHub, waitFor } from "./quick-service.mjs";

const HOUR = 3_600_000;

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

test("a bucket tree replaced at its commit while the marks read before its run is held: the answer is the replacement's, with the replacement's own source", async (t) => {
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
    await waitFor("the marks read before the run", () => held > 0, 30_000);
    q.free.ratio = 0;
    assert.ok(
      (await q.service.store.evict({})).some((e) => e.commit === c3),
      "c3's bucket tree goes while the service reads the marks"
    );
    q.free.ratio = 1;
    q.install(c3, "built-c3"); // another install of c3, a build, under the same path
    assert.equal(q.service.store.readReady(ID, c3).source, "build");
    release();
    const r = await pending;
    assert.deepEqual(
      [r.status, r.body.source, r.body.stdout],
      [200, "build", "built-c3"],
      `the replacement's bytes answer only with its own source: ${JSON.stringify(r.body)}`
    );
    const line = q
      .lines()
      .filter((l) => l.event === "query" && l.status === 200)
      .at(-1);
    assert.equal(line?.source, "build", "the answer's log line names the replacement's source");
  } finally {
    release();
    q.gcs.hold = null;
    await pending.catch(() => {});
    q.free.ratio = 1;
  }
});

test("a query whose bucket generation is withdrawn while it runs does not remove the rebuild of its commit installed meanwhile", async (t) => {
  const q = await quickService({ shared, gcs: true });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  const g1 = q.publish("bucket-a", c3, "bucket-g1");
  q.writeIndex("bucket-a", [g1]);
  assert.equal((await q.until(c3)).body.stdout, "bucket-g1");

  fs.writeFileSync(q.gate.armed, "");
  const pending = q.ask(c3);
  pending.catch(() => {});
  try {
    await waitFor("the run on G1's tree", () => fs.existsSync(q.gate.waiting));
    fs.rmSync(q.gate.armed); // later runs do not wait
    q.writeIndex("bucket-a", [g1], [g1.generation]);
    q.clock.offset += HOUR + 60_000; // the next query reads both indexes first
    const second = await q.ask(c3);
    assert.equal(second.status, 202, JSON.stringify(second.body));
    await q.job(c3); // G1 is withdrawn: the service builds c3 itself
    await q.upload(c3, "built-c3");
    await waitFor(
      "the rebuild's tree",
      () => q.service.store.readReady(ID, c3)?.source === "build"
    );
    fs.writeFileSync(q.gate.go, ""); // the first query's run ends; its generation is withdrawn
    const r = await pending;
    assert.equal(
      q.service.store.readReady(ID, c3)?.source,
      "build",
      "the rebuild's tree stays ready"
    );
    assert.deepEqual(
      [r.status, r.body.source, r.body.stdout],
      [200, "build", "built-c3"],
      JSON.stringify(r.body)
    );
    assert.ok(
      q
        .lines()
        .some((l) => l.event === "withdrawn" && l.state === "tree-removed" && l.commit === c3),
      "G1's tree was removed"
    );
  } finally {
    fs.rmSync(q.gate.armed, { force: true });
    fs.writeFileSync(q.gate.go, "");
    await pending.catch(() => {});
  }
});
