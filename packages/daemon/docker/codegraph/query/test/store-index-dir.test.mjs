// A commit can track .codegraph: Git checks out a symlink there as a symlink, and a file or a directory with an old
// database as committed. install must never write through what the commit put there: it removes that entry without
// following it and installs the sealed database in a fresh directory of the checkout (review finding H03).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createStore } from "../src/store.mjs";
import { tmpdir } from "./helpers.mjs";

const ID = 1146927990;
const sha = (c) => c.repeat(40);

function stage(store, commit) {
  const staging = store.newStaging(ID, sha(commit));
  const checkout = path.join(staging, "legion");
  fs.mkdirSync(path.join(checkout, "src"), { recursive: true });
  fs.writeFileSync(path.join(checkout, "src", "a.ts"), "export const a = 1;\n");
  const dbFile = path.join(staging, "upload.db");
  fs.writeFileSync(dbFile, `db-${commit}`);
  return { staging, checkout, dbFile };
}

function install(store, commit, { staging, dbFile }) {
  return store.install({
    repositoryId: ID,
    commit: sha(commit),
    name: "legion",
    staging,
    dbFile,
    source: "build",
  });
}

// The installed index: a real directory of the checkout that holds only the .gitignore of --local-only and the database.
function assertFreshIndex(store, commit) {
  const index = path.join(store.checkoutPath(ID, sha(commit), "legion"), ".codegraph");
  const stat = fs.lstatSync(index);
  assert.ok(stat.isDirectory() && !stat.isSymbolicLink(), ".codegraph is a real directory");
  assert.deepEqual(fs.readdirSync(index).sort(), [".gitignore", "codegraph.db"]);
  assert.equal(fs.readFileSync(path.join(index, "codegraph.db"), "utf8"), `db-${commit}`);
  assert.equal(fs.statSync(path.join(index, "codegraph.db")).mode & 0o777, 0o444);
  assert.equal(fs.readFileSync(path.join(index, ".gitignore"), "utf8"), "*\n");
}

test("a tracked .codegraph symlink: install writes nothing where it points, and the database is in the checkout", () => {
  const store = createStore({ dataRoot: tmpdir() });
  const outside = tmpdir("cgq-outside.");
  fs.writeFileSync(path.join(outside, ".gitignore"), "sentinel\n");
  const staged = stage(store, "a");
  fs.symlinkSync(outside, path.join(staged.checkout, ".codegraph"));
  install(store, "a", staged);
  assert.deepEqual(
    fs.readdirSync(outside),
    [".gitignore"],
    "install wrote where the symlink pointed"
  );
  assert.equal(fs.readFileSync(path.join(outside, ".gitignore"), "utf8"), "sentinel\n");
  assertFreshIndex(store, "a");
});

test("a tracked .codegraph symlink into another stored tree leaves that tree's database as it was", () => {
  const store = createStore({ dataRoot: tmpdir() });
  install(store, "a", stage(store, "a"));
  const other = path.join(store.checkoutPath(ID, sha("a"), "legion"), ".codegraph");
  const staged = stage(store, "b");
  fs.symlinkSync(other, path.join(staged.checkout, ".codegraph"));
  install(store, "b", staged);
  assert.equal(
    fs.readFileSync(path.join(other, "codegraph.db"), "utf8"),
    "db-a",
    "tree a's database was replaced"
  );
  assertFreshIndex(store, "a");
  assertFreshIndex(store, "b");
});

test("a tracked .codegraph directory: install replaces it, so no tracked database or journal sits beside the sealed one", () => {
  const store = createStore({ dataRoot: tmpdir() });
  const staged = stage(store, "a");
  const tracked = path.join(staged.checkout, ".codegraph");
  fs.mkdirSync(path.join(tracked, "nested"), { recursive: true });
  fs.writeFileSync(path.join(tracked, "codegraph.db"), "tracked-db");
  fs.writeFileSync(path.join(tracked, "codegraph.db-journal"), "tracked-journal");
  fs.writeFileSync(path.join(tracked, "nested", "file"), "tracked");
  install(store, "a", staged);
  assertFreshIndex(store, "a");
});

test("a tracked .codegraph file: install replaces it with the index directory", () => {
  const store = createStore({ dataRoot: tmpdir() });
  const staged = stage(store, "a");
  fs.writeFileSync(path.join(staged.checkout, ".codegraph"), "a tracked file\n");
  install(store, "a", staged);
  assertFreshIndex(store, "a");
});
