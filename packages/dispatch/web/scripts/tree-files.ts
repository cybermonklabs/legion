import { lstatSync } from "node:fs";
import { join } from "node:path";

async function lsFiles(root: string, args: readonly string[]): Promise<string[]> {
  // An inherited GIT_DIR or GIT_INDEX_FILE would override this working directory.
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => !name.startsWith("GIT_"))
  );
  const child = Bun.spawn(["git", "ls-files", ...args], {
    cwd: root,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`git ls-files exited ${code} in ${root}: ${stderr.trim()}`);
  return stdout.split("\0").slice(0, -1);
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
