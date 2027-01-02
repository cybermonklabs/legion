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

// codegraph-base reader <index directory>: rewrites the reader records of the container that the directory's pointer
// names at the directory's current path, then its base-reader file. The receipt gives only the repository: the base is
// the one the container's own record names (podstore's refreshReader). Exits 0 whatever happens, since the read that
// runs it must go on.
export async function main(args, env = process.env) {
  const indexDir = path.resolve(args[0] ?? ".");
  try {
    const receipt = JSON.parse(fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8"));
    const name = pointedContainer(path.join(indexDir, "codegraph.db"));
    markReader(
      indexDir,
      name
        ? await refreshReader(
            storeRoot(env),
            receipt.repo,
            receipt.repositoryId,
            path.join(indexDir, name)
          )
        : false
    );
  } catch (error) {
    process.stderr.write(`codegraph-base reader: ${error.message}\n`);
  }
  return 0;
}
