// A shared-page index's files as the layer lays them out (docker/codegraph/cgcow/cgcow.c), read without the layer:
// codegraph.db is a 4096-byte pointer that names its container codegraph.db.cgcow-<32 hex> in the same directory, and
// a container's generation is its file and the files beside it with the layer's suffixes. gc reads a pointer here
// without SQLite, and prepare removes the containers a published index replaced.
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

const POINTER_MAGIC = "CGCOW-POINTER-1\n";
const CONTAINER = /^(.*)\.cgcow-[0-9a-f]{32}$/;
const INDEX_CONTAINER = /^codegraph\.db\.cgcow-[0-9a-f]{32}$/;

// The file name of the container that the pointer at dbPath names: after the magic, the container's file name and its
// id, each on a line of its own. Null for a missing file, or one that is no pointer (a plain database). Any other error
// throws: an error never reads as "no pointer" (PagesLead's rule B; PRCReview at 015d7508, an EIO on the open).
export function pointedContainer(dbPath) {
  let fd;
  try {
    fd = fs.openSync(dbPath, "r");
  } catch (error) {
    if (error.code === "ENOENT" || error.code === "ENOTDIR") return null;
    throw error;
  }
  try {
    const head = Buffer.alloc(512);
    const text = head.subarray(0, fs.readSync(fd, head, 0, head.length, 0)).toString("latin1");
    if (!text.startsWith(POINTER_MAGIC)) return null;
    return text.slice(POINTER_MAGIC.length).split("\n")[0] || null;
  } finally {
    fs.closeSync(fd);
  }
}

// Whether the pointer next to container (its path without .cgcow-<id>) names it, so the index in place reads it.
export function pointerNames(container) {
  const match = CONTAINER.exec(container);
  return match !== null && pointedContainer(match[1]) === path.basename(container);
}

// The files of one container generation, as the layer names them (cgcow.c, generation_suffixes).
const GENERATION = ["", "-wal", "-shm", "-journal", ".base", ".building", ".pointer", ".retired"];

// Removes the containers in indexDir that its codegraph.db does not name, as the layer removes an obsolete generation
// (cgcow.c, remove_generation): it marks the container retired, then unlinks its files under an exclusive flock(2) on
// it, which flock(1) gets only while no handle reads the container (each handle holds a shared lock on it, and the
// layer opens no container under that exclusive lock). A container that a handle still reads stays, and the layer's
// last close of it removes it (reap_retired). A codegraph.db that is no pointer names no container, so all go; one it
// cannot read throws before any goes. Returns the paths of the containers it retired; one left in place is retired
// again by the next publish.
export function reapContainers(indexDir) {
  const current = pointedContainer(path.join(indexDir, "codegraph.db"));
  const retired = [];
  for (const name of fs.readdirSync(indexDir)) {
    if (!INDEX_CONTAINER.test(name) || name === current) continue;
    const container = path.join(indexDir, name);
    try {
      fs.closeSync(fs.openSync(`${container}.retired`, "a"));
    } catch {
      continue;
    }
    const files = GENERATION.map((suffix) => `${container}${suffix}`);
    spawnSync("flock", ["-n", "-x", container, "rm", "-f", "--", ...files], { stdio: "ignore" });
    retired.push(container);
  }
  return retired;
}
