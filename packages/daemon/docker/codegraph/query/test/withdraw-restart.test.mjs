// c-r20 on the service across a restart: a commit that a withdrawn generation named is built by the service itself.
// The service keeps, by chain and on the data root, the commit each index entry's generation named, and before it
// removes a prefetched copy of a withdrawn generation it records the copy's commit. So after a restart, with the
// withdrawn generation's entry gone from the index, that commit is still build-only, and a replacement generation of
// the same commit is not used.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { ID, quickService, sharedGitHub, sleep, waitFor } from "./quick-service.mjs";

let shared; // one upstream and fake GitHub for the file's services
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

// A service whose prefetch downloaded generation G of c3 from bucket-a, then stopped. Its fake GCS and metadata server
// stay up (until the test ends) for the service restarted on its data root.
async function prefetchedThenStopped(t) {
  const first = await quickService({ gcs: true, shared, settings: { prefetchMs: 100 } });
  t.after(first.stop);
  const { c3 } = first.up.commits;
  const g = first.publish("bucket-a", c3, "bucket-g");
  first.writeIndex("bucket-a", [g]);
  const copy = path.join(first.settings.dataRoot, "bases", String(ID), c3);
  await waitFor("G's prefetch", () => fs.existsSync(path.join(copy, "base.json")));
  await first.service.stop();
  await sleep(300); // an index read of the stopped service's last prefetch ends
  return { first, g, c3 };
}

// The service restarted on the first one's data root, reading the same buckets.
async function restarted(t, first) {
  const q = await quickService({
    gcs: true,
    shared,
    settings: {
      dataRoot: first.settings.dataRoot,
      gcsEndpoint: first.settings.gcsEndpoint,
      metadataHost: first.settings.metadataHost,
      prefetchMs: 100,
    },
  });
  t.after(q.stop);
  return q;
}

// After the restart, the index withdraws G at its top level and holds no entry of G, only a replacement generation G2
// of the same commit: G's copy is removed, c3 is build-only, and a query at c3 is built, never answered from G2.
async function assertBuildOnly(q, first, c3) {
  await waitFor("the removal of G's copy", () =>
    q.lines().some((l) => l.event === "withdrawn" && l.state === "copy-removed" && l.commit === c3)
  );
  const { marks } = q.repoStatus();
  assert.ok(marks.buildOnly.includes(c3), `c3 is build-only: ${JSON.stringify(marks)}`);
  const r = await q.ask(c3);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  await waitFor(
    "a build Job or a ready tree of c3",
    () => q.kube.jobs.size > 0 || q.service.store.readReady(ID, c3)
  );
  assert.equal(q.service.store.readReady(ID, c3), null, "nothing is installed from G2");
  await q.upload(c3, "built-c3");
  const built = await q.until(c3);
  assert.deepEqual([built.body.source, built.body.stdout], ["build", "built-c3"]);
  assert.equal(
    first.gcs.requests.filter((r) => r.includes("codegraph.db.zst")).length,
    1,
    "the only database read is the first service's prefetch of G"
  );
}

test("a prefetched generation withdrawn after a restart, its entry gone, leaves its commit build-only: a replacement generation of it is not used", async (t) => {
  const { first, g, c3 } = await prefetchedThenStopped(t);
  const g2 = first.publish("bucket-a", c3, "bucket-g2");
  first.writeIndex("bucket-a", [g2], [g.generation]);
  const q = await restarted(t, first);
  await assertBuildOnly(q, first, c3);
});

test("with the marks file lost, the commit of a prefetched copy removed for its withdrawn generation is still build-only", async (t) => {
  const { first, g, c3 } = await prefetchedThenStopped(t);
  fs.rmSync(path.join(first.settings.dataRoot, "marks.json"));
  const g2 = first.publish("bucket-a", c3, "bucket-g2");
  first.writeIndex("bucket-a", [g2], [g.generation]);
  const q = await restarted(t, first);
  await assertBuildOnly(q, first, c3);
});
