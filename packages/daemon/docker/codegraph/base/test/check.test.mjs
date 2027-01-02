// Rows for the alignment before sync (the rows outside the checkout's differences get the checkout's sizes and mtimes,
// so stock sync examines only the differences) and the content check of the check command (does every scanned file
// have its row and hash?).
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { alignStats, checkIndex, contentCheck, differences } from "../lib/check.mjs";
import { loadEngine } from "../lib/engine.mjs";
import {
  checkoutAt,
  env,
  FAKE_CLI,
  FAKE_ENGINE,
  git,
  repo,
  run,
  tmpdir,
  write,
} from "./helpers.mjs";

const engine = loadEngine(FAKE_ENGINE);

// A full build of commit in a checkout of its own: the path of its codegraph.db.
function baseOf(source, commit) {
  const dir = checkoutAt(source, commit);
  execFileSync(FAKE_CLI, ["init", "--yes", "--local-only", dir], { stdio: "ignore" });
  return path.join(dir, ".codegraph", "codegraph.db");
}

function copy(db) {
  const to = path.join(tmpdir(), "codegraph.db");
  fs.copyFileSync(db, to);
  for (const suffix of ["-wal", "-shm"])
    if (fs.existsSync(db + suffix)) fs.copyFileSync(db + suffix, to + suffix);
  return to;
}

function rows(db) {
  const handle = new DatabaseSync(db, { readOnly: true });
  try {
    return new Map(
      handle
        .prepare("SELECT path, content_hash, size, modified_at FROM files")
        .all()
        .map((r) => [r.path, r])
    );
  } finally {
    handle.close();
  }
}

const HISTORY = [
  { "a.ts": "a1\n", "b.ts": "b1\n", "c.py": "c1\n", "e.ts": "e1\n", "notes.txt": "n\n" },
  { "a.ts": "a2\n", "d.go": "d1\n" },
  { "b.ts": "b3\n", "c.py": null },
];

test("differences are the working tree against the base commit, deletions and untracked files included", () => {
  const { dir, commits } = repo(HISTORY);
  write(dir, { "new.ts": "untracked\n", "a.ts": "edited\n" });
  const d = differences(dir, commits[0]);
  assert.deepEqual([...d].sort(), ["a.ts", "b.ts", "c.py", "d.go", "new.ts"]);
});

test("the alignment gives every row outside the differences the checkout's size and mtime, so stock sync parses only the differences", () => {
  const { dir, commits } = repo(HISTORY);
  const base = copy(baseOf(dir, commits[0]));
  const checkout = checkoutAt(dir, commits[2]);
  const d = differences(checkout, commits[0]);
  const before = rows(base);
  const e = fs.statSync(path.join(checkout, "e.ts"));
  assert.notEqual(
    Math.floor(before.get("e.ts").modified_at),
    Math.floor(e.mtimeMs),
    "CONTROL: the builder's mtime differs"
  );
  const result = alignStats({ db: base, root: checkout, differences: d });
  assert.deepEqual(result, {
    rows: 4,
    differences: 4,
    hidden: 0,
    aligned: 1,
    absent: 0,
    invalidated: 3,
  });
  const after = rows(base);
  assert.equal(Math.floor(after.get("e.ts").modified_at), Math.floor(e.mtimeMs));
  assert.equal(after.get("e.ts").size, e.size);
  assert.equal(
    after.get("a.ts").modified_at,
    0,
    "a row in the differences is left for sync to hash"
  );
  fs.mkdirSync(path.join(checkout, ".codegraph"));
  fs.copyFileSync(base, path.join(checkout, ".codegraph", "codegraph.db"));
  const out = execFileSync(FAKE_CLI, ["sync", checkout], { encoding: "utf8" });
  assert.match(out, /Added: 1, Modified: 2, Removed: 1/);
});

test("without the alignment stock sync reads and hashes every unchanged file again", () => {
  const { dir, commits } = repo(HISTORY);
  const base = copy(baseOf(dir, commits[0]));
  const checkout = checkoutAt(dir, commits[0]);
  fs.mkdirSync(path.join(checkout, ".codegraph"));
  fs.copyFileSync(base, path.join(checkout, ".codegraph", "codegraph.db"));
  const unaligned = statMismatches(path.join(checkout, ".codegraph", "codegraph.db"), checkout);
  assert.equal(unaligned, 4, "CONTROL: every row carries the builder's mtime");
  alignStats({
    db: path.join(checkout, ".codegraph", "codegraph.db"),
    root: checkout,
    differences: differences(checkout, commits[0]),
  });
  assert.equal(statMismatches(path.join(checkout, ".codegraph", "codegraph.db"), checkout), 0);
});

test("a row whose file is gone outside the differences is left for sync to remove", () => {
  const { dir, commits } = repo(HISTORY);
  const base = copy(baseOf(dir, commits[0]));
  const handle = new DatabaseSync(base);
  handle
    .prepare(
      "INSERT INTO files (path, content_hash, language, size, modified_at, indexed_at) VALUES ('ghost.ts', 'x', 'fake', 1, 1, 1)"
    )
    .run();
  handle.close();
  const checkout = checkoutAt(dir, commits[0]);
  const result = alignStats({
    db: base,
    root: checkout,
    differences: differences(checkout, commits[0]),
  });
  assert.equal(result.absent, 1);
  assert.equal(result.aligned, 4);
});

// H6: a row of a path that differs from the base (D), or that Git hides from D, keeps no stat fields that let stock sync
// skip it.
test("a same-size tracked edit that carries the base row's mtime is re-parsed by stock sync", () => {
  const { dir, commits } = repo(HISTORY);
  const base = copy(baseOf(dir, commits[0]));
  const checkout = checkoutAt(dir, commits[1]);
  const row = rows(base).get("a.ts");
  const file = path.join(checkout, "a.ts");
  assert.equal(fs.statSync(file).size, row.size, "CONTROL: the edit keeps the size");
  fs.utimesSync(file, row.modified_at / 1000, row.modified_at / 1000);
  assert.equal(Math.floor(fs.statSync(file).mtimeMs), Math.floor(row.modified_at));
  const d = differences(checkout, commits[0]);
  assert.ok(d.has("a.ts"), "CONTROL: Git names the edit");
  alignStats({ db: base, root: checkout, differences: d });
  fs.mkdirSync(path.join(checkout, ".codegraph"));
  fs.copyFileSync(base, path.join(checkout, ".codegraph", "codegraph.db"));
  const out = execFileSync(FAKE_CLI, ["sync", checkout], { encoding: "utf8" });
  assert.match(out, /Modified: 1\b/, "a.ts is parsed again");
  const check = contentCheck({
    db: path.join(checkout, ".codegraph", "codegraph.db"),
    root: checkout,
    engine,
  });
  assert.equal(check.hashMismatches, 0, JSON.stringify(check));
  assert.equal(check.ok, true, JSON.stringify(check));
});

// Review 12: stock sync skips a file whose size and floor(mtime) equal its row's, so modified_at 0 alone leaves a row
// that sync skips when the file's own mtime is the epoch and its size is unchanged.
test("a same-size tracked edit whose mtime is the epoch is re-parsed by stock sync after the alignment", () => {
  const { dir, commits } = repo(HISTORY);
  const base = copy(baseOf(dir, commits[0]));
  const checkout = checkoutAt(dir, commits[1]);
  const file = path.join(checkout, "a.ts");
  assert.equal(
    fs.statSync(file).size,
    rows(base).get("a.ts").size,
    "CONTROL: the edit keeps the size"
  );
  fs.utimesSync(file, 0, 0);
  assert.equal(fs.statSync(file).mtimeMs, 0, "CONTROL: the file's mtime is the epoch");
  const d = differences(checkout, commits[0]);
  assert.ok(d.has("a.ts"), "CONTROL: Git names the edit");
  alignStats({ db: base, root: checkout, differences: d });
  fs.mkdirSync(path.join(checkout, ".codegraph"));
  const db = path.join(checkout, ".codegraph", "codegraph.db");
  fs.copyFileSync(base, db);
  const out = execFileSync(FAKE_CLI, ["sync", checkout], { encoding: "utf8" });
  assert.match(out, /Modified: 1\b/, "a.ts is parsed again");
  const check = contentCheck({ db, root: checkout, engine });
  assert.equal(check.hashMismatches, 0, JSON.stringify(check));
  assert.equal(check.ok, true, JSON.stringify(check));
});

test("an assume-unchanged or skip-worktree edit, which Git leaves out of the differences, is re-parsed by stock sync", () => {
  const { dir, commits } = repo(HISTORY);
  const base = copy(baseOf(dir, commits[0]));
  const checkout = checkoutAt(dir, commits[0]);
  write(checkout, { "e.ts": "e-hidden-edit\n", "b.ts": "b-skipped-edit\n" });
  git(checkout, "update-index", "--assume-unchanged", "e.ts");
  git(checkout, "update-index", "--skip-worktree", "b.ts");
  const d = differences(checkout, commits[0]);
  assert.equal(d.size, 0, "CONTROL: Git names neither edit");
  const result = alignStats({ db: base, root: checkout, differences: d });
  assert.equal(result.hidden, 2, JSON.stringify(result));
  assert.equal(result.invalidated, 2, JSON.stringify(result));
  fs.mkdirSync(path.join(checkout, ".codegraph"));
  fs.copyFileSync(base, path.join(checkout, ".codegraph", "codegraph.db"));
  const out = execFileSync(FAKE_CLI, ["sync", checkout], { encoding: "utf8" });
  assert.match(out, /Modified: 2\b/, "both hidden edits are parsed again");
  const check = contentCheck({
    db: path.join(checkout, ".codegraph", "codegraph.db"),
    root: checkout,
    engine,
  });
  assert.equal(check.ok, true, JSON.stringify(check));
});

// How many rows the stock sync rule would read and hash again: size or floor(mtime) differ from the file's.
function statMismatches(db, root) {
  let n = 0;
  for (const [file, row] of rows(db)) {
    const s = fs.statSync(path.join(root, file), { throwIfNoEntry: false });
    if (!s || s.size !== row.size || Math.floor(s.mtimeMs) !== Math.floor(row.modified_at)) n++;
  }
  return n;
}

test("the content check passes a fresh full build and names each kind of mismatch by count", () => {
  const { dir, commits } = repo(HISTORY);
  const db = baseOf(dir, commits[2]);
  const root = path.dirname(path.dirname(db));
  const clean = contentCheck({ db, root, engine });
  assert.equal(clean.ok, true, JSON.stringify(clean));
  assert.equal(clean.scanned, 4);

  const handle = new DatabaseSync(db);
  handle.prepare("UPDATE files SET content_hash = 'bad' WHERE path = 'a.ts'").run();
  handle.prepare("DELETE FROM files WHERE path = 'b.ts'").run();
  handle
    .prepare(
      "INSERT INTO files (path, content_hash, language, size, modified_at, indexed_at) VALUES ('gone.ts', 'x', 'fake', 1, 1, 1)"
    )
    .run();
  handle.close();
  const bad = contentCheck({ db, root, engine });
  assert.equal(bad.ok, false);
  assert.deepEqual(
    { hashMismatches: bad.hashMismatches, missingRows: bad.missingRows, extraRows: bad.extraRows },
    {
      hashMismatches: 1,
      missingRows: 1,
      extraRows: 1,
    }
  );
});

test("the content check reads files as CodeGraph does: an oversize file hashes as its stamp, an MPEG stream named .ts has no row", () => {
  const big = "x".repeat(1024 * 1024 + 5);
  const mpeg = Buffer.alloc(400, 0);
  mpeg[0] = 0x47;
  mpeg[188] = 0x47;
  const { dir, commits } = repo([{ "big.js": big, "clip.ts": mpeg, "a.ts": "a\n" }]);
  const db = baseOf(dir, commits[0]);
  const root = path.dirname(path.dirname(db));
  assert.equal(
    rows(db).get("big.js").content_hash,
    engine.hashContent(`codegraph:oversize:${big.length}`)
  );
  assert.equal(rows(db).has("clip.ts"), false, "CONTROL: CodeGraph stores no row for the stream");
  assert.equal(contentCheck({ db, root, engine }).ok, true);
});

// Where a string's bytes sit in a database file: the numbers of the table leaf pages that hold them.
function pagesHolding(file, text) {
  const bytes = fs.readFileSync(file);
  const needle = Buffer.from(text, "latin1");
  const pages = new Set();
  for (let at = bytes.indexOf(needle); at >= 0; at = bytes.indexOf(needle, at + 1)) {
    const page = Math.floor(at / 4096);
    if (bytes[page * 4096 + (page === 0 ? 100 : 0)] === 0x0d) pages.add(page);
  }
  return [...pages];
}

test("the content check reads every row of the table: a lost page write that leaves a file's old row beside its new one fails it", () => {
  // Enough files that the table spans several pages, so a.ts's row and the row sync appends sit on different pages.
  const files = { "a.ts": "a1\n" };
  for (let i = 0; i < 80; i++)
    files[`filler-${String(i).padStart(3, "0")}-${"x".repeat(40)}.ts`] = `f${i}\n`;
  const { dir, commits } = repo([files]);
  const db = baseOf(dir, commits[0]);
  const root = path.dirname(path.dirname(db));
  const handle = new DatabaseSync(db);
  // VACUUM with secure_delete writes each page afresh and zeroes freed space: no copy of a row survives in the free
  // space an earlier page split left.
  handle.exec(
    "PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode=DELETE; PRAGMA secure_delete=ON; VACUUM"
  );
  const old = handle
    .prepare("SELECT content_hash FROM files WHERE path = 'a.ts'")
    .get().content_hash;
  handle.close();
  assert.equal(contentCheck({ db, root, engine }).ok, true, "CONTROL: the fresh build passes");
  const holding = pagesHolding(db, old);
  assert.equal(holding.length, 1, "CONTROL: one page holds a.ts's row");
  const [page] = holding;
  const stale = Buffer.alloc(4096);
  const fd = fs.openSync(db, "r+");
  fs.readSync(fd, stale, 0, 4096, page * 4096);

  // Stock sync re-indexes a changed file by deleting its row and inserting a new one (a new rowid, at the table's end).
  write(root, { "a.ts": "a2\n" });
  const fresh = engine.hashContent("a2\n");
  const w = new DatabaseSync(db);
  w.prepare("DELETE FROM files WHERE path = 'a.ts'").run();
  w.prepare(
    "INSERT INTO files (path, content_hash, language, size, modified_at, indexed_at) VALUES ('a.ts', ?, 'fake', 3, 1, 1)"
  ).run(fresh);
  w.close();
  assert.notDeepEqual(pagesHolding(db, fresh), [page], "CONTROL: the new row sits on another page");
  // The lost write: the old row's page keeps its content from before sync.
  fs.writeSync(fd, stale, 0, 4096, page * 4096);
  fs.closeSync(fd);

  const r = new DatabaseSync(db, { readOnly: true });
  const byPath = r.prepare("SELECT content_hash FROM files WHERE path = 'a.ts'").get().content_hash;
  const inTable = r
    .prepare("SELECT content_hash FROM files NOT INDEXED WHERE path = 'a.ts'")
    .all()
    .map((x) => x.content_hash);
  const integrity = r.prepare("PRAGMA integrity_check").get().integrity_check;
  r.close();
  assert.equal(byPath, fresh, "CONTROL: a lookup by path reads the new row");
  assert.deepEqual(
    inTable.sort(),
    [old, fresh].sort(),
    "CONTROL: the table holds the old row beside the new one"
  );
  assert.notEqual(integrity, "ok", "CONTROL: SQLite calls the file damaged");

  const check = contentCheck({ db, root, engine });
  assert.equal(check.ok, false, JSON.stringify(check));
  assert.equal(check.hashMismatches, 1);
  assert.equal(check.duplicateRows, 1);
});

test("the checks print no path: their results are counts", () => {
  const { dir, commits } = repo(HISTORY);
  const db = baseOf(dir, commits[0]);
  const result = contentCheck({ db, root: path.dirname(path.dirname(db)), engine });
  for (const value of Object.values(result))
    assert.ok(typeof value === "number" || typeof value === "boolean", JSON.stringify(result));
  git(dir, "status");
});

// A checkout whose index misses one edit: a same-size edit of a.ts that carries its row's mtime, so stock sync skips it.
function staleIndex() {
  const { dir, commits } = repo(HISTORY);
  const db = baseOf(dir, commits[0]);
  const root = path.dirname(path.dirname(db));
  const row = rows(db).get("a.ts");
  const file = path.join(root, "a.ts");
  fs.writeFileSync(file, "aX\n");
  fs.utimesSync(file, row.modified_at / 1000, row.modified_at / 1000);
  execFileSync(FAKE_CLI, ["sync", root], { stdio: "ignore" });
  return { db, root };
}

test("when the content check fails, stock sync re-indexes the files it names, and the check runs again", () => {
  const { db, root } = staleIndex();
  assert.equal(
    contentCheck({ db, root, engine }).hashMismatches,
    1,
    "CONTROL: sync missed the edit"
  );
  const result = checkIndex({
    db,
    root,
    engine,
    env: { ...process.env, CODEGRAPH_BASE_CLI: FAKE_CLI },
  });
  assert.equal(result.ok, true, JSON.stringify(result));
  assert.equal(result.reindexed, 1);
  assert.equal(result.first.hashMismatches, 1);
  assert.equal(result.hashMismatches, 0);
  assert.equal(contentCheck({ db, root, engine }).ok, true);
  for (const value of [...Object.values(result), ...Object.values(result.first)])
    assert.ok(typeof value !== "string", "counts only, no path");
});

test("a re-index that does not repair the index leaves the check failed", () => {
  const { db, root } = staleIndex();
  const result = checkIndex({
    db,
    root,
    engine,
    env: { ...process.env, CODEGRAPH_BASE_CLI: FAKE_CLI, FAKE_SYNC_CORRUPT: "1" },
  });
  assert.equal(result.ok, false, JSON.stringify(result));
  assert.equal(result.reindexed, 1);
  assert.equal(result.hashMismatches, 1);
});

// Review 12, through the command itself: a same-size edit of a file whose mtime is the epoch, which sync skipped, so its
// row already holds modified_at 0. `codegraph-base check` must still make sync re-index it.
test("codegraph-base check repairs a missed same-size edit of a file whose mtime is the epoch", () => {
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[0]);
  const file = path.join(checkout, "a.ts");
  fs.utimesSync(file, 0, 0);
  execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  const db = path.join(checkout, ".codegraph", "codegraph.db");
  fs.writeFileSync(file, "aX\n");
  fs.utimesSync(file, 0, 0);
  execFileSync(FAKE_CLI, ["sync", checkout], { stdio: "ignore" });
  const row = rows(db).get("a.ts");
  assert.equal(row.modified_at, 0, "CONTROL: the row holds the epoch");
  assert.equal(row.size, fs.statSync(file).size, "CONTROL: the edit keeps the size");
  assert.equal(
    contentCheck({ db, root: checkout, engine }).hashMismatches,
    1,
    "CONTROL: sync missed the edit"
  );
  const result = run(["check", checkout], env());
  const shown = result.stdout + result.stderr;
  assert.equal(result.json?.first?.hashMismatches, 1, shown);
  assert.equal(result.json.reindexed, 1, shown);
  assert.equal(result.json.syncExit, 0, shown);
  assert.equal(result.json.hashMismatches, 0, shown);
  assert.equal(result.json.state, "match", shown);
  assert.equal(result.code, 0, shown);
  assert.equal(contentCheck({ db, root: checkout, engine }).ok, true);
});

test("a passing content check runs no sync", () => {
  const { dir, commits } = repo(HISTORY);
  const db = baseOf(dir, commits[0]);
  const root = path.dirname(path.dirname(db));
  const log = path.join(tmpdir(), "cli.log");
  const result = checkIndex({
    db,
    root,
    engine,
    env: { ...process.env, CODEGRAPH_BASE_CLI: FAKE_CLI, FAKE_CODEGRAPH_LOG: log },
  });
  assert.equal(result.ok, true);
  assert.equal(result.reindexed, 0);
  assert.equal(fs.existsSync(log), false);
});
