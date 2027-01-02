// Spec v48 R19 with a base that a checkout reads through a hard link (cgcow_attach's base_ref "link", the .base beside
// its container): the base counts with the checkout's index, not toward the store limit, also when it is the newest,
// and deleting its store name frees none of its blocks, so a claim credits no free space for it.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { cowEnv, repositoryStore } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, tmpdir } from "./helpers.mjs";
import { generationsIn, MiB, pad, seedDirect, storeBytes } from "./store-helpers.mjs";

test("R19 does not count the newest base when only a link-mode checkout reads it", () => {
  const e = cowEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const prepared = run(["prepare", checkout], e);
  assert.equal(prepared.code, 0, prepared.stdout + prepared.stderr);
  assert.equal(prepared.json.baseRef, "link");
  const db = path.join(
    repositoryStore(e, ENGINE, ID),
    "bases",
    prepared.json.generation,
    "codegraph.db"
  );
  assert.equal(fs.statSync(db).nlink, 2, "CONTROL: the checkout hard-links the stored database");
  const census = run(["store-state", "--json"], e);
  assert.equal(census.code, 0, census.stdout + census.stderr);
  const [base] = census.json.repositories[0].bases;
  assert.equal(base.newest, true);
  assert.equal(base.heldByCommand, false);
  const { counted, readByRecord, readByLink, bytes } = base;
  assert.deepEqual(
    { counted, readByLink },
    { counted: false, readByLink: true },
    JSON.stringify({ counted, readByRecord, readByLink, bytes })
  );
  assert.equal(census.json.repositories[0].bytes, 0, "the store counts no base toward the limit");
});

test("a download's free-space test credits nothing for evicting a base that a checkout links", async () => {
  const e = cowEnv({ CODEGRAPH_BASES_GC_LOOP: "off", CODEGRAPH_BASES_RESERVE_BYTES: "0" });
  const { dir, commits } = repo(HISTORY);
  const built = (commit) => {
    const result = publish(e, dir, commit);
    assert.equal(result.code, 0, result.stderr);
    return result.json.generation;
  };
  const A = built(commits[0]);
  const C = built(commits[2]);
  await pad(e, A, 10 * MiB);
  await pad(e, C, 10 * MiB);
  const store = path.join(tmpdir("cgb-link-room."), "store");
  await seedDirect(e, A, store);
  const inStore = { ...e, CODEGRAPH_BASES_STORE: store };
  const linked = run(["prepare", checkoutAt(dir, commits[1])], inStore);
  assert.equal(linked.code, 0, linked.stdout + linked.stderr);
  assert.deepEqual([linked.json.generation, linked.json.baseRef], [A, "link"]);

  // C's download writes 20 MiB to the store's volume. 11 MiB are free; deleting A's store name would free its 10 MiB
  // only if no checkout linked it. So C does not fit, and the stored A serves.
  const result = run(["prepare", checkoutAt(dir, commits[3])], {
    ...inStore,
    CODEGRAPH_BASES_TEST_VOLUME_BYTES: String(storeBytes(store) + 11 * MiB),
  });
  assert.equal(result.code, 0, `${result.stdout}${result.stderr}`);
  assert.deepEqual(
    [result.json.generation, result.json.source],
    [A, "store"],
    `the linked A counted as room for C: ${result.stdout}`
  );
  assert.ok(generationsIn(store).includes(A), "the claim deleted the linked A's store name");
});
