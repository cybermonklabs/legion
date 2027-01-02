// R14 in cow mode (review 3-1): cow mode never copies the store's base. Its download verified the raw digest and
// recorded the database file's identity (device, inode, size, mtime); while the file keeps it, prepare attaches without
// reading it again, else it reads the base once for SHA-256. A base whose bytes changed at the same size is refused
// (raw-digest) and deleted, and prepare downloads the bucket's entry of the same generation, as copy mode does. A base
// that a path-mode checkout reads by its reader record is refused and kept, in both modes: gc deletes it once no record
// reads it (PRCReview at 7225c75f).
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { cowEnv, pathEnv, query, readerRecords, repositoryStore, sha256 } from "./cow.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, index, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, TOOL, tmpdir } from "./helpers.mjs";

function rowHash(file, row) {
  const handle = new DatabaseSync(file, { readOnly: true });
  try {
    return handle.prepare("SELECT content_hash FROM files WHERE path = ?").get(row)?.content_hash;
  } finally {
    handle.close();
  }
}

test("a stored base whose database changed at the same size is not attached: cow mode refuses it and downloads the entry", async () => {
  const e = cowEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const first = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(first.code, 0, first.stderr);
  assert.equal(first.json.mode, "cow", "CONTROL: the first prepare installs shared pages");
  const entry = (await index(e, "west")).entries.at(-1);
  const db = path.join(repositoryStore(e, ENGINE, ID), "bases", entry.generation, "codegraph.db");
  const good = rowHash(db, "a.ts");
  const bytes = fs.readFileSync(db);
  const at = bytes.indexOf(Buffer.from(good));
  assert.ok(at >= 0, "CONTROL: the row's hash is in the file");
  bytes[at] = good.startsWith("0") ? 0x31 : 0x30;
  fs.chmodSync(db, 0o600);
  fs.writeFileSync(db, bytes);
  fs.chmodSync(db, 0o400);
  assert.equal(bytes.length, entry.raw.size, "CONTROL: the stored database kept the raw size");
  assert.notEqual(sha256(db), entry.raw.sha256, "CONTROL: its digest changed");
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.state, "ready");
  assert.equal(result.json.mode, "cow");
  assert.deepEqual(
    result.json.refused,
    [{ generation: entry.generation, source: "store", bucket: "west", reason: "raw-digest" }],
    `the changed stored base was attached: ${result.stdout}`
  );
  assert.equal(result.json.source, "bucket");
  assert.equal(sha256(db), entry.raw.sha256, "the store holds the bucket's verified bytes again");
});

test("a same-size change that keeps the recorded identity (mtime put back) is attached unread: the identity stands for the verified bytes", async () => {
  const e = cowEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const first = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(first.code, 0, first.stderr);
  assert.equal(first.json.mode, "cow");
  const entry = (await index(e, "west")).entries.at(-1);
  const base = path.join(repositoryStore(e, ENGINE, ID), "bases", entry.generation);
  const db = path.join(base, "codegraph.db");
  const { identity } = JSON.parse(fs.readFileSync(path.join(base, "entry.json"), "utf8"));
  const before = fs.statSync(db, { bigint: true });
  assert.deepEqual(
    identity,
    {
      dev: String(before.dev),
      ino: String(before.ino),
      size: String(before.size),
      mtimeNs: String(before.mtimeNs),
      sha256: entry.raw.sha256,
    },
    "the download recorded the database file's identity with its verified digest"
  );
  const good = rowHash(db, "a.ts");
  const bytes = fs.readFileSync(db);
  const at = bytes.indexOf(Buffer.from(good));
  bytes[at] = good.startsWith("0") ? 0x31 : 0x30;
  fs.chmodSync(db, 0o600);
  fs.writeFileSync(db, bytes);
  fs.chmodSync(db, 0o400);
  // GNU touch sets the nanoseconds that fs.utimesSync rounds away.
  const ns = before.mtimeNs % 1_000_000_000n;
  const touched = spawnSync("touch", [
    "-m",
    "-d",
    `@${before.mtimeNs / 1_000_000_000n}.${String(ns).padStart(9, "0")}`,
    db,
  ]);
  assert.equal(touched.status, 0, String(touched.stderr));
  const after = fs.statSync(db, { bigint: true });
  assert.equal(after.mtimeNs, before.mtimeNs, "CONTROL: the mtime is back");
  assert.notEqual(sha256(db), entry.raw.sha256, "CONTROL: the bytes changed");
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(
    result.json.source,
    "store",
    "the store's base was attached without a read of its bytes"
  );
  assert.deepEqual(result.json.refused, []);
});

// The store's record names another raw digest and both buckets are off, so the store's base is the only candidate.
for (const mode of ["cow", "copy"])
  test(`a raw-digest refusal in ${mode} mode keeps the base that a path-mode checkout reads`, () => {
    const e = pathEnv();
    const { dir, commits } = repo(HISTORY);
    assert.equal(publish(e, dir, commits[0]).code, 0);
    const checkout = checkoutAt(dir, commits[3]);
    const first = run(["prepare", checkout], e);
    assert.equal(first.code, 0, first.stdout + first.stderr);
    assert.equal(first.json.baseRef, "path");
    const base = path.join(repositoryStore(e, ENGINE, ID), "bases", first.json.generation);
    const entry = path.join(base, "entry.json");
    const recorded = JSON.parse(fs.readFileSync(entry, "utf8"));
    recorded.entry.raw.sha256 = "f".repeat(64);
    fs.writeFileSync(entry, JSON.stringify(recorded));
    for (const bucket of ["west", "central"])
      fs.renameSync(path.join(bucketsOf(e), bucket), path.join(bucketsOf(e), `${bucket}.off`));
    assert.equal(query(checkout).code, 0, "CONTROL: the path-mode checkout reads its base");
    const other = run(["prepare", checkoutAt(dir, commits[3])], {
      ...e,
      CODEGRAPH_BASES_COW: mode === "cow" ? "on" : "off",
    });
    assert.equal(other.json.refused[0]?.reason, "raw-digest", other.stdout + other.stderr);
    const after = query(checkout);
    assert.equal(
      after.code,
      0,
      `base kept: ${fs.existsSync(path.join(base, "codegraph.db"))}; query: ${after.out.trim()}`
    );
  });

// The refusal decides and deletes under the store lock, which the reader refresh of a moved checkout holds while it
// replaces the record: a refresh run between the refusal's listing of the records and its reading of them waits, so
// the refusal still finds the old record (PRCReview at 7225c75f).
test("a raw-digest refusal keeps the base while a moved checkout's reader refresh replaces its record", () => {
  const e = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], e);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const repoDir = repositoryStore(e, ENGINE, ID);
  const base = path.join(repoDir, "bases", first.json.generation);
  const db = path.join(base, "codegraph.db");
  const entry = path.join(base, "entry.json");
  const recorded = JSON.parse(fs.readFileSync(entry, "utf8"));
  recorded.entry.raw.sha256 = "f".repeat(64);
  fs.writeFileSync(entry, JSON.stringify(recorded));
  for (const bucket of ["west", "central"])
    fs.renameSync(path.join(bucketsOf(e), bucket), path.join(bucketsOf(e), `${bucket}.off`));
  const moved = path.join(tmpdir("cgb-moved."), "checkout");
  fs.renameSync(checkout, moved);
  assert.equal(query(moved).code, 0, "CONTROL: the moved checkout reads its base");
  assert.ok(
    readerRecords(e, ENGINE, ID)[0]?.container.startsWith(`${checkout}/`),
    "CONTROL: the record names the old path"
  );
  // After the digest read, the first listing of the readers directory runs the moved checkout's refresh.
  const marker = path.join(tmpdir("cgb-race."), "refresh.json");
  const preload = `${marker}.cjs`;
  fs.writeFileSync(
    preload,
    `const fs = require("node:fs");
const { spawnSync } = require("node:child_process");
const open = fs.openSync;
const readdir = fs.readdirSync;
let hashed = false;
let ran = false;
fs.openSync = (file, ...args) => {
  const fd = open(file, ...args);
  if (file === ${JSON.stringify(db)} && new Error().stack.includes("rawMatches")) hashed = true;
  return fd;
};
fs.readdirSync = (dir, ...args) => {
  const listed = readdir(dir, ...args);
  if (dir === ${JSON.stringify(path.join(repoDir, "readers"))} && hashed && !ran) {
    ran = true;
    const refresh = spawnSync(
      process.execPath,
      [${JSON.stringify(TOOL)}, "reader", ${JSON.stringify(path.join(moved, ".codegraph"))}],
      { env: { ...process.env, NODE_OPTIONS: "" }, timeout: 2500, killSignal: "SIGKILL" }
    );
    fs.writeFileSync(${JSON.stringify(marker)}, JSON.stringify({ listed: listed.length, status: refresh.status }));
  }
  return listed;
};
`
  );
  const other = run(["prepare", checkoutAt(dir, commits[3])], {
    ...e,
    NODE_OPTIONS: `--require="${preload}"`,
  });
  assert.equal(other.json.refused[0]?.reason, "raw-digest", other.stdout + other.stderr);
  assert.ok(
    fs.existsSync(marker),
    "CONTROL: the refresh ran inside the refusal's read of the records"
  );
  const raced = JSON.parse(fs.readFileSync(marker, "utf8"));
  assert.equal(raced.listed, 1, "CONTROL: the refusal listed one record");
  const after = query(moved);
  assert.equal(
    after.code,
    0,
    `refresh: ${JSON.stringify(raced)}; base kept: ${fs.existsSync(db)}; query: ${after.out.trim()}`
  );
  const refresh = run(["reader", path.join(moved, ".codegraph")], e);
  assert.equal(refresh.code, 0, refresh.stderr);
  assert.ok(
    readerRecords(e, ENGINE, ID)[0]?.container.startsWith(`${moved}/`),
    "the same refresh after the refusal rewrites the record"
  );
});
