// The files of a tree that the census groups and the ratchet readers read.
//
// A tree is a git work tree (the checkout, a worktree of the base, or a Bazel test's copy, which
// the runner makes a git repository of its declared files with git_index) or a directory of a
// commit's files with no .git (a change_base snapshot, bazel/change_base.bzl). In a git work tree
// the files are those git tracks, staged ones among them; in a snapshot they are every file below
// the paths, since a snapshot holds only the commit's files.
import { existsSync, lstatSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { git } from "./census/git";

export const PACKAGES = ["packages/dispatch", "packages/proof-editor"] as const;

// A test file: its name holds .test., .spec., .e2e., fixture or .coverage., or it is under a
// __tests__, fixtures, __fixtures__ or testdata directory (the module rules' production file is
// any other file).
export const TEST_FILE =
  /(\.test\.|\.spec\.|\.e2e\.|fixture|\.coverage\.)[^/]*$|\/(__tests__|fixtures|__fixtures__|testdata)\//;

export const SCRIPT_EXTENSIONS: Readonly<Record<string, true>> = {
  ".ts": true,
  ".tsx": true,
  ".mts": true,
  ".cts": true,
  ".js": true,
  ".jsx": true,
  ".mjs": true,
  ".cjs": true,
};

const SKIPPED_DIRECTORIES: Readonly<Record<string, true>> = { ".git": true, node_modules: true };

function walk(root: string, path: string, out: string[]): void {
  let names: string[];
  try {
    names = readdirSync(join(root, path));
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return;
    throw error;
  }
  for (const name of names) {
    const child = `${path}/${name}`;
    if (statSync(join(root, child)).isDirectory()) {
      if (!Object.hasOwn(SKIPPED_DIRECTORIES, name)) walk(root, child, out);
    } else {
      out.push(child);
    }
  }
}

// The files below dirs (paths from root, with no trailing /), sorted.
export async function trackedFiles(root: string, dirs: readonly string[]): Promise<string[]> {
  if (!existsSync(join(root, ".git"))) {
    const out: string[] = [];
    for (const dir of dirs) walk(root, dir, out);
    return [...new Set(out)].sort();
  }
  const listed = (await git(["ls-files", "-z", "--cached", "--", ...dirs], root))
    .split("\0")
    .slice(0, -1);
  return [...new Set(listed)]
    .filter((path) => {
      try {
        lstatSync(join(root, path));
        return true;
      } catch {
        return false;
      }
    })
    .sort();
}
