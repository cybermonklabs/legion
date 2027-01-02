// The reader record of a checkout whose shared-page index names its base by the store's path (base_ref "path") keeps
// that base in the pod store (podstore.mjs). The record names the container by its absolute path, so after the
// checkout moves, the next codegraph read in it rewrites the record at the new path: codegraph-launcher.sh compares the
// index directory's path with the one in its base-reader file, a shell read with no process, and runs this module's
// command only when they differ.
import fs from "node:fs";
import path from "node:path";
import { cowInfo } from "./cow.mjs";
import { baseOfPath, forgetReader, refreshReader } from "./podstore.mjs";
import { pointedContainer } from "./pointer.mjs";
import { pausePoint } from "./testhooks.mjs";

// In an index directory with a reader record: the directory's path when its record was last written. The launcher
// compares it with the directory's path to start the refresh; nothing reads a store, a repository or a base from it.
// Prepare writes and removes it; the refresh only rewrites it (main).
export const READER_FILE = "base-reader";

// Writes the base-reader file of an index directory whose container a reader record keeps (kept): its path; else no
// file, so the launcher runs no refresh there.
export function markReader(indexDir, kept) {
  const file = path.join(indexDir, READER_FILE);
  if (!kept) {
    fs.rmSync(file, { force: true });
    return;
  }
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, `${indexDir}\n`);
  fs.renameSync(tmp, file);
}

// The stored base that the shared-page index at dbPath (a pointer) names by the store's path, from its container's
// header (cowInfo's base_path; podstore's baseOfPath): { root, repo, repositoryId, repoDir, generation, container },
// container being the container's path; null for an index that is no pointer, or one whose container names its base
// by a link (link mode keeps its base by that link). Throws when the layer cannot read the container, so a caller can
// tell a failed read from an index with no base to keep. The container and its base come from one layer call, which
// resolves the pointer once: a prepare that replaces the pointer between two reads cannot pair one container with
// another's base (PRCReview).
export function readBase(dbPath, env = process.env) {
  if (!pointedContainer(dbPath)) return null;
  const info = cowInfo(dbPath, env);
  if (info?.mode !== "cow" || info.base_ref !== "path" || typeof info.container !== "string")
    return null;
  const base = baseOfPath(info.base_path);
  return base && { ...base, container: path.join(path.dirname(dbPath), info.container) };
}

// codegraph-base reader <index directory>: rewrites the reader record of the container that the directory's pointer
// names at the directory's current path, then its base-reader file. The pointer and its container's header alone give
// the container, the store, the repository and the base (readBase), so no kill between two renames of prepare can
// make the refresh join files that name different ones (PagesLead; PRCReview at 23523518, 7225c75f and 7a317207).
//
// A prepare in the same checkout can replace the pointer while this runs, and forgets the replaced container's records
// after its commit. So after writing a record, the refresh reads the pointer again: when it names another container
// now, the record goes and the refresh runs again (a commit after that read comes before the prepare's forget, which
// then removes the record). And the refresh never removes the base-reader file, only writes the directory's path in
// it: a refresh that found no path-mode container must not remove the file that a prepare committing beside it has just
// written. A file beside an index with no path-mode container costs one refresh after each move. A read of the
// container that fails while the pointer stays leaves the file as it was, so the next read tries again (PRCReview at
// 5ac387ad); the record at the old path keeps the base for the grace period meanwhile.
//
// Exits 0 whatever happens, since the read that runs it must go on.
export async function main(args, env = process.env) {
  const indexDir = path.resolve(args[0] ?? ".");
  const db = path.join(indexDir, "codegraph.db");
  try {
    for (let round = 1; round <= 3; round++) {
      const before = pointedContainer(db);
      let base;
      try {
        base = readBase(db, env);
      } catch (error) {
        if (pointedContainer(db) === before) throw error;
        continue;
      }
      await pausePoint("reader-read", env);
      if (base) await refreshReader(base.container, base);
      const now = pointedContainer(db);
      if (base ? path.basename(base.container) === now : now === before) break;
      if (base) forgetReader(base.repoDir, base.container);
    }
    markReader(indexDir, true);
  } catch (error) {
    process.stderr.write(`codegraph-base reader: ${error.message}\n`);
  }
  return 0;
}
