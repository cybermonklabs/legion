// The service end to end with f1's bases in the buckets: a base whose index entry has one faulty field, or whose entry
// and manifest agree on a tree other than the commit's tree in Git or on another repository, is refused by that field's
// name alone, nothing is installed from it, and the commit is built instead.
import assert from "node:assert/strict";
import { after, before, describe, test } from "node:test";
import { jobName } from "../src/kube.mjs";
import { bucketFixture, refusals, waitFor } from "./service-bucket-setup.mjs";
import { ID, LEGION } from "./service-setup.mjs";

const FAULTS = [
  "database.objectGeneration",
  "database.size",
  "database.sha256",
  "raw.size",
  "raw.sha256",
  "manifest.sha256",
];

// Bases whose entry and manifest agree with each other, and so pass every object check, but name something other than
// the request: the field each is refused by, and the options of f.publish that make it.
const IDENTITIES = {
  tree: { tree: "d".repeat(40) }, // not c3's tree in Git
  repositoryId: { repositoryId: 1418087578 }, // objects of another repository's chain, listed in legion's index
};

let f;
before(async () => {
  f = await bucketFixture({ realBase: false });
});
after(() => f.close());

// One service per fault, all at once.
describe("each faulty field of a base's entry", { concurrency: true }, () => {
  for (const fault of FAULTS) {
    test(`a base whose entry's ${fault} is wrong is refused by that field's name, and the commit is built instead`, async () => {
      const bucket = `fault-${fault}`;
      f.publish(bucket, { fault });
      const s = await f.serviceOf([bucket]);
      s.runJobs = false;
      const r = await s.query({ repo: LEGION, argv: ["files"] });
      assert.equal(r.status, 202, JSON.stringify(r.body));
      const { c3 } = s.up.commits;
      await waitFor(() => s.kube.jobs.has(jobName(ID, c3)), "a build Job");
      assert.deepEqual(
        refusals(s),
        [{ state: "refused", field: fault }],
        "the refusal names the field"
      );
      assert.equal(
        s.service.store.readReady(ID, c3),
        null,
        "nothing installed from the refused base"
      );
    });
  }
});

describe("a base whose entry and manifest agree on something other than the request", {
  concurrency: true,
}, () => {
  for (const [field, options] of Object.entries(IDENTITIES)) {
    test(`a base whose documents agree on another ${field} is refused by ${field}, and the commit is built instead`, async () => {
      const bucket = `identity-${field}`;
      f.publish(bucket, options);
      const s = await f.serviceOf([bucket]);
      s.runJobs = false;
      const r = await s.query({ repo: LEGION, argv: ["files"] });
      assert.equal(r.status, 202, JSON.stringify(r.body));
      const { c3 } = s.up.commits;
      await waitFor(
        () => s.kube.jobs.has(jobName(ID, c3)) || s.service.store.readReady(ID, c3),
        "a build Job or a ready tree"
      );
      assert.equal(s.service.store.readReady(ID, c3), null, "nothing installed from the base");
      assert.deepEqual(refusals(s), [{ state: "refused", field }], "the refusal names the field");
      assert.ok(s.kube.jobs.has(jobName(ID, c3)), "the commit is built");
    });
  }
});

test("no token, query text, symbol, path or source appears in the services' logs", () => {
  f.assertCleanLogs();
});
