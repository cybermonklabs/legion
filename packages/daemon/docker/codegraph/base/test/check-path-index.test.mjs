// The content check (R8) reads the files table's indexes as well as its rows. A lost write to an index page leaves every
// row right while a lookup through that index (stock sync's lookup by path, its REPLACE) misses a row or reads a wrong
// one, so the check must fail, and prepare's gate must fall back to a full copy although the check names no file.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { contentCheck, forceReindex } from "../lib/check.mjs";
import { loadEngine } from "../lib/engine.mjs";
import { cowEnv, POINTER_MAGIC } from "./cow.mjs";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, FAKE_CLI, FAKE_ENGINE, repo, run, tmpdir, write } from "./helpers.mjs";

const engine = loadEngine(FAKE_ENGINE);
const PAGE = 4096;

// A full build of files, in DELETE journal mode so each write lands in the database file itself.
function base(files) {
  const { dir } = repo([files]);
  execFileSync(FAKE_CLI, ["init", "--yes", "--local-only", dir], { stdio: "ignore" });
  const db = path.join(dir, ".codegraph", "codegraph.db");
  const handle = new DatabaseSync(db);
  handle.exec("PRAGMA journal_mode=DELETE");
  assert.equal(handle.prepare("PRAGMA page_size").get().page_size, PAGE);
  handle.close();
  return { dir, db };
}

// Runs change on db and then puts back the page the index named index had before it, as a page write the layer lost.
// The index must fit in its root page (a leaf), so that page alone holds every entry the change moves.
function loseIndexWrite(db, index, change) {
  const handle = new DatabaseSync(db);
  const root = handle
    .prepare("SELECT rootpage FROM sqlite_master WHERE name = ?")
    .get(index).rootpage;
  const before = Buffer.from(fs.readFileSync(db).subarray((root - 1) * PAGE, root * PAGE));
  assert.equal(before[0], 0x0a, "CONTROL: the index's root page is its only (leaf) page");
  change(handle);
  handle.close();
  const after = fs.readFileSync(db).subarray((root - 1) * PAGE, root * PAGE);
  assert.notDeepEqual(after, before, "CONTROL: the change writes the index page");
  const fd = fs.openSync(db, "r+");
  try {
    fs.writeSync(fd, before, 0, PAGE, (root - 1) * PAGE);
  } finally {
    fs.closeSync(fd);
  }
}

function integrity(db) {
  const handle = new DatabaseSync(db, { readOnly: true });
  try {
    return handle
      .prepare("PRAGMA integrity_check")
      .all()
      .map((r) => r.integrity_check);
  } finally {
    handle.close();
  }
}

function assertCountsOnly(result) {
  for (const value of Object.values(result))
    assert.ok(typeof value === "number" || typeof value === "boolean", JSON.stringify(result));
}

test("a stale page of the files path index fails the content check although every row is right", () => {
  const { dir, db } = base({ "a.ts": "a1\n" });
  fs.renameSync(path.join(dir, "a.ts"), path.join(dir, "b.ts"));
  loseIndexWrite(db, "sqlite_autoindex_files_1", (handle) =>
    handle.prepare("UPDATE files SET path = 'b.ts' WHERE path = 'a.ts'").run()
  );
  const damaged = new DatabaseSync(db, { readOnly: true });
  try {
    assert.deepEqual(
      damaged
        .prepare("SELECT path FROM files NOT INDEXED")
        .all()
        .map((r) => r.path),
      ["b.ts"],
      "CONTROL: the table holds the right row"
    );
    assert.equal(
      damaged.prepare("SELECT path FROM files WHERE path = ?").get("b.ts"),
      undefined,
      "CONTROL: a lookup by path misses it"
    );
  } finally {
    damaged.close();
  }
  assert.notDeepEqual(integrity(db), ["ok"], "CONTROL: SQLite calls the file damaged");

  const named = new Set();
  const result = contentCheck({ db, root: dir, engine, named });
  assert.equal(result.ok, false, JSON.stringify(result));
  assert.ok(result.integrityErrors > 0, JSON.stringify(result));
  assert.equal(
    result.hashMismatches + result.missingRows + result.extraRows + result.duplicateRows,
    0
  );
  assert.equal(named.size, 0, "every row is right: the check names no file");
  assertCountsOnly(result);
});

test("the healthy rename passes the content check: the index check sees no fault where there is none", () => {
  const { dir, db } = base({ "a.ts": "a1\n" });
  fs.renameSync(path.join(dir, "a.ts"), path.join(dir, "b.ts"));
  const handle = new DatabaseSync(db);
  handle.prepare("UPDATE files SET path = 'b.ts' WHERE path = 'a.ts'").run();
  handle.close();
  const result = contentCheck({ db, root: dir, engine });
  assert.equal(result.ok, true, JSON.stringify(result));
  assert.equal(result.integrityErrors, 0);
});

test("a stale page of another index of files (CodeGraph's idx_files_modified_at) fails the content check", () => {
  const { dir, db } = base({ "a.ts": "a1\n", "b.ts": "b1\n" });
  // CodeGraph 1.6.4's schema.sql creates it; the fake engine's schema has the path index only.
  const handle = new DatabaseSync(db);
  handle.exec("CREATE INDEX idx_files_modified_at ON files(modified_at)");
  handle.close();
  assert.equal(contentCheck({ db, root: dir, engine }).ok, true, "CONTROL: the fresh build passes");
  // alignStats writes modified_at of every row, so every page of this index changes in prepare.
  loseIndexWrite(db, "idx_files_modified_at", (h) =>
    h.prepare("UPDATE files SET modified_at = 7 WHERE path = 'a.ts'").run()
  );
  const damaged = new DatabaseSync(db, { readOnly: true });
  try {
    assert.equal(
      damaged.prepare("SELECT modified_at FROM files WHERE path = 'a.ts'").get().modified_at,
      7,
      "CONTROL: the row is right"
    );
    assert.equal(
      damaged
        .prepare(
          "SELECT count(*) AS n FROM files INDEXED BY idx_files_modified_at WHERE modified_at = 7"
        )
        .get().n,
      0,
      "CONTROL: a lookup through the index misses it"
    );
  } finally {
    damaged.close();
  }
  const result = contentCheck({ db, root: dir, engine });
  assert.equal(result.ok, false, JSON.stringify(result));
  assert.ok(result.integrityErrors > 0, JSON.stringify(result));
});

test("prepare's re-index does not hide a stale index page: the check after forceReindex and sync fails again", () => {
  const { dir, db } = base({ "a.ts": "a1\n" });
  fs.renameSync(path.join(dir, "a.ts"), path.join(dir, "b.ts"));
  loseIndexWrite(db, "sqlite_autoindex_files_1", (handle) =>
    handle.prepare("UPDATE files SET path = 'b.ts' WHERE path = 'a.ts'").run()
  );
  const named = new Set();
  assert.equal(contentCheck({ db, root: dir, engine, named }).ok, false);
  // cowInstall's steps after a failed check: invalidate the named rows (none here), sync, check again.
  forceReindex(db, named);
  execFileSync(FAKE_CLI, ["sync", dir], { stdio: "ignore" });
  const still = contentCheck({ db, root: dir, engine });
  assert.equal(still.ok, false, JSON.stringify(still));
});

// A stock CLI whose sync, when codegraph.db is a pointer, loses its write to the root page of the files path index:
// after the fake CLI's sync it clears that block's bit in the container's bitmap (from byte 4096, bit block % 8 of byte
// block / 8: cgcow.c bit_is_set), so the layer reads the base's page again, with the paths from before sync, while the
// table pages sync wrote stay. marker gets a line for each write lost, the control that the fault fired.
function losingCli(marker) {
  const file = path.join(tmpdir(), "codegraph");
  fs.writeFileSync(
    file,
    `#!${process.execPath}
const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");
const { DatabaseSync } = require("node:sqlite");
const args = process.argv.slice(2);
const sync = spawnSync(${JSON.stringify(FAKE_CLI)}, args, { stdio: "inherit" });
if (args[0] === "sync" && sync.status === 0) {
  const dir = path.join(args[1], process.env.CODEGRAPH_DIR || ".codegraph");
  const db = path.join(dir, "codegraph.db");
  const head = Buffer.alloc(16);
  const fd = fs.openSync(db, "r");
  fs.readSync(fd, head, 0, 16, 0);
  fs.closeSync(fd);
  if (head.toString("latin1") === ${JSON.stringify(POINTER_MAGIC)}) {
    const handle = new DatabaseSync(db, { readOnly: true });
    const root = handle.prepare("SELECT rootpage FROM sqlite_master WHERE name = 'sqlite_autoindex_files_1'").get().rootpage;
    handle.close();
    const container = fs.readdirSync(dir).find((n) => /^codegraph\\.db\\.cgcow-[0-9a-f]{32}$/.test(n));
    const block = root - 1;
    const at = ${PAGE} + Math.floor(block / 8);
    const bit = 1 << (block % 8);
    const cfd = fs.openSync(path.join(dir, container), "r+");
    const byte = Buffer.alloc(1);
    fs.readSync(cfd, byte, 0, 1, at);
    if (byte[0] & bit) {
      byte[0] &= ~bit;
      fs.writeSync(cfd, byte, 0, 1, at);
      fs.appendFileSync(${JSON.stringify(marker)}, "lost\\n");
    }
    fs.closeSync(cfd);
  }
}
process.exit(sync.status ?? 1);
`,
    { mode: 0o755 }
  );
  return file;
}

test("prepare falls back to a full copy when the layer loses a write to the files path index", () => {
  const e = cowEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  write(checkout, { "new.ts": "untracked\n" });
  const log = path.join(tmpdir(), "cli.log");
  const marker = path.join(tmpdir(), "lost");
  const result = run(["prepare", checkout], {
    ...e,
    CODEGRAPH_BASE_CLI: losingCli(marker),
    FAKE_CODEGRAPH_LOG: log,
  });
  assert.equal(result.code, 0, result.stderr);
  assert.ok(fs.existsSync(marker), "CONTROL: the layer lost the index page's write");
  const r = result.json;
  assert.equal(r.mode, "copy", JSON.stringify(r));
  assert.equal(r.fallback.from, "cow");
  assert.equal(r.fallback.reason, "content-check");
  assert.equal(
    r.fallback.forced,
    0,
    "the check names no file, and prepare falls back all the same"
  );
  assert.equal(r.fallback.contentCheck.ok, false);
  assert.equal(
    r.fallback.contentCheck.hashMismatches +
      r.fallback.contentCheck.missingRows +
      r.fallback.contentCheck.extraRows +
      r.fallback.contentCheck.duplicateRows,
    0,
    "every row is right: only the index is stale"
  );
  assert.equal(r.contentCheck.ok, true, "the full copy passes");
  const syncs = fs
    .readFileSync(log, "utf8")
    .split("\n")
    .filter((l) => l.startsWith("sync "));
  assert.equal(syncs.length, 3, "cow, cow again, then the copy");
  assert.deepEqual(integrity(path.join(checkout, ".codegraph", "codegraph.db")), ["ok"]);
  for (const text of [result.stdout, result.stderr])
    assert.ok(!/new\.ts|b\.ts|e\.ts|a\.ts/.test(text), "no repository path in the output");
});
