// The index directory of a checkout, <checkout>/.codegraph, as the build Job and the store make it: always a new empty
// directory of their own. A commit can track .codegraph: Git checks out a symlink there as a symlink (writes through it
// leave the checkout), and a file or a directory with an old database as committed (stock `codegraph init` prints
// "Already initialized" and exits 0 on a database that is there). So whatever the checkout holds at that name is removed
// first without following it.
import fs from "node:fs";
import path from "node:path";

export function freshIndexDir(checkout) {
  const dir = path.join(checkout, ".codegraph");
  let found = null;
  try {
    found = fs.lstatSync(dir);
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
  }
  // rmSync removes a symlink inside the directory as a link, never what it points to.
  if (found?.isDirectory()) fs.rmSync(dir, { recursive: true, force: true });
  else if (found) fs.unlinkSync(dir);
  fs.mkdirSync(dir, { mode: 0o755 });
  const made = fs.lstatSync(dir);
  if (made.isSymbolicLink() || !made.isDirectory())
    throw new Error("the checkout's .codegraph is not the directory just made");
  return dir;
}
