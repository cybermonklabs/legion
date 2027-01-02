// The service end to end, a new default-branch head: while the new head builds, the default branch (by no ref and by
// its name) answers from the ready head before it, which the service saw as head within two full build times, and the
// answer names that commit; then it answers at the new head (spec v45 R35).
//
// The bound is two times c3's real build, some seconds, and this file's own steps between c3's last sight as head and
// the asks take longer than that on a loaded pod (at load 28-37 a 17.6 s build made a 35 s bound, and the asks came
// later). So the service's clock stands still from c3's last sight until both refs have answered, and then runs on
// from where it stopped: the answer depends on the bound, not on how fast this pod runs.
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { after, before, test } from "node:test";
import { promisify } from "node:util";
import { jobName } from "../src/kube.mjs";
import { GIT_ENV, git, write } from "./helpers.mjs";
import { assertCleanLogs, ID, LEGION, sleep, startService } from "./service-setup.mjs";

// The service's clock: the real one less the time it stood still (stoppedAt is set while it stands still).
const clock = { offset: 0, stoppedAt: null };
const serviceNow = () => clock.stoppedAt ?? Date.now() + clock.offset;
const stopClock = () => {
  clock.stoppedAt = serviceNow();
};
const startClock = () => {
  clock.offset = clock.stoppedAt - Date.now();
  clock.stoppedAt = null;
};

let s;
// c4, the next commit of main: committed and sent to the upstream (under a ref no request reads) while c3 builds, so
// that moving main to it later is one ref update.
let c4;
before(async () => {
  s = await startService({ deps: { now: serviceNow } });
  const gitAsync = (...args) =>
    promisify(execFile)("git", ["-C", s.up.work, ...args], { env: GIT_ENV });
  const committed = (async () => {
    write(s.up.work, {
      "src/d.ts": 'import { alpha } from "./a";\nexport const eta = () => alpha(2) + alpha(1);\n',
    });
    await gitAsync("add", "-A");
    await gitAsync("commit", "--quiet", "-m", "c4");
    await gitAsync("push", "--quiet", s.up.bare, "HEAD:refs/pending/c4");
    return (await gitAsync("rev-parse", "HEAD")).stdout.trim();
  })();
  await s.until({ repo: LEGION, argv: ["files"] }); // c3, the head, built, ready and seen as head
  c4 = await committed;
});
after(() => s.stop());

test("the default branch, by no ref and by its name, answers from the ready head before it while its new head builds, then at the new head (spec v45 R35)", async () => {
  const { c3 } = s.up.commits;
  stopClock(); // until both refs have answered
  try {
    // c3 is seen as head again just before main moves: the bound (two c3 build times) starts here.
    assert.equal((await s.query({ repo: LEGION, argv: ["files"] })).body.commit, c3);
    git(s.up.bare, "update-ref", "refs/heads/main", c4); // main moves to c4
    s.runJobs = false; // c4's build waits until both refs have asked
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
    startClock();
    const name = jobName(ID, c4);
    for (let i = 0; i < 100 && !s.kube.jobs.has(name); i++) await sleep(100);
    assert.ok(s.kube.jobs.has(name), "the service builds c4");
    assert.equal(await s.runJob(s.kube.jobs.get(name)), 0);
  } finally {
    if (clock.stoppedAt !== null) startClock();
    s.runJobs = true;
  }
  // c4 is ready once its Job has ended: the service installs the upload before it replies to it.
  const [exact, byName] = await Promise.all([
    s.until(
      { repo: LEGION, argv: ["callers", "alpha"] },
      (x) => x.status === 200 && x.body.commit === c4
    ),
    s.query({ repo: LEGION, ref: "main", argv: ["callers", "alpha"] }),
  ]);
  assert.equal(exact.body.requestedCommit, c4);
  assert.equal(byName.body.commit, c4);
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
