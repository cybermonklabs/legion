// c-r20's read before a command, for marks older than one hour, and a stored base that the pod read withdrawn before,
// refused when the index no longer shows it.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { repositoryDir } from "../lib/podstore.mjs";
import { bucketsOf, ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { checkoutAt, run } from "./helpers.mjs";
import { age, fourBases, query, ready, receipt, withdraw } from "./withdraw-helpers.mjs";

test("with no loop read, the read before a command refreshes marks older than one hour", async () => {
  const { e, source, gens } = await fourBases();
  const worktree = ready(e, source, source.commits[1]);
  assert.equal(withdraw(e, gens[1]).code, 0);
  age(e, 61);
  const r = query(e, worktree);
  assert.match(r.stderr, /base-withdrawn/);
  assert.equal(receipt(worktree).generation, gens[0]);
});

test("a stored base that the index no longer shows is still refused when the pod read its mark before", async () => {
  const { e, source, gens } = await fourBases();
  ready(e, source, source.commits[2]);
  const bases = path.join(repositoryDir(e.CODEGRAPH_BASES_STORE, ENGINE, REPO, ID), "bases");
  assert.ok(fs.existsSync(path.join(bases, gens[2])), "the store holds G2");
  assert.equal(withdraw(e, gens[2]).code, 0);
  assert.equal(run(["marks"], e).code, 0);
  // Both indexes become unreadable (as when the bucket cannot be reached): the store is the only source, and it holds
  // withdrawn G2 at the checkout's own commit.
  fs.rmSync(bucketsOf(e), { recursive: true, force: true });
  const fresh = checkoutAt(source.dir, source.commits[2]);
  const r = run(["prepare", fresh], e);
  assert.notEqual(
    r.json?.generation,
    gens[2],
    "the pod step does not pick withdrawn G2 from the store"
  );
  assert.deepEqual([r.code, r.json?.state], [3, "base-missing"], r.stdout + r.stderr);
});
