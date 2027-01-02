// c-r20 across an upgrade (review finding F04). The first start of this version removes trees an earlier version
// installed (their ready records lack this version's format, F02), and an earlier version kept no other record of the
// commit a bucket tree's generation named. So before it removes such a tree, the service keeps that link in its marks:
// after an upgrade where the index has dropped the withdrawn generation's entry and kept its mark, the commit is still
// build-only, and a replacement generation of the same commit is not used.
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

test("a tree an earlier version installed from a generation withdrawn at the upgrade, its entry gone, leaves its commit build-only", async (t) => {
  const first = await quickService({ gcs: true, shared });
  t.after(first.stop);
  const { c3 } = first.up.commits;
  const g = first.publish("bucket-a", c3, "bucket-g");
  first.writeIndex("bucket-a", [g]);
  const answered = await first.until(c3);
  assert.deepEqual([answered.body.source, answered.body.stdout], ["bucket", "bucket-g"]);
  await first.service.stop();
  await sleep(300); // an index read of the stopped service ends

  // What an earlier version left on the data root: the tree's ready record without this version's format, and no
  // marks file or prefetched copy that names G's commit.
  const root = first.settings.dataRoot;
  const readyFile = path.join(first.service.store.treeBase(ID, c3), "ready.json");
  const ready = JSON.parse(fs.readFileSync(readyFile, "utf8"));
  assert.equal(ready.base?.generation, g.generation, "the tree was installed from G");
  delete ready.format;
  fs.writeFileSync(readyFile, JSON.stringify(ready));
  fs.rmSync(path.join(root, "marks.json"), { force: true });
  fs.rmSync(path.join(root, "bases"), { recursive: true, force: true });

  // At the upgrade the index withdraws G at its top level and holds only a replacement generation G2 of the same commit.
  const g2 = first.publish("bucket-a", c3, "bucket-g2");
  first.writeIndex("bucket-a", [g2], [g.generation]);
  const q = await quickService({
    gcs: true,
    shared,
    settings: {
      dataRoot: root,
      gcsEndpoint: first.settings.gcsEndpoint,
      metadataHost: first.settings.metadataHost,
      prefetchMs: 100,
    },
  });
  t.after(q.stop);
  await waitFor("the read of G's withdrawal", () =>
    q.repoStatus().marks.withdrawn.includes(g.generation)
  );
  const { marks } = q.repoStatus();
  assert.ok(marks.buildOnly.includes(c3), `c3 is build-only: ${JSON.stringify(marks)}`);
  assert.equal(q.service.store.readReady(ID, c3), null, "the earlier version's tree is not ready");
  const r = await q.ask(c3);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  await waitFor(
    "a build Job or a ready tree of c3",
    () => q.kube.jobs.size > 0 || q.service.store.readReady(ID, c3)
  );
  assert.equal(q.service.store.readReady(ID, c3), null, "nothing is installed from G2");
  assert.equal(
    first.gcs.requests.filter((req) => req.includes("codegraph.db.zst")).length,
    1,
    "the only database read is the first service's download of G"
  );
});
