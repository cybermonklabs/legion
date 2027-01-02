// c-r20's reads check the receipt of the index's database in place (receiptFor, INFRA-6812 R20): after a kill between a
// publication's receipt rename and its database rename, that is the earlier receipt the file keeps as previous; a
// receipt file that names no database in place has each of its records checked, so a withdrawn one still refuses.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { age, fourBases, query, ready, receipt, withdraw } from "./withdraw-helpers.mjs";

// Writes the checkout's receipt file as fields, in place of the one the pod step wrote.
function writeReceipt(checkout, fields) {
  fs.writeFileSync(
    path.join(checkout, ".codegraph", "base-receipt.json"),
    `${JSON.stringify(fields)}\n`
  );
}

// live's record for generation (at commit) of a database that is not in place: another inode.
function elsewhere(live, generation, commit, ino) {
  return { ...live, generation, commit, database: { dev: live.database.dev, ino } };
}

test("after a kill between the two renames, a read checks the receipt of the database in place, not the staged one", async () => {
  const { e, source, gens } = await fourBases();
  const [, , G3, G4] = gens;
  const worktree = ready(e, source, source.commits[3]);
  const live = receipt(worktree);
  assert.equal(live.generation, G4);
  assert.ok(live.database?.ino, "CONTROL: the pod step's receipt names its database");
  // A publication of G3 stopped after its receipt's rename: the file holds G3's receipt, which names the staged
  // database, and as previous the receipt of G4's database, which is still in place.
  const staged = elsewhere(live, G3, source.commits[2], "999999999");
  writeReceipt(worktree, { ...staged, previous: live });
  assert.equal(withdraw(e, G3).code, 0);
  age(e, 61);
  const r = query(e, worktree);
  assert.equal(r.code, 0, `G4's database answers, though the staged G3 is withdrawn: ${r.stderr}`);
  assert.doesNotMatch(r.stderr, /base-withdrawn/);
  // CONTROL: the same mark refuses where the receipt of the database in place is G3's.
  writeReceipt(worktree, { ...live, generation: G3, commit: source.commits[2] });
  const refused = query(e, worktree);
  assert.match(refused.stderr, new RegExp(`generation ${G3} is withdrawn`), refused.stderr);
});

test("a receipt file that names no database in place has each of its records checked, so a withdrawn one refuses", async () => {
  const { e, source, gens } = await fourBases();
  const [, G2, G3] = gens;
  const worktree = ready(e, source, source.commits[3]);
  const live = receipt(worktree);
  // Neither record names the database in place: the receipt names one inode, its previous another.
  const top = elsewhere(live, G3, source.commits[2], "999999998");
  const previous = elsewhere(live, G2, source.commits[1], "999999997");
  writeReceipt(worktree, { ...top, previous });
  assert.equal(withdraw(e, G2).code, 0);
  age(e, 61);
  const r = query(e, worktree);
  assert.match(
    r.stderr,
    new RegExp(`generation ${G2} is withdrawn`),
    `the previous record's withdrawn generation is found: ${r.stderr}`
  );
  // CONTROL: with no record withdrawn, the same file answers.
  const clean = await fourBases();
  const other = ready(clean.e, clean.source, clean.source.commits[3]);
  const otherLive = receipt(other);
  writeReceipt(other, {
    ...elsewhere(otherLive, clean.gens[2], clean.source.commits[2], "999999998"),
    previous: elsewhere(otherLive, clean.gens[1], clean.source.commits[1], "999999997"),
  });
  const answered = query(clean.e, other);
  assert.equal(answered.code, 0, answered.stderr);
  assert.doesNotMatch(answered.stderr, /base-withdrawn/);
});
