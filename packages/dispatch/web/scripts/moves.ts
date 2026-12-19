import { existsSync } from "node:fs";
import { join } from "node:path";
import { git } from "./census/git";

/** The registry of moves, from the repository root. */
export const REGISTRY = "tools/moves/registry/";

/** The directories that the head adds under the registry, each with a tracked path on disk. */
export async function movesOf(root: string, base: string): Promise<string[]> {
  const atBase = new Set(
    (await git(["ls-tree", "-z", "-d", "--name-only", base, "--", REGISTRY], root)).split("\0")
  );
  const added = new Set<string>();
  const tracked = await git(["ls-files", "-z", "--cached", "--", REGISTRY], root);
  for (const path of tracked.split("\0")) {
    const slash = path.indexOf("/", REGISTRY.length);
    if (!path.startsWith(REGISTRY) || slash === -1) continue;
    const directory = path.slice(0, slash);
    if (!atBase.has(directory) && !added.has(directory) && existsSync(join(root, path))) {
      added.add(directory);
    }
  }
  return [...added].sort();
}

/** The commit `args` print, or undefined where git exits 1 and prints none: `rev-parse --verify
 *  --quiet` of a name that is no commit, or `merge-base` of two commits with no common ancestor. */
async function commitOf(root: string, args: readonly string[]): Promise<string | undefined> {
  const commit = (await git(args, root, [0, 1])).trim();
  return commit === "" ? undefined : commit;
}

/** Resolve an explicit base, or the common ancestor with origin/main if both commits exist. */
export async function resolveMoveBase(root: string, ref?: string): Promise<string | undefined> {
  const commit = await commitOf(root, [
    "rev-parse",
    "--verify",
    "--quiet",
    "--end-of-options",
    `${ref ?? "origin/main"}^{commit}`,
  ]);
  if (ref !== undefined || commit === undefined) return commit;
  const head = await commitOf(root, ["rev-parse", "--verify", "--quiet", "HEAD^{commit}"]);
  return head === undefined ? undefined : commitOf(root, ["merge-base", head, commit]);
}
