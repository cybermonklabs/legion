// The moves a change adds: each directory under tools/moves/registry/ that the head holds and the
// base does not. A move renames or moves files, so a baseline entry keyed by a path may have no
// equal at the base while its count does not grow (web/scripts/ratchets/ratchets.ts).
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { git } from "./census/git";
import { trackedFiles } from "./tree-files";

// The registry of moves, from the repository root.
export const REGISTRY = "tools/moves/registry/";

// The registry directories of the commit base in the repository at root.
export async function registryAtCommit(root: string, base: string): Promise<Set<string>> {
  const listed = await git(["ls-tree", "-z", "-d", "--name-only", base, "--", REGISTRY], root);
  return new Set(listed.split("\0").filter((path) => path !== ""));
}

// The registry directories of a tree of a commit's files, such as a change_base snapshot.
export function registryInTree(tree: string): Set<string> {
  try {
    return new Set(
      readdirSync(join(tree, REGISTRY), { withFileTypes: true })
        .filter((entry) => entry.isDirectory())
        .map((entry) => `${REGISTRY}${entry.name}`)
    );
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return new Set();
    throw error;
  }
}

// The registry directories that the head at root adds to atBase, each with a file that exists
// and that git tracks (committed or staged; list as in trackedFiles).
export async function movesOf(
  root: string,
  atBase: ReadonlySet<string>,
  list?: string
): Promise<string[]> {
  const added = new Set<string>();
  for (const path of await trackedFiles(root, [REGISTRY.slice(0, -1)], list)) {
    const slash = path.indexOf("/", REGISTRY.length);
    if (slash === -1) continue;
    const directory = path.slice(0, slash);
    if (!atBase.has(directory)) added.add(directory);
  }
  return [...added].sort();
}

// The commit that ref names in the repository at root, or undefined where it names none.
export async function commitOf(root: string, ref: string): Promise<string | undefined> {
  const commit = (
    await git(
      ["rev-parse", "--verify", "--quiet", "--end-of-options", `${ref}^{commit}`],
      root,
      [0, 1]
    )
  ).trim();
  return commit === "" ? undefined : commit;
}
