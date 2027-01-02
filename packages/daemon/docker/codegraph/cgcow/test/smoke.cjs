const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const fs = require("node:fs");
const { spawnSync } = require("node:child_process");
const { join } = require("node:path");
const { DatabaseSync } = require("node:sqlite");
const { Worker, isMainThread, parentPort, workerData } = require("node:worker_threads");

const fixtureMtime = 1700000000;

function row(db) {
  return db.prepare("SELECT x FROM t").get().x;
}

function rejectOpen(pointer) {
  assert.throws(() => new DatabaseSync(pointer), { errcode: 14 });
}

function flipByte(path, offset, check) {
  const fd = fs.openSync(path, "r+");
  const byte = Buffer.alloc(1);
  try {
    assert.equal(fs.readSync(fd, byte, 0, 1, offset), 1);
    byte[0] ^= 1;
    fs.writeSync(fd, byte, 0, 1, offset);
    try {
      check();
    } finally {
      byte[0] ^= 1;
      fs.writeSync(fd, byte, 0, 1, offset);
    }
  } finally {
    fs.closeSync(fd);
  }
}

function changedBase(attach, pointer, store, mode) {
  const base = new DatabaseSync(store);
  const payload = Buffer.alloc(65_536, 0x5a);
  base.exec("CREATE TABLE t(x)");
  base.prepare("INSERT INTO t VALUES (?)").run(payload);
  base.close();
  fs.utimesSync(store, fixtureMtime, fixtureMtime);
  const receipt = JSON.parse(attach.get(pointer, store).receipt);
  assert.equal(receipt.base_ref, mode);
  const cow = new DatabaseSync(pointer);
  assert.deepEqual(Buffer.from(row(cow)), payload);
  cow.close();
  const target = receipt.base_path;
  flipByte(target, 16_400, () => {
    fs.utimesSync(target, fixtureMtime, fixtureMtime + 1);
    rejectOpen(pointer);
  });
  fs.utimesSync(target, fixtureMtime, fixtureMtime);
  const replacement = `${target}.replacement`;
  fs.copyFileSync(target, replacement);
  fs.utimesSync(replacement, fixtureMtime, fixtureMtime);
  fs.renameSync(replacement, target);
  rejectOpen(pointer);
}

function unsealedBase(attach, dir) {
  const store = join(dir, "unsealed.db");
  const pointer = join(dir, "unsealed-pointer.db");
  const base = new DatabaseSync(store);
  base.exec("CREATE TABLE t(x); INSERT INTO t VALUES (0)");
  base.exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; UPDATE t SET x=1");
  assert(fs.statSync(`${store}-wal`).size > 32);
  assert.equal(row(base), 1);
  assert.throws(() => attach.get(pointer, store), /unsealed SQLite base/);
  base.close();
  assert.equal(fs.existsSync(`${store}-wal`), false);
  assert.throws(() => attach.get(pointer, store), /unsealed SQLite base/);
  const rollback = new DatabaseSync(store);
  rollback.exec("PRAGMA journal_mode=DELETE; BEGIN IMMEDIATE; UPDATE t SET x=2");
  assert(fs.statSync(`${store}-journal`).size > 0);
  assert.throws(() => attach.get(pointer, store), /unsealed SQLite base/);
  assert.equal(fs.existsSync(pointer), false);
  rollback.exec("ROLLBACK");
  rollback.close();
  attach.get(pointer, store);
  const cow = new DatabaseSync(pointer);
  assert.equal(row(cow), 1);
  cow.close();
}

function retiredRollback(attach, dir, base) {
  const pointer = join(dir, "retired-rollback.db");
  const old = JSON.parse(attach.get(pointer, base).receipt);
  const container = join(dir, old.container);
  const reader = new DatabaseSync(pointer);
  reader.exec("PRAGMA journal_mode=DELETE; UPDATE t SET x=11; BEGIN");
  assert.equal(row(reader), 11);
  const stale = new DatabaseSync(pointer);
  assert.equal(row(stale), 11);
  attach.get(pointer, base);
  assert(fs.existsSync(container));
  assert.equal(row(reader), 11);
  const current = new DatabaseSync(pointer);
  assert.equal(row(current), 42);
  current.close();
  reader.close();
  assert.throws(() => stale.exec("UPDATE t SET x=12"), /attempt to write a readonly database/);
  assert.equal(row(stale), 11);
  stale.close();
  assert.equal(fs.existsSync(container), false);
}

function relocatedLink(loader, attach, dir, base) {
  const staging = join(dir, "staging");
  const installed = join(dir, "relocated");
  fs.mkdirSync(staging);
  const receipt = JSON.parse(attach.get(join(staging, "codegraph.db"), base).receipt);
  assert.equal(receipt.base_ref, "link");
  fs.renameSync(staging, installed);
  const pointer = join(installed, "codegraph.db");
  const cow = new DatabaseSync(pointer);
  assert.equal(row(cow), 42);
  cow.close();
  const info = loader.prepare("SELECT cgcow_info(?) AS info");
  const resolved = join(installed, `${receipt.container}.base`);
  assert.equal(JSON.parse(info.get(pointer).info).base_path, resolved);
  const header = fs.readFileSync(join(installed, receipt.container)).subarray(0, 4096);
  assert.equal(header[176], 0);
  // Replace the link with an identical file so only its inode changes.
  const replacement = `${resolved}.replacement`;
  fs.copyFileSync(resolved, replacement);
  fs.utimesSync(replacement, fixtureMtime, fixtureMtime);
  fs.renameSync(replacement, resolved);
  rejectOpen(pointer);
}

function batchedWalMirror(attach, dir, base) {
  const pointer = join(dir, "batched-mirror.db");
  const receipt = JSON.parse(attach.get(pointer, base).receipt);
  const wal = join(dir, `${receipt.container}-wal`);
  const mirror = `${pointer}-wal`;
  const db = new DatabaseSync(pointer);
  db.exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA wal_autocheckpoint=0;
    CREATE TABLE large_payloads(data BLOB);
    WITH RECURSIVE ids(id) AS (VALUES(1) UNION ALL SELECT id+1 FROM ids WHERE id<600)
    INSERT INTO large_payloads SELECT CAST(printf('%.*c', 3000, 'A') AS BLOB) FROM ids`);
  const walBytes = fs.statSync(wal).size;
  const lag = walBytes - fs.statSync(mirror).size;
  assert(walBytes > 2 * 1024 * 1024);
  assert(lag >= 0 && lag < 1024 * 1024, `WAL mirror lagged by ${lag} bytes`);
  db.exec("PRAGMA wal_checkpoint(TRUNCATE)");
  assert.equal(fs.statSync(mirror).size, 0);
  db.close();
}

function crossDevice(dir, extension) {
  const other = fs.mkdtempSync("/dev/shm/cgcow-smoke-");
  try {
    assert.notEqual(fs.statSync(dir).dev, fs.statSync(other).dev);
    const basePath = join(other, "base.db");
    const base = new DatabaseSync(basePath);
    base.exec("CREATE TABLE t(x); INSERT INTO t VALUES (7)");
    base.close();
    const pointer = join(dir, "cross-device.db");
    const loader = new DatabaseSync(":memory:", { allowExtension: true });
    loader.loadExtension(extension);
    const attach = loader.prepare("SELECT cgcow_attach(?, ?) AS receipt");
    changedBase(attach, join(dir, "identity-path.db"), join(other, "identity.db"), "path");
    const previous = JSON.parse(attach.get(pointer, basePath).receipt);
    const old = join(dir, previous.container);
    assert.equal(previous.base_ref, "path");
    assert.equal(previous.base_path, basePath);
    assert.equal(fs.existsSync(`${old}.base`), false);
    const cow = new DatabaseSync(pointer);
    assert.equal(row(cow), 7);
    cow.close();
    for (const suffix of ["-wal", "-shm", "-journal"]) {
      fs.writeFileSync(pointer + suffix, "");
      fs.writeFileSync(old + suffix, "");
    }
    attach.get(pointer, basePath);
    loader.close();
    assert.equal(fs.existsSync(old), false);
    rejectOpen(old);
    for (const suffix of ["-wal", "-shm", "-journal"]) {
      assert.equal(fs.existsSync(pointer + suffix), false);
      assert.equal(fs.existsSync(old + suffix), false);
    }
    fs.unlinkSync(basePath);
    rejectOpen(pointer);
  } finally {
    fs.rmSync(other, { recursive: true });
  }
}

function duplicateExtension(dir, extension, basePath) {
  const other = join(dir, "second-extension");
  fs.mkdirSync(other);
  const duplicate = join(other, "cgcow.so");
  fs.copyFileSync(extension, duplicate);
  const probe = spawnSync(
    process.execPath,
    [
      "--disable-warning=ExperimentalWarning",
      "-e",
      `
    const assert = require('node:assert/strict');
    const { DatabaseSync } = require('node:sqlite');
    const [original, copy, pointer, base] = process.argv.slice(1);
    const loader = new DatabaseSync(':memory:', { allowExtension: true });
    loader.loadExtension(original);
    assert.throws(() => loader.loadExtension(copy), /another cgcow extension is already loaded/);
    loader.prepare('SELECT cgcow_attach(?, ?)').get(pointer, base);
    assert.equal(new DatabaseSync(pointer).prepare('SELECT x FROM t').get().x, 42);
  `,
      extension,
      duplicate,
      join(other, "codegraph.db"),
      basePath,
    ],
    { encoding: "utf8", env: { ...process.env, NODE_OPTIONS: "" } }
  );
  assert.equal(probe.status, 0, probe.stderr);
}

function ordinaryOpenErrors(dir, extension, basePath) {
  const directory = join(dir, "directory.db");
  const writeOnly = join(dir, "write-only.db");
  fs.mkdirSync(directory);
  fs.copyFileSync(basePath, writeOnly);
  fs.chmodSync(writeOnly, 0o200);
  const script = `
    const { DatabaseSync } = require('node:sqlite');
    const [extension, ...paths] = process.argv.slice(1);
    if (extension) {
      const loader = new DatabaseSync(':memory:', {allowExtension: true});
      loader.loadExtension(extension);
      loader.close();
    }
    for (const path of paths) {
      try {
        const db = new DatabaseSync(path);
        db.prepare('SELECT x FROM t').get();
        db.close();
        console.log('opened');
      } catch (error) {
        console.log(error.errcode, error.errstr);
      }
    }
  `;
  const args = ["--disable-warning=ExperimentalWarning", "-e", script];
  const options = { encoding: "utf8", env: { ...process.env, NODE_OPTIONS: "" } };
  const stock = spawnSync(process.execPath, [...args, "", directory, writeOnly], options);
  const cow = spawnSync(process.execPath, [...args, extension, directory, writeOnly], options);
  fs.chmodSync(writeOnly, 0o600);
  assert.equal(stock.status, 0, stock.stderr);
  assert.equal(cow.status, 0, cow.stderr);
  assert.equal(stock.stdout.split("\n")[0], "14 unable to open database file");
  if (process.getuid() !== 0)
    assert.equal(stock.stdout.split("\n")[1], "14 unable to open database file");
  assert.equal(cow.stdout, stock.stdout);
  assert.equal(cow.stderr, stock.stderr);
}

async function main(dir, extension) {
  const basePath = join(dir, "base.db");
  const pointer = join(dir, "codegraph.db");
  const base = new DatabaseSync(basePath);
  base.exec("CREATE TABLE t(x); INSERT INTO t VALUES (42)");
  base.close();
  fs.utimesSync(basePath, fixtureMtime, fixtureMtime);
  duplicateExtension(dir, extension, basePath);
  ordinaryOpenErrors(dir, extension, basePath);
  const loader = new DatabaseSync(":memory:", { allowExtension: true });
  loader.loadExtension(extension);
  const attach = loader.prepare("SELECT cgcow_attach(?, ?) AS receipt");
  changedBase(attach, join(dir, "identity-link.db"), join(dir, "identity.db"), "link");
  unsealedBase(attach, dir);
  retiredRollback(attach, dir, basePath);
  relocatedLink(loader, attach, dir, basePath);
  batchedWalMirror(attach, dir, basePath);
  assert.throws(() => attach.get(pointer, extension), /SQLite/);
  const alias = join(dir, "symlink.db");
  fs.symlinkSync(basePath, alias);
  const original = fs.readFileSync(basePath);
  assert.throws(() => attach.get(alias, basePath), /check destination/);
  assert.equal(fs.readlinkSync(alias), basePath);
  assert.deepEqual(fs.readFileSync(basePath), original);
  const invalid = join(dir, "signature-only.db");
  const fake = Buffer.alloc(4096);
  fake.write("SQLite format 3\0");
  fs.writeFileSync(invalid, fake);
  assert.throws(() => attach.get(pointer, invalid), /SQLite/);
  const receipt = JSON.parse(attach.get(pointer, basePath).receipt);
  assert.equal(receipt.base_ref, "link");
  assert.equal(fs.statSync(pointer).size, 4096);
  assert.equal(fs.readFileSync(pointer).subarray(0, 16).toString(), "CGCOW-POINTER-1\n");
  const info = loader.prepare("SELECT cgcow_info(?) AS info");
  assert.equal(JSON.parse(info.get(basePath).info).mode, "plain");
  const initial = JSON.parse(info.get(pointer).info);
  assert.equal(initial.blocks_set, 0);
  assert.equal(initial.logical_size, fs.statSync(basePath).size);
  const container = join(dir, initial.container);
  const samples = fs.readFileSync(basePath);
  const header = fs.readFileSync(container).subarray(0, 4096);
  assert.deepEqual(
    header.subarray(64, 96),
    createHash("sha256").update(samples.subarray(0, 4096)).digest()
  );
  assert.deepEqual(
    header.subarray(96, 128),
    createHash("sha256").update(samples.subarray(-4096)).digest()
  );
  assert.equal(fs.statSync(`${container}.base`).ino, fs.statSync(basePath).ino);
  fs.unlinkSync(basePath);
  loader.close();
  const plain = spawnSync(
    process.execPath,
    [
      "--disable-warning=ExperimentalWarning",
      "-e",
      'new (require("node:sqlite").DatabaseSync)(process.argv[1]).prepare("SELECT * FROM t").get()',
      pointer,
    ],
    { encoding: "utf8", env: { ...process.env, NODE_OPTIONS: "" } }
  );
  assert.equal(plain.status, 1);
  assert.match(plain.stderr, /file is not a database/);
  const cow = new DatabaseSync(pointer);
  assert.equal(row(cow), 42);
  cow.exec(
    "PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA wal_autocheckpoint=0; UPDATE t SET x=61"
  );
  assert(fs.statSync(`${container}-wal`).size > 32);
  assert.equal(fs.statSync(`${pointer}-wal`).size, fs.statSync(`${container}-wal`).size);
  assert(fs.readFileSync(`${pointer}-wal`).every((byte) => byte === 0));
  fs.unlinkSync(`${pointer}-wal`);
  cow.exec("UPDATE t SET x=99");
  assert.equal(fs.statSync(`${pointer}-wal`).size, fs.statSync(`${container}-wal`).size);
  const direct = new DatabaseSync(container, { readOnly: true });
  assert.equal(row(direct), 99);
  direct.close();
  await new Promise((resolve, reject) => {
    const worker = new Worker(__filename, { execArgv: [], workerData: pointer });
    worker.once("error", reject);
    worker.once("message", (value) => {
      try {
        assert.equal(value, 99);
        resolve();
      } catch (err) {
        reject(err);
      }
    });
    worker.once("exit", (code) => {
      if (code !== 0) reject(new Error(`worker exited ${code}`));
    });
  });
  const checkpointReader = new DatabaseSync(pointer, { readOnly: true });
  checkpointReader.exec("BEGIN");
  assert.equal(row(checkpointReader), 99);
  cow.exec("UPDATE t SET x=101");
  const partial = cow.prepare("PRAGMA wal_checkpoint(PASSIVE)").get();
  assert.equal(partial.busy, 0);
  assert(partial.checkpointed > 0 && partial.checkpointed < partial.log);
  assert.equal(row(checkpointReader), 99);
  assert.equal(row(cow), 101);
  checkpointReader.close();
  cow.exec("PRAGMA wal_checkpoint(TRUNCATE)");
  assert.equal(fs.statSync(`${pointer}-wal`).size, 0);
  cow.close();
  assert.equal(fs.existsSync(`${pointer}-wal`), false);
  const reopen = new DatabaseSync(pointer);
  assert.equal(row(reopen), 101);
  reopen.close();
  // A remount can give the same base inode a different device number.
  flipByte(container, 4016, () => {
    const remounted = new DatabaseSync(pointer);
    assert.equal(row(remounted), 101);
    remounted.close();
  });
  flipByte(container, 0, () => rejectOpen(pointer));
  flipByte(container, 16, () => rejectOpen(pointer));
  for (const offset of [100, samples.length - 1]) {
    flipByte(`${container}.base`, offset, () => {
      fs.utimesSync(`${container}.base`, fixtureMtime, fixtureMtime);
      rejectOpen(pointer);
    });
  }
  fs.truncateSync(`${container}.base`, samples.length + 1);
  rejectOpen(pointer);
  fs.truncateSync(`${container}.base`, samples.length);
  fs.unlinkSync(`${container}.base`);
  rejectOpen(pointer);
  fs.unlinkSync(container);
  rejectOpen(pointer);
  assert.equal(fs.existsSync(container), false);
  crossDevice(dir, extension);
  console.log(
    "attach, pointer refusal, direct WAL open, worker, mirror, hard link and EXDEV, cleanup, format/hash/size refusals passed"
  );
}

if (isMainThread)
  main(process.argv[2], process.argv[3]).catch((err) => {
    console.error(err);
    process.exitCode = 1;
  });
else {
  const db = new DatabaseSync(workerData);
  parentPort.postMessage(row(db));
  db.close();
}
