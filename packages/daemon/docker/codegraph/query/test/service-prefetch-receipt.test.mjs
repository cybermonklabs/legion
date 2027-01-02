// The service end to end with f1's bases prefetched: a prefetched copy is used only while the entry the index holds now
// has the receipt the copy was downloaded under. A change to any field of the entry's manifest object (its name, object
// generation or size) sends the service down the cold path, which downloads and checks the entry in full, refuses it by
// the changed field, and builds the commit. A copy whose entry and manifest agree on a tree other than the commit's
// tree in Git is refused by tree. An entry whose commit is no commit ID is never prefetched.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, describe, test } from "node:test";
import { jobName } from "../src/kube.mjs";
import { bucketFixture, events, refusals, waitFor } from "./service-bucket-setup.mjs";
import { ID, LEGION } from "./service-setup.mjs";

// Each change of the manifest object's fields in the index entry, by the field the cold path refuses.
const CHANGES = {
  "manifest.objectGeneration": (m) => ({ ...m, objectGeneration: m.objectGeneration + 1000 }),
  "manifest.size": (m) => ({ ...m, size: m.size + 1 }),
  "manifest.object": (m) => ({
    ...m,
    object: m.object.replace(/manifest\.json$/, "manifest-2.json"),
  }),
};

let f;
before(async () => {
  f = await bucketFixture({ realBase: false });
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

// After the first query, the build Job of c3 or a tree of c3, whichever comes first.
async function builtOrInstalled(s) {
  const { c3 } = s.up.commits;
  await waitFor(
    () => s.kube.jobs.has(jobName(ID, c3)) || s.service.store.readReady(ID, c3),
    "a build Job or a ready tree of c3"
  );
  return c3;
}

describe("a prefetched copy whose index entry's manifest object changed after the prefetch", {
  concurrency: true,
}, () => {
  for (const [field, change] of Object.entries(CHANGES)) {
    test(`a changed ${field} is not answered from the copy: the entry is checked in full, refused by ${field}, and the commit is built`, async () => {
      const bucket = `receipt-${field}`;
      const entry = f.publish(bucket);
      const s = await prefetched(bucket);
      s.runJobs = false;
      f.writeIndex(bucket, [{ ...entry, manifest: change(entry.manifest) }]);
      const first = await s.query({ repo: LEGION, argv: ["files"] });
      assert.equal(first.status, 202, JSON.stringify(first.body));
      const c3 = await builtOrInstalled(s);
      assert.equal(
        s.service.store.readReady(ID, c3),
        null,
        "nothing is installed from the prefetched copy"
      );
      assert.deepEqual(
        refusals(s),
        [{ state: "refused", field }],
        "the cold path refused the field"
      );
      assert.ok(s.kube.jobs.has(jobName(ID, c3)), "the commit is built");
    });
  }
});

test("an entry whose commit is no 40-hex commit ID is never prefetched: the newest usable entry before it is", async () => {
  const bucket = "receipt-bad-commit";
  const good = f.publish(bucket);
  const bad = f.publish(bucket, { commit: "../../trees" }); // a directory outside bases/, as a path
  f.writeIndex(bucket, [good, bad]);
  const s = await prefetched(bucket);
  const { c3 } = s.up.commits;
  assert.deepEqual(
    events(s, "prefetch").map((l) => [l.state, l.commit]),
    [["downloaded", c3]],
    "the entry of c3 is prefetched, the other one is not"
  );
  assert.ok(!fs.existsSync(path.join(s.dataRoot, "trees", "base.json")), "trees/ holds no copy");
  assert.deepEqual(fs.readdirSync(path.join(s.dataRoot, "bases", String(ID))), [c3]);
});

test("a prefetched copy whose entry and manifest agree on a tree other than the commit's tree in Git is refused by tree; the commit is built", async () => {
  const bucket = "receipt-wrong-tree";
  f.publish(bucket, { tree: "d".repeat(40) });
  const s = await prefetched(bucket);
  s.runJobs = false;
  const first = await s.query({ repo: LEGION, argv: ["files"] });
  assert.equal(first.status, 202, JSON.stringify(first.body));
  const c3 = await builtOrInstalled(s);
  assert.equal(s.service.store.readReady(ID, c3), null, "nothing is installed from the copy");
  assert.deepEqual(refusals(s), [{ state: "refused", field: "tree" }]);
  assert.ok(s.kube.jobs.has(jobName(ID, c3)), "the commit is built");
});

test("no token, query text, symbol, path or source appears in the services' logs", () => {
  f.assertCleanLogs();
});
