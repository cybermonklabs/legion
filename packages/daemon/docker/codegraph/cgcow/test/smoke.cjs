const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const fs = require("node:fs");
const { spawnSync } = require("node:child_process");
const { dirname, join } = require("node:path");
const { DatabaseSync } = require("node:sqlite");
const { promisify } = require("node:util");
const { Worker, isMainThread, parentPort, workerData } = require("node:worker_threads");

const fixtureMtime = 1700000000;
const GiB = 1024 ** 3;
// Above 1.25 GiB both stock readers change with the size: the WAL valve's soft limit (a quarter of the database,
// 256 MB at least) and the resolver pool's memory per worker (a fifth of it, 256 MiB at least).
const statBaseBytes = 1.5 * GiB;
// resolvePoolSize's inputs: 8 CPUs cap the pool at 4 workers and this budget fits 4 workers of 256 MiB, 3 of 307 MiB.
const poolInputs = { availableParallelism: 8, memoryBudget: 1.5 * GiB };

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

async function attempt(read) {
  try {
    return await read();
  } catch (error) {
    return `error ${error.code} ${error.message}`;
  }
}

function shown(stats) {
  if (stats === undefined || typeof stats === "string") return String(stats);
  const size = typeof stats.size === "bigint" ? `${stats.size}n` : stats.size;
  return `${stats.constructor.name} ${size}`;
}

// Stock's getDbFileSizeBytes of each path in a worker thread, which gets NODE_OPTIONS as stock's workers do.
function workerSizes(dbModule, paths) {
  return new Promise((resolve, reject) => {
    const worker = new Worker(
      `const { parentPort, workerData } = require("node:worker_threads");
      const { DatabaseConnection } = require(workerData.dbModule);
      const read = (dbPath) => DatabaseConnection.prototype.getDbFileSizeBytes.call({ dbPath });
      parentPort.postMessage(workerData.paths.map(read));`,
      { eval: true, workerData: { dbModule, paths } }
    );
    worker.once("message", resolve);
    worker.once("error", reject);
  });
}

// The child process of statSizes: each fs stat form and stock CodeGraph's own size readers on each path, as JSON. Mode
// "preload" runs with the layer's preload in NODE_OPTIONS and loads it a second time, as a process that gets it twice
// would; mode "direct" loads cgcow.so itself, with no stat wrap. opens counts the files that fs.statSync opened.
async function statProbe(mode, layer, stock, paths) {
  if (mode === "preload") {
    const preload = require.resolve(join(layer, "preload.cjs"));
    assert(require.cache[preload], "NODE_OPTIONS loaded the preload");
    delete require.cache[preload];
    require(preload);
  } else {
    const loader = new DatabaseSync(":memory:", { allowExtension: true });
    loader.loadExtension(join(layer, "cgcow.so"));
    loader.close();
  }
  const dist = join(stock, "lib", "dist");
  const dbModule = join(dist, "db", "index.js");
  const { DatabaseConnection } = require(dbModule);
  const { resolveWalValveMb } = require(join(dist, "db", "wal-valve.js"));
  const { ResolverPool } = require(join(dist, "resolution", "resolver-pool.js"));
  const connection = DatabaseConnection.prototype;
  const inWorker = await workerSizes(dbModule, paths);
  const opened = [];
  const openSync = fs.openSync;
  fs.openSync = function (...args) {
    opened.push(args[0]);
    return Reflect.apply(openSync, this, args);
  };
  const viaCallback = (path, ...options) =>
    new Promise((resolve, reject) =>
      fs.stat(path, ...options, (error, stats) => (error ? reject(error) : resolve(stats)))
    );
  const out = {};
  for (const [i, path] of paths.entries()) {
    opened.length = 0;
    const sync = shown(await attempt(() => fs.statSync(path)));
    const opens = opened.length;
    const stats = fs.statSync(path, { throwIfNoEntry: false });
    const fileSize = connection.getDbFileSizeBytes.call({ dbPath: path });
    out[path] = {
      opens,
      identity: stats && { ino: stats.ino, mode: stats.mode, blocks: stats.blocks },
      sizes: {
        sync,
        syncBigint: shown(await attempt(() => fs.statSync(path, { bigint: true }))),
        noEntry: shown(await attempt(() => fs.statSync(path, { throwIfNoEntry: false }))),
        callback: shown(await attempt(() => viaCallback(path))),
        callbackBigint: shown(await attempt(() => viaCallback(path, { bigint: true }))),
        promise: shown(await attempt(() => fs.promises.stat(path))),
        promiseBigint: shown(await attempt(() => fs.promises.stat(path, { bigint: true }))),
        promisified: shown(await attempt(() => promisify(fs.stat)(path))),
        getSize: await attempt(() => connection.getSize.call({ dbPath: path })),
        fileSize,
        worker: inWorker[i],
        valveMb: resolveWalValveMb(undefined, fileSize),
        poolSize: ResolverPool.resolvePoolSize({ ...poolInputs, dbSizeBytes: fileSize }),
      },
    };
  }
  fs.openSync = openSync;
  process.stdout.write(JSON.stringify(out));
}

// With the preload, stock CodeGraph reads a pointer's size as its database's (preload.cjs); without it, as 4096.
function statSizes(attach, dir, extension, stock) {
  const root = join(dir, "stat-sizes");
  const index = join(root, ".codegraph");
  const crafted = join(root, "crafted");
  fs.mkdirSync(index, { recursive: true });
  fs.mkdirSync(crafted);
  // A sealed base with a sparse tail: SQLite takes the page count from the header and never reads the tail.
  const base = join(root, "base.db");
  const sealed = new DatabaseSync(base);
  sealed.exec(
    "PRAGMA page_size=4096; PRAGMA journal_mode=DELETE; CREATE TABLE t(x); INSERT INTO t VALUES (42)"
  );
  sealed.close();
  fs.truncateSync(base, statBaseBytes);
  const pointer = join(index, "codegraph.db");
  assert.equal(JSON.parse(attach.get(pointer, base).receipt).logical_size, statBaseBytes);
  const cow = new DatabaseSync(pointer);
  assert.equal(row(cow), 42);
  cow.close();
  const onDisk = fs.statSync(base).blocks * 512;
  assert(onDisk < 1024 * 1024, `the sparse base holds ${onDisk} bytes on disk`);
  const onePage = join(root, "one-page.db");
  const page = new DatabaseSync(onePage);
  page.exec("PRAGMA page_size=4096; PRAGMA user_version=7");
  page.close();
  assert.equal(fs.statSync(onePage).size, 4096);
  // Pointers made by hand: good names a valid container of logical size 7777, and each other one has one defect.
  const id = (c) => c.repeat(32);
  const file = (name, bytes) => {
    fs.writeFileSync(join(crafted, name), bytes);
    return join(crafted, name);
  };
  const pointerBlock = (name, identity, length = 4096) => {
    const block = Buffer.alloc(length);
    block.write(`CGCOW-POINTER-1\n${name}\n${identity}\n`, "latin1");
    return block;
  };
  const header = (length = 4096, magic = "CGCOW-CONTAINER1") => {
    const bytes = Buffer.alloc(4096);
    bytes.write(magic, "latin1");
    bytes.writeBigUInt64LE(7777n, 40);
    return bytes.subarray(0, length);
  };
  const goodContainer = file(`good.db.cgcow-${id("a")}`, header());
  const good = file("good.db", pointerBlock(`good.db.cgcow-${id("a")}`, id("a")));
  file(`other-id.db.cgcow-${id("b")}`, header());
  file(`bad-magic.db.cgcow-${id("d")}`, header(4096, "CGCOW-CONTAINER2"));
  file(`short.db.cgcow-${id("e")}`, header(40));
  fs.symlinkSync(goodContainer, join(crafted, `linked.db.cgcow-${id("f")}`));
  file(`long.db.cgcow-${id("0")}`, header());
  const defects = [
    file("renamed.db", pointerBlock(`good.db.cgcow-${id("a")}`, id("a"))),
    file("other-id.db", pointerBlock(`other-id.db.cgcow-${id("b")}`, id("9"))),
    file("missing.db", pointerBlock(`missing.db.cgcow-${id("c")}`, id("c"))),
    file("bad-magic.db", pointerBlock(`bad-magic.db.cgcow-${id("d")}`, id("d"))),
    file("short.db", pointerBlock(`short.db.cgcow-${id("e")}`, id("e"))),
    file("linked.db", pointerBlock(`linked.db.cgcow-${id("f")}`, id("f"))),
    file("no-name.db", Buffer.concat([Buffer.from("CGCOW-POINTER-1\n"), Buffer.alloc(4080, "x")])),
  ];
  const long = file("long.db", pointerBlock(`long.db.cgcow-${id("0")}`, id("0"), 4097));
  const absent = join(root, "absent.db");
  const paths = [base, pointer, onePage, good, long, absent, ...defects];
  const layer = dirname(extension);
  const probe = (mode) => {
    const run = spawnSync(
      process.execPath,
      [
        "--disable-warning=ExperimentalWarning",
        __filename,
        "stat-probe",
        mode,
        layer,
        stock,
        ...paths,
      ],
      {
        encoding: "utf8",
        env: {
          ...process.env,
          NODE_OPTIONS: mode === "preload" ? `--require="${join(layer, "preload.cjs")}"` : "",
        },
      }
    );
    assert.equal(run.status, 0, run.stderr);
    return JSON.parse(run.stdout);
  };
  const direct = probe("direct");
  const wrapped = probe("preload");
  const valve = (mb) => `${mb}/${mb * 2}/${mb * 4}`;
  console.log(
    `stat sizes: pointer ${direct[pointer].sizes.fileSize} B without the wrap, ${wrapped[pointer].sizes.fileSize} B with it, full database ${wrapped[base].sizes.fileSize} B; WAL valve soft/hard/file cap ${valve(direct[pointer].sizes.valveMb)} MB without, ${valve(wrapped[pointer].sizes.valveMb)} MB with; resolver pool ${direct[pointer].sizes.poolSize} without, ${wrapped[pointer].sizes.poolSize} with; sparse base ${onDisk} B on disk`
  );
  // CONTROL: without the wrap every reader sees the 4096-byte pointer, and the base's size moves both stock readers.
  assert.deepEqual(direct[pointer].sizes, {
    sync: "Stats 4096",
    syncBigint: "BigIntStats 4096n",
    noEntry: "Stats 4096",
    callback: "Stats 4096",
    callbackBigint: "BigIntStats 4096n",
    promise: "Stats 4096",
    promiseBigint: "BigIntStats 4096n",
    promisified: "Stats 4096",
    getSize: 4096,
    fileSize: 4096,
    worker: 4096,
    valveMb: 256,
    poolSize: 4,
  });
  assert.deepEqual(direct[base].sizes, {
    sync: `Stats ${statBaseBytes}`,
    syncBigint: `BigIntStats ${statBaseBytes}n`,
    noEntry: `Stats ${statBaseBytes}`,
    callback: `Stats ${statBaseBytes}`,
    callbackBigint: `BigIntStats ${statBaseBytes}n`,
    promise: `Stats ${statBaseBytes}`,
    promiseBigint: `BigIntStats ${statBaseBytes}n`,
    promisified: `Stats ${statBaseBytes}`,
    getSize: statBaseBytes,
    fileSize: statBaseBytes,
    worker: statBaseBytes,
    valveMb: 384,
    poolSize: 3,
  });
  assert.equal(direct[good].sizes.sync, "Stats 4096");
  assert.deepEqual(
    wrapped[pointer].sizes,
    wrapped[base].sizes,
    "with the preload, stock reads the pointer as the full database"
  );
  assert.equal(wrapped[good].sizes.callbackBigint, "BigIntStats 7777n");
  assert.equal(wrapped[good].sizes.fileSize, 7777);
  // Every other file keeps the stats fs made, errors included.
  const kept = ({ identity, sizes }) => ({ identity, sizes });
  for (const path of [base, onePage, long, absent, ...defects])
    assert.deepEqual(kept(wrapped[path]), kept(direct[path]), path);
  // fs.statSync opens only a regular file of exactly 4096 bytes, then the container that a valid name in it names. The
  // second load of the preload added no second wrap, which would open the one-page database twice.
  assert.deepEqual(
    paths.map((path) => wrapped[path].opens),
    [0, 2, 1, 2, 0, 0, 1, 1, 2, 2, 2, 2, 1]
  );
}

async function main(dir, extension, stock) {
  assert(stock, "usage: smoke.cjs DIRECTORY CGCOW_SO CODEGRAPH_BUNDLE");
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
  statSizes(attach, dir, extension, stock);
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
    "attach, pointer refusal, direct WAL open, worker, mirror, hard link and EXDEV, cleanup, format/hash/size refusals, stat sizes passed"
  );
}

if (!isMainThread) {
  const db = new DatabaseSync(workerData);
  parentPort.postMessage(row(db));
  db.close();
} else if (process.argv[2] === "stat-probe")
  statProbe(process.argv[3], process.argv[4], process.argv[5], process.argv.slice(6)).catch(
    (err) => {
      console.error(err);
      process.exitCode = 1;
    }
  );
else
  main(process.argv[2], process.argv[3], process.argv[4]).catch((err) => {
    console.error(err);
    process.exitCode = 1;
  });
