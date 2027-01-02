// The store's accounting (spec v48 R19) and its census, `codegraph-base store-state --json` (c-r19 after the rollout).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { repositoryState } from "../lib/podstore.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { env, run, tmpdir } from "./helpers.mjs";
import {
  basesPath,
  fakeBase,
  gen,
  holdBase,
  lockStore,
  MiB,
  storeBytes,
} from "./store-helpers.mjs";

const OTHER = "e2".repeat(32);

test("v48 R19: a base that only reader records read counts toward no limit, the newest too; a base a running command reads counts", async () => {
  const store = path.join(tmpdir("cgb-counted."), "store");
  fakeBase(store, gen(3), 3, 3 * MiB);
  fakeBase(store, gen(2), 2, 2 * MiB);
  fakeBase(store, gen(1), 1, 1 * MiB);
  const dirBytes = (g) => storeBytes(path.join(basesPath(store), g));
  const all = [gen(1), gen(2), gen(3)].reduce((sum, g) => sum + dirBytes(g), 0);
  const plain = repositoryState(store, REPO, ID);
  assert.equal(plain.bytes, all, "CONTROL: with no reader record every base counts");
  // Every base is named by a reader record; a running command also reads gen(1).
  const byRecord = () => true;
  const read = await holdBase(store, gen(1));
  try {
    const s = repositoryState(store, REPO, ID, { readByRecord: byRecord });
    const of = (g) => s.bases.find((b) => b.generation === g);
    assert.equal(of(gen(3)).newest, true);
    assert.equal(
      of(gen(3)).counted,
      false,
      "the newest base that only records read is not counted"
    );
    assert.equal(of(gen(2)).counted, false, "an older base that only records read is not counted");
    assert.equal(of(gen(1)).counted, true, "a base a running command reads is counted");
    assert.deepEqual(
      s.bases.map((b) => [b.generation, b.held, b.heldByCommand, b.readByRecord]).sort(),
      [
        [gen(1), true, true, true],
        [gen(2), true, false, true],
        [gen(3), true, false, true],
      ],
      "held is either read, so R5 and its exception keep every one of them"
    );
    assert.equal(s.bytes, dirBytes(gen(1)), "the bytes sum only the counted base");
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
});

test("store-state --json prints, per repository, the counted bytes, the limit and each base's engine, generation, newest, held and counted", async () => {
  const e = env({ CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS: "1" });
  const store = e.CODEGRAPH_BASES_STORE;
  const none = run(["store-state", "--json"], e);
  assert.equal(none.code, 3, none.stdout);
  assert.equal(none.json.state, "no-store", "no store is not a clean census");
  assert.ok(!none.stdout.includes(store), `no-store names no path (the log rule): ${none.stdout}`);
  fs.mkdirSync(store, { recursive: true });
  const empty = run(["store-state", "--json"], e);
  assert.equal(empty.code, 3, empty.stdout);
  assert.equal(empty.json.state, "empty", "a store with no repository is not a clean census");
  assert.ok(!empty.stdout.includes(store), `empty names no path: ${empty.stdout}`);

  fakeBase(store, gen(3), 3, 3 * MiB);
  fakeBase(store, gen(2), 2, 2 * MiB);
  fakeBase(store, gen(1), 1, MiB / 2, OTHER);
  const read = await holdBase(store, gen(2));
  let result;
  try {
    result = run(["store-state", "--json"], e);
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
  assert.equal(result.code, 0, `${result.stdout}${result.stderr}`);
  assert.equal(result.json.state, "ok");
  assert.ok(!result.stdout.includes(store), `ok names no path: ${result.stdout}`);
  assert.equal(result.json.repositories.length, 1);
  const [r] = result.json.repositories;
  assert.deepEqual([r.repo, r.repositoryId], [REPO, ID]);
  assert.equal(r.bytes, storeBytes(store), "every base counts on this branch: the store's bytes");
  assert.equal(r.limitBytes, 6 * MiB, "twice the largest raw base, 3 MiB");
  assert.equal(r.overLimit, false);
  assert.deepEqual(
    r.bases.map((b) => [b.engineHash, b.generation, b.newest, b.held, b.counted]).sort(),
    [
      [ENGINE, gen(2), false, true, true],
      [ENGINE, gen(3), true, false, true],
      [OTHER, gen(1), true, false, true],
    ].sort()
  );

  const locker = await lockStore(store, REPO, ID);
  try {
    const stuck = run(["store-state", "--json"], e);
    assert.equal(stuck.code, 1, stuck.stdout);
    assert.equal(stuck.json.state, "partial");
    assert.deepEqual(
      stuck.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
      [[REPO, ID, "lock-timeout"]],
      "a repository it could not read is named, not left out, with a stable reason"
    );
    assert.ok(
      !stuck.stdout.includes(store),
      `partial names no path (the log rule): ${stuck.stdout}`
    );
  } finally {
    locker.child.kill("SIGTERM");
    await locker.ended;
  }
});

test("a base directory whose entry cannot be read counts, makes the census partial, and gc removes it", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  fakeBase(store, gen(1), 1, 3 * MiB);
  const broken = path.join(basesPath(store), gen(1));
  fs.writeFileSync(path.join(broken, "entry.json"), "{");
  const brokenBytes = storeBytes(broken);
  assert.ok(brokenBytes > 3 * MiB, "CONTROL: the broken directory holds its database");
  const census = run(["store-state", "--json"], e);
  assert.equal(census.code, 1, census.stdout);
  assert.equal(census.json.state, "partial", "a directory it could not read is no clean census");
  assert.deepEqual(
    census.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
    [[REPO, ID, "unreadable-base"]]
  );
  const [r] = census.json.repositories;
  assert.equal(
    r.bytes,
    storeBytes(store),
    "every byte in the store counts, the broken directory's too"
  );
  assert.deepEqual(r.unreadable, { count: 1, bytes: brokenBytes });
  const gc = run(["gc"], e);
  assert.equal(gc.code, 0, `${gc.stdout}${gc.stderr}`);
  assert.ok(
    !fs.existsSync(broken),
    "gc removes a base directory that no hold covers and no entry names"
  );
  assert.ok(fs.existsSync(path.join(basesPath(store), gen(2))), "CONTROL: the valid base stays");
  const after = run(["store-state", "--json"], e);
  assert.equal(after.code, 0, after.stdout);
  assert.equal(after.json.state, "ok");
});
