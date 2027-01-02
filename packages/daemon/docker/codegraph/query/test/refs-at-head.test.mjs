// Spec v45 R35 (HostedLead): only the default branch answers from a ready ancestor, the newest one, and only when the
// service saw it as the default head within two full build times. Another branch's head, a pull request head and a
// commit answer only at the head.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { quickService, sharedGitHub } from "./quick-service.mjs";

let shared; // one upstream and fake GitHub for the file's services
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

test("a ready ancestor never seen as the default head does not answer the default branch", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  const { c1, c2 } = q.up.commits;
  q.setMain(c2);
  q.install(c1, "tree-c1");
  const r = await q.ask("");
  assert.deepEqual([r.status, r.body.requestedCommit], [202, c2], JSON.stringify(r.body));
});

test("the default branch answers only from the newest ready ancestor: an older one within the bound does not stand in", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  const { c1, c2, c3 } = q.up.commits;
  q.setMain(c1);
  q.install(c1, "tree-c1");
  assert.equal((await q.ask("")).body.commit, c1);
  q.install(c2, "tree-c2"); // ready (asked by SHA, say), never seen as head
  q.setMain(c3);
  const r = await q.ask("");
  assert.deepEqual([r.status, r.body.requestedCommit], [202, c3], JSON.stringify(r.body));
});

test("another branch, a pull request head and a commit answer only at the head, with an ancestor ready and seen as default head", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  const { c1, c2, pr, feature } = q.up.commits;
  q.setMain(c1);
  q.install(c1, "tree-c1");
  assert.equal((await q.ask("")).body.commit, c1);
  for (const [ref, commit] of [
    ["feature", feature],
    ["pr:1", pr],
    [c2, c2],
  ]) {
    const r = await q.ask(ref);
    assert.deepEqual(
      [r.status, r.body.state, r.body.ref, r.body.requestedCommit],
      [202, "preparing", ref, commit],
      `${ref}: ${JSON.stringify(r.body)}`
    );
  }
  q.install(feature, "tree-feature");
  const exact = await q.ask("feature");
  assert.deepEqual(
    [exact.status, exact.body.commit, exact.body.requestedCommit, exact.body.stdout],
    [200, feature, feature, "tree-feature"]
  );
});
