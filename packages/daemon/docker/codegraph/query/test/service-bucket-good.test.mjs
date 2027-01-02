// The service end to end with f1's bases in the buckets: a good base of exactly the commit is installed with no
// build, answers as a fresh full index of that commit, and names its object generation and digest; a refused base in
// the first bucket gives way to a good one in the second.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { bucketFixture, events, refusals } from "./service-bucket-setup.mjs";
import { ARGVS, answerOf, ID, LEGION } from "./service-setup.mjs";

let f;
before(async () => {
  f = await bucketFixture();
});
after(() => f.close());

test("a good base answers as a fresh index of its commit, with no Job, and names its object generation and digest", async () => {
  const entry = f.publish("good");
  const s = await f.serviceOf(["good"]);
  const { c3 } = s.up.commits;
  const answers = await s.untilAll({ repo: LEGION });
  ARGVS.forEach((argv, i) => {
    assert.equal(answers[i].body.commit, c3);
    assert.equal(answers[i].body.source, "bucket");
    assert.deepEqual(
      answerOf(answers[i].body),
      f.reference.get(JSON.stringify(argv)),
      `${argv.join(" ")}: the base's answer differs from a fresh index`
    );
  });
  assert.equal(s.kube.jobs.size, 0, "no build Job");
  const named = {
    objectGeneration: entry.database.objectGeneration,
    sha256: entry.database.sha256,
  };
  const ready = s.service.store.readReady(ID, c3);
  assert.equal(ready.source, "bucket");
  assert.deepEqual(
    { objectGeneration: ready.base.objectGeneration, sha256: ready.base.sha256 },
    named,
    "ready.json"
  );
  const tree = (await s.status()).repositories
    .find((r) => r.repo === LEGION)
    .trees.find((t) => t.commit === c3);
  assert.equal(tree.source, "bucket");
  assert.deepEqual(
    { objectGeneration: tree.base.objectGeneration, sha256: tree.base.sha256 },
    named,
    "/v1/status"
  );
  const line = events(s, "ready").find((l) => l.commit === c3);
  assert.deepEqual(
    { source: line.source, objectGeneration: line.objectGeneration, sha256: line.sha256 },
    { source: "bucket", ...named },
    "the ready log line"
  );
  assert.equal(f.objectReads(entry.database.object), 1, "the database was read once");
  assert.ok(
    f.gcs.requests.some((q) => q.includes(`generation=${entry.database.objectGeneration}`)),
    "at the entry's object generation"
  );
});

test("a refused base in the first bucket gives way to a good one in the second", async () => {
  f.publish("first-bad", { fault: "raw.sha256" });
  const good = f.publish("second-good");
  const s = await f.serviceOf(["first-bad", "second-good"]);
  const r = await s.until({ repo: LEGION, argv: ["files"] });
  assert.equal(r.body.source, "bucket");
  assert.deepEqual(answerOf(r.body), f.reference.get(JSON.stringify(["files"])));
  const ready = s.service.store.readReady(ID, s.up.commits.c3);
  assert.equal(ready.base.bucket, "second-good");
  assert.equal(ready.base.objectGeneration, good.database.objectGeneration);
  assert.deepEqual(refusals(s), [{ state: "refused", field: "raw.sha256" }]);
  assert.equal(s.kube.jobs.size, 0);
});

test("no token, query text, symbol, path or source appears in the services' logs", () => {
  f.assertCleanLogs();
});
