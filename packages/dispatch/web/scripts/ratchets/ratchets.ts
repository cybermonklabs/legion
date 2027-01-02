// The `ratchets` command: each lint baseline of the repository may only shrink against the base.
//
//   bun run ratchets -- --base <ref>   in packages/dispatch: the base is the commit ref names, read
//                                      from a detached worktree under $TMPDIR, removed afterwards.
//   bun run ratchets                   in the Bazel target //packages/dispatch:ratchets: the base
//                                      is the change_base repository whose state file
//                                      RATCHETS_BASE_STATE names (bazel/change_base.bzl).
//
// The head is the work tree of the repository the command runs in (git rev-parse
// --show-toplevel). A reader is each *.ts file directly in web/scripts/ratchets/readers/ of the
// head, in name order, whose default export is a RatchetReader: a name, and read(treeRoot), which
// gives the entries of its baseline in that tree, or null where the tree holds none of its files.
// Each reader reads both trees.
//
// It prints whether a move applies (the head adds a directory under tools/moves/registry/ that
// holds a tracked file), one Markdown table with a row for each reader, rule and owner and its
// count of entries at the base and at the head, each failure, and a summary. The rows of a reader
// that gave null at the base print `new` and pass. Any other reader fails the run (exit 1) where:
//
// - a count at the head is above its count at the base, move or no move;
// - an entry at the head has no equal at the base (the same rule and key as many times), unless a
//   move applies or the entry is that of a file that moved;
// - an entry's size at the head is above the size of the entry of its rule and key at the base, or
//   of the entry at its old path where its file moved;
// - the reader gives null at the head where it gave a list at the base, an empty one included.
//
// A file moved where the one at the base is gone at the head and the one at the head was not at the
// base; in a key that names two files, an importer and its target, it also keeps its name. An entry
// is that of a file that moved where the base holds an entry with no equal at the head, of the same
// reader and rule, whose key differs only in files that moved. Each entry of the base answers for
// one entry of the head. The files are those of packages/dispatch and packages/proof-editor
// (web/scripts/tree-files.ts).
//
// It prints UNKNOWN and exits 2 where it reads 0 rules: no reader, or no entry on either side. It
// exits 2 as well on a bad command line; on a ref that names no commit; on a change base whose
// state is unset; on a reader file that does not load or exports no reader; on a reader that
// throws; on a reader that gives one rule and key more than once over either side while an entry
// of them has a size, since a size is held to its base only where its rule and key name one entry;
// and on a git or tar command that fails. Under the change base state `none` (CI_COMPARISON_KIND=none,
// a run with no base) it compares nothing and exits 0. Where the base holds no
// web/scripts/ratchets/ratchets.ts, the base is older than this rule, so it prints that, compares
// nothing and exits 0: main's cache run takes as its base the last commit whose every check
// passed, which can be older than this command.
import { spawnSync } from "node:child_process";
import { type Dirent, existsSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";
import { parseArgs } from "node:util";
import { git } from "../census/git";
import { type Base, changeBase } from "../change-base";
import { commitOf, movesOf, REGISTRY, registryAtCommit, registryInTree } from "../moves";
import { PACKAGES, trackedFiles } from "../tree-files";

// One entry of a baseline. Equal entries have the same rule and key.
export interface RatchetEntry {
  readonly rule: string;
  // The issue that takes the entry away, or null where none does.
  readonly owner: string | null;
  readonly key: string;
  readonly place?: { readonly files: readonly string[]; readonly rest: string };
  // A measure that may only come down, such as a file's line ceiling.
  readonly size?: number;
}

export interface RatchetReader {
  readonly name: string;
  read(treeRoot: string): Promise<RatchetEntry[] | null>;
}

// The directory of the readers, from the repository root.
const READERS = "packages/dispatch/web/scripts/ratchets/readers";

// This file, from the repository root: a base that holds no such file is older than this rule.
const COMMAND = "packages/dispatch/web/scripts/ratchets/ratchets.ts";

const BASE_STATE = "RATCHETS_BASE_STATE";

const USAGE = `usage: bun run ratchets -- --base <ref>, or bun run ratchets with ${BASE_STATE} set (the Bazel target //packages/dispatch:ratchets)`;

type Side = "base" | "head";

export type Files = Readonly<Record<Side, ReadonlySet<string>>>;

export interface Read {
  readonly name: string;
  readonly base: readonly RatchetEntry[] | null;
  readonly head: readonly RatchetEntry[] | null;
}

// One row of the table: a reader's count of entries of one rule and owner at each side.
interface Row {
  readonly reader: string;
  readonly rule: string;
  readonly owner: string;
  // Whether the reader gave null at the base.
  readonly fresh: boolean;
  base: number;
  head: number;
}

// How many entries of one rule and key a side holds, and the size an entry of them carries.
interface Keyed {
  readonly rule: string;
  readonly key: string;
  readonly place: RatchetEntry["place"];
  count: number;
  size?: number;
}

// The base tree to read, the text that names it, the registry directories it holds, and whether
// the base holds this command (a base that does not is older than this rule).
interface BaseTree {
  readonly tree: string;
  readonly label: string;
  readonly registry: ReadonlySet<string>;
  readonly holdsCommand: boolean;
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function counted(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

// The ref of `--base <ref>`, undefined for no argument, or null for any other command line.
function baseRef(args: string[]): string | undefined | null {
  try {
    const { values, positionals } = parseArgs({
      args,
      options: { base: { type: "string" } },
      strict: true,
      allowPositionals: true,
    });
    const ref = values.base;
    if (positionals.length > 0) return null;
    if (ref === undefined) return undefined;
    return ref === "" || ref.startsWith("-") ? null : ref;
  } catch {
    return null;
  }
}

function isReader(value: unknown): value is RatchetReader {
  return (
    typeof value === "object" &&
    value !== null &&
    "name" in value &&
    typeof value.name === "string" &&
    "read" in value &&
    typeof value.read === "function"
  );
}

// The reader of each *.ts file directly in directory, in name order.
async function readersOf(directory: string): Promise<RatchetReader[]> {
  let listed: Dirent[];
  try {
    listed = readdirSync(directory, { withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }
  const files = listed
    .filter((file) => file.isFile() && file.name.endsWith(".ts"))
    .map((file) => join(directory, file.name))
    .sort();
  const readers: RatchetReader[] = [];
  for (const file of files) {
    let loaded: { default?: unknown };
    try {
      // The readers are the files the head's directory holds when the command runs, so no static
      // import can name them.
      loaded = await import(file);
    } catch (error) {
      throw new Error(`the reader file ${file} does not load: ${messageOf(error)}`);
    }
    if (!isReader(loaded.default)) {
      throw new Error(`${file} default-exports no reader: { name: string, read: function }`);
    }
    readers.push(loaded.default);
  }
  return readers;
}

// Each rule and key of entries, sorted.
function keyed(entries: readonly RatchetEntry[]): Map<string, Keyed> {
  const keys = new Map<string, Keyed>();
  for (const { rule, key, place, size } of entries) {
    const id = JSON.stringify([rule, key]);
    const held = keys.get(id) ?? { rule, key, place, count: 0 };
    held.count += 1;
    if (size !== undefined) held.size = size;
    keys.set(id, held);
  }
  return new Map([...keys].sort(([one], [other]) => (one < other ? -1 : one > other ? 1 : 0)));
}

// What reader gives over the tree at root; throws where the reader throws, and where it gives one
// rule and key more than once while an entry of them has a size.
export async function entriesOf(reader: RatchetReader, root: string, side: Side) {
  let entries: RatchetEntry[] | null;
  try {
    entries = await reader.read(root);
  } catch (error) {
    throw new Error(`the reader ${reader.name} threw over the ${side}: ${messageOf(error)}`);
  }
  for (const { rule, key, count, size } of keyed(entries ?? []).values()) {
    if (count > 1 && size !== undefined) {
      throw new Error(
        `the reader ${reader.name} gave ${count} entries of the rule ${rule} and the key ${key} over the ${side}, and a rule and key with a size may have only one`
      );
    }
  }
  return entries;
}

// The order of the table: by reader, then rule, then owner.
function byRow(one: Row, other: Row): number {
  const mine = [one.reader, one.rule, one.owner];
  const theirs = [other.reader, other.rule, other.owner];
  const at = mine.findIndex((text, index) => text !== theirs[index]);
  return at === -1 ? 0 : mine[at] < theirs[at] ? -1 : 1;
}

function rowsOf({ name, base, head }: Read): Row[] {
  const rows = new Map<string, Row>();
  const tally = (entries: readonly RatchetEntry[] | null, side: Side) => {
    for (const { rule, owner } of entries ?? []) {
      const group = JSON.stringify([rule, owner]);
      const row = rows.get(group) ?? {
        reader: name,
        rule,
        owner: owner ?? "none",
        fresh: base === null,
        base: 0,
        head: 0,
      };
      row[side] += 1;
      rows.set(group, row);
    }
  };
  tally(base, "base");
  tally(head, "head");
  return [...rows.values()].sort(byRow);
}

function movedKey({ rule, place }: Keyed, side: Side, files: Files): string | undefined {
  if (place === undefined) return undefined;
  const other = files[side === "base" ? "head" : "base"];
  const moved = place.files.map((file) => files[side].has(file) && !other.has(file));
  if (!moved.includes(true)) return undefined;
  const name = (file: string) => (place.files.length === 1 ? "" : basename(file));
  const ends = place.files.map((file, index) => (moved[index] ? { name: name(file) } : file));
  return JSON.stringify([rule, place.rest, ...ends]);
}

function movedFrom(
  atBase: ReadonlyMap<string, Keyed>,
  atHead: ReadonlyMap<string, Keyed>,
  files: Files
): Map<string, number[]> {
  const from = new Map<string, number[]>();
  for (const [id, entry] of atBase) {
    const shared = atHead.has(id) ? undefined : movedKey(entry, "base", files);
    if (shared === undefined) continue;
    const sizes = from.get(shared) ?? [];
    for (let each = 0; each < entry.count; each += 1) sizes.push(entry.size ?? Infinity);
    from.set(shared, sizes);
  }
  return from;
}

function takeSize(sizes: number[], size: number): number | undefined {
  sizes.sort((one, other) => one - other);
  const at = sizes.findIndex((each) => each >= size);
  return sizes.splice(at, 1)[0];
}

function judged(
  { name, base, head }: Read,
  rows: readonly Row[],
  moved: boolean,
  files: Files
): { failures: string[]; followed: number } {
  if (base === null) return { failures: [], followed: 0 };
  if (head === null) {
    // A base that held no entry loses nothing; with no rows the run is UNKNOWN instead.
    if (base.length === 0) return { failures: [], followed: 0 };
    const entries = counted(base.length, "entry", "entries");
    return {
      failures: [`fail (reader read nothing at the head): ${name}: base ${entries}, head null`],
      followed: 0,
    };
  }
  const failures = rows
    .filter((row) => row.head > row.base)
    .map(
      (row) =>
        `fail (count above the base): ${name} | ${row.rule} | ${row.owner}: base ${row.base}, head ${row.head}`
    );
  const atBase = keyed(base);
  const atHead = keyed(head);
  const from = movedFrom(atBase, atHead, files);
  let followed = 0;
  const largestFirst = [...atHead].sort(
    ([, one], [, other]) => (other.size ?? 0) - (one.size ?? 0)
  );
  for (const [id, entry] of largestFirst) {
    const { rule, key, count, size } = entry;
    const was = atBase.get(id);
    const before = was?.count ?? 0;
    let allowed = was?.size;
    let found = 0;
    if (!moved && count > before) {
      const sizes = from.get(movedKey(entry, "head", files) ?? "") ?? [];
      if (sizes.length < count - before) {
        failures.push(
          `fail (entry with no equal at the base): ${name} | ${rule} | ${key}: base ${before}, head ${count}`
        );
      } else {
        found = count - before;
        for (let each = before; each < count; each += 1) allowed = takeSize(sizes, size ?? 0);
      }
    }
    if (size !== undefined && allowed !== undefined && size > allowed) {
      failures.push(
        `fail (size above the base): ${name} | ${rule} | ${key}: base ${allowed}, head ${size}`
      );
    } else {
      followed += found;
    }
  }
  return { failures, followed };
}

function statusOf({ fresh, base, head }: Row): string {
  if (fresh) return "new";
  if (head === base) return "same";
  return head < base ? "fewer" : "more";
}

function tableOf(rows: readonly Row[]): string[] {
  const cells = (texts: readonly (string | number)[]) =>
    `| ${texts.map((text) => String(text).replaceAll("|", "\\|")).join(" | ")} |`;
  return [
    cells(["reader", "rule", "owner", "base", "head", "status"]),
    cells(["---", "---", "---", "---", "---", "---"]),
    ...rows.map((row) =>
      cells([row.reader, row.rule, row.owner, row.fresh ? "-" : row.base, row.head, statusOf(row)])
    ),
  ];
}

// The move line, a line for each reader with entries of files that moved, the table, the failures
// and the summary over what each reader gave, where the head adds the registry directories moves
// and the sides hold files, and the exit status.
export function judge(
  reads: readonly Read[],
  moves: readonly string[],
  files: Files
): { status: number; lines: string[] } {
  const moved = moves.length > 0;
  const perReader = reads.map((read) => {
    const rows = rowsOf(read);
    return { name: read.name, rows, ...judged(read, rows, moved, files) };
  });
  const rows = perReader.flatMap((each) => each.rows).sort(byRow);
  const failures = perReader.flatMap((each) => each.failures);
  const followed = perReader
    .filter((each) => each.followed > 0)
    .map(
      (each) =>
        `moved files: ${counted(each.followed, "entry", "entries")} of ${each.name} ${each.followed === 1 ? "passes at a new path" : "pass at new paths"}, since the old file is gone at the head`
    );
  const readers = counted(reads.length, "reader", "readers");
  const counts = `${counted(rows.length, "row", "rows")} of ${readers}`;
  const status = failures.length > 0 ? 1 : rows.length === 0 ? 2 : 0;
  const summary = [
    `PASS, ${counts}, none above its base`,
    `FAIL, ${counted(failures.length, "failure", "failures")} over ${counts}`,
    `UNKNOWN, the ${readers} read 0 rules at the head and at the base`,
  ][status];
  const move = moved
    ? `move: applies, the head adds ${moves.join(", ")}, so an entry with no equal at the base passes`
    : `move: does not apply, the head adds no directory under ${REGISTRY}`;
  const table = rows.length > 0 ? tableOf(rows) : [];
  return { status, lines: [move, ...followed, ...table, ...failures, `ratchets: ${summary}`] };
}

async function compare(head: string, base: BaseTree, readers: readonly RatchetReader[]) {
  console.log(`base: ${base.label}`);
  if (!base.holdsCommand) {
    console.log(
      `ratchets: PASS, compared no baseline: the base holds no ${COMMAND}, so this rule is younger than the base`
    );
    return 0;
  }
  console.log(`readers: ${readers.map((reader) => reader.name).join(", ")}`);
  const reads: Read[] = [];
  for (const reader of readers) {
    const atHead = await entriesOf(reader, head, "head");
    reads.push({
      name: reader.name,
      head: atHead,
      base: await entriesOf(reader, base.tree, "base"),
    });
  }
  const files: Files = {
    base: new Set(await trackedFiles(base.tree, PACKAGES)),
    head: new Set(await trackedFiles(head, PACKAGES)),
  };
  const { status, lines } = judge(reads, await movesOf(head, base.registry), files);
  console.log(lines.join("\n"));
  return status;
}

// Compares against a detached worktree of the commit ref names, which it removes.
async function againstCommit(head: string, ref: string, readers: readonly RatchetReader[]) {
  const commit = await commitOf(head, ref);
  if (commit === undefined) throw new Error(`--base ${ref} names no commit`);
  const tree = mkdtempSync(join(tmpdir(), "ratchets-base-"));
  let added = false;
  try {
    await git(["worktree", "add", "--detach", tree, commit], head);
    added = true;
    const registry = await registryAtCommit(head, commit);
    // From the commit, not the worktree: a sparse checkout leaves tracked files out of it.
    const holdsCommand =
      (await git(["ls-tree", "--name-only", commit, "--", COMMAND], head)).trim() !== "";
    const label = `${ref} = ${commit}, checked out at ${tree}`;
    return await compare(head, { tree, label, registry, holdsCommand }, readers);
  } finally {
    try {
      if (added) await git(["worktree", "remove", "--force", tree], head);
    } finally {
      rmSync(tree, { recursive: true, force: true });
    }
  }
}

// Compares against the change_base snapshot, whose files.tar it unpacks into a directory it
// removes; answers undefined where the state asks for no comparison.
async function againstChangeBase(head: string, readers: readonly RatchetReader[]) {
  let base: Base | undefined;
  try {
    base = changeBase(BASE_STATE);
  } catch (error) {
    throw new Error(
      `${messageOf(error)}: a run with a base sets LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS, and a run with none sets CI_COMPARISON_KIND=none (bazel/change_base.bzl)`
    );
  }
  if (base?.state === "none") {
    console.log(
      "ratchets: compared no baseline: the change base is none (CI_COMPARISON_KIND=none)"
    );
    return 0;
  }
  if (base?.files === undefined) {
    throw new Error(
      `the change base's state is ${base?.state ?? "unread"}: set LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS for a run with a base, or CI_COMPARISON_KIND=none for a run with none (bazel/change_base.bzl)`
    );
  }
  const archive = join(dirname(base.files), "files.tar");
  if (!existsSync(archive)) throw new Error(`the change base holds no ${archive}`);
  const tree = mkdtempSync(join(tmpdir(), "ratchets-base-"));
  try {
    const untar = spawnSync("tar", ["-xf", archive, "-C", tree], { encoding: "utf8" });
    if (untar.error || untar.status !== 0) {
      throw new Error(
        `tar -xf ${archive} exited ${untar.status}: ${untar.error?.message ?? untar.stderr.trim()}`
      );
    }
    const label = `the change base snapshot ${archive}, unpacked at ${tree}`;
    const holdsCommand = existsSync(join(tree, COMMAND));
    return await compare(
      head,
      { tree, label, registry: registryInTree(tree), holdsCommand },
      readers
    );
  } finally {
    rmSync(tree, { recursive: true, force: true });
  }
}

async function main(args: string[]): Promise<number> {
  const ref = baseRef(args);
  if (ref === null || (ref === undefined && !process.env[BASE_STATE])) {
    console.error(USAGE);
    return 2;
  }
  try {
    const head = (await git(["rev-parse", "--show-toplevel"], process.cwd())).trim();
    const readers = await readersOf(join(head, READERS));
    console.log(`head: ${head}`);
    if (readers.length === 0) {
      console.log(`ratchets: UNKNOWN, no reader file in ${join(head, READERS)}`);
      return 2;
    }
    return ref === undefined
      ? await againstChangeBase(head, readers)
      : await againstCommit(head, ref, readers);
  } catch (error) {
    console.error(`ratchets: ${messageOf(error)}`);
    return 2;
  }
}

if (import.meta.main) process.exitCode = await main(process.argv.slice(2));
