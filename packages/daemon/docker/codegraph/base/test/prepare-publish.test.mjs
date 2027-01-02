// How prepare publishes the index: it copies, aligns and syncs in a staging directory beside the index directory and
// renames the database into place, so a reader sees no index or a ready one (review H5), and the index directory keeps
// its other files and prepare's write holder (review 13). A receipt that cannot take its path leaves the index directory
// as it was, never with a new database and no receipt of it (review 3-8). The receipt names its database, and
// receiptFor reads it only beside that database, also after a kill between the two renames (review 4). indexReady is
// the launcher's test of "an index is here".
import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { dbExists, indexReady } from "../lib/check.mjs";
import { receiptFor } from "../lib/prepare.mjs";
import { HISTORY, index, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, FAKE_CLI, repo, TOOL, tmpdir } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";

// Starts the tool without waiting: { done } resolves to { code, stdout, stderr, json }.
function start(args, environment) {
  const child = spawn(process.execPath, ["--disable-warning=ExperimentalWarning", TOOL, ...args], {
    env: environment,
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (c) => {
    stdout += c;
  });
  child.stderr.on("data", (c) => {
    stderr += c;
  });
  const done = new Promise((resolve) =>
    child.on("close", (code) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").at(-1));
      } catch {}
      resolve({ code, stdout, stderr, json });
    })
  );
  return { child, done };
}

// The fake CLI's query in checkout: { code, out }.
function query(checkout, extra = {}) {
  const r = spawnSync(FAKE_CLI, ["query", checkout], {
    encoding: "utf8",
    env: { ...process.env, ...extra },
  });
  return { code: r.status, out: `${r.stdout}${r.stderr}` };
}

function schemaless(file) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const db = new DatabaseSync(file);
  db.exec("CREATE TABLE unrelated (x INTEGER); INSERT INTO unrelated VALUES (1);");
  db.close();
}

// An interrupted stock init: a database file without tables, whose tables are only in the write-ahead log beside it.
function interruptedInit(file) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const db = new DatabaseSync(file);
  db.exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;");
  db.exec("CREATE TABLE unrelated (x INTEGER); INSERT INTO unrelated VALUES (1);");
  const main = fs.readFileSync(file);
  const wal = fs.readFileSync(`${file}-wal`);
  db.close();
  fs.rmSync(`${file}-shm`, { force: true });
  fs.writeFileSync(file, main);
  fs.writeFileSync(`${file}-wal`, wal);
}

function stagingDirs(checkout) {
  return fs.readdirSync(checkout).filter((name) => name.startsWith(".codegraph-"));
}

test("a query while sync runs sees no index; the index appears ready, with its receipt, when prepare ends", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  // A database without CodeGraph's schema, as an interrupted init leaves: prepare replaces it at the rename.
  schemaless(path.join(checkout, ".codegraph", "codegraph.db"));
  const log = path.join(tmpdir(), "cli.log");
  const pause = pauseAt("fake-sync");
  const run = start(["prepare", checkout], { ...e, ...pause.env, FAKE_CODEGRAPH_LOG: log });
  try {
    await reached(pause.dir, "fake-sync");
    const db = path.join(checkout, ".codegraph", "codegraph.db");
    assert.equal(indexReady(db), false, "no index is visible while sync runs");
    const during = query(checkout);
    assert.notEqual(during.code, 0, `a query while sync runs found an index: ${during.out}`);
    assert.match(during.out, /not initialized/);
    const staging = stagingDirs(checkout);
    assert.equal(staging.length, 1, JSON.stringify(staging));
    assert.match(staging[0], /^\.codegraph-staging-[0-9a-f]+$/);
    assert.ok(fs.existsSync(path.join(checkout, staging[0], ".gitignore")));
  } finally {
    release(pause.dir, "fake-sync");
  }
  const result = await run.done;
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.state, "ready");
  const db = path.join(checkout, ".codegraph", "codegraph.db");
  assert.equal(indexReady(db), true);
  assert.equal(query(checkout).code, 0);
  assert.deepEqual(stagingDirs(checkout), [], "no staging or replaced directory is left");
  const receipt = JSON.parse(
    fs.readFileSync(path.join(checkout, ".codegraph", "base-receipt.json"), "utf8")
  );
  assert.equal(receipt.generation, result.json.generation);
  assert.deepEqual(receiptFor(path.join(checkout, ".codegraph")), receipt, "receiptFor reads it");
  assert.equal(fs.statSync(db).mode & 0o777, 0o644);
  assert.ok(
    fs
      .readFileSync(path.join(checkout, ".codegraph", ".gitignore"), "utf8")
      .includes("*\n!.gitignore\n")
  );
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "rebuild.pid")), false);
  assert.deepEqual(
    fs.readFileSync(log, "utf8").trim().split("\n"),
    [`sync ${checkout}`],
    "stock sync ran once, and no init"
  );
});

test("prepare publishes into the index directory CODEGRAPH_DIR names, and stock sync runs in the staging directory", async () => {
  const name = ".codegraph-worktree-0123456789abcdef01234567";
  const e = env({ CODEGRAPH_DIR: name });
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const pause = pauseAt("fake-sync");
  const run = start(["prepare", checkout], { ...e, ...pause.env });
  try {
    await reached(pause.dir, "fake-sync");
    const staging = stagingDirs(checkout).filter((n) => n.startsWith(".codegraph-staging-"));
    assert.equal(staging.length, 1);
    assert.equal(indexReady(path.join(checkout, staging[0], "codegraph.db")), true);
    assert.equal(fs.existsSync(path.join(checkout, name, "codegraph.db")), false);
  } finally {
    release(pause.dir, "fake-sync");
  }
  const result = await run.done;
  assert.equal(result.code, 0, result.stderr);
  assert.equal(indexReady(path.join(checkout, name, "codegraph.db")), true);
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph")), false);
  assert.deepEqual(stagingDirs(checkout), [name]);
  assert.equal(query(checkout, { CODEGRAPH_DIR: name }).code, 0);
});

test("prepare keeps the index directory's other files: an auxiliary file and a custom ignore file keep their bytes", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const indexDir = path.join(checkout, ".codegraph");
  fs.mkdirSync(indexDir);
  const keep = "notes a user keeps beside the index\n";
  const ignore = "# local rules\n*\n!.gitignore\n!keep.txt\n";
  fs.writeFileSync(path.join(indexDir, "keep.txt"), keep);
  fs.writeFileSync(path.join(indexDir, ".gitignore"), ignore);
  const result = await start(["prepare", checkout], e).done;
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.state, "ready");
  assert.equal(indexReady(path.join(indexDir, "codegraph.db")), true);
  assert.equal(query(checkout).code, 0);
  assert.equal(
    fs.existsSync(path.join(indexDir, "keep.txt")) &&
      fs.readFileSync(path.join(indexDir, "keep.txt"), "utf8"),
    keep,
    "keep.txt kept its bytes"
  );
  assert.equal(
    fs.readFileSync(path.join(indexDir, ".gitignore"), "utf8"),
    ignore,
    "the custom ignore file kept its bytes"
  );
  assert.deepEqual(stagingDirs(checkout), []);
});

test("an interrupted init's write-ahead log does not reach the published index", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const db = path.join(checkout, ".codegraph", "codegraph.db");
  interruptedInit(db);
  assert.ok(fs.statSync(`${db}-wal`).size > 0, "CONTROL: the old database has a write-ahead log");
  const result = await start(["prepare", checkout], e).done;
  assert.equal(result.code, 0, result.stdout);
  assert.equal(indexReady(db), true, "the old log changed the published index");
  const q = query(checkout);
  assert.equal(q.code, 0, q.out);
  assert.match(q.out, /files: [1-9]/);
});

test("prepare's write holder stays at its path in the index directory while the index is published", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const holder = path.join(checkout, ".codegraph", "rebuild.pid");
  const pause = pauseAt("published");
  const run = start(["prepare", checkout], { ...e, ...pause.env });
  try {
    const pid = await reached(pause.dir, "published");
    assert.equal(
      indexReady(path.join(checkout, ".codegraph", "codegraph.db")),
      true,
      "CONTROL: the index is published"
    );
    assert.ok(fs.existsSync(holder), "the write holder left the index directory at publication");
    assert.equal(JSON.parse(fs.readFileSync(holder, "utf8")).pid, pid);
  } finally {
    release(pause.dir, "published");
  }
  const result = await run.done;
  assert.equal(result.code, 0, result.stderr);
  assert.equal(fs.existsSync(holder), false, "the write holder is let go");
});

test("a failed stock sync leaves no index and no staging directory", () => {
  const e = env({ CODEGRAPH_BASE_CLI: path.join(tmpdir(), "missing-cli") });
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish({ ...e, CODEGRAPH_BASE_CLI: FAKE_CLI }, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const result = spawnSync(process.execPath, [TOOL, "prepare", checkout], {
    env: e,
    encoding: "utf8",
  });
  assert.equal(result.status, 2, result.stdout);
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
  assert.deepEqual(stagingDirs(checkout), []);
});

// What the index directory holds of the files that publication replaces: the database, its sidecars and the receipt,
// each by its bytes (base64), or "directory".
function published(indexDir) {
  const state = {};
  for (const name of [
    "codegraph.db",
    "codegraph.db-wal",
    "codegraph.db-shm",
    "codegraph.db-journal",
    "base-receipt.json",
  ]) {
    const file = path.join(indexDir, name);
    if (!fs.existsSync(file)) continue;
    state[name] = fs.statSync(file).isDirectory()
      ? "directory"
      : fs.readFileSync(file).toString("base64");
  }
  return state;
}

// A checkout at HISTORY's third commit whose buckets hold a base of its second, with earlier(indexDir) run first.
function checkoutWith(earlier) {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const indexDir = path.join(checkout, ".codegraph");
  fs.mkdirSync(indexDir);
  earlier(indexDir);
  return { e, checkout, indexDir };
}

const EARLIER = [
  ["no database", () => {}],
  [
    "the database that an interrupted init left, with its log",
    (indexDir) => interruptedInit(path.join(indexDir, "codegraph.db")),
  ],
];

for (const [earlier, make] of EARLIER)
  test(`a directory at the receipt's path fails prepare before it replaces the database: the checkout keeps ${earlier} (review 3-8)`, async () => {
    const { e, checkout, indexDir } = checkoutWith((dir) => {
      make(dir);
      fs.mkdirSync(path.join(dir, "base-receipt.json"));
    });
    const before = published(indexDir);
    // The publish pause point, let go in advance: prepare passes it on its way to replace the database, and writes
    // publish.reached when it does.
    const pause = pauseAt("publish");
    release(pause.dir, "publish");
    const result = await start(["prepare", checkout], { ...e, ...pause.env }).done;
    assert.deepEqual(
      published(indexDir),
      before,
      `prepare changed what the index directory held: ${result.stdout}`
    );
    assert.equal(
      fs.existsSync(path.join(pause.dir, "publish.reached")),
      false,
      "prepare went on to replace the database with a directory at the receipt's path"
    );
    assert.equal(result.code, 2, result.stdout);
    assert.equal(result.json.state, "error");
    assert.deepEqual(stagingDirs(checkout), []);
  });

// What a reader finds in the index directory: the database's inode and the rows of its table unrelated (null for each
// when there is no database), and the receipt's bytes (null when there is none). The reader is read-only, so it folds
// no log into the database. Publication folds the log of the database in place into it before it sets the log aside
// (review 4), so the files' bytes change while what a reader finds does not.
function seen(indexDir) {
  const file = path.join(indexDir, "codegraph.db");
  const receipt = path.join(indexDir, "base-receipt.json");
  let ino = null;
  let rows = null;
  if (fs.existsSync(file)) {
    ino = fs.statSync(file).ino;
    const db = new DatabaseSync(file, { readOnly: true });
    try {
      rows = db
        .prepare("SELECT x FROM unrelated")
        .all()
        .map((row) => row.x);
    } finally {
      db.close();
    }
  }
  return { ino, rows, receipt: fs.existsSync(receipt) ? fs.readFileSync(receipt, "utf8") : null };
}

for (const [earlier, make] of [
  ...EARLIER,
  [
    "the database that an interrupted init left, with its log and a receipt",
    (indexDir) => {
      interruptedInit(path.join(indexDir, "codegraph.db"));
      fs.writeFileSync(path.join(indexDir, "base-receipt.json"), '{"state":"ready"}\n');
    },
  ],
])
  test(`a database whose rename fails after the receipt's puts back ${earlier} (reviews 3-8 and 4)`, async () => {
    const { e, checkout, indexDir } = checkoutWith(make);
    const before = seen(indexDir);
    const pause = pauseAt("publish");
    const run = start(["prepare", checkout], { ...e, ...pause.env });
    try {
      await reached(pause.dir, "publish");
      // prepare has checked the receipt's path; the staged database goes, so its rename fails after the receipt's.
      const staging = stagingDirs(checkout);
      assert.equal(staging.length, 1, JSON.stringify(staging));
      fs.rmSync(path.join(checkout, staging[0], "codegraph.db"));
    } finally {
      release(pause.dir, "publish");
    }
    const result = await run.done;
    assert.deepEqual(
      seen(indexDir),
      before,
      `prepare did not put back what the index directory held: ${result.stdout}`
    );
    assert.equal(result.code, 2, result.stdout);
    assert.equal(result.json.state, "error");
    assert.deepEqual(stagingDirs(checkout), []);
  });

// A checkout at HISTORY's third commit that holds the index of a first base, G0 of its first commit, with G0's
// receipt, and buckets whose newest base is now G1, of its second commit, which the next prepare installs.
// { e, checkout, indexDir, earlier: G0, newer: G1, earlierIno: the inode of G0's database in the checkout }.
async function reinstall() {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const first = await start(["prepare", checkout], e).done;
  assert.equal(first.code, 0, `CONTROL: the first base is installed: ${first.stdout}`);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const newer = (await index(e)).entries.at(-1).generation;
  assert.notEqual(newer, first.json.generation, "CONTROL: the buckets' newest base is another");
  const indexDir = path.join(checkout, ".codegraph");
  const earlierIno = fs.statSync(path.join(indexDir, "codegraph.db")).ino;
  return { e, checkout, indexDir, earlier: first.json.generation, newer, earlierIno };
}

// The kill points of a publication: between its two renames, and just after the database's rename.
for (const point of ["between-renames", "database-renamed"])
  test(`a prepare killed at ${point} leaves no receipt of another base than the database's (review 4)`, async () => {
    const { e, checkout, indexDir, earlier, newer, earlierIno } = await reinstall();
    const pause = pauseAt(point);
    const run = start(["prepare", checkout], { ...e, ...pause.env });
    try {
      const pid = await reached(pause.dir, point);
      assert.equal(pid, run.child.pid, "the pod step itself stopped there");
      run.child.kill("SIGKILL");
      await run.done;
    } finally {
      release(pause.dir, point);
    }
    const db = path.join(indexDir, "codegraph.db");
    const base = fs.statSync(db).ino === earlierIno ? earlier : newer;
    const receipt = receiptFor(indexDir);
    const file = JSON.parse(fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8"));
    assert.ok(
      receipt === null || receipt.generation === base,
      `the receipt names generation ${receipt?.generation} beside the database of ${base} (earlier ${earlier}, newer ${newer})`
    );
    // Where each kill stops: between the renames, the new receipt is in place beside the earlier database, and
    // receiptFor gives the earlier base's receipt, which it keeps as its previous one; just after the database's
    // rename, both are the newer base's.
    if (point === "between-renames") {
      assert.equal(base, earlier, "CONTROL: the earlier database is still in place");
      assert.equal(file.generation, newer, "CONTROL: the newer receipt is in place");
      assert.equal(
        receipt?.generation,
        earlier,
        "the earlier base's receipt is not read beside the earlier base's database"
      );
    } else {
      assert.equal(base, newer, "CONTROL: the newer database is in place");
      assert.equal(receipt?.generation, newer, "the committed publication's receipt is not read");
    }
    assert.equal(indexReady(db), true);
  });

test("a whole publication over an earlier base leaves the newer base's receipt alone in the file (review 4)", async () => {
  const { e, checkout, indexDir, newer } = await reinstall();
  const result = await start(["prepare", checkout], e).done;
  assert.equal(result.code, 0, result.stdout);
  const file = JSON.parse(fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8"));
  assert.equal(file.generation, newer);
  assert.equal("previous" in file, false, "the receipt keeps its previous one after the commit");
  assert.deepEqual(receiptFor(indexDir), file);
});

// FreshReview6812 pass 4: the rewrite that drops previous after the commit failed the pod step (exit 2) although the
// newer base was in place with its receipt readable.
test("a publication whose receipt rewrite fails after the commit stands: prepare succeeds with the newer base's receipt (review 4)", async () => {
  const { e, checkout, indexDir, newer, earlierIno } = await reinstall();
  const pause = pauseAt("database-renamed");
  const run = start(["prepare", checkout], { ...e, ...pause.env });
  try {
    await reached(pause.dir, "database-renamed");
    // The rewrite writes the receipt at this path in the staging directory first: a directory there makes it fail.
    const staging = stagingDirs(checkout);
    assert.equal(staging.length, 1, JSON.stringify(staging));
    fs.mkdirSync(path.join(checkout, staging[0], "base-receipt.json"));
  } finally {
    release(pause.dir, "database-renamed");
  }
  const result = await run.done;
  const db = path.join(indexDir, "codegraph.db");
  const file = JSON.parse(fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8"));
  assert.notEqual(fs.statSync(db).ino, earlierIno, "CONTROL: the newer database is in place");
  assert.equal(
    file.previous?.generation !== undefined,
    true,
    "CONTROL: the rewrite did not happen"
  );
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.state, "ready", result.stdout);
  assert.equal(
    receiptFor(indexDir)?.generation,
    newer,
    "the committed publication's receipt is not read"
  );
  assert.deepEqual(stagingDirs(checkout), []);
});

// A writer that commits a row, 47 in table fixture, to the database at file, in its write-ahead log only, and dies by
// SIGKILL, so no checkpoint on close folds the log into the database.
async function commitToLog(file) {
  const writer = spawn(
    process.execPath,
    [
      "--disable-warning=ExperimentalWarning",
      "-e",
      `const { DatabaseSync } = require("node:sqlite");
const db = new DatabaseSync(process.argv[1]);
db.exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE fixture (v INTEGER); INSERT INTO fixture VALUES (47);");
process.stdout.write("committed\\n");
setInterval(() => {}, 1000);`,
      file,
    ],
    { stdio: ["ignore", "pipe", "inherit"] }
  );
  const closed = new Promise((resolve) => writer.on("close", resolve));
  await new Promise((resolve, reject) => {
    writer.stdout.on("data", resolve);
    writer.on("close", () => reject(new Error("the writer ended before it committed")));
  });
  writer.kill("SIGKILL");
  await closed;
}

// What a fresh reader of the database at file reads of table fixture: its row's value, "no row", or the error.
function fixtureRow(file, options = {}) {
  let db;
  try {
    db = new DatabaseSync(file, options);
    return db.prepare("SELECT v FROM fixture").get()?.v ?? "no row";
  } catch (error) {
    return `${error.code}: ${error.message}`;
  } finally {
    db?.close();
  }
}

test("a prepare killed after it sets the sidecars of the database in place aside leaves its committed rows readable (review 4)", async () => {
  const { e, checkout, indexDir, earlierIno } = await reinstall();
  const db = path.join(indexDir, "codegraph.db");
  await commitToLog(db);
  assert.equal(fixtureRow(db, { readOnly: true }), 47, "CONTROL: a reader reads the committed row");
  const alone = path.join(tmpdir(), "alone.db");
  fs.copyFileSync(db, alone);
  assert.match(
    String(fixtureRow(alone)),
    /no such table/,
    "CONTROL: the row is only in the log, not in the database file"
  );
  const pause = pauseAt("sidecars-aside");
  const run = start(["prepare", checkout], { ...e, ...pause.env });
  try {
    const pid = await reached(pause.dir, "sidecars-aside");
    assert.equal(pid, run.child.pid, "the pod step itself stopped there");
    run.child.kill("SIGKILL");
    await run.done;
  } finally {
    release(pause.dir, "sidecars-aside");
  }
  assert.equal(fs.statSync(db).ino, earlierIno, "CONTROL: the earlier database is still in place");
  assert.equal(
    fixtureRow(db),
    47,
    "a reader does not read the row committed to the database in place"
  );
});

test("a database in place whose log does not fold fails prepare before it changes the index directory (review 4)", async () => {
  const { e, checkout, indexDir, earlierIno } = await reinstall();
  const db = path.join(indexDir, "codegraph.db");
  const receipt = path.join(indexDir, "base-receipt.json");
  await commitToLog(db);
  const before = fs.readFileSync(receipt, "utf8");
  // A reader in a read transaction reads from the log, which no checkpoint can empty until it ends.
  const reader = new DatabaseSync(db, { readOnly: true });
  let result;
  try {
    reader.exec("BEGIN");
    assert.equal(
      reader.prepare("SELECT v FROM fixture").get()?.v,
      47,
      "CONTROL: the reader reads the row"
    );
    result = await start(["prepare", checkout], e).done;
  } finally {
    reader.close();
  }
  assert.equal(result.code, 2, result.stdout);
  assert.equal(result.json.state, "error");
  assert.equal(result.json.reason, "the index in place did not fold its log into it");
  assert.equal(fs.statSync(db).ino, earlierIno, "prepare replaced the database in place");
  assert.equal(fs.readFileSync(receipt, "utf8"), before, "prepare changed the receipt");
  assert.equal(
    fixtureRow(db),
    47,
    "a reader does not read the row committed to the database in place"
  );
  assert.deepEqual(stagingDirs(checkout), []);
});

test("receiptFor gives the receipt only when it names the device and inode of the index directory's database (review 4)", () => {
  const dir = tmpdir();
  const db = path.join(dir, "codegraph.db");
  const file = path.join(dir, "base-receipt.json");
  const other = path.join(dir, "other.db");
  fs.writeFileSync(db, "a database\n");
  fs.writeFileSync(other, "another file\n");
  const identity = (f) => {
    const s = fs.statSync(f, { bigint: true });
    return { dev: String(s.dev), ino: String(s.ino) };
  };
  const write = (database, previous) =>
    fs.writeFileSync(
      file,
      `${JSON.stringify({ state: "ready", generation: "g", database, previous })}\n`
    );
  write(identity(db));
  assert.deepEqual(
    receiptFor(dir),
    { state: "ready", generation: "g", database: identity(db) },
    "CONTROL: a receipt that names the database"
  );
  write(identity(other));
  assert.equal(receiptFor(dir), null, "a receipt that names another inode");
  write(undefined);
  assert.equal(receiptFor(dir), null, "a receipt that names no database");
  const earlier = { state: "ready", generation: "f", database: identity(db) };
  write(identity(other), earlier);
  assert.deepEqual(
    receiptFor(dir),
    earlier,
    "a receipt of another database, whose previous names this one"
  );
  write(identity(other), { ...earlier, database: identity(other) });
  assert.equal(receiptFor(dir), null, "a receipt and its previous, both of another database");
  write(identity(db), earlier);
  assert.deepEqual(
    receiptFor(dir),
    { state: "ready", generation: "g", database: identity(db) },
    "a receipt of this database comes without its previous one"
  );
  write(identity(db));
  // A rebuild writes a new file and renames it over the database: a new inode.
  fs.writeFileSync(`${db}.new`, "a rebuilt database\n");
  fs.renameSync(`${db}.new`, db);
  assert.equal(receiptFor(dir), null, "a receipt of the database that a new file replaced");
  write(identity(db));
  fs.rmSync(db);
  assert.equal(receiptFor(dir), null, "a receipt with no database");
  fs.writeFileSync(db, "a database\n");
  fs.rmSync(file);
  assert.equal(receiptFor(dir), null, "no receipt");
});

test("indexReady (and dbExists, the same function) is true only for a database with CodeGraph's schema", () => {
  assert.equal(dbExists, indexReady);
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[0]);
  const db = path.join(checkout, ".codegraph", "codegraph.db");
  assert.equal(indexReady(db), false, "no file");
  fs.mkdirSync(path.dirname(db), { recursive: true });
  fs.writeFileSync(db, "");
  assert.equal(indexReady(db), false, "an empty file");
  fs.writeFileSync(db, "not sqlite at all, but more than one hundred bytes long. ".repeat(4));
  assert.equal(indexReady(db), false, "not SQLite");
  fs.rmSync(db);
  schemaless(db);
  assert.ok(fs.statSync(db).size > 0, "CONTROL: a nonempty SQLite file");
  assert.equal(dbExists(db), false, "a database without CodeGraph's schema is no index");
  fs.rmSync(db);
  execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  assert.equal(indexReady(db), true, "a full build");
});

test("the fake CLI reads CODEGRAPH_DIR as stock 1.6.4 does: a trimmed name of one component, else .codegraph", () => {
  const { dir, commits } = repo(HISTORY);
  for (const [value, want] of [
    ["  .codegraph-x  ", ".codegraph-x"],
    ["a/b", ".codegraph"],
    ["..", ".codegraph"],
    [".", ".codegraph"],
    ["", ".codegraph"],
  ]) {
    const checkout = checkoutAt(dir, commits[0]);
    execFileSync(FAKE_CLI, ["init", checkout], {
      stdio: "ignore",
      env: { ...process.env, CODEGRAPH_DIR: value },
    });
    assert.equal(
      indexReady(path.join(checkout, want, "codegraph.db")),
      true,
      JSON.stringify(value)
    );
  }
});
