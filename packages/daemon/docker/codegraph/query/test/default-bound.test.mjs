// Spec v45 R35 on the default branch (ref "" or the default branch's name): the answer comes from the head when its
// tree is ready, else from the newest ready ancestor of the head, but only when that ancestor was seen as the default
// branch's head no more than two full build times before the request; otherwise 202 preparing. A full build time is the
// longest build Job of the repository the service has recorded, or CODEGRAPH_QUERY_INITIAL_BUILD_S (900) before any.
// Another branch's head, a pull request head and a commit answer only at the head (HostedLead, v45 R35).
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { pushCommit } from "./helpers.mjs";
import { ID, quickService, sharedGitHub } from "./quick-service.mjs";

let shared; // one upstream and fake GitHub for the file's services
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

test("CODEGRAPH_QUERY_INITIAL_BUILD_S sets the full build time used before any build is recorded (default 900 s)", () => {
  assert.equal(loadSettings({}).initialBuildSeconds, 900);
  assert.equal(loadSettings({ CODEGRAPH_QUERY_INITIAL_BUILD_S: "1200" }).initialBuildSeconds, 1200);
});

test("the default branch answers from its newest ready ancestor within two full build times of its last sight as head, then from the recorded build time", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  q.install(c2, "tree-c2");
  let r = await q.ask("");
  assert.equal(r.status, 200, JSON.stringify(r.body));
  assert.deepEqual([r.body.commit, r.body.requestedCommit, r.body.stdout], [c2, c2, "tree-c2"]);

  // main moves to c3, which is not ready: c2 answers and the answer names it, for "" and for "main".
  q.setMain(c3);
  q.clock.offset += 1_000_000;
  for (const ref of ["", "main"]) {
    r = await q.ask(ref);
    assert.equal(r.status, 200, `${ref}: ${JSON.stringify(r.body)}`);
    assert.deepEqual(
      [r.body.ref, r.body.commit, r.body.requestedCommit, r.body.stdout],
      [ref, c2, c3, "tree-c2"]
    );
  }
  let d = q.repoStatus().defaultBranch;
  assert.deepEqual(
    [d.longestFullBuildMs, d.longestFullBuildSource, d.boundMs],
    [900_000, "initial", 1_800_000]
  );
  assert.deepEqual(d.fullBuilds, []);
  assert.deepEqual(
    d.heads.map((h) => h.commit),
    [c2, c3]
  );
  assert.ok(
    d.heads.every(
      (h) => !Number.isNaN(Date.parse(h.firstSeenAt)) && !Number.isNaN(Date.parse(h.seenAt))
    )
  );

  // c2 was last seen as head more than 2 x 900 s ago: preparing. (c3's build Job starts before the clock moves.)
  await q.job(c3);
  q.clock.offset += 800_001;
  r = await q.ask("");
  assert.equal(r.status, 202, JSON.stringify(r.body));
  assert.deepEqual([r.body.state, r.body.requestedCommit], ["preparing", c3]);

  // c3's build Job (created at the first request at c3) uploads now, about 800 s later: that is the full build time.
  await q.upload(c3, "built-c3");
  r = await q.ask("");
  assert.deepEqual([r.status, r.body.commit, r.body.stdout], [200, c3, "built-c3"]);
  d = q.repoStatus().defaultBranch;
  const longest = d.longestFullBuildMs;
  assert.ok(longest >= 800_001 && longest < 850_000, String(longest));
  assert.deepEqual([d.longestFullBuildSource, d.boundMs], ["recorded", 2 * longest]);
  assert.deepEqual(
    d.fullBuilds.map((b) => [b.commit, b.ms]),
    [[c3, longest]]
  );
  const built = q.lines().filter((l) => l.event === "build" && l.state === "built");
  assert.deepEqual(
    built.map((l) => [l.repositoryId, l.commit, l.ms]),
    [[ID, c3, longest]],
    "the log names each full build's duration"
  );

  // c4 on main: c3 answers within 2 x the recorded build, and not past it, though 2 x 900 s would still allow it.
  const c4 = pushCommit(q.up, { "src/d.ts": "export const d = () => 4;\n" }, "c4");
  r = await q.ask("");
  assert.deepEqual([r.status, r.body.commit, r.body.requestedCommit], [200, c3, c4]);
  q.clock.offset += 2 * longest + 1;
  r = await q.ask("");
  assert.deepEqual([r.status, r.body.requestedCommit], [202, c4], JSON.stringify(r.body));
});

test("the bound runs from the last request that saw the ancestor as head, not the first", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  q.install(c2, "tree-c2");
  assert.equal((await q.ask("")).body.commit, c2);
  q.clock.offset += 1_000_000;
  assert.equal((await q.ask("")).body.commit, c2, "c2 is still the head");
  q.setMain(c3);
  q.clock.offset += 1_500_000; // 2,500 s after c2 was first seen as head, 1,500 s after it was last seen
  const r = await q.ask("");
  assert.deepEqual(
    [r.status, r.body.commit, r.body.requestedCommit],
    [200, c2, c3],
    JSON.stringify(r.body)
  );
  const seen = q.repoStatus().defaultBranch.heads.find((h) => h.commit === c2);
  assert.equal(
    Date.parse(seen.seenAt) - Date.parse(seen.firstSeenAt) >= 1_000_000,
    true,
    JSON.stringify(seen)
  );
});
