// c-r20's builder rows: a commit-level mark (withdraw --commit) stops the builder from building that commit again in
// each bucket, while a generation mark alone lets the same commit build again as a new generation (R4).
import assert from "node:assert/strict";
import { test } from "node:test";
import { index, publish } from "./flow-helpers.mjs";
import { fourBases, withdraw } from "./withdraw-helpers.mjs";

test("the builder refuses a commit that a commit-level mark withdrew, in each bucket", async () => {
  const { e, source } = await fourBases();
  const tip = source.commits[3];
  assert.equal(withdraw(e, tip).code, 0);
  const before = (await index(e, "west")).entries.length;
  const r = publish(e, source.dir, tip);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  for (const region of ["us-west1", "us-central1"])
    assert.deepEqual(r.json.buckets[region], { result: "commit-withdrawn" }, region);
  assert.equal((await index(e, "west")).entries.length, before, "no new entry");
});

test("a generation mark alone lets the same commit build again as a new generation", async () => {
  const { e, source, gens } = await fourBases();
  const tip = source.commits[3];
  assert.equal(withdraw(e, gens[3]).code, 0);
  const r = publish(e, source.dir, tip);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  const west = await index(e, "west");
  const rebuilt = west.entries.at(-1);
  assert.equal(rebuilt.commit, tip);
  assert.notEqual(rebuilt.generation, gens[3]);
  assert.equal(r.json.buckets["us-west1"].result, "published");
});
