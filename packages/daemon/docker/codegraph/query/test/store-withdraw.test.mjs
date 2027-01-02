// The store's install identity and conditional withdrawal: each install writes its own installId into ready.json, and
// withdraw(id, commit, expected) removes the tree only while its ready record still has the expected installId, so a
// later install at the same commit is kept.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createStore } from "../src/store.mjs";
import { tmpdir } from "./helpers.mjs";

const ID = 1146927990;
const COMMIT = "a".repeat(40);

function install(store, source) {
  const staging = store.newStaging(ID, COMMIT);
  fs.mkdirSync(path.join(staging, "legion"), { recursive: true });
  const dbFile = path.join(staging, "upload.db");
  fs.writeFileSync(dbFile, `db-${source}`);
  return store.install({
    repositoryId: ID,
    commit: COMMIT,
    name: "legion",
    staging,
    dbFile,
    source,
  });
}

test("each install of a commit has its own install identity in ready.json", () => {
  const store = createStore({ dataRoot: tmpdir() });
  const first = install(store, "bucket");
  assert.match(first.installId, /^[0-9a-f-]{36}$/);
  assert.equal(store.readReady(ID, COMMIT).installId, first.installId);
  assert.equal(store.withdraw(ID, COMMIT, first.installId), true);
  const second = install(store, "build");
  assert.notEqual(second.installId, first.installId);
});

test("withdraw removes the tree only while its ready record has the expected install identity", () => {
  const store = createStore({ dataRoot: tmpdir() });
  const first = install(store, "bucket");
  assert.equal(store.withdraw(ID, COMMIT, first.installId), true);
  assert.equal(store.readReady(ID, COMMIT), null);
  assert.ok(!fs.existsSync(store.treeBase(ID, COMMIT)), "the tree is gone from trees/");
  const second = install(store, "build");
  assert.equal(
    store.withdraw(ID, COMMIT, first.installId),
    false,
    "the old identity removes nothing"
  );
  assert.deepEqual(store.readReady(ID, COMMIT), second, "the later install stays ready");
  assert.equal(
    fs.readFileSync(
      path.join(store.checkoutPath(ID, COMMIT, "legion"), ".codegraph", "codegraph.db"),
      "utf8"
    ),
    "db-build"
  );
  assert.equal(store.withdraw(ID, COMMIT, undefined), false, "no identity removes nothing");
  assert.equal(store.withdraw(ID, "b".repeat(40), second.installId), false, "no such tree");
  assert.equal(store.withdraw(ID, COMMIT, second.installId), true);
  assert.equal(store.readReady(ID, COMMIT), null);
});

test("a ready record written before install identities existed is withdrawn by its own missing identity", () => {
  const store = createStore({ dataRoot: tmpdir() });
  install(store, "bucket");
  const file = path.join(store.treeBase(ID, COMMIT), "ready.json");
  const { installId: _, ...legacy } = JSON.parse(fs.readFileSync(file, "utf8"));
  fs.writeFileSync(file, JSON.stringify(legacy));
  assert.equal(store.withdraw(ID, COMMIT, "another-install"), false);
  assert.equal(store.withdraw(ID, COMMIT, store.readReady(ID, COMMIT).installId), true);
  assert.equal(store.readReady(ID, COMMIT), null);
});
