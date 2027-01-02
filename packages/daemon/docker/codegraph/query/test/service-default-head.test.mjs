// The service end to end, a new default-branch head: while the new head builds, the default branch (by no ref and by
// its name) answers from the ready head before it, which the service saw as head within two full build times, and the
// answer names that commit; then it answers at the new head (spec v45 R35).
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { jobName } from "../src/kube.mjs";
import { pushCommit } from "./helpers.mjs";
import { assertCleanLogs, ID, LEGION, sleep, startService } from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
  await s.until({ repo: LEGION, argv: ["files"] }); // c3, the head, built, ready and seen as head
});
after(() => s.stop());

test("the default branch, by no ref and by its name, answers from the ready head before it while its new head builds, then at the new head (spec v45 R35)", async () => {
  const { c3 } = s.up.commits;
  // c3 is seen as head again just before main moves: the bound (two c3 build times, some seconds) starts here.
  assert.equal((await s.query({ repo: LEGION, argv: ["files"] })).body.commit, c3);
  const c4 = pushCommit(
    s.up,
    { "src/d.ts": 'import { alpha } from "./a";\nexport const eta = () => alpha(2) + alpha(1);\n' },
    "c4"
  );
  s.runJobs = false; // c4's build waits until both refs have asked
  try {
    for (const ref of [undefined, "main"]) {
      const r = await s.query({ repo: LEGION, ref, argv: ["callers", "beta", "--limit", "20"] });
      const bound = (await s.status()).repositories.find(
        (x) => x.repositoryId === ID
      ).defaultBranch;
      assert.equal(r.status, 200, `${ref}: ${JSON.stringify(r.body)} ${JSON.stringify(bound)}`);
      assert.deepEqual([r.body.ref, r.body.commit, r.body.requestedCommit], [ref ?? "", c3, c4]);
      assert.equal(
        bound.longestFullBuildSource,
        "recorded",
        "c3's build is the recorded full build time"
      );
    }
    const name = jobName(ID, c4);
    for (let i = 0; i < 100 && !s.kube.jobs.has(name); i++) await sleep(100);
    assert.ok(s.kube.jobs.has(name), "the service builds c4");
    assert.equal(await s.runJob(s.kube.jobs.get(name)), 0);
  } finally {
    s.runJobs = true;
  }
  const exact = await s.until(
    { repo: LEGION, argv: ["callers", "alpha"] },
    (x) => x.status === 200 && x.body.commit === c4
  );
  assert.equal(exact.body.requestedCommit, c4);
  assert.equal(
    (await s.query({ repo: LEGION, ref: "main", argv: ["callers", "alpha"] })).body.commit,
    c4
  );
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
