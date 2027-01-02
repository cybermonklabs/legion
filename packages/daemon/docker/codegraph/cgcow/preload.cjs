// The cgcow layer for Node programs (README.md). The codegraph launcher puts this file in NODE_OPTIONS (--require), so
// Node runs it first in each CodeGraph process and again in each worker thread, whose environment carries
// NODE_OPTIONS. It does two things:
//
// - It loads cgcow.so from this directory. The extension's init registers the cgcow VFS as SQLite's default for the
//   whole process, so node:sqlite opens a checkout's pointer codegraph.db through its container.
// - It makes fs.statSync, fs.stat and fs.promises.stat give a pointer the size of its database: the logical size in its
//   container's header, the size a full copy has. Stock CodeGraph reads the database size with fs.statSync of
//   codegraph.db alone (db/index.js getSize and getDbFileSizeBytes, resolution/resolver-pool.js tryCreate) to size its
//   WAL valve and resolver pool and to show the status DB size; without this it reads the 4096-byte pointer. Stock
//   calls no lstat or fstat on the database, so those stay as they are.
//
// The stat wrap reads no file but a regular file of exactly 4096 bytes. It reads the first 16 bytes of such a file,
// and for a pointer (the magic) it then reads the rest of it and its container's header. A pointer
// names its container as cgcow.c reads it (read_marker): after the magic, the container's file name (the pointer's
// name, .cgcow- and the 32-hex ID) and the ID, each on a line of its own, then a NUL. Any error (a missing or short
// file, another magic, another name) gives the stats as fs made them. The result keeps its type (Stats, or BigIntStats
// with {bigint: true}), and errors, throwIfNoEntry: false and callback and promise behaviour are fs's own. Loading
// this file twice wraps fs once.
const fs = require("node:fs");
const { basename, dirname, join } = require("node:path");
const { DatabaseSync } = require("node:sqlite");

const loader = new DatabaseSync(":memory:", { allowExtension: true });
try {
  loader.loadExtension(join(__dirname, "cgcow.so"));
} finally {
  loader.close();
}

// cgcow.c: BLOCK, POINTER_MAGIC, CONTAINER_MAGIC, ID_LEN and offsetof(Header, logical_size).
const POINTER_BYTES = 4096;
const POINTER_MAGIC = Buffer.from("CGCOW-POINTER-1\n", "latin1");
const CONTAINER_MAGIC = Buffer.from("CGCOW-CONTAINER1", "latin1");
const ID_LEN = 32;
const ID = /^[0-9a-f]{32}$/;
const LOGICAL_SIZE_OFFSET = 40;
const WRAPPED = Symbol.for("cgcow.preload.stat");
const { O_NOFOLLOW, O_NONBLOCK, O_RDONLY } = fs.constants;

// The container file name that a pointer block names, or null. pointerName is the pointer's own file name.
function containerName(block, pointerName) {
  const end = block.indexOf(0x0a, POINTER_MAGIC.length);
  if (end < 0 || block.length - end <= ID_LEN + 2) return null;
  if (block[end + ID_LEN + 1] !== 0x0a || block[end + ID_LEN + 2] !== 0) return null;
  const id = block.toString("latin1", end + 1, end + ID_LEN + 1);
  if (!ID.test(id)) return null;
  const name = `${pointerName}.cgcow-${id}`;
  return block.subarray(POINTER_MAGIC.length, end).equals(Buffer.from(name)) ? name : null;
}

// The logical size in a container's header, or null. Like cgcow.c, it opens no symbolic link as a container.
function containerSize(path) {
  const fd = fs.openSync(path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK);
  try {
    const header = Buffer.alloc(LOGICAL_SIZE_OFFSET + 8);
    if (fs.readSync(fd, header, 0, header.length, 0) !== header.length) return null;
    if (!header.subarray(0, CONTAINER_MAGIC.length).equals(CONTAINER_MAGIC)) return null;
    const size = header.readBigUInt64LE(LOGICAL_SIZE_OFFSET);
    return size <= BigInt(Number.MAX_SAFE_INTEGER) ? size : null;
  } finally {
    fs.closeSync(fd);
  }
}

// The logical size of the database that the pointer at path names, as a bigint; null for any other file or any error.
function logicalSize(path) {
  let fd;
  try {
    fd = fs.openSync(path, O_RDONLY | O_NONBLOCK);
    const block = Buffer.alloc(POINTER_BYTES);
    const magic = POINTER_MAGIC.length;
    if (fs.readSync(fd, block, 0, magic, 0) !== magic) return null;
    if (!block.subarray(0, magic).equals(POINTER_MAGIC)) return null;
    if (fs.readSync(fd, block, magic, POINTER_BYTES - magic, magic) !== POINTER_BYTES - magic)
      return null;
    // cgcow.c names the container beside the pointer's resolved path (SQLite's full pathname follows links).
    const pointer = fs.realpathSync.native(path);
    const name = containerName(block, basename(pointer));
    return name === null ? null : containerSize(join(dirname(pointer), name));
  } catch {
    return null;
  } finally {
    if (fd !== undefined)
      try {
        fs.closeSync(fd);
      } catch {}
  }
}

function withLogicalSize(path, stats) {
  if (Number(stats.size) !== POINTER_BYTES || !stats.isFile()) return stats;
  const size = logicalSize(path);
  if (size !== null) stats.size = typeof stats.size === "bigint" ? size : Number(size);
  return stats;
}

function wrap(owner, key, makeWrapper) {
  const original = owner[key];
  if (typeof original !== "function" || original[WRAPPED]) return;
  const wrapper = makeWrapper(original);
  Object.defineProperties(wrapper, {
    name: { value: original.name },
    length: { value: original.length },
    [WRAPPED]: { value: original },
  });
  owner[key] = wrapper;
}

wrap(
  fs,
  "statSync",
  (statSync) =>
    function (...args) {
      const stats = Reflect.apply(statSync, this, args);
      return stats === undefined ? stats : withLogicalSize(args[0], stats);
    }
);

// fs.stat(path[, options], callback): the callback is the second argument when it is a function, else the third.
wrap(
  fs,
  "stat",
  (stat) =>
    function (...args) {
      const at = typeof args[1] === "function" ? 1 : 2;
      const callback = args[at];
      if (typeof callback === "function")
        args[at] = function (error, ...rest) {
          if (!error && rest.length > 0) rest[0] = withLogicalSize(args[0], rest[0]);
          return Reflect.apply(callback, this, [error, ...rest]);
        };
      return Reflect.apply(stat, this, args);
    }
);

wrap(
  fs.promises,
  "stat",
  (stat) =>
    function (...args) {
      return Reflect.apply(stat, this, args).then((stats) => withLogicalSize(args[0], stats));
    }
);
