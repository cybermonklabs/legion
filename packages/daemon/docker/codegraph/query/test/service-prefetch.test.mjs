// The service end to end with f1's bases in the buckets, prefetched: the first prefetch runs at the start and downloads
// the newest base; a query uses that copy only while the index still holds the entry it matched.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { jobName } from "../src/kube.mjs";
import { bucketFixture, events, refusals, waitFor } from "./service-bucket-setup.mjs";
import { answerOf, ID, LEGION } from "./service-setup.mjs";

let f;
before(async () => {
  f = await bucketFixture();
});
after(() => f.close());

// A service whose first prefetch (at its start) has downloaded the bucket's base.
async function prefetched(bucket) {
  const s = await f.serviceOf([bucket], { prefetchMs: 60_000 });
  await waitFor(
    () => events(s, "prefetch").some((l) => l.state === "downloaded"),
    `${bucket}: the prefetch`
  );
  return s;
}

test("a prefetched base is used while its index entry is unchanged: no second download", async () => {
  const entry = f.publish("prefetch-used");
  const s = await prefetched("prefetch-used");
  assert.equal(f.objectReads(entry.database.object), 1, "the prefetch read the database once");
  const r = await s.until({ repo: LEGION, argv: ["files"] });
  assert.equal(r.body.source, "bucket");
  assert.deepEqual(answerOf(r.body), f.reference.get(JSON.stringify(["files"])));
  assert.equal(f.objectReads(entry.database.object), 1, "the query used the prefetched copy");
  assert.equal(s.service.store.readReady(ID, s.up.commits.c3).base.generation, entry.generation);
});

test("a prefetched base whose entry the index replaced is not used: the new entry's database is read and installed", async () => {
  const old = f.publish("prefetch-replaced");
  const s = await prefetched("prefetch-replaced");
  const replacement = f.publish("prefetch-replaced"); // another generation of the same commit
  const r = await s.until({ repo: LEGION, argv: ["files"] });
  assert.equal(r.body.source, "bucket");
  assert.equal(
    f.objectReads(replacement.database.object),
    1,
    "the replacement's database was read"
  );
  assert.equal(
    f.objectReads(old.database.object),
    1,
    "the old generation was read only by the prefetch"
  );
  assert.equal(
    s.service.store.readReady(ID, s.up.commits.c3).base.generation,
    replacement.generation
  );
});

test("a prefetched base whose entry now names another raw digest is refused by that field; the commit is built", async () => {
  const entry = f.publish("prefetch-changed");
  const s = await prefetched("prefetch-changed");
  s.runJobs = false;
  f.writeIndex("prefetch-changed", [{ ...entry, raw: { ...entry.raw, sha256: "f".repeat(64) } }]);
  const first = await s.query({ repo: LEGION, argv: ["files"] });
  assert.equal(first.status, 202, JSON.stringify(first.body));
  const { c3 } = s.up.commits;
  await waitFor(() => s.kube.jobs.has(jobName(ID, c3)), "a build Job");
  assert.deepEqual(refusals(s), [{ state: "refused", field: "raw.sha256" }]);
  assert.equal(s.service.store.readReady(ID, c3), null);
});

test("no token, query text, symbol, path or source appears in the services' logs", () => {
  f.assertCleanLogs();
});
