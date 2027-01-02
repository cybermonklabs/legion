// The service end to end with f1's bases in the buckets: a base whose index entry has one faulty field is refused by
// that field's name alone, nothing is installed from it, and the commit is built instead.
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

test("no token, query text, symbol, path or source appears in the services' logs", () => {
  f.assertCleanLogs();
});
