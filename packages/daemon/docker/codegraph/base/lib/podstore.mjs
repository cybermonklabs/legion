// The pod store: verified bases shared by every checkout in the pod, one directory per generation, its collector (gc)
// and its limit.
//
//   <root>/<engine hash>/<host>/<owner>/<name>/<repository ID>/bases/<generation>/   a verified base
//                                                           bases/.staging-<generation>-<pid>/   a download in progress
//                                                           holds/<generation>.lock  a hold: held shared by each reader
//                                                           holds/.staging-<generation>-<pid>.lock  the writer's lock,
//                                                                 holding the bytes it reserved (JSON)
//                                                           readers/<sha256 of a container path>.json  a reader record
//   <root>/locks/<host>/<owner>/<name>/<repository ID>.lock  the store lock of a repository, over all engines
//
// R5: a base is unused when it is not the store's newest of its repository and engine and no hold covers it; gc deletes
// each unused base, each staging directory whose writer died, and nothing else. A pod step holds its base from selection
// to the end of its copy. R19: a repository's bases and downloads in progress, of all engines, use at most twice the raw
// size of its largest base; a pod step reserves the bytes of a download under the store lock before it stages, and a
// pod step with no usable base may download one above the limit. Holds are taken and tested only under the store lock.
// A shared-page container that names its base by the store path (base_ref "path") has a reader record, which keeps
// that base as a hold does while the pointer in the container's index directory names the container, and for
// READER_GRACE_MS after the container's path went (the checkout may have moved); a base that only records read counts
// with those checkout indexes, not toward the limit (spec v48 R19). A container with a .base hard link needs no record:
// its base counts with the checkout too, and deleting its store name frees no blocks.
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { isHeld, lockFile, processAlive, procStat, withLockFile } from "./holds.mjs";
import { pointerNames } from "./pointer.mjs";
import { errorReason } from "./reason.mjs";
import { pausePoint } from "./testhooks.mjs";

// The store lock guards short steps (a selection with its hold and reservation, a gc pass), so a wait longer than this
// means a stuck holder; the pod step then reports an error rather than wait past R16's five minutes.
const STORE_LOCK_WAIT_SECONDS = 120;
const ENGINE_HASH = /^[a-f0-9]{64}$/;
const STAGING = /^\.staging-(.+)-([0-9]+)$/;

// CODEGRAPH_BASES_STORE, a supported setting (sami-devbox host sessions get theirs from the dotfiles launcher), else
// /legion/scratch/data/codegraph-shared where a Legion pod's data volume exists, else /work/.codegraph-shared, else
// $XDG_CACHE_HOME/codegraph-shared.
export function storeRoot(env = process.env) {
  if (env.CODEGRAPH_BASES_STORE) return env.CODEGRAPH_BASES_STORE;
  if (isDir("/legion/scratch/data")) return "/legion/scratch/data/codegraph-shared";
  if (isDir("/work")) return "/work/.codegraph-shared";
  const cache = env.XDG_CACHE_HOME || path.join(env.HOME || os.homedir(), ".cache");
  return path.join(cache, "codegraph-shared");
}

function isDir(dir) {
  try {
    return fs.statSync(dir).isDirectory();
  } catch {
    return false;
  }
}

// <root>/<engine hash>/<host>/<owner>/<name>/<repository ID>
export function repositoryDir(root, engineHash, repo, repositoryId) {
  return path.join(root, engineHash, ...repo.split("/"), String(repositoryId));
}

export function basesDir(repoDir) {
  return path.join(repoDir, "bases");
}

function holdPath(repoDir, name) {
  return path.join(repoDir, "holds", `${name}.lock`);
}

// <repository dir>/readers: one record per shared-page container that names a stored base by its path.
export function readersDir(repoDir) {
  return path.join(repoDir, "readers");
}

// How long a reader record keeps its base after its container's path is gone. The checkout may have moved: the next
// codegraph read in it rewrites the record at the new path (codegraph-launcher.sh runs reader.mjs). The time counts
// from the record's mtime, which prepare, that rewrite and each gc pass that finds the container in use set. After it,
// the index of a moved checkout that no read touched fails with "cgcow: base missing", and its next prepare installs
// it again (README.md).
export const READER_GRACE_MS = 24 * 60 * 60 * 1000;

function recordFile(repoDir, container) {
  return path.join(
    readersDir(repoDir),
    `${crypto.createHash("sha256").update(container).digest("hex")}.json`
  );
}

// Records that container (its path once published) names the stored base of generation by the base's store path, as a
// container does when the checkout and the store are on two filesystems (cgcow_attach's base_ref "path"). Called while
// the pod step holds that generation.
export function recordReader(repoDir, { generation, container }) {
  const file = recordFile(repoDir, container);
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const tmp = path.join(path.dirname(file), `.${path.basename(file)}.${process.pid}.tmp`);
  fs.writeFileSync(tmp, `${JSON.stringify({ generation, container })}\n`);
  fs.renameSync(tmp, file);
}

// Deletes the record of container: prepare's shared-page install fell back, so the container never moved into place.
export function forgetReader(repoDir, container) {
  fs.rmSync(recordFile(repoDir, container), { force: true });
}

// The stored base at basePath, the path of a base's database in a store (<root>/<engine hash>/<host>/<owner>/<name>/
// <repository ID>/bases/<generation>/codegraph.db), as a path-mode container's header names it: { root, repo,
// repositoryId, repoDir, generation }, or null for a path of another shape. A container's header is the one record of
// its base that no rename of prepare's replaces, so the reader refresh and publishIndex take the store, the repository
// and the generation from it, never from a receipt or the base-reader file (PagesLead, PRCReview at 7a317207: a kill
// between two renames left those naming another repository or base).
export function baseOfPath(basePath) {
  if (typeof basePath !== "string" || !path.isAbsolute(basePath)) return null;
  const parts = path.normalize(basePath).split(path.sep);
  if (parts.length < 10) return null;
  const [engineHash, host, owner, name, id, bases, generation, file] = parts.slice(-8);
  if (
    !ENGINE_HASH.test(engineHash) ||
    !/^[0-9]+$/.test(id) ||
    bases !== "bases" ||
    file !== "codegraph.db" ||
    !generation ||
    generation.startsWith(".")
  )
    return null;
  const root = parts.slice(0, -8).join(path.sep) || path.sep;
  const repo = [host, owner, name].join("/");
  const repositoryId = Number(id);
  const repoDir = repositoryDir(root, engineHash, repo, repositoryId);
  if (path.join(basesDir(repoDir), generation, "codegraph.db") !== path.normalize(basePath))
    return null;
  return { root, repo, repositoryId, repoDir, generation };
}

// Whether the stored base (baseOfPath's) still has its database, read under the repository's store lock: false only for
// a file that is not there; any other error throws, since an error never reads as "no base" (PagesLead's rule B).
export function baseThere(base) {
  try {
    return fs.statSync(path.join(basesDir(base.repoDir), base.generation, "codegraph.db")).isFile();
  } catch (error) {
    if (error.code === "ENOENT" || error.code === "ENOTDIR") return false;
    throw error;
  }
}

// A reader record file's text and times, to put it back as it was: null where there is none. Any other error throws,
// since an error never reads as "no record" (rule B).
function recordSnapshot(file) {
  try {
    const stat = fs.lstatSync(file);
    if (!stat.isFile()) return null;
    const text = fs.readFileSync(file, "utf8");
    return { file, text, atime: stat.atimeMs / 1000, mtime: stat.mtimeMs / 1000 };
  } catch (error) {
    if (error.code === "ENOENT") return null;
    throw error;
  }
}

function putBack({ file, text, atime, mtime }) {
  const tmp = path.join(path.dirname(file), `.${path.basename(file)}.${process.pid}.tmp`);
  fs.writeFileSync(tmp, text);
  fs.utimesSync(tmp, atime, mtime);
  fs.renameSync(tmp, file);
}

// Moves the record of container, a path-mode container at its current path, for base (baseOfPath of its header's base
// path), from the container's records at other paths (its file name holds the layer's random id for it). The move is
// complete or absent (PagesLead's rule B; PRCReview at b94886c7): write() writes the record at the new path; the caller
// then reads the pointer again and calls finish(), which deletes the records at other paths, or undo(), which puts every
// record back as it was (text and times; none at the new path where there was none). After an error in write() nothing
// changed; after one in finish(), the caller undoes. The caller holds the repository's store lock, which gc and every
// deletion of a base hold while they read the records, so no pass sees a state between two steps (PRCReview at
// 23523518). reader.mjs keepBase calls it.
export function moveReader(base, container) {
  const file = recordFile(base.repoDir, container);
  const before = recordSnapshot(file);
  const removed = [];
  let written = false;
  return {
    write() {
      recordReader(base.repoDir, { generation: base.generation, container });
      written = true;
    },
    finish() {
      for (const { file: other, record } of readerRecords(base.repoDir))
        if (
          typeof record?.container === "string" &&
          record.container !== container &&
          path.basename(record.container) === path.basename(container)
        ) {
          const snapshot = recordSnapshot(other);
          fs.rmSync(other, { force: true });
          if (snapshot) removed.push(snapshot);
        }
    },
    undo() {
      while (removed.length > 0) {
        putBack(removed.at(-1));
        removed.pop();
      }
      if (!written) return;
      if (before) putBack(before);
      else fs.rmSync(file, { force: true });
      written = false;
    },
  };
}

// Deletes the stored base of generation in repoDir unless a reader record reads it, under the repository's store lock
// (lockPath, storeLockPath's), which gc and the reader refresh hold while they read and change the records, so no refresh
// moves a record between the read and the delete (PRCReview at 7225c75f). Returns whether it deleted the base.
export async function removeUnreadBase(lockPath, repoDir, generation) {
  return withLockFile(
    lockPath,
    () => {
      if (isRead(repoDir, generation)) return false;
      removeTree(path.join(basesDir(repoDir), generation));
      return true;
    },
    { waitSeconds: STORE_LOCK_WAIT_SECONDS }
  );
}

// Deletes the records, under every engine of the repository, of the containers in indexDir other than keep: prepare
// published an index there that replaced them, or a prepare died before it published them.
export function forgetReadersIn(root, repo, repositoryId, indexDir, keep = null) {
  for (const engineHash of engineHashes(root))
    for (const { file, record } of readerRecords(
      repositoryDir(root, engineHash, repo, repositoryId)
    ))
      if (
        typeof record?.container === "string" &&
        path.dirname(record.container) === indexDir &&
        record.container !== keep
      )
        fs.rmSync(file, { force: true });
}

// The reader records of a repository and engine: [{ file, record }], record null where the file does not parse or went.
// The readers directory is read as the store's other directories are (storeNames): never through a link, and one it
// cannot read throws; a record that is no regular file reads as null. A record file it cannot read throws: an error
// never reads as a record that keeps nothing (rule B).
function readerRecords(repoDir) {
  return (storeNames(readersDir(repoDir)) ?? [])
    .filter((name) => !name.startsWith(".") && name.endsWith(".json"))
    .map((name) => {
      const file = path.join(readersDir(repoDir), name);
      let text;
      try {
        if (!fs.lstatSync(file).isFile()) return { file, record: null };
        text = fs.readFileSync(file, "utf8");
      } catch (error) {
        if (error.code === "ENOENT") return { file, record: null };
        throw error;
      }
      try {
        return { file, record: JSON.parse(text) };
      } catch {
        return { file, record: null };
      }
    });
}

// What a record's container does with its base: "live" while the pointer in its directory names it; "moved" while its
// path is gone and the record was written or seen live less than READER_GRACE_MS ago; else null, also for a container
// in place that no pointer names (an index replaced it, or a prepare died before it moved the pointer). The store
// serves the checkouts of one pod (or one host), so each container path means the same file to gc as to the pod step.
// A read that fails throws, so gc keeps the repository's bases for that pass.
function readerState({ file, record }, now = Date.now()) {
  if (typeof record?.container !== "string") return null;
  if (present(record.container)) return pointerNames(record.container) ? "live" : null;
  try {
    return now - fs.statSync(file).mtimeMs < READER_GRACE_MS ? "moved" : null;
  } catch (error) {
    if (error.code === "ENOENT") return null;
    throw error;
  }
}

// Whether file is there: false only when it is not; any other error throws (rule B: an error never reads as "gone").
function present(file) {
  try {
    fs.lstatSync(file);
    return true;
  } catch (error) {
    if (error.code === "ENOENT" || error.code === "ENOTDIR") return false;
    throw error;
  }
}

// Whether a reader record names generation for a container that reads it (readerState).
function isRead(repoDir, generation) {
  return readerRecords(repoDir).some(
    (entry) => entry.record?.generation === generation && readerState(entry) !== null
  );
}

// Deletes the reader records that keep nothing, and sets the mtime of each live one; the caller holds the store lock.
// The hold is read first: a pod step holds the generation while it writes its record and publishes the pointer that
// names its container, and ends the hold after that, so a record whose generation gc finds not held is one that a
// pointer named before gc read its container, or one that no pointer will name.
function dropReaders(repoDir) {
  const now = new Date();
  for (const entry of readerRecords(repoDir)) {
    if (entry.record && isHeld(holdPath(repoDir, entry.record.generation))) continue;
    const state = readerState(entry, now.getTime());
    if (state === "live")
      try {
        fs.utimesSync(entry.file, now, now);
      } catch {}
    if (state === null) fs.rmSync(entry.file, { force: true });
  }
}

// gc, the census and the pod step never enumerate, or delete, through a symbolic link at any level under the store root
// (the root itself may be one): a link there can name a directory outside the store (FastBaseLead, review pass 4).
function isRealDir(dir) {
  try {
    return fs.lstatSync(dir).isDirectory();
  } catch {
    return false;
  }
}

// Whether every directory from the store root down to dir is a directory and no link: false when one is not there, a
// link or no directory. Any other error (a directory it cannot search) throws, so the repository fails, never reads
// as absent (review pass 4).
function realStoreDir(root, dir) {
  let at = root;
  for (const part of path.relative(root, dir).split(path.sep)) {
    at = path.join(at, part);
    let stat;
    try {
      stat = fs.lstatSync(at);
    } catch (error) {
      if (error.code === "ENOENT") return false;
      throw error;
    }
    if (!stat.isDirectory()) return false;
  }
  return true;
}

// The names in dir, a directory of the store: null when dir is a link or no directory, which is never enumerated; []
// when it is not there. Any other error throws, so a census or gc that cannot read a directory names the repository as
// failed, with the error's code, and never counts a partial read (review pass 4).
function storeNames(dir) {
  let stat;
  try {
    stat = fs.lstatSync(dir);
  } catch (error) {
    if (error.code === "ENOENT") return [];
    throw error;
  }
  if (!stat.isDirectory()) return null;
  try {
    return fs.readdirSync(dir);
  } catch (error) {
    if (error.code === "ENOENT") return [];
    throw error;
  }
}

// Deletes the hold file of name, only when the holds directory is a directory and no link.
function removeHold(repoDir, name) {
  if (isRealDir(path.join(repoDir, "holds"))) fs.rmSync(holdPath(repoDir, name), { force: true });
}

// The store lock of a repository: one file for all of its engines, since the limit counts them all.
export function storeLockPath(root, repo, repositoryId) {
  return path.join(root, "locks", ...repo.split("/"), `${repositoryId}.lock`);
}

// Runs fn while this process holds an exclusive flock(2) on lockPath (lib/holds.mjs).
export async function withLock(lockPath, fn, { waitSeconds = 900 } = {}) {
  return withLockFile(lockPath, fn, { waitSeconds });
}

// Whether record, the parsed entry.json of the base directory named generation, is a record prepare writes: an entry of
// that generation with the raw size R19's limit reads (a safe integer), a run sequence that orders it (a safe integer,
// when there is one), and the bucket it was verified from.
function validRecord(record, generation) {
  const entry = record?.entry;
  return (
    typeof entry === "object" &&
    entry !== null &&
    entry.generation === generation &&
    Number.isSafeInteger(entry.raw?.size) &&
    entry.raw.size >= 0 &&
    (entry.runSequence === undefined || Number.isSafeInteger(entry.runSequence)) &&
    typeof record.bucket === "string" &&
    record.bucket !== ""
  );
}

// The bases in the store of one repository and engine, as { generation, dir, db, entry, bucket } with the index entry
// each was verified against. A base is a directory (not a link to one) holding a valid record and a database file.
export function storedBases(repoDir) {
  const dir = basesDir(repoDir);
  const names = storeNames(dir);
  if (!names) return [];
  const bases = [];
  for (const generation of names) {
    if (generation.startsWith(".")) continue;
    const base = path.join(dir, generation);
    try {
      if (!fs.lstatSync(base).isDirectory()) continue;
      const record = JSON.parse(fs.readFileSync(path.join(base, "entry.json"), "utf8"));
      if (!validRecord(record, generation)) continue;
      if (!fs.lstatSync(path.join(base, "codegraph.db")).isFile()) continue;
      bases.push({
        generation,
        dir: base,
        db: path.join(base, "codegraph.db"),
        entry: record.entry,
        bucket: record.bucket,
      });
    } catch {}
  }
  return bases;
}

// The entries of a repository's bases directory that are no base: no valid entry.json, no database, or no directory (a
// link). A base comes into place whole (prepare renames its staging directory after it writes and syncs entry.json),
// so such an entry is damage, never a base being written. A bases directory that is a link is itself such an entry,
// and nothing under it is read.
function unreadableEntries(repoDir, bases) {
  const dir = basesDir(repoDir);
  const valid = new Set(bases.map((b) => b.generation));
  const names = storeNames(dir);
  if (names === null) return [{ name: "bases", dir }];
  return names
    .filter((name) => !name.startsWith(".") && !valid.has(name))
    .map((name) => ({ name, dir: path.join(dir, name) }));
}

function entryBytes(entry) {
  try {
    const stat = fs.lstatSync(entry);
    return stat.isDirectory() ? treeBytes(entry) : stat.isFile() ? stat.size : 0;
  } catch {
    return 0;
  }
}

// The order of bases and candidates, newest first: by run sequence, then by creation.
export function newerFirst(a, b) {
  return (
    (b.runSequence ?? 0) - (a.runSequence ?? 0) ||
    (Date.parse(b.created) || 0) - (Date.parse(a.created) || 0)
  );
}

// Deletes a base or staging directory. Its database is read-only, but deleting a file needs write access to its
// directory only, so no file's mode changes (a hard link there can name a file outside the store). An entry that is no
// directory (a link, a file) is unlinked and never followed, so nothing outside the store changes.
export function removeTree(dir) {
  let stat;
  try {
    stat = fs.lstatSync(dir);
  } catch {
    return;
  }
  if (!stat.isDirectory()) {
    fs.rmSync(dir, { force: true });
    return;
  }
  fs.rmSync(dir, { recursive: true, force: true });
}

// The bytes of the regular files under dir.
export function treeBytes(dir) {
  let total = 0;
  let names;
  try {
    names = fs.readdirSync(dir, { withFileTypes: true });
  } catch {
    return 0;
  }
  for (const d of names) {
    const entry = path.join(dir, d.name);
    if (d.isDirectory()) total += treeBytes(entry);
    else if (d.isFile())
      try {
        total += fs.statSync(entry).size;
      } catch {}
  }
  return total;
}

function nearest(dir) {
  let probe = dir;
  while (!fs.existsSync(probe)) probe = path.dirname(probe);
  return probe;
}

// The free bytes of the volume that holds dir. CODEGRAPH_BASES_TEST_VOLUME_BYTES (tests only) makes every volume one
// of that capacity that holds the store and nothing else.
export function freeBytes(dir, env = process.env) {
  if (env.CODEGRAPH_BASES_TEST_VOLUME_BYTES)
    return Number(env.CODEGRAPH_BASES_TEST_VOLUME_BYTES) - treeBytes(storeRoot(env));
  const stats = fs.statfsSync(nearest(dir));
  return Number(stats.bavail) * Number(stats.bsize);
}

function sameVolume(a, b, env) {
  if (env.CODEGRAPH_BASES_TEST_VOLUME_BYTES) return true;
  return fs.statSync(nearest(a)).dev === fs.statSync(nearest(b)).dev;
}

// The engines that have a directory in the store (a directory, no link). A root that cannot be read throws, and a name
// whose lstat fails for another reason than absence is kept, so the walk that reads it fails and names the error: an
// unreadable store never reads as empty (review pass 4).
function engineHashes(root) {
  let names;
  try {
    names = fs.readdirSync(root);
  } catch (error) {
    if (error.code === "ENOENT") return [];
    throw error;
  }
  return names.filter((name) => {
    if (!ENGINE_HASH.test(name)) return false;
    try {
      return fs.lstatSync(path.join(root, name)).isDirectory();
    } catch (error) {
      return error.code !== "ENOENT";
    }
  });
}

// The repositories that have a directory in the store, under any engine: [{ repo, repositoryId }], by name and ID. A
// directory of the walk that cannot be read (other than one that is not there), the root included, adds its error's
// code to errors, so the census and gc name what discovery could not see (review pass 4).
export function storeRepositories(root, { errors = [] } = {}) {
  const found = new Map();
  let engines = [];
  try {
    engines = engineHashes(root);
  } catch (error) {
    errors.push(errorReason(error));
  }
  for (const engine of engines) {
    const walk = (dir, parts) => {
      let names;
      try {
        names = fs.readdirSync(dir, { withFileTypes: true });
      } catch (error) {
        if (error.code !== "ENOENT") errors.push(errorReason(error));
        return;
      }
      for (const d of names) {
        if (!d.isDirectory()) continue;
        if (parts.length === 3) {
          if (/^[0-9]+$/.test(d.name)) {
            const repo = parts.join("/");
            found.set(`${repo}/${d.name}`, { repo, repositoryId: Number(d.name) });
          }
        } else walk(path.join(dir, d.name), [...parts, d.name]);
      }
    };
    walk(path.join(root, engine), []);
  }
  return [...found.entries()].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)).map(([, r]) => r);
}

// The staging directories and reservations of one repository and engine: { name, dir, lock, generation, pid, reserved,
// live, bytes }. A staging directory is live while its writer holds its lock, or, with no lock file, while the PID in
// its name runs.
function stagingOf(repoDir) {
  const byName = new Map();
  const add = (name) => {
    const m = STAGING.exec(name);
    if (!m || byName.has(name)) return;
    byName.set(name, { name, generation: m[1], pid: Number(m[2]) });
  };
  // A bases directory that is a link is damage (unreadableEntries); a staging directory in it is never reached.
  if (!isRealDir(basesDir(repoDir))) return [];
  for (const dir of [basesDir(repoDir), path.join(repoDir, "holds")])
    for (const name of storeNames(dir) ?? [])
      add(name.endsWith(".lock") ? name.slice(0, -".lock".length) : name);
  return [...byName.values()].map((s) => {
    const dir = path.join(basesDir(repoDir), s.name);
    const lock = holdPath(repoDir, s.name);
    let reserved = 0;
    let hasLock = false;
    try {
      const text = fs.readFileSync(lock, "utf8");
      hasLock = true;
      reserved = Number(JSON.parse(text).bytes) || 0;
    } catch {}
    const live = hasLock ? isHeld(lock) : processAlive(s.pid);
    // entryBytes reads dir without following it: a staging entry that is a link counts nothing (review pass 4).
    return { ...s, dir, lock, reserved, live, bytes: entryBytes(dir) };
  });
}

// The store of one repository over all engines: its bases with their bytes, raw size, reads, withdrawal and whether
// each is the newest of its engine that is not withdrawn; the entries of its bases directories that are no base
// (unreadable, with their bytes); its staging directories; the bytes they count against the limit; the largest raw
// base. isWithdrawn(root, repo, repositoryId, engineHash, generation) reads the withdrawal marks (R20). A base's reads:
// heldByCommand, a running command's hold; readByRecord(repoDir, base), a shared-page checkout index that reads it
// through a reader record (recordReads). held, either read, is what R5 and its v46 exception test.
// readByLink(repoDir, base): a shared-page checkout index reads it through a hard link (linkReads); it holds nothing,
// since gc may delete the store's name while the link keeps the blocks. counted: spec v48 R19 counts a base that only
// checkout indexes read (by record or by link) as part of those indexes, not toward the store limit, also when it is
// its engine's newest base; bytes sums the counted bases, the unreadable entries and the staging.
export function repositoryState(
  root,
  repo,
  repositoryId,
  { isWithdrawn = notWithdrawn, readByRecord = recordReads, readByLink = linkReads } = {}
) {
  const bases = [];
  const staging = [];
  const unreadable = [];
  for (const engineHash of engineHashes(root)) {
    const repoDir = repositoryDir(root, engineHash, repo, repositoryId);
    if (!realStoreDir(root, repoDir)) continue;
    const mine = storedBases(repoDir).sort((a, b) => newerFirst(a.entry, b.entry));
    const withdrawn = new Set(
      mine
        .filter((b) => isWithdrawn(root, repo, repositoryId, engineHash, b.generation))
        .map((b) => b.generation)
    );
    const newest = mine.find((b) => !withdrawn.has(b.generation))?.generation;
    for (const b of mine) {
      let raw = 0;
      try {
        raw = fs.statSync(b.db).size;
      } catch {}
      const heldByCommand = isHeld(holdPath(repoDir, b.generation));
      const byRecord = readByRecord(repoDir, b);
      const byLink = readByLink(repoDir, b);
      const isNewest = b.generation === newest;
      bases.push({
        ...b,
        engineHash,
        repoDir,
        raw,
        bytes: treeBytes(b.dir),
        newest: isNewest,
        withdrawn: withdrawn.has(b.generation),
        heldByCommand,
        readByRecord: byRecord,
        readByLink: byLink,
        held: heldByCommand || byRecord,
        counted: !((byRecord || byLink) && !heldByCommand),
      });
    }
    for (const u of unreadableEntries(repoDir, mine))
      unreadable.push({
        ...u,
        engineHash,
        repoDir,
        bytes: entryBytes(u.dir),
        // A path-mode checkout can read it by its reader record while its entry.json is gone (PRCReview at 633fb11b).
        held: isHeld(holdPath(repoDir, u.name)) || readByRecord(repoDir, { generation: u.name }),
      });
    for (const s of stagingOf(repoDir)) {
      // A download counts its reservation until its base is in place, then the base counts.
      const done = isDir(path.join(basesDir(repoDir), s.generation));
      const counted = s.live ? (done ? s.bytes : Math.max(s.reserved, s.bytes)) : s.bytes;
      staging.push({ ...s, engineHash, repoDir, counted });
    }
  }
  const bytes =
    bases.filter((b) => b.counted).reduce((sum, b) => sum + b.bytes, 0) +
    unreadable.reduce((sum, u) => sum + u.bytes, 0) +
    staging.reduce((sum, s) => sum + s.counted, 0);
  const largestRaw = bases.reduce((max, b) => Math.max(max, b.raw, b.entry?.raw?.size ?? 0), 0);
  return { bases, unreadable, staging, bytes, largestRaw, limitBytes: 2 * largestRaw };
}

function notWithdrawn() {
  return false;
}

// Whether a reader record in <repoDir>/readers names base for a shared-page container that reads it.
function recordReads(repoDir, base) {
  return isRead(repoDir, base.generation);
}

// Whether a checkout's shared-page container reads base through a hard link of its database (the .base that
// cgcow_attach makes for base_ref "link"). The store's bases are never linked otherwise.
function linkReads(_repoDir, base) {
  try {
    return fs.statSync(base.db).nlink > 1;
  } catch {
    return false;
  }
}

// One gc pass over a repository; the caller holds its store lock. Deletes each base that is neither the newest of its
// engine that is not withdrawn nor held, and each staging directory whose writer died, with their lock files. With
// engineHash, gc's own engine, it then applies spec v46 R5's exception. It keeps the repository's directories and every
// file of the store root (the withdrawal marks among them).
export function collectLocked(
  root,
  repo,
  repositoryId,
  { isWithdrawn = notWithdrawn, engineHash = null } = {}
) {
  const state = repositoryState(root, repo, repositoryId, { isWithdrawn });
  const deleted = [];
  let kept = 0;
  for (const base of state.bases) {
    if (base.newest || base.held) {
      kept++;
      continue;
    }
    removeTree(base.dir);
    removeHold(base.repoDir, base.generation);
    deleted.push({ engineHash: base.engineHash, generation: base.generation, bytes: base.bytes });
  }
  // An entry of a bases directory that is no base (unreadable), which no hold or reader record covers.
  let unreadableDeleted = 0;
  for (const u of state.unreadable) {
    if (u.held) continue;
    removeTree(u.dir);
    removeHold(u.repoDir, u.name);
    unreadableDeleted++;
  }
  let stagingDeleted = 0;
  let stagingKept = 0;
  for (const s of state.staging) {
    if (s.live) {
      stagingKept++;
      continue;
    }
    removeTree(s.dir);
    removeHold(s.repoDir, s.name);
    stagingDeleted++;
  }
  // Spec v46 R5's exception: while the store is over R19's limit, the bases of engines other than gc's own that no
  // checkout index or running command reads (held, the same test as above) go, oldest first, until the store is within
  // the limit, twice the largest raw base left. Only other engines' bases go, so gc's own engine keeps its newest. A
  // base that does not count (a checkout links it) stays: deleting its name frees no counted bytes.
  if (engineHash) {
    const over = repositoryState(root, repo, repositoryId, { isWithdrawn });
    const left = new Set(over.bases);
    const limit = () =>
      2 * Math.max(0, ...[...left].map((b) => Math.max(b.raw, b.entry?.raw?.size ?? 0)));
    let usage = over.bytes;
    const others = over.bases
      .filter((b) => b.engineHash !== engineHash && !b.held && b.counted)
      .sort((x, y) => newerFirst(y.entry, x.entry));
    for (const base of others) {
      if (usage <= limit()) break;
      removeTree(base.dir);
      removeHold(base.repoDir, base.generation);
      deleted.push({
        engineHash: base.engineHash,
        generation: base.generation,
        bytes: base.bytes,
        overLimit: true,
      });
      kept--;
      usage -= base.bytes;
      left.delete(base);
    }
  }
  // The hold files of generations that are gone and that nobody holds, and the reader records that keep nothing.
  for (const engineHash of engineHashes(root)) {
    const repoDir = repositoryDir(root, engineHash, repo, repositoryId);
    if (!realStoreDir(root, repoDir)) continue;
    dropReaders(repoDir);
    const names = storeNames(path.join(repoDir, "holds")) ?? [];
    for (const name of names) {
      if (name.startsWith(".") || !name.endsWith(".lock")) continue;
      const generation = name.slice(0, -".lock".length);
      const file = path.join(repoDir, "holds", name);
      if (!isDir(path.join(basesDir(repoDir), generation)) && !isHeld(file))
        fs.rmSync(file, { force: true });
    }
  }
  const after = repositoryState(root, repo, repositoryId, { isWithdrawn });
  return {
    repo,
    repositoryId,
    deleted,
    kept,
    stagingDeleted,
    stagingKept,
    unreadableDeleted,
    bytes: after.bytes,
    limitBytes: after.limitBytes,
  };
}

// One gc pass over a repository, under its store lock. engineHash: gc's own engine, for spec v46 R5's exception.
export async function collectRepository(
  root,
  repo,
  repositoryId,
  { waitSeconds, isWithdrawn, engineHash } = {}
) {
  return withLockFile(
    storeLockPath(root, repo, repositoryId),
    () => collectLocked(root, repo, repositoryId, { isWithdrawn, engineHash }),
    { waitSeconds: waitSeconds ?? STORE_LOCK_WAIT_SECONDS }
  );
}

// The census of the store at root (c-r19 after the rollout): for each repository, read under its store lock, the bytes
// that count toward R19's limit, the limit, each base's engine, generation, newest, reads and counted, and the count and
// bytes of its entries that are no base. state is "ok", "partial" (a repository could not be read, or holds an entry
// that is no base; it is in failed), "empty" (a store with no repository) or "no-store".
export async function storeState(root, { isWithdrawn, waitSeconds } = {}) {
  if (!isDir(root)) return { state: "no-store", repositories: [], failed: [] };
  const repositories = [];
  const failed = [];
  const discovery = [];
  for (const { repo, repositoryId } of storeRepositories(root, { errors: discovery }))
    try {
      const s = await withLockFile(
        storeLockPath(root, repo, repositoryId),
        () => repositoryState(root, repo, repositoryId, { isWithdrawn }),
        { waitSeconds: waitSeconds ?? STORE_LOCK_WAIT_SECONDS }
      );
      repositories.push({
        repo,
        repositoryId,
        bytes: s.bytes,
        limitBytes: s.limitBytes,
        overLimit: s.bytes > s.limitBytes,
        bases: s.bases.map((b) => ({
          engineHash: b.engineHash,
          generation: b.generation,
          newest: b.newest,
          withdrawn: b.withdrawn,
          held: b.held,
          heldByCommand: b.heldByCommand,
          readByRecord: b.readByRecord,
          readByLink: b.readByLink,
          counted: b.counted,
          bytes: b.bytes,
        })),
        staging: s.staging.map((x) => ({
          engineHash: x.engineHash,
          generation: x.generation,
          live: x.live,
          countedBytes: x.counted,
        })),
        unreadable: {
          count: s.unreadable.length,
          bytes: s.unreadable.reduce((sum, u) => sum + u.bytes, 0),
        },
      });
      if (s.unreadable.length > 0) failed.push({ repo, repositoryId, error: "unreadable-base" });
    } catch (error) {
      failed.push({ repo, repositoryId, error: errorReason(error) });
    }
  // A store directory discovery could not read: repositories there may be missing from this census.
  for (const error of discovery) failed.push({ repo: null, repositoryId: null, error });
  const state = failed.length > 0 ? "partial" : repositories.length === 0 ? "empty" : "ok";
  return { state, repositories, failed };
}

function wholeBase(stored) {
  try {
    return fs.statSync(stored.db).isFile() && fs.existsSync(path.join(stored.dir, "entry.json"));
  } catch {
    return false;
  }
}

// The pod step's claim on candidate c, one source of one generation as prepare tries them ({ generation, kind: "store"
// or "bucket", entry, base: the store's verified copy for kind store }), under the repository's store lock. cached are
// the store's copies that prepare has still to try. One of:
//   { state: "stored", base, release }  c's stored copy, held until release(); base is c.base.
//   { state: "download", release }       c may be downloaded into bases/.staging-<generation>-<pid>: the bytes are
//                                        reserved and c's generation is held until release().
//   { state: "skip", limitBytes }        c does not fit the store limit and a cached copy is left to try.
//   { state: "disk-low", needBytes }     the free-space test (R7) fails after gc.
// A download first runs gc, then evicts the bases that no read holds, those of c's engine older than c first and then
// those of other engines, each oldest first, until c fits the limit. With no cached copy left, c is downloaded even when
// it does not fit (R19's exception); gc then brings the store back within the limit once the holds end.
export async function claimCandidate({
  root,
  repo,
  repositoryId,
  engineHash,
  candidate: c,
  cached = [],
  checkoutRoot,
  reserveBytes,
  env = process.env,
  isWithdrawn = notWithdrawn,
}) {
  const repoDir = repositoryDir(root, engineHash, repo, repositoryId);
  const generation = c.entry.generation;
  const need = c.entry.raw.size + reserveBytes;
  const claim = await withLockFile(
    storeLockPath(root, repo, repositoryId),
    async () => {
      if (c.kind === "store" && c.base && wholeBase(c.base)) {
        const hold = await lockFile(holdPath(repoDir, generation), {
          shared: true,
          waitSeconds: 10,
        });
        if (!hold) throw new Error("cannot hold a stored base");
        if (freeBytes(checkoutRoot, env) < need)
          collectLocked(root, repo, repositoryId, { isWithdrawn });
        if (freeBytes(checkoutRoot, env) < need) {
          await hold.release();
          return { state: "disk-low", needBytes: need };
        }
        return { state: "stored", base: c.base, release: () => hold.release() };
      }
      collectLocked(root, repo, repositoryId, { isWithdrawn });
      const state = repositoryState(root, repo, repositoryId, { isWithdrawn });
      const bytes = c.entry.raw.size + (c.entry.database?.size ?? 0);
      // R19's limit after the step: twice the largest of the bases left and c, read again after each eviction, since
      // evicting the largest base lowers it.
      const limitOf = (evicted) =>
        2 *
        state.bases
          .filter((b) => !evicted.includes(b))
          .reduce((max, b) => Math.max(max, b.raw, b.entry?.raw?.size ?? 0), c.entry.raw.size);
      let usage = state.bytes;
      // The bases c may evict, in the order it evicts them: first the bases of c's engine that are older than c, then the
      // bases of other engines (R19 counts every engine; R5 binds gc, not the pod step), each group oldest first. A base
      // that a read holds, a base of c's engine that is newer than c, and a base that does not count (a checkout links
      // it, so deleting its name frees no counted bytes and no blocks) stay.
      const other = (b) => (b.engineHash === engineHash ? 0 : 1);
      const evictable = state.bases
        .filter(
          (b) =>
            !b.held &&
            b.counted &&
            b.generation !== generation &&
            (other(b) || newerFirst(c.entry, b.entry) < 0)
        )
        .sort((x, y) => other(x) - other(y) || newerFirst(y.entry, x.entry));
      let evict = [];
      let limitBytes = limitOf(evict);
      for (const b of evictable) {
        if (usage + bytes <= limitBytes) break;
        evict.push(b);
        usage -= b.bytes;
        limitBytes = limitOf(evict);
      }
      if (usage + bytes > limitBytes) {
        if (cached.some(wholeBase)) return { state: "skip", limitBytes };
        evict = evictable;
      }
      // R7's free-space test, on the peak that the download writes to each volume: the store holds the compressed object
      // and the raw database at once while it decompresses, then the checkout gets its own raw copy. On one volume the
      // raw copy in the store stands beside either the compressed object or the checkout's copy.
      const freed = evict.reduce((sum, b) => sum + b.bytes, 0);
      const raw = c.entry.raw.size;
      const compressed = c.entry.database?.size ?? 0;
      const peaks = sameVolume(checkoutRoot, repoDir, env)
        ? [[repoDir, raw + Math.max(raw, compressed) + reserveBytes]]
        : [
            [repoDir, raw + compressed + reserveBytes],
            [checkoutRoot, raw + reserveBytes],
          ];
      for (const [volume, needBytes] of peaks) {
        const credit = sameVolume(volume, repoDir, env) ? freed : 0;
        if (freeBytes(volume, env) + credit < needBytes) return { state: "disk-low", needBytes };
      }
      for (const b of evict) {
        removeTree(b.dir);
        removeHold(b.repoDir, b.generation);
      }
      const name = `.staging-${generation}-${process.pid}`;
      const writerLock = holdPath(repoDir, name);
      fs.mkdirSync(path.dirname(writerLock), { recursive: true });
      fs.writeFileSync(
        writerLock,
        JSON.stringify({
          bytes,
          generation,
          pid: process.pid,
          start: procStat(process.pid)?.startTicks,
        })
      );
      const writer = await lockFile(writerLock, { waitSeconds: 10 });
      const hold = await lockFile(holdPath(repoDir, generation), { shared: true, waitSeconds: 10 });
      if (!writer || !hold) throw new Error("cannot reserve a download");
      return {
        state: "download",
        limitBytes,
        release: async () => {
          await hold.release();
          await writer.release();
          fs.rmSync(writerLock, { force: true });
        },
      };
    },
    { waitSeconds: Number(env.CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS) || STORE_LOCK_WAIT_SECONDS }
  );
  if (claim.state === "stored") await pausePoint("held", env);
  if (claim.state === "download") await pausePoint("reserved", env);
  return claim;
}
