// The reader record of a checkout whose shared-page index names its base by the store's path (base_ref "path") keeps
// that base in the pod store (podstore.mjs). The record names the container by its absolute path, so after the
// checkout moves, the next codegraph read in it rewrites the record at the new path: codegraph-launcher.sh compares the
// index directory's path with the one in its base-reader file, a shell read with no process, and runs this module's
// command only when they differ.
import fs from "node:fs";
import path from "node:path";
import { refreshReader, storeRoot } from "./podstore.mjs";
import { pointedContainer } from "./pointer.mjs";

// In an index directory with a reader record: the directory's path when its record was last written.
export const READER_FILE = "base-reader";

// Writes the base-reader file of an index directory whose container a reader record keeps (repository, the checkout's
// { repo, repositoryId }): its path on the first line, which the launcher compares, and the repository on the second,
// which the refresh reads when no receipt is there (a prepare killed between the pointer and receipt renames of its
// first publish). With no repository, no file, so the launcher runs no refresh there.
export function markReader(indexDir, repository) {
  const file = path.join(indexDir, READER_FILE);
  if (!repository) {
    fs.rmSync(file, { force: true });
    return;
  }
  const tmp = `${file}.${process.pid}.tmp`;
  const { repo, repositoryId } = repository;
  fs.writeFileSync(tmp, `${indexDir}\n${JSON.stringify({ repo, repositoryId })}\n`);
  fs.renameSync(tmp, file);
}

// The checkout's repository for the index in indexDir: its receipt's, else the one its base-reader file names.
function repositoryOf(indexDir) {
  try {
    const { repo, repositoryId } = JSON.parse(
      fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8")
    );
    if (repo) return { repo, repositoryId };
  } catch {}
  const [, line] = fs.readFileSync(path.join(indexDir, READER_FILE), "utf8").split("\n");
  return JSON.parse(line);
}

// codegraph-base reader <index directory>: rewrites the reader records of the container that the directory's pointer
// names at the directory's current path, then its base-reader file. The base is the one the container's own record
// names (podstore's refreshReader), never the receipt's. Exits 0 whatever happens, since the read that runs it must go
// on.
export async function main(args, env = process.env) {
  const indexDir = path.resolve(args[0] ?? ".");
  try {
    const repository = repositoryOf(indexDir);
    const name = pointedContainer(path.join(indexDir, "codegraph.db"));
    const kept = name
      ? await refreshReader(
          storeRoot(env),
          repository.repo,
          repository.repositoryId,
          path.join(indexDir, name)
        )
      : false;
    markReader(indexDir, kept ? repository : null);
  } catch (error) {
    process.stderr.write(`codegraph-base reader: ${error.message}\n`);
  }
  return 0;
}
