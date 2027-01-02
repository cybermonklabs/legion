// A build's checkout (a whole tree in staging/: 64,773 files for legion) is made when the build takes its slot, not
// when the preparation queues it, so the queue costs the data volume nothing however long it grows. The checkout still
// exists before the build's Job and its record in running-builds.json (a restart keeps it for the Job it takes back). A
// checkout that fails at the start fails that build alone, and the slot goes to the next queued build. The fetch and
// the commit check stay in the request: an unknown commit gets 404 and is never queued.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { GIT_ENV, tmpdir } from "./helpers.mjs";
import { askQueued, askStarted, end, pumpService, started } from "./pump-setup.mjs";
import { ID, quickService, sharedGitHub, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

// The entries of staging/ as "<repository ID>-<commit>", sorted.
const staged = (q) =>
  fs
    .readdirSync(q.service.store.dirs.staging)
    .map((n) => n.split(".")[0])
    .sort();

// A git for the service whose checkout step (git checkout --detach <commit>, run only by a build's checkout) fails
// for each commit fail(commit) listed; every other git call runs as usual.
function failingGit() {
  const dir = tmpdir("cgq-fail-git.");
  const list = path.join(dir, "fail-checkout");
  const wrapper = path.join(dir, "git");
  fs.writeFileSync(
    wrapper,
    `#!/bin/sh\ncase " $* " in *" checkout --quiet --detach "*) for c in $(cat '${list}' 2>/dev/null); do case " $* " in *" $c "*) exit 1 ;; esac; done ;; esac\nexec git "$@"\n`,
    { mode: 0o755 }
  );
  return { wrapper, fail: (commit) => fs.appendFileSync(list, `${commit}\n`) };
}

test("a queued build holds no checkout in staging/; the build that takes a freed slot makes its own", async (t) => {
  const q = await pumpService(t, shared, 1);
  const { c1, c2, feature, pr } = q.up.commits;
  await askStarted(q, c1, c1);
  for (const [ref, commit] of [
    [c2, c2],
    [feature, feature],
    ["pr:1", pr],
  ])
    await askQueued(q, ref, commit);
  assert.equal(q.service.status().builds.queued, 3);
  assert.deepEqual(staged(q), [`${ID}-${c1}`], "staging/ holds only the running build's checkout");

  // The pull request, asked for last, takes c1's slot and checks out at its start.
  end(q, c1);
  await waitFor("the pull request's build", () => started(q, pr));
  await waitFor("c1's checkout to go", () => staged(q).length === 1);
  assert.deepEqual(staged(q), [`${ID}-${pr}`]);
  const [dir] = fs.readdirSync(q.service.store.dirs.staging);
  const head = execFileSync(
    "git",
    ["-C", path.join(q.service.store.dirs.staging, dir, "legion"), "rev-parse", "HEAD"],
    { env: GIT_ENV }
  );
  assert.equal(head.toString("utf8").trim(), pr);
});

test("a checkout that fails at a build's start fails that build alone; the next queued build takes the slot", async (t) => {
  const git = failingGit();
  const q = await quickService({ shared, settings: { maxBuilds: 1, gitBinary: git.wrapper } });
  t.after(() => q.stop());
  const { c1, c2, feature } = q.up.commits;
  await askStarted(q, c1, c1);
  await askQueued(q, feature, feature);
  await askQueued(q, c2, c2); // asked for last: the first explicit build at the next free slot
  git.fail(c2);
  const mark = q.lines().length;
  end(q, c1);
  await waitFor("the freed slot's next build", () => started(q, feature) || started(q, c2));
  assert.ok(!started(q, c2), "c2's build got a Job although its checkout failed");
  await waitFor("feature's build", () => started(q, feature));
  const failed = q
    .lines()
    .slice(mark)
    .filter((l) => l.event === "build" && l.state === "failed")
    .map(({ commit, reason }) => ({ commit, reason }));
  assert.deepEqual(failed, [
    { commit: c1, reason: "job-failed" },
    { commit: c2, reason: "checkout-failed" },
  ]);
  assert.equal(q.service.status().builds.running, 1);
  assert.equal(q.service.status().builds.queued, 0);
  await waitFor("the failed checkouts to go", () => staged(q).length === 1);
  assert.deepEqual(staged(q), [`${ID}-${feature}`]);
});

test("an unknown commit gets 404 from its own request; nothing is queued or checked out", async (t) => {
  const q = await pumpService(t, shared, 1);
  const r = await q.ask("0123456789abcdef0123456789abcdef01234567");
  assert.equal(r.status, 404, JSON.stringify(r.body));
  assert.equal(r.body.reason, "the commit does not exist in the repository");
  assert.deepEqual(q.service.status().preparing, []);
  assert.equal(q.service.status().builds.queued, 0);
  assert.deepEqual(staged(q), []);
  assert.equal(q.kube.jobs.size, 0);
});

test("a started build's checkout is on disk before its Job's create request, and its record names that checkout", async (t) => {
  const q = await pumpService(t, shared, 1);
  const { c2 } = q.up.commits;
  const release = q.kube.holdCreates();
  const r = await q.ask(c2);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  await waitFor("the Job's create request", () =>
    q.kube.requests.some((x) => x.method === "POST" && x.path.endsWith("/jobs"))
  );
  const [dir, ...others] = fs.readdirSync(q.service.store.dirs.staging);
  assert.deepEqual(others, []);
  assert.ok(dir?.startsWith(`${ID}-${c2}.`), String(dir));
  const head = execFileSync(
    "git",
    ["-C", path.join(q.service.store.dirs.staging, dir, "legion"), "rev-parse", "HEAD"],
    { env: GIT_ENV }
  );
  assert.equal(head.toString("utf8").trim(), c2);
  release();
  const file = path.join(q.settings.dataRoot, "running-builds.json");
  const record = await waitFor("c2's record", () =>
    fs.existsSync(file)
      ? JSON.parse(fs.readFileSync(file, "utf8")).builds.find((b) => b.commit === c2)
      : null
  );
  assert.equal(record.staging, dir);
});
