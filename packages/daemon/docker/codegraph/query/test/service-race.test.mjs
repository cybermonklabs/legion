// The service end to end, eviction during a query: a ready ancestor that is evicted between the service's pick of it
// and its run is never run on.
import assert from "node:assert/strict";
import fs from "node:fs";
import { after, before, test } from "node:test";
import { EVICT_GRACE_MS } from "../src/store.mjs";
import { git, write } from "./helpers.mjs";
import { ID, LEGION, assertCleanLogs, sleep, startService } from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
  await s.until({ repo: LEGION, ref: s.up.commits.c2, argv: ["files"] }); // c2 built and ready
});
after(() => s.stop());

test("an ancestor evicted while the service picks it is not answered from: 202, never a run on a removed tree", async () => {
  const { c2 } = s.up.commits;
  const { up, gate } = s;
  git(up.work, "checkout", "--quiet", "-b", "race", c2);
  write(up.work, { "src/r.ts": 'import { beta } from "./a";\n\nexport const rho = () => beta(8);\n' });
  git(up.work, "add", "-A");
  git(up.work, "commit", "--quiet", "-m", "race");
  const head = git(up.work, "rev-parse", "HEAD");
  git(up.work, "push", "--quiet", up.bare, "race:race");
  git(up.work, "checkout", "--quiet", "main");
  s.runJobs = false;
  s.clockOffset = 2 * EVICT_GRACE_MS; // every tree is past the grace time
  fs.writeFileSync(gate.armed, "");
  try {
    const pending = s.query({ repo: LEGION, ref: "race", argv: ["files"] });
    for (let i = 0; i < 1200 && !fs.existsSync(gate.waiting); i++) await sleep(50);
    assert.ok(fs.existsSync(gate.waiting), "the service searches the branch's ancestry");
    s.freeRatio = 0;
    assert.ok(s.service.store.evict({}).some((e) => e.commit === c2), "c2, the branch's ready ancestor, goes while the service picks it");
    fs.writeFileSync(gate.go, "");
    const r = await pending;
    assert.equal(r.status, 202, JSON.stringify(r.body));
    assert.equal(r.body.requestedCommit, head);
    assert.equal(s.service.store.readReady(ID, c2), null);
  } finally {
    for (const file of Object.values(gate)) fs.rmSync(file, { force: true });
    s.runJobs = true;
    s.freeRatio = 1;
    s.clockOffset = 0;
  }
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
