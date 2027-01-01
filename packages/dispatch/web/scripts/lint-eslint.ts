/**
 * The ESLint half of the package's `lint:code` script.
 *
 * `bun packages/dispatch/web/scripts/lint-eslint.ts [--root <dir>] [--shard <i>/<n>]
 * [--suppress-all | --prune-suppressions]` lints the tree at `<dir>`, this checkout's root by
 * default. It lists the `.ts` and `.tsx` files under `packages/dispatch/web/src` and starts the
 * tree's ESLint at the tree's root on them, with `packages/dispatch/eslint.config.js`, the
 * suppressions file `packages/dispatch/eslint-suppressions.json` (the one ESLint baseline: path,
 * then rule id, then `{ "count": n }`) and `--max-warnings 0`, and reads ESLint's JSON report.
 *
 * `--shard <i>/<n>` (`i` from 0) lints share `i` of `n` (`shareOf`): the list, ordered by the
 * TypeScript program that holds each file, cut into `n` runs of the same length to one file. Each
 * file is in exactly one share. ESLint checks the entries of the files it lints; share 0 alone
 * also checks each key of the suppressions file that names no listed file, such as a deleted file
 * or one moved out of web/src.
 *
 * It prints each problem ESLint reports, as `<path>:<line>:<column> <level> <rule> <message>`,
 * the path from the tree's root, then `ESLint checked <n> files.`. It exits non-zero:
 *
 * - with ESLint's status where ESLint fails: 1 for an error or a warning, 2 for a suppression
 *   that counts more breaches than its file has. ESLint's standard error passes through.
 * - where it lists no file, or ESLint's report leaves out a file of the share, on a line that
 *   starts `UNKNOWN`: such a run shows nothing about those files.
 * - for each key of the suppressions file that names no listed file, which it names.
 *
 * `--suppress-all` and `--prune-suppressions` (one of the two) pass on to ESLint, which writes the
 * suppressions file; they lint every file, with no shard. This script then drops each key that
 * names no listed file, which ESLint keeps, and writes the file again in Biome's format. Where
 * ESLint's report leaves out a file, holds a fatal error (such as a file it cannot parse) or says
 * that an ignore pattern covers a file, the script puts the file back as it was and fails: ESLint
 * reads no breach in such a file, so its write would drop that file's entries.
 */
import { existsSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";

/** This checkout's root: this file is `packages/dispatch/web/scripts/lint-eslint.ts`. */
const CHECKOUT = resolve(import.meta.dir, "..", "..", "..", "..");

/** The configuration and the suppressions file, from the root of the tree linted. */
const CONFIG_FILE = "packages/dispatch/eslint.config.js";
const SUPPRESSIONS_FILE = "packages/dispatch/eslint-suppressions.json";

/** The directory whose `.ts` and `.tsx` files ESLint lints, from the root of the tree linted. */
export const LINT_ROOT = "packages/dispatch/web/src";
const LINTED = /\.tsx?$/;

/** ESLint's options that write the suppressions file, which this script passes on. */
const SUPPRESSION_WRITES = ["--suppress-all", "--prune-suppressions"];

/** ESLint's heap limit, in MiB. A typed lint of all of web/src holds the whole TypeScript program,
 *  which needs more than 2 GiB of heap. Node sizes its default limit from the memory it sees: in a
 *  4 GiB container that is about 2 GiB, and ESLint dies out of memory and reports no file. */
const HEAP_MIB = 6144;

const USAGE =
  "usage: bun packages/dispatch/web/scripts/lint-eslint.ts [--root <dir>] [--shard <i>/<n>] [--suppress-all | --prune-suppressions]";

/** The fields of a message of ESLint's JSON report this script reads. */
interface LintMessage {
  readonly ruleId: string | null;
  readonly severity: number;
  /** True for a problem that stopped ESLint linting the file, such as a parse error. */
  readonly fatal?: boolean;
  readonly message: string;
  readonly line?: number;
  readonly column?: number;
}

/** The fields of a file's result in ESLint's JSON report this script reads. */
interface LintResult {
  readonly filePath: string;
  readonly messages: readonly LintMessage[];
}

/** Share `index` of `total` (`index` from 0). */
export interface Shard {
  readonly index: number;
  readonly total: number;
}

interface Options {
  readonly root: string;
  readonly shard: Shard | null;
  readonly passOn: readonly string[];
}

/** Share `index` of `total`, or null where the two do not name one. */
function parseShard(index: string | undefined, total: string | undefined): Shard | null {
  if (index === undefined || total === undefined) return null;
  if (!/^\d+$/.test(index) || !/^[1-9]\d*$/.test(total)) return null;
  const shard = { index: Number(index), total: Number(total) };
  return shard.index < shard.total ? shard : null;
}

/** The options of a run, or null where `args` are not this script's. With no shard, the run lints
 *  every file. */
function parseOptions(args: readonly string[]): Options | null {
  const rest = [...args];
  let root = CHECKOUT;
  let shard: Shard | null = null;
  const passOn: string[] = [];
  for (let arg = rest.shift(); arg !== undefined; arg = rest.shift()) {
    if (SUPPRESSION_WRITES.includes(arg)) {
      passOn.push(arg);
      continue;
    }
    if (arg === "--shard") {
      const [index, total, extra] = (rest.shift() ?? "").split("/");
      shard = extra === undefined ? parseShard(index, total) : null;
      if (shard === null) return null;
      continue;
    }
    const directory = arg === "--root" ? rest.shift() : undefined;
    if (directory === undefined) return null;
    root = resolve(directory);
  }
  if (passOn.length > 1 || (shard !== null && passOn.length > 0)) return null;
  return { root, shard, passOn };
}

/** The `.ts` and `.tsx` files under `LINT_ROOT` of the tree at `root`, from that root, sorted;
 *  none where the directory does not exist. */
export function lintedFiles(root: string): string[] {
  const directory = join(root, LINT_ROOT);
  if (!existsSync(directory)) return [];
  return readdirSync(directory, { recursive: true, withFileTypes: true })
    .filter((entry) => entry.isFile() && LINTED.test(entry.name))
    .map((entry) => relative(root, join(entry.parentPath, entry.name)))
    .filter((path) => !path.split("/").includes("node_modules"))
    .sort();
}

/** A test file and a file of the build's own program, by the patterns of web/tsconfig.test.json
 *  and web/tsconfig.scripts.json; every other file of web/src is web/tsconfig.app.json's. */
const TEST_FILE = /\.(test|spec|e2e)(\.[^/]*)?\.tsx?$|fixture[^/]*$|\/__tests__\//;
const BUILD_FILE = /-in-build[^/]*$/;

/** The place of the program that holds `path` in the order of the shares. The switch rule builds
 *  the program of each file it lints, about 10 s a program, so a share of one program builds one.
 *  A file placed in the wrong program still lints, in a share that builds one program more. */
function programOf(path: string): number {
  if (BUILD_FILE.test(path)) return 1;
  return TEST_FILE.test(path) ? 2 : 0;
}

/** Share `index` of `total` of `files`: `files` ordered by program, then as given, and cut into
 *  `total` runs whose lengths differ by one file at most. Each file is in exactly one share. */
export function shareOf(files: readonly string[], { index, total }: Shard): string[] {
  const ordered = [...files].sort((one, other) => programOf(one) - programOf(other));
  const cut = (at: number) => Math.floor((at * ordered.length) / total);
  return ordered.slice(cut(index), cut(index + 1));
}

/** The first ESLint that exists: the tree's package's, the tree's root's, then this checkout's
 *  package's (Bun's isolated install links a workspace's own binaries under that workspace's
 *  `node_modules/.bin`). Null where there is none. */
function eslintOf(root: string): string | null {
  const candidates = [
    join(root, "packages/dispatch/node_modules/.bin/eslint"),
    join(root, "node_modules/.bin/eslint"),
    join(CHECKOUT, "packages/dispatch/node_modules/.bin/eslint"),
  ];
  return candidates.find((path) => existsSync(path)) ?? null;
}

function isLintMessage(value: unknown): value is LintMessage {
  return (
    typeof value === "object" &&
    value !== null &&
    "ruleId" in value &&
    (value.ruleId === null || typeof value.ruleId === "string") &&
    "severity" in value &&
    typeof value.severity === "number" &&
    "message" in value &&
    typeof value.message === "string"
  );
}

function isLintResult(value: unknown): value is LintResult {
  return (
    typeof value === "object" &&
    value !== null &&
    "filePath" in value &&
    typeof value.filePath === "string" &&
    "messages" in value &&
    Array.isArray(value.messages) &&
    value.messages.every(isLintMessage)
  );
}

/** ESLint's warning for a file it was given that an ignore pattern covers, or that no
 *  configuration matches: it has no rule and no `fatal` flag, and ESLint reads no rule there. */
const IGNORED_FILE = "File ignored";

/** True where the message says that ESLint read no rule in its file: a fatal error, such as a
 *  parse error, or ESLint's warning that it ignored the file. */
function isUnread({ fatal, ruleId, message }: LintMessage): boolean {
  return fatal === true || (ruleId === null && message.startsWith(IGNORED_FILE));
}

/** ESLint's results, or none where its standard output holds no JSON report, which it prints. */
function readResults(stdout: string): readonly LintResult[] {
  if (stdout.trim() === "") return [];
  let parsed: unknown;
  try {
    parsed = JSON.parse(stdout);
  } catch {
    parsed = null;
  }
  if (Array.isArray(parsed) && parsed.every(isLintResult)) return parsed;
  console.error(`ESLint printed no JSON report:\n${stdout}`);
  return [];
}

function problemLine(root: string, result: LintResult, message: LintMessage): string {
  const level = message.severity === 2 ? "error" : "warning";
  const rule = message.ruleId ?? "(no rule)";
  // A React hook rule's message goes on to draw the code; its first line says what is wrong.
  const [summary] = message.message.split("\n", 1);
  const at = `${relative(root, result.filePath)}:${message.line ?? 0}:${message.column ?? 0}`;
  return `${at} ${level} ${rule} ${summary}`;
}

/** The suppressions file at `path` as an object of paths; an empty one where the file does not
 *  exist, which ESLint has already refused. */
function readSuppressions(path: string): object {
  if (!existsSync(path)) return {};
  const suppressions: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (typeof suppressions !== "object" || suppressions === null || Array.isArray(suppressions)) {
    throw new Error(`${SUPPRESSIONS_FILE} is not an object of paths`);
  }
  return suppressions;
}

/** Writes the suppressions file again with only the keys in `listed`, as Biome formats it: ESLint
 *  keeps the entries of a file it did not lint, ends the file with no newline, and writes an empty
 *  one as `{` and `}` on two lines. */
function rewriteSuppressions(path: string, listed: ReadonlySet<string>): void {
  if (!existsSync(path)) return;
  const kept = Object.fromEntries(
    Object.entries(readSuppressions(path)).filter(([file]) => listed.has(file))
  );
  writeFileSync(path, `${JSON.stringify(kept, null, 2)}\n`);
}

/** Puts the suppressions file back as `before` held it, or removes it where there was none. */
function restoreSuppressions(path: string, before: Buffer | null): void {
  if (before === null) rmSync(path, { force: true });
  else writeFileSync(path, before);
}

async function main({ root, shard, passOn }: Options): Promise<number> {
  const eslint = eslintOf(root);
  if (eslint === null) {
    console.error(`UNKNOWN: there is no ESLint under ${root} or this checkout: run bun install`);
    return 1;
  }
  const listed = lintedFiles(root);
  const share = shard === null ? listed : shareOf(listed, shard);
  const named = shard === null ? "" : ` (share ${shard.index} of ${shard.total})`;
  if (share.length === 0) {
    console.log(`ESLint checked 0 files${named}.`);
    console.error(`UNKNOWN: ${LINT_ROOT} holds no .ts or .tsx file for this run to lint`);
    return 1;
  }
  const suppressions = join(root, SUPPRESSIONS_FILE);
  const before = passOn.length > 0 && existsSync(suppressions) ? readFileSync(suppressions) : null;
  const child = Bun.spawn(
    [
      eslint,
      "--config",
      CONFIG_FILE,
      "--suppressions-location",
      SUPPRESSIONS_FILE,
      "--max-warnings",
      "0",
      "--format",
      "json",
      ...passOn,
      ...share,
    ],
    {
      cwd: root,
      env: {
        ...process.env,
        NODE_OPTIONS: `${process.env.NODE_OPTIONS ?? ""} --max-old-space-size=${HEAP_MIB}`.trim(),
      },
      stdout: "pipe",
      stderr: "inherit",
    }
  );
  const [stdout, eslintStatus] = await Promise.all([
    new Response(child.stdout).text(),
    child.exited,
  ]);
  const listedSet = new Set(listed);

  const results = readResults(stdout);
  for (const result of results) {
    for (const message of result.messages) console.log(problemLine(root, result, message));
  }
  console.log(`ESLint checked ${results.length} files${named}.`);
  const linted = new Set(results.map(({ filePath }) => relative(root, filePath)));
  const unlinted = share.filter((path) => !linted.has(path));
  const unread = results.filter(({ messages }) => messages.some(isUnread));
  if (passOn.length > 0) {
    if (unlinted.length === 0 && unread.length === 0) rewriteSuppressions(suppressions, listedSet);
    else {
      restoreSuppressions(suppressions, before);
      console.error(
        `${SUPPRESSIONS_FILE} is as it was: ESLint did not read every file, so its write would drop their entries`
      );
    }
  }
  if (unlinted.length > 0) {
    // A file ESLint left out of its report would read as clean, and its entries as unchecked.
    console.error(
      `UNKNOWN: ESLint's report leaves out ${unlinted.length} of the ${share.length} files it was given, such as ${unlinted[0]}`
    );
    return eslintStatus === 0 ? 1 : eslintStatus;
  }
  if (passOn.length > 0 && unread.length > 0) return eslintStatus === 0 ? 1 : eslintStatus;
  // Each shard's ESLint checks the entries of its own files; share 0 checks the rest.
  const stale =
    shard === null || shard.index === 0
      ? Object.keys(readSuppressions(suppressions)).filter((path) => !listedSet.has(path))
      : [];
  for (const path of stale) {
    console.error(
      `${SUPPRESSIONS_FILE} holds ${path}, which names no file under ${LINT_ROOT} that ESLint lints`
    );
  }
  if (eslintStatus !== 0) return eslintStatus;
  return stale.length === 0 ? 0 : 1;
}

if (import.meta.main) {
  const options = parseOptions(process.argv.slice(2));
  if (options === null) {
    console.error(USAGE);
    process.exit(2);
  }
  try {
    process.exit(await main(options));
  } catch (error) {
    console.error(`lint-eslint: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
