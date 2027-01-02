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
  ENGINE2,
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

// entry.json forms that name no base: not JSON, JSON that is no record (review pass 4: `{}` was admitted as a base
// with no entry), a record of another generation, a record without the raw size R19's limit reads, one whose raw size
// is no number (review pass 4: the census said ok with no limit), and one whose run sequence is no number.
for (const [label, text] of [
  ["not JSON", "{"],
  ["JSON with no entry", "{}"],
  [
    "an entry of another generation",
    JSON.stringify({
      entry: { generation: gen(9), runSequence: 1, raw: { size: 3 } },
      bucket: "west",
    }),
  ],
  [
    "an entry without its raw size",
    JSON.stringify({ entry: { generation: gen(1), runSequence: 1 }, bucket: "west" }),
  ],
  [
    "an entry whose raw size is no number",
    JSON.stringify({
      entry: { generation: gen(1), runSequence: 1, raw: { size: "3 MiB" } },
      bucket: "west",
    }),
  ],
  [
    "an entry whose run sequence is no number",
    JSON.stringify({
      entry: { generation: gen(1), runSequence: "first", raw: { size: 3 } },
      bucket: "west",
    }),
  ],
])
  test(`a base directory whose entry.json is ${label} counts, makes the census partial, and gc removes it`, () => {
    const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
    const store = e.CODEGRAPH_BASES_STORE;
    fakeBase(store, gen(2), 2, MiB);
    fakeBase(store, gen(1), 1, 3 * MiB);
    const broken = path.join(basesPath(store), gen(1));
    fs.writeFileSync(path.join(broken, "entry.json"), text);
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

// A symbolic link in a bases directory, to a directory outside the store that looks like a base (review pass 4: gc
// followed it and set a file outside the store to mode 0600). It is no base, and gc removes the link alone.
test("a symbolic link in a bases directory is no base: the census counts it unreadable, and gc removes only the link", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  const outside = path.join(tmpdir("cgb-outside."), gen(1));
  fs.mkdirSync(outside);
  fs.writeFileSync(path.join(outside, "codegraph.db"), Buffer.alloc(3 * MiB));
  fs.chmodSync(path.join(outside, "codegraph.db"), 0o644);
  fs.writeFileSync(
    path.join(outside, "entry.json"),
    JSON.stringify({
      entry: { generation: gen(1), runSequence: 1, raw: { size: 3 * MiB } },
      bucket: "west",
    })
  );
  fs.writeFileSync(path.join(outside, "notes.txt"), "a user's file\n");
  fs.chmodSync(path.join(outside, "notes.txt"), 0o644);
  const link = path.join(basesPath(store), gen(1));
  fs.symlinkSync(outside, link);
  const census = run(["store-state", "--json"], e);
  assert.equal(census.code, 1, census.stdout);
  assert.deepEqual(
    census.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
    [[REPO, ID, "unreadable-base"]],
    "the link is no base"
  );
  const [r] = census.json.repositories;
  assert.deepEqual(
    r.bases.map((b) => b.generation),
    [gen(2)],
    "the directory the link names is not admitted as a base"
  );
  const gc = run(["gc"], e);
  assert.equal(gc.code, 0, `${gc.stdout}${gc.stderr}`);
  assert.throws(() => fs.lstatSync(link), { code: "ENOENT" }, "gc removes the link");
  for (const name of ["codegraph.db", "notes.txt"]) {
    const file = path.join(outside, name);
    assert.ok(fs.existsSync(file), `gc leaves ${name} outside the store`);
    assert.equal(
      fs.statSync(file).mode & 0o777,
      0o644,
      `gc leaves the mode of ${name} outside the store`
    );
  }
  assert.ok(fs.existsSync(path.join(basesPath(store), gen(2))), "CONTROL: the valid base stays");
});

// A directory outside the store, as a symbolic link in the store would reach it: a base directory whose entry.json is
// not JSON (damage gc removes inside the store) and a sentinel file. Returns { dir, broken, sentinel }.
function outsideTarget(prefix) {
  const dir = tmpdir(prefix);
  const broken = path.join(dir, gen(1));
  fs.mkdirSync(broken);
  fs.writeFileSync(path.join(broken, "codegraph.db"), Buffer.alloc(4096));
  fs.writeFileSync(path.join(broken, "entry.json"), "{");
  const sentinel = path.join(dir, "sentinel.txt");
  fs.writeFileSync(sentinel, "outside the store\n");
  return { dir, broken, sentinel };
}

function assertUntouched(target, where) {
  assert.ok(fs.existsSync(target.sentinel), `gc keeps the sentinel outside the store (${where})`);
  assert.ok(
    fs.existsSync(path.join(target.broken, "entry.json")),
    `gc keeps the directory outside the store (${where})`
  );
}

// FreshReview6812 pass 4: gc followed a symbolic link at a store directory and deleted what it found outside the store.
// gc must never enumerate through a link at any level under the store root (FastBaseLead).
test("a bases directory that is a symbolic link: the census is partial, and gc deletes nothing outside the store", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  const target = outsideTarget("cgb-bases-link.");
  // A staging directory of a dead writer in the outside directory, whose lock file the store's real holds directory
  // names: gc's staging sweep must not reach it through the link either.
  const staging = `.staging-${gen(5)}-999999`;
  fs.mkdirSync(path.join(target.dir, staging));
  fs.writeFileSync(path.join(target.dir, staging, "codegraph.db"), "partial\n");
  const repoDir = path.dirname(basesPath(store));
  fs.mkdirSync(path.join(repoDir, "holds"), { recursive: true });
  fs.writeFileSync(path.join(repoDir, "holds", `${staging}.lock`), "{}\n");
  fs.symlinkSync(target.dir, basesPath(store));
  const census = run(["store-state", "--json"], e);
  assert.equal(census.code, 1, census.stdout);
  assert.deepEqual(
    census.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
    [[REPO, ID, "unreadable-base"]],
    "a bases directory that is a link is damage the census names"
  );
  assert.deepEqual(
    census.json.repositories[0].staging,
    [],
    "the census reads no staging directory through the link"
  );
  run(["gc"], e);
  assertUntouched(target, "bases link");
  assert.ok(
    fs.existsSync(path.join(target.dir, staging, "codegraph.db")),
    "gc keeps a staging directory outside the store (bases link)"
  );
});

test("an engine directory that is a symbolic link: gc deletes nothing outside the store", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  // The outside directory holds a whole engine tree, so a walk through the link finds a repository there.
  const elsewhere = path.join(tmpdir("cgb-engine-link."), "store");
  fakeBase(elsewhere, gen(2), 2, MiB);
  const target = outsideTarget("cgb-engine-link-target.");
  fs.renameSync(target.broken, path.join(basesPath(elsewhere), gen(1)));
  target.broken = path.join(basesPath(elsewhere), gen(1));
  fs.renameSync(target.sentinel, path.join(basesPath(elsewhere), "sentinel.txt"));
  target.sentinel = path.join(basesPath(elsewhere), "sentinel.txt");
  fs.mkdirSync(store, { recursive: true });
  fs.symlinkSync(path.join(elsewhere, ENGINE), path.join(store, ENGINE));
  const census = run(["store-state", "--json"], e);
  assert.equal(
    census.json.state,
    "empty",
    `the census lists no repository through the link: ${census.stdout}`
  );
  run(["gc"], e);
  assertUntouched(target, "engine link");
});

test("a holds directory that is a symbolic link: gc deletes no lock file outside the store", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  fakeBase(store, gen(1), 1, MiB);
  const outside = tmpdir("cgb-holds-link.");
  // gen(7): no base, so gc's sweep of stale hold files reaches it; gen(1): a base gc deletes, with its hold file.
  const locks = [gen(7), gen(1)].map((g) => path.join(outside, `${g}.lock`));
  for (const lock of locks) fs.writeFileSync(lock, "");
  fs.symlinkSync(outside, path.join(path.dirname(basesPath(store)), "holds"));
  run(["gc"], e);
  assert.ok(
    !fs.existsSync(path.join(basesPath(store), gen(1))),
    "CONTROL: gc deletes the older base"
  );
  for (const lock of locks)
    assert.ok(fs.existsSync(lock), `gc keeps ${path.basename(lock)} outside the store`);
  assert.ok(fs.existsSync(path.join(basesPath(store), gen(2))), "CONTROL: the valid base stays");
});

test("a repository path directory that is a symbolic link, under a second engine: gc deletes nothing outside the store", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  const elsewhere = path.join(tmpdir("cgb-repo-link."), "store");
  fakeBase(elsewhere, gen(3), 3, MiB, ENGINE2);
  const target = outsideTarget("cgb-repo-link-target.");
  fs.renameSync(target.broken, path.join(basesPath(elsewhere, ENGINE2), gen(1)));
  target.broken = path.join(basesPath(elsewhere, ENGINE2), gen(1));
  fs.renameSync(target.sentinel, path.join(basesPath(elsewhere, ENGINE2), "sentinel.txt"));
  target.sentinel = path.join(basesPath(elsewhere, ENGINE2), "sentinel.txt");
  // The store's second engine directory is real; its host directory is a link to the outside tree.
  const host = REPO.split("/")[0];
  fs.mkdirSync(path.join(store, ENGINE2));
  fs.symlinkSync(path.join(elsewhere, ENGINE2, host), path.join(store, ENGINE2, host));
  run(["gc"], e);
  assertUntouched(target, "repository path link");
  assert.ok(fs.existsSync(path.join(basesPath(store), gen(2))), "CONTROL: the valid base stays");
});

// FreshReview6812 pass 4: removeTree set each regular file of a directory it deleted to mode 0600, and a hard link there
// to a file outside the store changed that file's mode. Deleting a file needs write access to its directory only.
test("gc deletes a broken base that holds a hard link to a file outside the store, and leaves that file's mode", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  fakeBase(store, gen(1), 1, MiB);
  const broken = path.join(basesPath(store), gen(1));
  fs.writeFileSync(path.join(broken, "entry.json"), "{");
  const outside = path.join(tmpdir("cgb-hardlink."), "shared.txt");
  fs.writeFileSync(outside, "outside the store\n");
  fs.chmodSync(outside, 0o644);
  fs.linkSync(outside, path.join(broken, "shared.txt"));
  run(["gc"], e);
  assert.ok(!fs.existsSync(broken), "CONTROL: gc deletes the broken base");
  assert.ok(fs.existsSync(outside), "gc leaves the file outside the store");
  assert.equal(
    fs.statSync(outside).mode & 0o777,
    0o644,
    "gc leaves the mode of the file outside the store"
  );
});

// FreshReview6812 pass 4: a bases directory that could not be read read as empty, so the census said ok with 0 bytes.
// An enumeration that fails (other than a directory that is not there) makes the repository a failed row of the census
// and of gc, with the error's code, and the census reports no bytes it did not read.
test("a bases directory that cannot be read: the census and gc name the repository with the code, and report no partial read", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  const dir = basesPath(store);
  fs.chmodSync(dir, 0o000);
  try {
    assert.throws(
      () => fs.readdirSync(dir),
      { code: "EACCES" },
      "CONTROL: the bases directory cannot be read"
    );
    const census = run(["store-state", "--json"], e);
    assert.equal(census.code, 1, census.stdout);
    assert.equal(census.json.state, "partial");
    assert.deepEqual(
      census.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
      [[REPO, ID, "EACCES"]]
    );
    assert.deepEqual(
      census.json.repositories,
      [],
      "a repository it could not read whole is not reported"
    );
    const gc = run(["gc"], e);
    assert.equal(gc.code, 1, gc.stdout);
    assert.deepEqual(
      gc.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
      [[REPO, ID, "EACCES"]]
    );
  } finally {
    fs.chmodSync(dir, 0o755);
  }
  const after = run(["store-state", "--json"], e);
  assert.equal(after.json.state, "ok", "CONTROL: readable again, the census is ok");
});

// FreshReview6812 pass 4: with one engine directory of a repository unreadable, discovery dropped the error and the walk
// below the root read the failed lstat as absence, so the census said ok with one base of two.
test("an engine directory that cannot be read: the census and gc fail with its code, and report no partial read", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  fakeBase(store, gen(3), 3, MiB, ENGINE2);
  const engineDir = path.join(store, ENGINE2);
  fs.chmodSync(engineDir, 0o000);
  try {
    assert.throws(
      () => fs.readdirSync(engineDir),
      { code: "EACCES" },
      "CONTROL: the engine directory cannot be read"
    );
    const census = run(["store-state", "--json"], e);
    assert.equal(census.code, 1, census.stdout);
    assert.equal(census.json.state, "partial");
    const rows = census.json.failed.map((f) => [f.repo, f.repositoryId, f.error]);
    assert.ok(
      rows.some(([repo, id, error]) => repo === REPO && id === ID && error === "EACCES"),
      `the repository it could not read whole is a failed row: ${JSON.stringify(rows)}`
    );
    assert.ok(
      rows.some(([repo, id, error]) => repo === null && id === null && error === "EACCES"),
      `the directory discovery could not read is a failed row: ${JSON.stringify(rows)}`
    );
    assert.deepEqual(
      census.json.repositories,
      [],
      "a repository it could not read whole is not reported"
    );
    const gc = run(["gc"], e);
    assert.equal(gc.code, 1, gc.stdout);
    assert.ok(
      gc.json.failed.some((f) => f.repo === REPO && f.error === "EACCES"),
      `gc names the repository it could not read: ${gc.stdout}`
    );
  } finally {
    fs.chmodSync(engineDir, 0o755);
  }
});

// FreshReview6812 pass 4: an entry named as a staging directory that is a symbolic link counted the bytes of the
// directory it names, outside the store.
test("a staging entry that is a symbolic link counts none of the bytes of the directory it names", () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(2), 2, MiB);
  const before = run(["store-state", "--json"], e);
  assert.equal(before.code, 0, before.stdout);
  const outside = tmpdir("cgb-staging-link.");
  fs.writeFileSync(path.join(outside, "big.bin"), Buffer.alloc(3 * MiB));
  fs.symlinkSync(outside, path.join(basesPath(store), `.staging-${gen(5)}-999999`));
  const census = run(["store-state", "--json"], e);
  const [r] = census.json.repositories;
  assert.equal(
    r.bytes,
    before.json.repositories[0].bytes,
    "a link counts no bytes of the directory it names"
  );
  assert.equal(r.overLimit, false, "the store is within its limit");
  run(["gc"], e);
  assert.ok(fs.existsSync(path.join(outside, "big.bin")), "gc keeps the file outside the store");
});

// FreshReview6812 pass 4: a store root that could not be read (mode 000), or whose engine directories could not be
// examined (mode 0400), read as empty: census `empty`, gc `ok`, no failed row, on a store that holds a base.
for (const [label, mode, control] of [
  ["cannot be read", 0o000, (store) => fs.readdirSync(store)],
  ["cannot be searched", 0o400, (store) => fs.lstatSync(path.join(store, ENGINE))],
])
  test(`a store root that ${label}: the census and gc fail with its code, not empty or ok`, () => {
    const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
    const store = e.CODEGRAPH_BASES_STORE;
    fakeBase(store, gen(2), 2, MiB);
    fs.chmodSync(store, mode);
    try {
      assert.throws(() => control(store), { code: "EACCES" }, `CONTROL: the store root ${label}`);
      const census = run(["store-state", "--json"], e);
      assert.equal(census.code, 1, census.stdout);
      assert.equal(census.json.state, "partial");
      assert.deepEqual(
        census.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
        [[null, null, "EACCES"]],
        "what discovery could not read is a failed row"
      );
      const gc = run(["gc"], e);
      assert.equal(gc.code, 1, gc.stdout);
      assert.deepEqual(
        gc.json.failed.map((f) => [f.repo, f.repositoryId, f.error]),
        [[null, null, "EACCES"]]
      );
    } finally {
      fs.chmodSync(store, 0o755);
    }
  });
