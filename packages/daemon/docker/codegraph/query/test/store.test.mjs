// The store under the data root: a tree is ready only once ready.json is in place (written by rename), with its sealed
// database read-only beside the checkout; eviction frees space least recently used first and never removes the newest
// ready default-branch commit of a repository or a tree a query is reading.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createStore, EVICT_GRACE_MS } from "../src/store.mjs";
import { tmpdir } from "./helpers.mjs";

const ID = 1146927990;
const sha = (c) => c.repeat(40);

function stage(store, commit, body = `db-${commit}`) {
  const staging = store.newStaging(ID, commit);
  fs.mkdirSync(path.join(staging, "legion", "src"), { recursive: true });
  fs.writeFileSync(path.join(staging, "legion", "src", "a.ts"), "export const a = 1;\n");
  const db = path.join(staging, "upload.db");
  fs.writeFileSync(db, body);
  return { staging, db };
}

test("a tree is ready only after install writes ready.json, with a read-only database beside the checkout", () => {
  const root = tmpdir();
  const store = createStore({ dataRoot: root });
  const { staging, db } = stage(store, "a");
  assert.equal(store.readReady(ID, sha("a")), null);
  const ready = store.install({
    repositoryId: ID,
    commit: sha("a"),
    name: "legion",
    staging,
    dbFile: db,
    source: "build",
    info: { buildMs: 5 },
  });
  assert.equal(ready.commit, sha("a"));
  assert.equal(ready.source, "build");
  assert.equal(ready.database.sha256, crypto.createHash("sha256").update("db-a").digest("hex"));
  assert.equal(ready.database.size, 4);
  const checkout = store.checkoutPath(ID, sha("a"), "legion");
  const dbPath = path.join(checkout, ".codegraph", "codegraph.db");
  assert.equal(fs.readFileSync(dbPath, "utf8"), "db-a");
  assert.equal(fs.statSync(dbPath).mode & 0o777, 0o444);
  assert.equal(fs.readFileSync(path.join(checkout, ".codegraph", ".gitignore"), "utf8"), "*\n");
  assert.deepEqual(store.readReady(ID, sha("a")), ready);
  assert.ok(!fs.existsSync(staging));
  assert.deepEqual(
    store.listReady(ID).map((r) => r.commit),
    [sha("a")]
  );
});

test("a moved tree without ready.json is not ready", () => {
  const root = tmpdir();
  const store = createStore({ dataRoot: root });
  const base = path.join(root, "trees", String(ID), sha("b"));
  fs.mkdirSync(path.join(base, "legion"), { recursive: true });
  assert.equal(store.readReady(ID, sha("b")), null);
  assert.deepEqual(store.listReady(ID), []);
});

test("eviction removes least recently used trees until 20% is free, keeping the newest default-branch tree and trees in use", async () => {
  const root = tmpdir();
  let clock = 1000;
  let free = 0.1;
  const store = createStore({ dataRoot: root, now: () => clock, freeRatio: () => free });
  for (const c of ["a", "b", "c", "d"]) {
    const { staging, db } = stage(store, c);
    store.install({
      repositoryId: ID,
      commit: sha(c),
      name: "legion",
      staging,
      dbFile: db,
      source: "build",
    });
  }
  store.noteDefaultHead(ID, sha("b"));
  clock += 1;
  store.noteDefaultHead(ID, sha("a")); // a is the newest default-branch commit, and the least recently used
  for (const c of ["a", "b", "c", "d"]) {
    clock += 10;
    store.markUsed(ID, sha(c));
  }
  clock += EVICT_GRACE_MS + 1; // every tree is past the grace time
  const inUse = new Set([`${ID}/${sha("c")}`]);
  const evicted = await store.evict({
    inUse,
    onEvict: () => {
      if (store.listReady(ID).length <= 2) free = 0.5;
    },
  });
  assert.deepEqual(
    evicted.map((e) => e.commit),
    [sha("b"), sha("d")]
  );
  assert.deepEqual(
    store
      .listReady(ID)
      .map((r) => r.commit)
      .sort(),
    [sha("a"), sha("c")]
  );
  assert.ok(!fs.existsSync(store.checkoutPath(ID, sha("b"), "legion")));
});

test("eviction never removes a tree made ready or used within the grace time, so a commit built for a caller answers it", async () => {
  const root = tmpdir();
  let clock = 1_000_000;
  const store = createStore({ dataRoot: root, now: () => clock, freeRatio: () => 0 }); // a volume that never frees
  for (const c of ["a", "b"]) {
    const { staging, db } = stage(store, c);
    store.install({
      repositoryId: ID,
      commit: sha(c),
      name: "legion",
      staging,
      dbFile: db,
      source: "build",
    });
  }
  clock += EVICT_GRACE_MS + 1;
  store.markUsed(ID, sha("a")); // a was used just now; b's last use is older than the grace time
  const { staging, db } = stage(store, "c");
  store.install({
    repositoryId: ID,
    commit: sha("c"),
    name: "legion",
    staging,
    dbFile: db,
    source: "build",
  }); // c just became ready
  assert.deepEqual(
    (await store.evict({})).map((e) => e.commit),
    [sha("b")]
  );
  assert.deepEqual(
    store
      .listReady(ID)
      .map((r) => r.commit)
      .sort(),
    [sha("a"), sha("c")]
  );
  clock += EVICT_GRACE_MS + 1;
  assert.deepEqual(
    (await store.evict({})).map((e) => e.commit).sort(),
    [sha("a"), sha("c")],
    "past the grace time, both go"
  );
});

test("eviction does nothing while 20% or more is free", async () => {
  const root = tmpdir();
  const store = createStore({ dataRoot: root, freeRatio: () => 0.2 });
  const { staging, db } = stage(store, "e");
  store.install({
    repositoryId: ID,
    commit: sha("e"),
    name: "legion",
    staging,
    dbFile: db,
    source: "build",
  });
  assert.deepEqual(await store.evict({}), []);
  assert.equal(store.listReady(ID).length, 1);
});

// A process that ended leaves a checkout in staging for each build it had in flight (about 2 s of rmSync each for
// legion's 64,773 files; 30 of them, when queued builds held checkouts too, held the server for 90 s before it
// listened). cleanWork must only move them aside; they are removed in the background, and eviction waits for that
// removal, which frees the space.
test("cleanWork moves leftovers into trash at once and removes them in the background; eviction waits for that", async () => {
  const root = tmpdir();
  let clock = 1_000_000;
  const store = createStore({ dataRoot: root, now: () => clock, freeRatio: () => 0 });
  const { staging, db } = stage(store, "a");
  store.install({
    repositoryId: ID,
    commit: sha("a"),
    name: "legion",
    staging,
    dbFile: db,
    source: "build",
    info: { buildMs: 5 },
  });
  clock += 2 * EVICT_GRACE_MS; // tree a is past its grace time: only the pending removal holds eviction back
  for (let i = 0; i < 3; i++) stage(store, String(i));
  fs.mkdirSync(path.join(store.dirs.tmp, "base-x"));
  fs.writeFileSync(path.join(store.dirs.tmp, "base-x", "codegraph.db"), "x");
  fs.mkdirSync(path.join(store.dirs.trash, "old.1234"));
  fs.writeFileSync(path.join(store.dirs.trash, "old.1234", "f"), "x");

  const drained = store.cleanWork();
  assert.deepEqual(
    fs.readdirSync(store.dirs.staging),
    [],
    "staging is empty when cleanWork returns"
  );
  assert.deepEqual(fs.readdirSync(store.dirs.tmp), []);
  assert.equal(
    fs.readdirSync(store.dirs.trash).length,
    5,
    "the 5 leftovers wait in trash, not removed while the caller waits"
  );
  assert.deepEqual(
    await store.evict({}),
    [],
    "no eviction while the leftovers' space is being freed"
  );
  assert.ok(store.readReady(ID, sha("a")));
  await drained;
  assert.deepEqual(fs.readdirSync(store.dirs.trash), [], "the leftovers are removed");
  assert.deepEqual(
    (await store.evict({})).map((e) => e.commit),
    [sha("a")],
    "eviction runs again once they are gone"
  );
});
