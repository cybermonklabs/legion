// c-r20 on the service (R20, f3's contract): a generation is withdrawn when either bucket's index of its chain lists it
// in `withdrawn` or marks its entry `withdrawn: true`; the union counts, and a mark once read stays. The service reads
// both indexes every 30 minutes, and before an answer from a bucket base when its last read of the chain is over an
// hour old, and again before it releases the answer. A tree installed from a withdrawn generation stops answering at
// once; the service builds that commit itself (or replies preparing), and never chooses the generation again.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { ID, quickService, sleep } from "./quick-service.mjs";

const HOUR = 3_600_000;

async function waitFor(what, fn, timeoutMs = 10_000) {
  const started = Date.now();
  for (;;) {
    const value = fn();
    if (value) return value;
    if (Date.now() - started > timeoutMs) throw new Error(`timed out waiting for ${what}`);
    await sleep(50);
  }
}

test("a withdrawal listed only in the other bucket's index stops the default head's bucket tree; the service builds the commit itself", async (t) => {
  const q = await quickService({ gcs: true });
  t.after(q.stop);
  const { c3 } = q.up.commits;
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
    lines.some((l) => l.event === "withdrawn" && l.state === "seen" && l.generation === g1.generation && l.field === "withdrawn" && l.bucket === "bucket-b"),
    "the withdrawal is logged with the generation, the field and the bucket",
  );
  assert.ok(lines.some((l) => l.event === "withdrawn" && l.state === "tree-removed" && l.commit === c3 && l.generation === g1.generation));
  assert.ok(!q.repoStatus().commits.includes(c3), "the withdrawn tree is not listed as ready");
  assert.ok(!JSON.stringify(lines).includes("bucket-g1"), "no content in the log");

  await q.job(c3); // the commit is built, not taken from bucket-b's other generation of it
  await q.upload(c3, "built-c3");
  r = await q.until("");
  assert.deepEqual([r.body.commit, r.body.source, r.body.stdout], [c3, "build", "built-c3"]);
});

test("an entry marked withdrawn counts; the mark stays after the index drops it, so the generation is never chosen again", async (t) => {
  const q = await quickService({ gcs: true });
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
  assert.ok(q.lines().some((l) => l.event === "withdrawn" && l.state === "seen" && l.generation === g2.generation && l.field === "entries.withdrawn"));

  // The index is rewritten without the mark (a stale copy, say) and read again; the build fails, so the service must
  // choose again for c2: it builds, and never takes G2.
  q.writeIndex("bucket-a", [g2]);
  q.clock.offset += HOUR + 60_000;
  const job = await q.job(c2);
  q.kube.setStatus(job.metadata.name, { conditions: [{ type: "Failed", status: "True" }] });
  await waitFor("the failed build", () => q.lines().some((l) => l.event === "build" && l.state === "failed" && l.commit === c2));
  q.kube.jobs.delete(job.metadata.name);
  r = await q.ask(c2);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  await q.job(c2);
  assert.ok(!q.repoStatus().commits.includes(c2));
  assert.ok(q.lines().some((l) => l.event === "bucket" && l.state === "withdrawn" && l.commit === c2 && l.generation === g2.generation));
});

test("an answer whose generation is withdrawn while it runs is not released", async (t) => {
  const q = await quickService({ gcs: true });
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
  assert.ok(q.lines().some((l) => l.event === "query" && l.status === 202 && l.reason === "base-withdrawn"));
});

test("with no query, the 30-minute read removes a tree of a withdrawn generation at once", async (t) => {
  const q = await quickService({ gcs: true, settings: { marksMs: 100 } });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  const g1 = q.publish("bucket-a", c3, "bucket-g1");
  q.writeIndex("bucket-a", [g1]);
  assert.equal((await q.until(c3)).body.source, "bucket");
  q.writeIndex("bucket-b", [], [g1.generation]);
  await waitFor("the tree's removal", () => !q.repoStatus().commits.includes(c3));
  const lines = q.lines();
  assert.ok(lines.some((l) => l.event === "marks" && l.state === "read" && l.bucket === "bucket-b" && l.repositoryId === ID));
  assert.ok(lines.some((l) => l.event === "withdrawn" && l.state === "tree-removed" && l.commit === c3));
  const marks = q.repoStatus().marks;
  assert.ok(marks.withdrawn.includes(g1.generation), JSON.stringify(marks));
  assert.ok(["bucket-a", "bucket-b"].every((b) => !Number.isNaN(Date.parse(marks.readAt[b]))), JSON.stringify(marks));
});

test("prefetch skips a generation withdrawn in the other bucket, and removes a prefetched copy once its generation is withdrawn", async (t) => {
  const q = await quickService({ gcs: true, settings: { prefetchMs: 100, marksMs: 100 } });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  const g5 = q.publish("bucket-a", c3, "bucket-g5");
  q.writeIndex("bucket-b", [], [g5.generation]);
  q.writeIndex("bucket-a", [g5]);
  const bases = path.join(q.settings.dataRoot, "bases", String(ID));
  await waitFor("two marks reads", () => q.lines().filter((l) => l.event === "marks" && l.state === "read").length >= 4);
  await sleep(500);
  assert.ok(!fs.existsSync(path.join(bases, c3)), "G5 is not downloaded");
  assert.ok(!q.lines().some((l) => l.event === "prefetch" && l.commit === c3));

  const g6 = q.publish("bucket-a", c2, "bucket-g6");
  q.writeIndex("bucket-a", [g5, g6]);
  await waitFor("G6's prefetch", () => fs.existsSync(path.join(bases, c2, "base.json")));
  q.writeIndex("bucket-b", [], [g5.generation, g6.generation]);
  await waitFor("the copy's removal", () => !fs.existsSync(path.join(bases, c2)));
  assert.ok(q.lines().some((l) => l.event === "withdrawn" && l.state === "copy-removed" && l.commit === c2 && l.generation === g6.generation));
});
