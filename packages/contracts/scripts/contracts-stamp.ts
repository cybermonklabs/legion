// The stamp `bun run contracts` writes after it writes every output: each input file it read,
// with the key and the hash a later freshness check compares, and a digest of the listing of the
// register directory and of each Go package directory and embedded directory it read, so a file
// added there is seen too. It uses only node: modules, so it runs under Node (Vite) as well as Bun.
import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, renameSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

export const STAMP = "packages/contracts/generated/stamp.json";

export interface Listing {
  dir: string;
  recursive: boolean;
}

export interface FileRecord {
  size: number;
  mtimeNs: string;
  ctimeNs: string;
  ino: string;
  sha256: string;
}

export interface Stamp {
  version: 1;
  written_at_ns: string;
  files: Record<string, FileRecord>;
  listings: Record<string, { recursive: boolean; sha256: string }>;
}

/** The stamp's record of one input file. A path that is no regular file throws, naming it. */
export function fileRecord(root: string, path: string): FileRecord {
  const absolute = join(root, path);
  const stat = statSync(absolute, { bigint: true, throwIfNoEntry: false });
  if (stat === undefined || !stat.isFile()) {
    throw new Error(`stamp input ${path} is ${stat === undefined ? "missing" : "not a file"}`);
  }
  return {
    size: Number(stat.size),
    mtimeNs: stat.mtimeNs.toString(),
    ctimeNs: stat.ctimeNs.toString(),
    ino: stat.ino.toString(),
    sha256: createHash("sha256").update(readFileSync(absolute)).digest("hex"),
  };
}

function listing(root: string, dir: string, recursive: boolean, prefix = ""): string[] {
  const lines: string[] = [];
  const entries = readdirSync(join(root, dir), { withFileTypes: true }).sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0
  );
  for (const entry of entries) {
    const name = `${prefix}${entry.name}`;
    const type = entry.isDirectory() ? "d" : entry.isFile() ? "f" : "o";
    lines.push(`${type} ${name}`);
    if (recursive && entry.isDirectory()) {
      lines.push(...listing(root, `${dir}/${entry.name}`, true, `${name}/`));
    }
  }
  return lines;
}

/** A digest of `dir`'s sorted listing: each entry's name and type, every level when recursive. */
export function listingDigest(root: string, dir: string, recursive: boolean): string {
  return createHash("sha256")
    .update(listing(root, dir, recursive).join("\n"))
    .digest("hex");
}

/** Writes the stamp of `files` and `listings` under `root`, atomically, and answers its path. */
export function writeStamp(root: string, files: string[], listings: Listing[]): string {
  const stamp: Stamp = {
    version: 1,
    written_at_ns: (BigInt(Date.now()) * 1_000_000n).toString(),
    files: {},
    listings: {},
  };
  for (const path of [...new Set(files)].sort()) stamp.files[path] = fileRecord(root, path);
  for (const { dir, recursive } of [...listings].sort((a, b) => (a.dir < b.dir ? -1 : 1))) {
    stamp.listings[dir] = { recursive, sha256: listingDigest(root, dir, recursive) };
  }
  const target = join(root, STAMP);
  mkdirSync(dirname(target), { recursive: true });
  const temporary = `${target}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(stamp, null, 2)}\n`);
  renameSync(temporary, target);
  return target;
}
