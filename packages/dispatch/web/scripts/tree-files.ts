import { lstatSync } from "node:fs";
import { join } from "node:path";
import { git } from "./census/git";

export const PACKAGES = ["packages/dispatch", "packages/proof-editor"] as const;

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

async function lsFiles(root: string, args: readonly string[]): Promise<string[]> {
  return (await git(["ls-files", ...args], root)).split("\0").slice(0, -1);
}

export async function trackedFiles(root: string, pathspecs: readonly string[]): Promise<string[]> {
  const paths = await lsFiles(root, ["-z", "--cached", "--", ...pathspecs]);
  return [...new Set(paths)]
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

export async function indexEntries(
  root: string,
  pathspecs: readonly string[]
): Promise<{ mode: string; path: string }[]> {
  const entries = await lsFiles(root, ["-s", "-z", "--cached", "--", ...pathspecs]);
  // Git separates the mode from the object name with a space and the path with a tab.
  return entries.map((entry) => ({
    mode: entry.slice(0, entry.indexOf(" ")),
    path: entry.slice(entry.indexOf("\t") + 1),
  }));
}
