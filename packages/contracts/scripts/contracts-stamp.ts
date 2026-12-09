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
  /** Only these entry names are read during module resolution; absent names matter too.
   * Go packages, embeds and the register leave this unset and retain their complete listing. */
  names?: string[];
}

export interface FileRecord {
  size: number;
  mtimeNs: string;
  ctimeNs: string;
  ino: string;
  sha256: string;
}

/** Generator identity is checked only by the write command. Artifact readers need no Go or Bun
 * process beyond the reader they already run. File keys are portable hints, never identities. */
export interface GeneratorIdentity {
  settings: string;
  files: Record<string, FileRecord>;
}

export interface Stamp {
  version: 2;
  written_at_ns: string;
  files: Record<string, FileRecord>;
  listings: Record<string, { recursive: boolean; names?: string[]; sha256: string }>;
  inventory_sha256: string;
  generator?: GeneratorIdentity;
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

function listing(
  root: string,
  dir: string,
  recursive: boolean,
  names?: string[],
  prefix = ""
): string[] {
  const lines: string[] = [];
  const entries = readdirSync(join(root, dir), { withFileTypes: true }).sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0
  );
  for (const entry of entries) {
    if (names !== undefined && !names.includes(entry.name)) continue;
    const name = `${prefix}${entry.name}`;
    const type = entry.isDirectory() ? "d" : entry.isFile() ? "f" : "o";
    lines.push(`${type} ${name}`);
    if (recursive && entry.isDirectory()) {
      lines.push(...listing(root, `${dir}/${entry.name}`, true, undefined, `${name}/`));
    }
  }
  return lines;
}

/** `dir`'s sorted listing, a line per entry: its type (d, f or o) and its name, every level when
 * recursive. */
export function listingLines(
  root: string,
  dir: string,
  recursive: boolean,
  names?: string[]
): string[] {
  return listing(root, dir, recursive, names);
}

/** A digest of `dir`'s sorted listing: each entry's name and type, every level when recursive. */
export function listingDigest(
  root: string,
  dir: string,
  recursive: boolean,
  names?: string[]
): string {
  return createHash("sha256")
    .update(listing(root, dir, recursive, names).join("\n"))
    .digest("hex");
}

/** One listing per directory: a complete listing includes every selected name, and a recursive
 * listing includes every shallow one. */
export function mergeListings(listings: Iterable<Listing>): Listing[] {
  const merged = new Map<string, Listing>();
  for (const listing of listings) {
    const seen = merged.get(listing.dir);
    const recursive = (seen?.recursive ?? false) || listing.recursive;
    const names =
      !recursive && listing.names !== undefined && (seen === undefined || seen.names !== undefined)
        ? [...new Set([...(seen?.names ?? []), ...listing.names])].sort()
        : undefined;
    merged.set(listing.dir, {
      dir: listing.dir,
      recursive,
      ...(names === undefined ? {} : { names }),
    });
  }
  return [...merged.values()].sort((a, b) => (a.dir < b.dir ? -1 : a.dir > b.dir ? 1 : 0));
}

/** The stamp of `files` and `listings` as they are now, unwritten. A directory listed twice is
 * recorded once, every level down where either listing reads it so. */
export function readStampOf(
  root: string,
  files: string[],
  listings: Listing[],
  generator?: GeneratorIdentity
): Stamp {
  const stamp: Stamp = {
    version: 2,
    written_at_ns: (BigInt(Date.now()) * 1_000_000n).toString(),
    files: {},
    listings: {},
    inventory_sha256: "",
    ...(generator === undefined ? {} : { generator }),
  };
  for (const path of [...new Set(files)].sort()) stamp.files[path] = fileRecord(root, path);
  for (const { dir, recursive, names } of mergeListings(listings)) {
    stamp.listings[dir] = {
      recursive,
      ...(names === undefined ? {} : { names }),
      sha256: listingDigest(root, dir, recursive, names),
    };
  }
  stamp.inventory_sha256 = inventoryDigest(stamp);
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

const DIGEST = /^[a-f0-9]{64}$/;
const DECIMAL = /^\d+$/;

/** A parsed JSON object whose values readStamp has yet to check, under the keys `T` names. */
type Unchecked<T> = { [K in keyof T]?: unknown };

function object<T>(value: unknown): value is Unchecked<T> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function inventoryDigest(stamp: Pick<Stamp, "files" | "listings">): string {
  return createHash("sha256")
    .update(JSON.stringify([stamp.files, stamp.listings]))
    .digest("hex");
}

export function readStamp(root: string): Stamp | undefined {
  let stamp: unknown;
  try {
    stamp = JSON.parse(readFileSync(join(root, STAMP), "utf8"));
  } catch {
    return undefined;
  }
  if (
    !object<Stamp>(stamp) ||
    stamp.version !== 2 ||
    typeof stamp.written_at_ns !== "string" ||
    !DECIMAL.test(stamp.written_at_ns) ||
    !object<Stamp["files"]>(stamp.files) ||
    !object<Stamp["listings"]>(stamp.listings) ||
    typeof stamp.inventory_sha256 !== "string"
  ) {
    return undefined;
  }
  for (const record of Object.values(stamp.files)) {
    if (
      !object<FileRecord>(record) ||
      typeof record.size !== "number" ||
      !Number.isSafeInteger(record.size) ||
      record.size < 0 ||
      !(["mtimeNs", "ctimeNs", "ino"] as const).every(
        (key) => typeof record[key] === "string" && DECIMAL.test(record[key])
      ) ||
      typeof record.sha256 !== "string" ||
      !DIGEST.test(record.sha256)
    ) {
      return undefined;
    }
  }
  for (const record of Object.values(stamp.listings)) {
    if (
      !object<Stamp["listings"][string]>(record) ||
      typeof record.recursive !== "boolean" ||
      typeof record.sha256 !== "string" ||
      !DIGEST.test(record.sha256) ||
      (record.names !== undefined &&
        (!Array.isArray(record.names) ||
          record.recursive ||
          !record.names.every((name) => typeof name === "string" && !name.includes("/"))))
    ) {
      return undefined;
    }
  }
  if (stamp.inventory_sha256 !== inventoryDigest(stamp as Stamp)) return undefined;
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
    for (const entry of entries) {
      for (const path of [
        entry.file,
        ...entry.steps.flatMap((step) => [
          ...step.outputs.map((output) => output.path),
          ...(step.inputs.ts_closure === undefined ? [] : [step.inputs.ts_closure]),
        ]),
      ]) {
        if (!(path in stamp.files)) differ.push(`unrecorded ${path}`);
      }
    }
    if (!("contracts/register" in stamp.listings)) differ.push("unrecorded contracts/register");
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
    for (const [dir, { recursive, names, sha256 }] of Object.entries(stamp.listings)) {
      const now = existsSync(join(root, dir))
        ? listingDigest(root, dir, recursive, names)
        : undefined;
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
