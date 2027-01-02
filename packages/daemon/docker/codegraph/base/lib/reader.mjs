// The reader record of a checkout whose shared-page index names its base by the store's path (base_ref "path") keeps
// that base in the pod store (podstore.mjs). The record names the container by its absolute path, so after the
// checkout moves, the next codegraph read in it rewrites the record at the new path: codegraph-launcher.sh compares the
// index directory's path with the one in its base-reader file, a shell read with no process, and runs this module's
// command only when they differ.
import fs from "node:fs";
import path from "node:path";
import { cowInfo } from "./cow.mjs";
import { withLockFile } from "./holds.mjs";
import { baseOfPath, baseThere, moveReader, storeLockPath, storeRoot } from "./podstore.mjs";
import { pointedContainer } from "./pointer.mjs";
import { pausePoint } from "./testhooks.mjs";

// In an index directory with a reader record: the directory's path when its record was last written. The launcher
// compares it with the directory's path to start the refresh; nothing reads a store, a repository or a base from it.
// Prepare writes and removes it; the refresh only rewrites it (main).
export const READER_FILE = "base-reader";

const RECEIPT = "base-receipt.json";

function writeMarker(indexDir, text) {
  const file = path.join(indexDir, READER_FILE);
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, text);
  fs.renameSync(tmp, file);
}

// Writes the base-reader file of an index directory whose container a reader record keeps (kept): its path; else no
// file, so the launcher runs no refresh there.
export function markReader(indexDir, kept) {
  if (kept) writeMarker(indexDir, `${indexDir}\n`);
  else fs.rmSync(path.join(indexDir, READER_FILE), { force: true });
}

// Writes a base-reader file that names no path, so the launcher runs the refresh on its next read, moved or not:
// publishIndex writes it when it could not rewrite the replaced container's record (rule B), so that move stays
// pending until a refresh writes the record and the directory's path.
export function markPending(indexDir) {
  writeMarker(indexDir, "\n");
}

// The stored base that the shared-page index at dbPath (a pointer) names by the store's path, from its container's
// header (cowInfo's base_path; podstore's baseOfPath): { root, repo, repositoryId, repoDir, generation, container },
// container being the container's path; null for an index that is no pointer, or one whose container names its base
// by a link (link mode keeps its base by that link). Throws when the pointer or the container cannot be read: an error
// never reads as "no container" (rule B). The container and its base come from one layer call, which resolves the
// pointer once, so a prepare that replaces the pointer between two reads cannot pair one container with another's base.
export function readBase(dbPath, env = process.env) {
  if (!pointedContainer(dbPath)) return null;
  const info = cowInfo(dbPath, env);
  if (info?.mode !== "cow" || info.base_ref !== "path" || typeof info.container !== "string")
    return null;
  const base = baseOfPath(info.base_path);
  return base && { ...base, container: path.join(path.dirname(dbPath), info.container) };
}

// The store lock that keepBase takes first: that of the repository the receipt next to dbPath names, in the store at
// root. Only the lock: keepBase reads the pointer and the header under it and goes on only when the header names that
// repository. Null where the receipt does not read.
export function receiptLock(dbPath, root) {
  try {
    const receipt = JSON.parse(fs.readFileSync(path.join(path.dirname(dbPath), RECEIPT), "utf8"));
    if (typeof receipt?.repo === "string" && Number.isSafeInteger(receipt.repositoryId))
      return { root, repo: receipt.repo, repositoryId: receipt.repositoryId };
  } catch {}
  return null;
}

const sameRepository = (a, b) =>
  a.root === b.root && a.repo === b.repo && a.repositoryId === b.repositoryId;

const compare = (a, b) => (a < b ? -1 : a > b ? 1 : 0);

// Runs fn while this process holds the store locks of locks (null entries and repeats dropped), taken one after another
// in one order for every process: by repository name, then repository ID, then store root. Two processes that each
// take two store locks therefore never wait on each other (PagesLead, PRCReview at b94886c7).
async function withStoreLocks(locks, fn, waitSeconds) {
  const distinct = locks.filter(
    (lock, i) => lock && locks.findIndex((other) => other && sameRepository(lock, other)) === i
  );
  distinct.sort(
    (a, b) => compare(a.repo, b.repo) || a.repositoryId - b.repositoryId || compare(a.root, b.root)
  );
  const take = (i) =>
    i === distinct.length
      ? fn()
      : withLockFile(
          storeLockPath(distinct[i].root, distinct[i].repo, distinct[i].repositoryId),
          () => take(i + 1),
          { waitSeconds }
        );
  return take(0);
}

// Keeps the base of the path-mode container that the pointer at dbPath names by a reader record at the container's
// current path (PagesLead's rules A and B). Under the store lock of the base's repository, which gc and every deletion
// of a base hold, it reads the pointer and the container's header, checks that the base is there, writes the record,
// reads the pointer again and only then deletes the container's records at other paths (podstore moveReader); no gc
// pass can run between a read and the change it decides. The lock to take comes from lock (receiptLock), else from a
// first read of the header outside any lock, which only chooses the lock; the header is then read again under it. A
// header that names another repository than the lock's starts again with that repository's lock. also is a second
// repository whose store lock is held throughout as well, in the one global order (withStoreLocks): a publish whose
// new index belongs to another repository than the one it replaces holds both (PagesLead, PRCReview at b94886c7). A
// pointer that names another container after the write puts the records back and starts again. Any error throws with
// the records as they were: the move is complete or absent. Returns the base, with gone when its database is not there
// (nothing to keep), or null when the pointer names no path-mode container.
export async function keepBase(
  dbPath,
  env = process.env,
  { lock = null, also = null, waitSeconds = 10 } = {}
) {
  let held = lock;
  for (let round = 1; round <= 3; round++) {
    if (!held) {
      const first = pointedContainer(dbPath);
      held = readBase(dbPath, env);
      if (!held) {
        if (pointedContainer(dbPath) === first) return null;
        continue;
      }
    }
    const lockOf = held;
    const outcome = await withStoreLocks(
      [lockOf, also],
      async () => {
        const first = pointedContainer(dbPath);
        const base = readBase(dbPath, env);
        await pausePoint("reader-read", env);
        if (!base) return pointedContainer(dbPath) === first ? { base: null } : { again: null };
        if (!sameRepository(base, lockOf)) return { again: base };
        if (!baseThere(base)) return { base: { ...base, gone: true } };
        const move = moveReader(base, base.container);
        move.write();
        try {
          if (pointedContainer(dbPath) !== path.basename(base.container)) {
            move.undo();
            return { again: null };
          }
          move.finish();
        } catch (error) {
          try {
            move.undo();
          } catch {}
          throw error;
        }
        return { base };
      },
      waitSeconds
    );
    if (!("again" in outcome)) return outcome.base;
    held = outcome.again;
  }
  throw new Error("the pointer changed on every read");
}

// codegraph-base reader <index directory>: rewrites the reader record of the container that the directory's pointer
// names at the directory's current path (keepBase), then its base-reader file. The pointer and its container's header
// alone give the container, the store, the repository and the base, so no kill between two renames of prepare can make
// the refresh join files that name different ones (PagesLead; PRCReview at 23523518, 7225c75f and 7a317207); the
// receipt names only the lock to take first.
//
// The base-reader file comes last, and only when keepBase returned: after the record was written and the pointer read
// again with the same result, or after it found no path-mode container or no base to keep. Any error leaves the file as
// it was, so the next read tries again, while the record at the old path keeps the base for the grace period (rule B;
// PRCReview at 5ac387ad and 015d7508). The refresh never removes the file: a prepare that commits beside it may have
// just written it. A file beside an index with no path-mode container costs one refresh after each move.
//
// Its one line on stderr, which the launcher shows: a store lock that stayed busy for the whole wait (a long gc pass, a
// stuck holder) says so, since the base then stays kept by the record at the old path for the grace period alone, and
// a read after that period finds no index and installs it again (README.md).
//
// Exits 0 whatever happens, since the read that runs it must go on.
export async function main(args, env = process.env) {
  const indexDir = path.resolve(args[0] ?? ".");
  const db = path.join(indexDir, "codegraph.db");
  const waitSeconds = 10;
  try {
    await keepBase(db, env, { lock: receiptLock(db, storeRoot(env)), waitSeconds });
    await pausePoint("reader-marking", env);
    markReader(indexDir, true);
  } catch (error) {
    process.stderr.write(
      error?.code === "lock-timeout"
        ? `codegraph-base reader: the pod store's lock stayed busy for ${waitSeconds} s, so this moved index's base is kept only for 24 hours after the move; the next codegraph read tries again\n`
        : `codegraph-base reader: ${error.message}\n`
    );
  }
  return 0;
}
