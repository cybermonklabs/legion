// c-r20's loop arm: after the gc loop's marks read, a query on withdrawn G1 refuses or starts again on G3, and no pod
// step picks G1 or G2; the marks command reads every chain the store knows.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { loopPass } from "../lib/gc.mjs";
import { repositoryDir } from "../lib/podstore.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { env, run } from "./helpers.mjs";
import { age, fourBases, query, ready, receipt, withdraw } from "./withdraw-helpers.mjs";

test("G1 and G2 withdrawn: the loop's read makes the next query refuse or start again on G3, and no pod step picks G1 or G2", async () => {
  const { e, source, gens } = await fourBases();
  const [G3, G1, G2] = gens;
  const worktree = ready(e, source, source.commits[1]);
  assert.equal(receipt(worktree).generation, G1);
  // G2 is held in the store by a second worktree.
  const other = ready(e, source, source.commits[2]);
  assert.equal(receipt(other).generation, G2);
  assert.ok(
    fs.existsSync(path.join(repositoryDir(e.CODEGRAPH_BASES_STORE, ENGINE, REPO, ID), "bases", G2))
  );
  const before = query(e, worktree);
  assert.equal(before.code, 0, before.stderr);
  assert.ok(before.stdout.length > 0);
  assert.equal(withdraw(e, G1).code, 0);
  assert.equal(withdraw(e, G2).code, 0);
  // Inside the hour since the pod's last read, the query still answers: R20 allows the hour.
  assert.equal(query(e, worktree).code, 0);
  // The gc loop's read, 30 minutes on.
  age(e, 31);
  const loop = run(["marks"], e);
  assert.equal(loop.code, 0, loop.stdout + loop.stderr);
  const after = query(e, worktree);
  assert.match(after.stderr, /base-withdrawn/);
  assert.equal(after.code, 0, after.stderr);
  assert.equal(receipt(worktree).generation, G3, "a new pod step on G3");
  // No pod step picks G1 or G2: not a new checkout at commit 2 (G2 in the store, G1 an ancestor), and not the other
  // worktree.
  const fresh = ready(e, source, source.commits[2]);
  assert.equal(receipt(fresh).generation, G3);
  const held = query(e, other);
  assert.match(held.stderr, /base-withdrawn/);
  assert.equal(receipt(other).generation, G3);
});

test("the marks command reads every chain the store knows, and says when it knows none", async () => {
  const e = env();
  const none = run(["marks"], e);
  assert.equal(none.code, 0);
  assert.equal(none.json.state, "nothing-to-read");
  const { e: e2, source } = await fourBases();
  ready(e2, source, source.commits[3]);
  const r = run(["marks"], e2);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  assert.deepEqual([r.json.chains, r.json.read, r.json.failed], [1, 2, 0]);
});

test("a failing marks read in the gc loop is named by a code of its own, never by its message", async () => {
  const { e, source } = await fourBases();
  ready(e, source, source.commits[3]);
  // A backend the store cannot open: its message names the setting's value, which no log may carry.
  const bad = { ...e, CODEGRAPH_BASES_BACKEND: "nonsense-5e1f:/secret/path" };
  const pass = await loopPass({
    root: e.CODEGRAPH_BASES_STORE,
    env: bad,
    isWithdrawn: () => false,
  });
  assert.deepEqual(pass.hooks, [{ ok: false, error: "marks-unknown-backend" }]);
  assert.ok(!JSON.stringify(pass).includes("secret"), JSON.stringify(pass));
});
