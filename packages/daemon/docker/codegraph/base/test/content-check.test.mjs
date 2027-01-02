// The content check (R8) that prepare runs after sync and the check command runs on a checkout: does every scanned file
// have exactly one row with its hash? The alignment rows are in check.test.mjs; one file each, so each Bazel target
// stays within the small size's 60 s.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { contentCheck } from "../lib/check.mjs";
import { loadEngine } from "../lib/engine.mjs";
import { checkoutAt, FAKE_CLI, FAKE_ENGINE, git, repo, write } from "./helpers.mjs";

const engine = loadEngine(FAKE_ENGINE);

// A full build of commit in a checkout of its own: the path of its codegraph.db.
function baseOf(source, commit) {
  const dir = checkoutAt(source, commit);
  execFileSync(FAKE_CLI, ["init", "--yes", "--local-only", dir], { stdio: "ignore" });
  return path.join(dir, ".codegraph", "codegraph.db");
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
  for (let i = 0; i < 80; i++) files[`filler-${String(i).padStart(3, "0")}-${"x".repeat(40)}.ts`] = `f${i}\n`;
  const { dir, commits } = repo([files]);
  const db = baseOf(dir, commits[0]);
  const root = path.dirname(path.dirname(db));
  const handle = new DatabaseSync(db);
  // VACUUM with secure_delete writes each page afresh and zeroes freed space: no copy of a row survives in the free
  // space an earlier page split left.
  handle.exec("PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode=DELETE; PRAGMA secure_delete=ON; VACUUM");
  const old = handle.prepare("SELECT content_hash FROM files WHERE path = 'a.ts'").get().content_hash;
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
  const inTable = r.prepare("SELECT content_hash FROM files NOT INDEXED WHERE path = 'a.ts'").all().map((x) => x.content_hash);
  const integrity = r.prepare("PRAGMA integrity_check").get().integrity_check;
  r.close();
  assert.equal(byPath, fresh, "CONTROL: a lookup by path reads the new row");
  assert.deepEqual(inTable.sort(), [old, fresh].sort(), "CONTROL: the table holds the old row beside the new one");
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
