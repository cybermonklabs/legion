// The stamp `bun run contracts` writes after it writes every output: each input file it read and
// each output it wrote, with the key and the hash a later freshness check compares, and a digest of
// the listing of the register directory and of each Go package directory and embedded directory it
// read, so a file added there is seen too. `assertContractsFresh` is that check: the test preloads
// (stamp-preload.ts) and the dashboard's Vite build (`contractsFreshPlugin`) run it before anything
// reads an output. It uses only node: modules and the register reader, so it runs under Node
// (Vite) as well as Bun.
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { expandGlob, isFile, isGlob, loadRegister } from "./contracts-register";

export const STAMP = "packages/contracts/generated/stamp.json";

/** The directory of the generated files no commit holds, which the stamp is written in. */
export const GENERATED = "packages/contracts/generated/";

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

/** The stamp's record of one input or output file. A path that is no regular file throws,
 * naming it. */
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

/** `dir`'s sorted listing, a line per entry: its type (d, f or o) and its name, every level when
 * recursive. */
export function listingLines(root: string, dir: string, recursive: boolean): string[] {
  return listing(root, dir, recursive);
}

/** A digest of `dir`'s sorted listing: each entry's name and type, every level when recursive. */
export function listingDigest(root: string, dir: string, recursive: boolean): string {
  return createHash("sha256")
    .update(listing(root, dir, recursive).join("\n"))
    .digest("hex");
}

/** The stamp of `files` and `listings` as they are now, unwritten. A directory listed twice is
 * recorded once, every level down where either listing reads it so. */
export function readStampOf(root: string, files: string[], listings: Listing[]): Stamp {
  const stamp: Stamp = {
    version: 1,
    written_at_ns: (BigInt(Date.now()) * 1_000_000n).toString(),
    files: {},
    listings: {},
  };
  for (const path of [...new Set(files)].sort()) stamp.files[path] = fileRecord(root, path);
  const recursive = new Map<string, boolean>();
  for (const listing of listings) {
    recursive.set(listing.dir, (recursive.get(listing.dir) ?? false) || listing.recursive);
  }
  const dirs = [...recursive.keys()].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  for (const dir of dirs) {
    const every = recursive.get(dir) ?? false;
    stamp.listings[dir] = { recursive: every, sha256: listingDigest(root, dir, every) };
  }
  return stamp;
}

/** Writes `stamp` under `root`, atomically, and answers its path. */
export function publishStamp(root: string, stamp: Stamp): string {
  const target = join(root, STAMP);
  mkdirSync(dirname(target), { recursive: true });
  const temporary = `${target}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(stamp, null, 2)}\n`);
  renameSync(temporary, target);
  return target;
}

function readStamp(root: string): Stamp | undefined {
  let stamp: unknown;
  try {
    stamp = JSON.parse(readFileSync(join(root, STAMP), "utf8"));
  } catch {
    return undefined;
  }
  if (
    stamp === null ||
    typeof stamp !== "object" ||
    !("version" in stamp) ||
    stamp.version !== 1 ||
    !("written_at_ns" in stamp) ||
    typeof stamp.written_at_ns !== "string" ||
    !("files" in stamp) ||
    typeof stamp.files !== "object" ||
    stamp.files === null ||
    !("listings" in stamp) ||
    typeof stamp.listings !== "object" ||
    stamp.listings === null
  ) {
    return undefined;
  }
  return stamp as Stamp;
}

/** Whether the file a record names still holds what the stamp read: a file whose key (size,
 * times and inode) is unchanged and was written before the stamp is taken as unchanged, and any
 * other is hashed again. */
function unchanged(root: string, path: string, record: FileRecord, writtenAt: bigint): boolean {
  const stat = statSync(join(root, path), { bigint: true, throwIfNoEntry: false });
  if (stat === undefined || !stat.isFile()) return false;
  const sameKey =
    stat.size === BigInt(record.size) &&
    stat.mtimeNs.toString() === record.mtimeNs &&
    stat.ctimeNs.toString() === record.ctimeNs &&
    stat.ino.toString() === record.ino;
  if (sameKey && stat.mtimeNs < writtenAt) return true;
  return (
    createHash("sha256")
      .update(readFileSync(join(root, path)))
      .digest("hex") === record.sha256
  );
}

/** Throws, naming `bun run contracts` and each path that differs, unless every registered output
 * under GENERATED exists and the stamp still matches every input and output it records: no
 * recorded file changed or went, no file the register's input paths name now is new, and no
 * listing it records changed (a Go file or an embedded file added or removed). */
export function assertContractsFresh(root: string): void {
  const entries = loadRegister(root);
  const differ: string[] = [];
  for (const entry of entries) {
    for (const step of entry.steps) {
      for (const { path } of step.outputs) {
        if (path.startsWith(GENERATED) && !isFile(root, path)) differ.push(`missing ${path}`);
      }
    }
  }
  const stamp = readStamp(root);
  if (stamp === undefined) {
    differ.unshift(`${existsSync(join(root, STAMP)) ? "unreadable" : "missing"} ${STAMP}`);
  } else {
    const writtenAt = BigInt(stamp.written_at_ns);
    for (const [path, record] of Object.entries(stamp.files)) {
      if (!unchanged(root, path, record, writtenAt)) {
        differ.push(`${isFile(root, path) ? "changed" : "missing"} ${path}`);
      }
    }
    for (const entry of entries) {
      for (const step of entry.steps) {
        for (const pattern of step.inputs.paths ?? []) {
          const files = isGlob(pattern) ? expandGlob(root, pattern) : [pattern];
          for (const file of files) {
            if (!(file in stamp.files) && isFile(root, file)) differ.push(`new ${file}`);
          }
        }
      }
    }
    for (const [dir, { recursive, sha256 }] of Object.entries(stamp.listings)) {
      const now = existsSync(join(root, dir)) ? listingDigest(root, dir, recursive) : undefined;
      if (now !== sha256)
        differ.push(`${now === undefined ? "missing" : "changed listing of"} ${dir}`);
    }
  }
  const lines = [...new Set(differ)];
  if (lines.length === 0) return;
  const shown = lines.slice(0, 20).map((line) => `  ${line}`);
  if (lines.length > shown.length) shown.push(`  and ${lines.length - shown.length} more`);
  throw new Error(
    `${GENERATED} is missing or stale: run \`bun run contracts\` at the repository root.\n${shown.join("\n")}`
  );
}

/** The Vite build plugin the dashboard's vite.config.ts runs first: it fails the build before it
 * reads a module when the outputs under `root` are missing or stale (assertContractsFresh), under
 * Node when Node runs Vite. It is typed by shape, so this package needs no Vite. */
export function contractsFreshPlugin(root: string) {
  return {
    name: "contracts-fresh",
    apply: "build" as const,
    buildStart() {
      assertContractsFresh(root);
    },
  };
}
