// The service end to end, explicit refs: a commit answers exactly, and a pull request head answers only from its own
// index, never from its ready parent.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { assertCleanLogs, LEGION, startService } from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
});
after(() => s.stop());

test("a commit ref answers exactly; a pull request head never answers from an ancestor (202 until its own index)", async () => {
  const { c1, pr } = s.up.commits;
  const byCommit = await s.until({ repo: LEGION, ref: c1, argv: ["files"] });
  assert.equal(byCommit.body.commit, c1);
  assert.equal(byCommit.body.requestedCommit, c1);
  assert.equal(byCommit.body.ref, c1);
  const first = await s.query({ repo: LEGION, ref: "pr:1", argv: ["files"] });
  assert.equal(
    first.status,
    202,
    "c1, the pull request head's parent, is ready, yet a pull request ref answers only from its head"
  );
  assert.equal(first.body.requestedCommit, pr);
  const exact = await s.until({ repo: LEGION, ref: "pr:1", argv: ["query", "zeta"] });
  assert.equal(exact.body.commit, pr);
  assert.equal(exact.body.ref, "pr:1");
  assert.match(exact.body.stdout, /zeta/);
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
