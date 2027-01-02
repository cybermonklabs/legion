// c-r20 on the service (R20, f3's contract): a generation is withdrawn when either bucket's index of its chain lists it
// in `withdrawn` or marks its entry `withdrawn: true`; the union counts, and a mark once read stays. The service reads
// both indexes every 30 minutes, and before an answer from a bucket base when its last read of the chain is over an
// hour old, and again before it releases the answer. A tree installed from a withdrawn generation stops answering at
// once; the service builds that commit itself (or replies preparing), and never chooses the generation again.
// This file: the background reads (W4-W5); withdraw-answer.test.mjs holds the answer path.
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

test("with no query, the 30-minute read removes a tree of a withdrawn generation at once", async (t) => {
  const q = await quickService({ gcs: true, shared, settings: { marksMs: 100 } });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  const g1 = q.publish("bucket-a", c3, "bucket-g1");
  q.writeIndex("bucket-a", [g1]);
  assert.equal((await q.until(c3)).body.source, "bucket");
  q.writeIndex("bucket-b", [], [g1.generation]);
  await waitFor("the tree's removal", () => !q.repoStatus().commits.includes(c3));
  const lines = q.lines();
  assert.ok(
    lines.some(
      (l) =>
        l.event === "marks" &&
        l.state === "read" &&
        l.bucket === "bucket-b" &&
        l.repositoryId === ID
    )
  );
  assert.ok(
    lines.some((l) => l.event === "withdrawn" && l.state === "tree-removed" && l.commit === c3)
  );
  const marks = q.repoStatus().marks;
  assert.ok(marks.withdrawn.includes(g1.generation), JSON.stringify(marks));
  assert.ok(
    ["bucket-a", "bucket-b"].every((b) => !Number.isNaN(Date.parse(marks.readAt[b]))),
    JSON.stringify(marks)
  );
});

test("prefetch skips a generation withdrawn in the other bucket, and removes a prefetched copy once its generation is withdrawn", async (t) => {
  const q = await quickService({ gcs: true, shared, settings: { prefetchMs: 100, marksMs: 100 } });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  const g5 = q.publish("bucket-a", c3, "bucket-g5");
  q.writeIndex("bucket-b", [], [g5.generation]);
  q.writeIndex("bucket-a", [g5]);
  const bases = path.join(q.settings.dataRoot, "bases", String(ID));
  await waitFor(
    "two marks reads",
    () => q.lines().filter((l) => l.event === "marks" && l.state === "read").length >= 4
  );
  await sleep(500);
  assert.ok(!fs.existsSync(path.join(bases, c3)), "G5 is not downloaded");
  assert.ok(!q.lines().some((l) => l.event === "prefetch" && l.commit === c3));

  const g6 = q.publish("bucket-a", c2, "bucket-g6");
  q.writeIndex("bucket-a", [g5, g6]);
  await waitFor("G6's prefetch", () => fs.existsSync(path.join(bases, c2, "base.json")));
  q.writeIndex("bucket-b", [], [g5.generation, g6.generation]);
  await waitFor("the copy's removal", () => !fs.existsSync(path.join(bases, c2)));
  assert.ok(
    q
      .lines()
      .some(
        (l) =>
          l.event === "withdrawn" &&
          l.state === "copy-removed" &&
          l.commit === c2 &&
          l.generation === g6.generation
      )
  );
});
