// c-r20 on the service (R20, f3's contract): a generation is withdrawn when either bucket's index of its chain lists it
// in `withdrawn` or marks its entry `withdrawn: true`; the union counts, and a mark once read stays. The service reads
// both indexes every 30 minutes, and before an answer from a bucket base when its last read of the chain is over an
// hour old, and again before it releases the answer. A tree installed from a withdrawn generation stops answering at
// once; the service builds that commit itself (or replies preparing), and never chooses the generation again.
// This file: the checks on the answer path (W1-W3); withdraw-reads.test.mjs holds the background reads.
import assert from "node:assert/strict";
import fs from "node:fs";
import { after, before, test } from "node:test";
import { quickService, sharedGitHub, waitFor } from "./quick-service.mjs";

const HOUR = 3_600_000;

let shared; // one upstream and fake GitHub for the file's services
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

test("a withdrawal listed only in the other bucket's index stops the default head's bucket tree; the service builds the commit itself", async (t) => {
  const q = await quickService({ gcs: true, shared });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  q.setMain(c3); // the shared upstream's main may have moved
  const g1 = q.publish("bucket-a", c3, "bucket-g1");
  const g1b = q.publish("bucket-b", c3, "bucket-g1b");
  q.writeIndex("bucket-a", [g1]);
  q.writeIndex("bucket-b", [g1b]);
  let r = await q.until("");
  assert.deepEqual([r.body.commit, r.body.source, r.body.stdout], [c3, "bucket", "bucket-g1"]);

  q.writeIndex("bucket-b", [g1b], [g1.generation]); // bucket-b lists G1 (which it does not hold) as withdrawn
  q.clock.offset += HOUR + 60_000; // the chain's last read is now over an hour old: the next answer reads both first
  r = await q.ask("");
  assert.equal(r.status, 202, JSON.stringify(r.body));
  assert.deepEqual([r.body.state, r.body.requestedCommit], ["preparing", c3]);
  const lines = q.lines();
  assert.ok(
    lines.some(
      (l) =>
        l.event === "withdrawn" &&
        l.state === "seen" &&
        l.generation === g1.generation &&
        l.field === "withdrawn" &&
        l.bucket === "bucket-b"
    ),
    "the withdrawal is logged with the generation, the field and the bucket"
  );
  assert.ok(
    lines.some(
      (l) =>
        l.event === "withdrawn" &&
        l.state === "tree-removed" &&
        l.commit === c3 &&
        l.generation === g1.generation
    )
  );
  assert.ok(!q.repoStatus().commits.includes(c3), "the withdrawn tree is not listed as ready");
  assert.ok(!JSON.stringify(lines).includes("bucket-g1"), "no content in the log");

  await q.job(c3); // the commit is built, not taken from bucket-b's other generation of it
  await q.upload(c3, "built-c3");
  r = await q.until("");
  assert.deepEqual([r.body.commit, r.body.source, r.body.stdout], [c3, "build", "built-c3"]);
});

test("an entry marked withdrawn counts; the mark stays after the index drops it, so the generation is never chosen again", async (t) => {
  const q = await quickService({ gcs: true, shared });
  t.after(q.stop);
  const { c2 } = q.up.commits;
  const g2 = q.publish("bucket-a", c2, "bucket-g2");
  q.writeIndex("bucket-a", [g2]);
  let r = await q.until(c2);
  assert.deepEqual([r.body.commit, r.body.source, r.body.stdout], [c2, "bucket", "bucket-g2"]);

  q.writeIndex("bucket-a", [{ ...g2, withdrawn: true }]);
  q.clock.offset += HOUR + 60_000;
  r = await q.ask(c2);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  assert.ok(
    q
      .lines()
      .some(
        (l) =>
          l.event === "withdrawn" &&
          l.state === "seen" &&
          l.generation === g2.generation &&
          l.field === "entries.withdrawn"
      )
  );

  // The index is rewritten without the mark (a stale copy, say) and read again; the build fails, so the service must
  // choose again for c2: it builds, and never takes G2.
  q.writeIndex("bucket-a", [g2]);
  q.clock.offset += HOUR + 60_000;
  const job = await q.job(c2);
  q.kube.setStatus(job.metadata.name, { conditions: [{ type: "Failed", status: "True" }] });
  await waitFor("the failed build", () =>
    q.lines().some((l) => l.event === "build" && l.state === "failed" && l.commit === c2)
  );
  q.kube.jobs.delete(job.metadata.name);
  r = await q.ask(c2);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  await q.job(c2);
  assert.ok(!q.repoStatus().commits.includes(c2));
  assert.ok(
    q
      .lines()
      .some(
        (l) =>
          l.event === "bucket" &&
          l.state === "withdrawn" &&
          l.commit === c2 &&
          l.generation === g2.generation
      )
  );
});

test("an answer whose generation is withdrawn while it runs is not released", async (t) => {
  const q = await quickService({ gcs: true, shared });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  const g3 = q.publish("bucket-a", c3, "bucket-g3");
  q.writeIndex("bucket-a", [g3]);
  assert.equal((await q.until(c3)).body.stdout, "bucket-g3");

  fs.writeFileSync(q.gate.armed, "");
  const pending = q.ask(c3);
  await waitFor("the run", () => fs.existsSync(q.gate.waiting));
  q.writeIndex("bucket-a", [g3], [g3.generation]);
  q.clock.offset += HOUR + 60_000; // the read before the run is now over an hour old: the check before release reads
  fs.writeFileSync(q.gate.go, "");
  const r = await pending;
  fs.rmSync(q.gate.armed);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  assert.ok(
    q.lines().some((l) => l.event === "query" && l.status === 202 && l.reason === "base-withdrawn")
  );
});
