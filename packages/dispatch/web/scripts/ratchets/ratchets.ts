/**
 * The `ratchets` command (INFRA-7726's R5 and its D9, which INFRA-7727 writes by INFRA-7111's
 * decision): `bun run ratchets -- --base <ref>` in `packages/dispatch` holds each lint baseline of
 * the repository to what it holds at the commit `<ref>` names, so a baseline may only shrink.
 *
 * A reader is each `*.ts` file directly in `packages/dispatch/web/scripts/ratchets/readers/` of the
 * head, loaded by its path in name order, whose default export is a `RatchetReader`: a name, and
 * `read(treeRoot)`, which gives the entries of the baseline it reads in the tree at `treeRoot`, or
 * null where that tree holds none of its files. The head is the working tree of the repository the
 * command runs in (`git rev-parse --show-toplevel`). The base is a detached worktree of the commit
 * in a fresh directory under `$TMPDIR` (`os.tmpdir()`), removed whatever the outcome. Each reader of
 * the head reads both trees.
 *
 * It prints the head, the base, the readers and whether a move applies: the head adds a directory
 * under `tools/moves/registry/`, one that holds a file git tracks there (committed or staged) and
 * that exists, and that the base does not hold. Then one Markdown table, a row for each reader, rule
 * and owner with its count of entries at the base and at the head, then each failure on a line of
 * its own, then a summary line. The rows of a reader that gave null at the base print `new` and
 * pass. Any other reader fails the run, with exit status 1, where:
 *
 * - a count at the head is above its count at the base, move or no move;
 * - an entry at the head has no equal at the base, the same rule and key as many times, unless a
 *   move applies;
 * - an entry's size at the head is above the size of the entry of the same rule and key at the
 *   base, move or no move;
 * - the reader gives null at the head where it gave a list at the base, an empty one included, so a
 *   baseline cannot go away with its input.
 *
 * It prints UNKNOWN and exits 2 where it reads 0 rules: no reader, or no entry on either side. It
 * exits 2 as well on a bad flag, printing the usage; on a ref that names no commit; on a reader file
 * that does not load or default-exports no reader; on a reader that throws; on a reader that gives
 * one rule and key more than once over either side while an entry of them has a size, since a size
 * is held to its base only where its rule and key name one entry; and on a git command that fails.
 */
import { type Dirent, existsSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";

/** One entry of a baseline, which a reader gives. Equal entries have the same rule and key. */
export interface RatchetEntry {
  readonly rule: string;
  /** The issue that takes the entry away, or null where none does. */
  readonly owner: string | null;
  readonly key: string;
  /** A measure that may only come down, such as a file's line ceiling. */
  readonly size?: number;
}

/** What each file of the readers directory default-exports. */
export interface RatchetReader {
  readonly name: string;
  /** The entries the tree at `treeRoot` holds, or null where it holds none of the reader's files. */
  read(treeRoot: string): Promise<RatchetEntry[] | null>;
}

/** The directory of the readers, and the registry of moves, from the repository root. */
const READERS = "packages/dispatch/web/scripts/ratchets/readers";
const REGISTRY = "tools/moves/registry/";

const USAGE = "usage: bun run ratchets -- --base <ref>";

/** The two trees the command reads: the base commit's, and the head's. */
type Side = "base" | "head";

/** What one reader gave over each tree. */
interface Read {
  readonly name: string;
  readonly base: readonly RatchetEntry[] | null;
  readonly head: readonly RatchetEntry[] | null;
}

/** One row of the table: a reader's count of entries of one rule and owner at each side. */
interface Row {
  readonly reader: string;
  readonly rule: string;
  readonly owner: string;
  /** Whether the reader gave null at the base. */
  readonly fresh: boolean;
  base: number;
  head: number;
}

/** How many entries of one rule and key a side holds, and the size an entry of them carries:
 *  `entriesOf` refuses a side where a rule and key with a size appear more than once. */
interface Keyed {
  readonly rule: string;
  readonly key: string;
  count: number;
  size?: number;
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** `count`, then the noun for one or for many. */
function counted(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

/** Runs git in `cwd`; throws where it does not start. */
function spawnGit(cwd: string, args: readonly string[]) {
  try {
    return Bun.spawnSync(["git", ...args], { cwd, stdout: "pipe", stderr: "pipe" });
  } catch (error) {
    throw new Error(`git ${args.join(" ")} did not start: ${messageOf(error)}`);
  }
}

/** What git printed in `cwd`; throws where it fails. */
function git(cwd: string, args: readonly string[]): string {
  const run = spawnGit(cwd, args);
  if (!run.success) {
    throw new Error(
      `git ${args.join(" ")} exited ${run.exitCode}: ${run.stderr.toString().trim()}`
    );
  }
  return run.stdout.toString();
}

/** The ref `args` name, or null where they are not `--base <ref>`. */
function baseRef(args: string[]): string | null {
  try {
    const { values } = parseArgs({ args, options: { base: { type: "string" } }, strict: true });
    const ref = values.base;
    return ref === undefined || ref === "" || ref.startsWith("-") ? null : ref;
  } catch {
    return null;
  }
}

function isReader(value: unknown): value is RatchetReader {
  if (typeof value !== "object" || value === null) return false;
  const { name, read } = value as Record<string, unknown>;
  return typeof name === "string" && typeof read === "function";
}

/** The reader of each `*.ts` file directly in `directory`, in name order; none where there is no
 *  such directory. */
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
    const reader = loaded.default;
    if (!isReader(reader)) {
      throw new Error(`${file} default-exports no reader: { name: string, read: function }`);
    }
    readers.push(reader);
  }
  return readers;
}

/** What `reader` gives over the tree at `root`, the `side`; throws where the reader throws, and
 *  where it gives one rule and key more than once while an entry of them has a size. */
async function entriesOf(reader: RatchetReader, root: string, side: Side) {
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

/** The directories directly under the registry that the head adds: each holds a file git tracks
 *  there that exists, and the base commit `base` holds none of them. */
function movesOf(head: string, base: string): string[] {
  const atBase = new Set(
    git(head, ["ls-tree", "-z", "-d", "--name-only", base, "--", REGISTRY]).split("\0")
  );
  const added = new Set<string>();
  for (const path of git(head, ["ls-files", "-z", "--cached", "--", REGISTRY]).split("\0")) {
    const slash = path.indexOf("/", REGISTRY.length);
    if (!path.startsWith(REGISTRY) || slash === -1) continue;
    const directory = path.slice(0, slash);
    if (!atBase.has(directory) && existsSync(join(head, path))) added.add(directory);
  }
  return [...added].sort();
}

/** The rows of one reader, over both sides, in the table's order. */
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

/** The order of the table: by reader, then rule, then owner. */
function byRow(one: Row, other: Row): number {
  const mine = [one.reader, one.rule, one.owner];
  const theirs = [other.reader, other.rule, other.owner];
  const at = mine.findIndex((text, index) => text !== theirs[index]);
  return at === -1 ? 0 : mine[at] < theirs[at] ? -1 : 1;
}

/** Each rule and key of `entries`, sorted. */
function keyed(entries: readonly RatchetEntry[]): Map<string, Keyed> {
  const keys = new Map<string, Keyed>();
  for (const { rule, key, size } of entries) {
    const id = JSON.stringify([rule, key]);
    const held = keys.get(id) ?? { rule, key, count: 0 };
    held.count += 1;
    if (size !== undefined) held.size = size;
    keys.set(id, held);
  }
  return new Map([...keys].sort(([one], [other]) => (one < other ? -1 : one > other ? 1 : 0)));
}

/** Each failure of one reader, whose rows, in the table's order, are `rows`; `moved` where a move
 *  applies. */
function failuresOf({ name, base, head }: Read, rows: readonly Row[], moved: boolean): string[] {
  if (base === null) return [];
  if (head === null) {
    const entries = counted(base.length, "entry", "entries");
    return [`fail (reader read nothing at the head): ${name}: base ${entries}, head null`];
  }
  const failures = rows
    .filter((row) => row.head > row.base)
    .map(
      (row) =>
        `fail (count above the base): ${name} | ${row.rule} | ${row.owner}: base ${row.base}, head ${row.head}`
    );
  const atBase = keyed(base);
  for (const [id, { rule, key, count, size }] of keyed(head)) {
    const was = atBase.get(id);
    const before = was?.count ?? 0;
    if (!moved && count > before) {
      failures.push(
        `fail (entry with no equal at the base): ${name} | ${rule} | ${key}: base ${before}, head ${count}`
      );
    }
    if (size !== undefined && was?.size !== undefined && size > was.size) {
      failures.push(
        `fail (size above the base): ${name} | ${rule} | ${key}: base ${was.size}, head ${size}`
      );
    }
  }
  return failures;
}

/** The status a row prints: `new` where its reader gave null at the base, else how its head count
 *  stands to its base count. */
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

/** Prints the moves, the table, the failures and the summary, and answers the exit status. */
function report(reads: readonly Read[], moves: readonly string[]): number {
  const moved = moves.length > 0;
  const perReader = reads.map((read) => ({ read, rows: rowsOf(read) }));
  const rows = perReader.flatMap((each) => each.rows).sort(byRow);
  const failures = perReader.flatMap((each) => failuresOf(each.read, each.rows, moved));
  const readers = counted(reads.length, "reader", "readers");
  const counts = `${counted(rows.length, "row", "rows")} of ${readers}`;
  const status = rows.length === 0 ? 2 : failures.length > 0 ? 1 : 0;
  const summary = [
    `PASS, ${counts}, none above its base`,
    `FAIL, ${counted(failures.length, "failure", "failures")} over ${counts}`,
    `UNKNOWN, the ${readers} read 0 rules at the head and at the base`,
  ][status];
  const move = moved
    ? `move: applies, the head adds ${moves.join(", ")}, so an entry with no equal at the base passes`
    : `move: does not apply, the head adds no directory under ${REGISTRY}`;
  const table = rows.length > 0 ? tableOf(rows) : [];
  console.log([move, ...table, ...failures, `ratchets: ${summary}`].join("\n"));
  return status;
}

/** Reads each reader over the head and over a worktree of `base`, which it removes, and reports. */
async function compare(
  head: string,
  ref: string,
  base: string,
  readers: readonly RatchetReader[]
): Promise<number> {
  const tree = mkdtempSync(join(tmpdir(), "ratchets-base-"));
  let added = false;
  try {
    git(head, ["worktree", "add", "--detach", tree, base]);
    added = true;
    console.log(`base: ${ref} = ${base}, checked out at ${tree}`);
    console.log(`readers: ${readers.map((reader) => reader.name).join(", ")}`);
    const reads: Read[] = [];
    for (const reader of readers) {
      const atHead = await entriesOf(reader, head, "head");
      reads.push({ name: reader.name, head: atHead, base: await entriesOf(reader, tree, "base") });
    }
    return report(reads, movesOf(head, base));
  } finally {
    try {
      if (added) git(head, ["worktree", "remove", "--force", tree]);
    } finally {
      rmSync(tree, { recursive: true, force: true });
    }
  }
}

async function main(args: string[]): Promise<number> {
  const ref = baseRef(args);
  if (ref === null) {
    console.error(USAGE);
    return 2;
  }
  try {
    const head = git(process.cwd(), ["rev-parse", "--show-toplevel"]).trim();
    const resolved = spawnGit(head, ["rev-parse", "--verify", "--quiet", `${ref}^{commit}`]);
    if (!resolved.success) throw new Error(`--base ${ref} names no commit`);
    const readers = await readersOf(join(head, READERS));
    console.log(`head: ${head}`);
    if (readers.length === 0) {
      console.log(`ratchets: UNKNOWN, no reader file in ${join(head, READERS)}`);
      return 2;
    }
    return await compare(head, ref, resolved.stdout.toString().trim(), readers);
  } catch (error) {
    console.error(`ratchets: ${messageOf(error)}`);
    return 2;
  }
}

if (import.meta.main) process.exitCode = await main(process.argv.slice(2));
