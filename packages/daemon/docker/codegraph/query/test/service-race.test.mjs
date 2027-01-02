// The service, eviction during a query: a ready ancestor that is evicted between the service's pick of it and its run
// is never run on. Only the default branch answers from a ready ancestor (spec v45 R35), and eviction keeps the newest
// ready commit seen as the default head, so the ancestor here is an older head: main went c2 -> c3 and then was
// force-moved to a child of c2. service-race-marks.test.mjs holds the same race during the withdrawal marks read.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { EVICT_GRACE_MS } from "../src/store.mjs";
import { git, tmpdir, write } from "./helpers.mjs";
import { ID, quickService, sharedGitHub, waitFor } from "./quick-service.mjs";

let shared;
let head; // a child of c2 on branch race, not a descendant of c3
before(async () => {
  shared = await sharedGitHub();
  const { up } = shared;
  git(up.work, "checkout", "--quiet", "-b", "race", up.commits.c2);
  write(up.work, {
    "src/r.ts": 'import { beta } from "./a";\n\nexport const rho = () => beta(8);\n',
  });
  git(up.work, "add", "-A");
  git(up.work, "commit", "--quiet", "-m", "race");
  head = git(up.work, "rev-parse", "HEAD");
  git(up.work, "push", "--quiet", up.bare, "race:race");
  git(up.work, "checkout", "--quiet", "main");
});
after(() => shared.close());

test("an ancestor evicted while the service picks it is not answered from: 202, never a run on a removed tree", async (t) => {
  // The service's git: while armed exists, a rev-list (the ancestor search) writes waiting and waits for go.
  const gateDir = tmpdir("cgq-gate.");
  const gate = {
    armed: path.join(gateDir, "armed"),
    waiting: path.join(gateDir, "waiting"),
    go: path.join(gateDir, "go"),
  };
  const gitWrapper = path.join(gateDir, "git");
  fs.writeFileSync(
    gitWrapper,
    `#!/bin/sh\nif [ -e '${gate.armed}' ]; then case " $* " in *" rev-list "*) : > '${gate.waiting}'; while [ ! -e '${gate.go}' ]; do sleep 0.05; done ;; esac; fi\nexec git "$@"\n`,
    { mode: 0o755 }
  );
  // A full build time of 2 h: c2, last seen as head an hour before the race, is within the bound (4 h).
  const q = await quickService({
    shared,
    settings: { gitBinary: gitWrapper, initialBuildSeconds: 7200 },
  });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  q.install(c2, "tree-c2");
  assert.equal((await q.ask("")).body.commit, c2);
  q.setMain(c3);
  q.install(c3, "tree-c3");
  assert.equal(
    (await q.ask("")).body.commit,
    c3,
    "c3, the newest ready head, is the one eviction keeps"
  );
  q.setMain(head);
  q.clock.offset += 2 * EVICT_GRACE_MS; // c2 is past the grace time and still within the bound

  fs.writeFileSync(gate.armed, "");
  const pending = q.ask("");
  pending.catch(() => {}); // awaited below or in finally
  try {
    await waitFor("the ancestor search", () => fs.existsSync(gate.waiting), 30_000);
    q.free.ratio = 0;
    const evicted = await q.service.store.evict({});
    assert.ok(
      evicted.some((e) => e.commit === c2),
      "c2, the head's ready ancestor, goes while the service picks it"
    );
    assert.ok(q.service.store.readReady(ID, c3), "c3 stays");
    fs.writeFileSync(gate.go, "");
    const r = await pending;
    assert.equal(r.status, 202, JSON.stringify(r.body));
    assert.deepEqual([r.body.state, r.body.requestedCommit], ["preparing", head]);
    assert.equal(q.service.store.readReady(ID, c2), null);
    assert.ok(
      !q.lines().some((l) => l.event === "query" && l.status !== 202 && l.requestedCommit === head),
      "no run, no error, for the head"
    );
  } finally {
    // A failed assertion must not leave the service's git waiting for go: release it, then let the request end.
    fs.rmSync(gate.armed, { force: true });
    fs.writeFileSync(gate.go, "");
    await pending.catch(() => {});
    for (const file of Object.values(gate)) fs.rmSync(file, { force: true });
    q.free.ratio = 1;
  }
});

test("control: with c2 kept, the same request answers from c2, so the race above is what made it 202", async (t) => {
  const q = await quickService({ shared, settings: { initialBuildSeconds: 7200 } });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  q.install(c2, "tree-c2");
  assert.equal((await q.ask("")).body.commit, c2);
  q.setMain(c3);
  q.install(c3, "tree-c3");
  assert.equal((await q.ask("")).body.commit, c3);
  q.setMain(head);
  q.clock.offset += 2 * EVICT_GRACE_MS;
  const r = await q.ask("");
  assert.deepEqual(
    [r.status, r.body.commit, r.body.requestedCommit, r.body.stdout],
    [200, c2, head, "tree-c2"],
    JSON.stringify(r.body)
  );
});
