// The change base of a check (bazel/change_base.bzl), and the files a change touches.
//
// A check whose list only shrinks reads two change_base repositories: its list at the base, and
// the source tree at the base. A file whose bytes are the same at the base and in the tree is not
// part of the change, so a difference between the list and such a file came from main (drift),
// not from the change.
import { spawnSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

export type Base = { state: string; files?: string };

// The change_base repository whose state file the environment variable names as a runfiles path:
// its state, and under state base, the directory of its files. Undefined where the variable is
// unset, as in a local run.
export function changeBase(variable: string): Base | undefined {
  const named = process.env[variable];
  if (!named) return undefined;
  const statePath = join(process.env.TEST_SRCDIR ?? "", named);
  const state = readFileSync(statePath, "utf8").trim();
  if (state !== "base" && process.env.LEGION_BASE_REQUIRED === "1") {
    throw new Error(`the change base's state is ${state}, and LEGION_BASE_REQUIRED=1`);
  }
  return state === "base" ? { state, files: join(dirname(statePath), "files") } : { state };
}

export async function unpacked<T>(
  base: Base | undefined,
  use: (tree: string | undefined) => Promise<T>
): Promise<T> {
  if (base?.files === undefined) return use(undefined);
  const archive = join(dirname(base.files), "files.tar");
  const tree = mkdtempSync(join(tmpdir(), "change-base-"));
  try {
    const untar = spawnSync("tar", ["-xf", archive, "-C", tree], { encoding: "utf8" });
    if (untar.error || untar.status !== 0) {
      const why = untar.error?.message ?? untar.stderr.trim();
      throw new Error(`tar -xf ${archive} exited ${untar.status}: ${why}`);
    }
    return await use(tree);
  } finally {
    rmSync(tree, { recursive: true, force: true });
  }
}

function walk(root: string, dir: string, out: Set<string>): void {
  let names: string[];
  try {
    names = readdirSync(join(root, dir));
  } catch {
    return;
  }
  for (const name of names) {
    const path = `${dir}/${name}`;
    if (statSync(join(root, path)).isDirectory()) walk(root, path, out);
    else out.add(path);
  }
}

// The files below dirs whose bytes differ between the tree at root and the base's files, and each
// file that only one of the two holds.
export function touchedFiles(root: string, files: string, dirs: string[]): Set<string> {
  const touched = new Set<string>();
  for (const dir of dirs) {
    const head = new Set<string>();
    const base = new Set<string>();
    walk(root, dir, head);
    walk(files, dir, base);
    for (const path of new Set([...head, ...base])) {
      if (!(head.has(path) && base.has(path))) {
        touched.add(path);
        continue;
      }
      const a = join(root, path);
      const b = join(files, path);
      if (statSync(a).size !== statSync(b).size || !readFileSync(a).equals(readFileSync(b))) {
        touched.add(path);
      }
    }
  }
  return touched;
}
