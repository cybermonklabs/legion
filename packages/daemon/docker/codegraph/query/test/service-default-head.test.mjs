// The service end to end, a new default-branch head: while the new head builds, the default branch (by no ref and by
// its name) prepares, and then answers at the new head.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { jobName } from "../src/kube.mjs";
import { pushCommit } from "./helpers.mjs";
import { ID, LEGION, assertCleanLogs, startService } from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
  await s.until({ repo: LEGION, argv: ["files"] }); // c3, the head, built and ready
});
after(() => s.stop());

test("the default branch, by no ref and by its name, answers only at its head: preparing while the head builds (spec v41 R35)", async () => {
  const { c3 } = s.up.commits;
  const c4 = pushCommit(s.up, { "src/d.ts": 'import { alpha } from "./a";\nexport const eta = () => alpha(2) + alpha(1);\n' }, "c4");
  for (const ref of [undefined, "main"]) {
    const r = await s.query({ repo: LEGION, ref, argv: ["callers", "beta", "--limit", "20"] });
    assert.equal(r.status, 202, `${ref}: ${JSON.stringify(r.body)}`);
    assert.equal(r.body.state, "preparing");
    assert.equal(r.body.requestedCommit, c4);
    assert.equal(r.body.ref, ref ?? "");
    assert.ok(!("commit" in r.body), "no answer from c3, the head's ready parent");
  }
  assert.ok(s.service.store.readReady(ID, c3), "c3 is ready and is an ancestor of the head, and is still not answered from");
  const exact = await s.until({ repo: LEGION, argv: ["callers", "alpha"] }, (x) => x.status === 200 && x.body.commit === c4);
  assert.equal(exact.body.requestedCommit, c4);
  assert.equal((await s.query({ repo: LEGION, ref: "main", argv: ["callers", "alpha"] })).body.commit, c4);
  assert.ok(s.kube.jobs.has(jobName(ID, c4)));
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
