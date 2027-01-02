// How prepare publishes the index: it copies, aligns and syncs in a staging directory beside the index directory and
// renames the database into place, so a reader sees no index or a ready one (review H5), and the index directory keeps
// its other files and prepare's write holder (review 13). A receipt that cannot take its path leaves the index directory
// as it was, never with a new database and no receipt of it (review 3-8). indexReady is the launcher's test of "an index
// is here".
import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { dbExists, indexReady } from "../lib/check.mjs";
import { HISTORY, publish } from "./flow-helpers.mjs";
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
  test(`a receipt whose rename fails after the database's puts back ${earlier} (review 3-8)`, async () => {
    const { e, checkout, indexDir } = checkoutWith(make);
    const before = published(indexDir);
    const pause = pauseAt("publish");
    const run = start(["prepare", checkout], { ...e, ...pause.env });
    try {
      await reached(pause.dir, "publish");
      // prepare has checked the receipt's path; the staged receipt goes, so its rename fails after the database's.
      const staging = stagingDirs(checkout);
      assert.equal(staging.length, 1, JSON.stringify(staging));
      fs.rmSync(path.join(checkout, staging[0], "base-receipt.json"));
    } finally {
      release(pause.dir, "publish");
    }
    const result = await run.done;
    assert.deepEqual(
      published(indexDir),
      before,
      `prepare left a database that its receipt does not name: ${result.stdout}`
    );
    assert.equal(result.code, 2, result.stdout);
    assert.equal(result.json.state, "error");
    assert.deepEqual(stagingDirs(checkout), []);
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
