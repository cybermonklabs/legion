/**
 * The clone gate refuses a new copy of code, of 50 tokens and 5 lines or more, in the production
 * `.ts`, `.mts`, `.cts` and `.tsx` files of the dashboard (`packages/dispatch/web/src`) and of the
 * proof editor (`packages/proof-editor/src`), and it refuses any growth of the committed baseline,
 * `web/scripts/jscpd-baseline.json`, which holds the copies that were there before the gate. A
 * copy kept on purpose sits between a `jscpd:ignore-start` mark that says why on its own line and
 * a `jscpd:ignore-end` mark. The removal of a copy the baseline holds passes.
 *
 * jscpd's fingerprint is a hash of the clone's text, so editing inside one of the copies the
 * baseline holds, where both sides still hold a copy of 50 tokens and 5 lines or more, makes a
 * new fingerprint: the gate refuses it as a new copy and `--update-baseline` fails the ratchet.
 * This is the design: remove the copy, or put it between a `jscpd:ignore-start` mark that says
 * why on its line and a `jscpd:ignore-end` mark.
 *
 * `bun run check:clones [--base <rev>] [--update-baseline]`, from packages/dispatch; the script
 * runs jscpd and git in packages/dispatch whatever the caller's directory. Each run does the three
 * parts below and prints every fault it finds, each (but the `UNKNOWN` line) as a GitHub
 * annotation that reads as plain text off CI too:
 *
 * (1) The scan: the scan and the marks read one list of files, the `.ts`, `.mts`, `.cts` and
 *     `.tsx` files under the two `src` folders that git tracks, or that are untracked and not
 *     ignored by git, less the tests (`SCAN_IGNORE`). jscpd is given those files by path, so no
 *     ignore file and no git attribute hides one from it or from the marks, and each jscpd run
 *     reads a configuration file the gate writes empty for it (`--config`), so no `.jscpd.json`
 *     and no `jscpd` key of a `package.json` in packages/dispatch changes its options. A file
 *     over `MAX_FILE_BYTES`, a file that is not valid UTF-8 and a listed path whose bytes are not
 *     valid UTF-8 each fail by name, so no listed file passes unread. jscpd compares the
 *     typescript files with the tsx ones (`--cross-formats`), so a copy from a `.ts` file into a
 *     `.tsx` file is found. It reads the baseline on disk with `--fail-on-new-clones`.
 *     A clone whose fingerprint the baseline does not hold is new, and its line names both files
 *     by their paths below the repository's root, with their lines. An empty file list, or a scan
 *     that read no file, prints a line that starts `UNKNOWN`: it looked for no copy, so it fails.
 * (2) The marks: it reads each `jscpd:ignore-start` in that same list of files, and each mark it
 *     reads carries a reason on its own line: a letter or a digit in the text after the mark, up
 *     to the first end of a block comment (a `*` followed by a `/`) after it on that line, or to
 *     the end of the line where none follows, whatever comment the mark is in.
 * (3) The ratchet: the baseline on disk holds no fingerprint that the base's baseline does not
 *     hold, and no fingerprint more times than the base's does, so the file only shrinks. A swap
 *     of one fingerprint for a new one at the same total fails. Without it, `--update-baseline`
 *     would record a new copy and the scan would pass it. The base is `--base <rev>` where given;
 *     on CI, by GITHUB_EVENT_NAME, main's commit under a merge group (the merge base of HEAD with
 *     origin's main, which .github/scripts/edited-migrations-base.sh finds in the history the
 *     checkout holds, run from the repository's root, and not the payload's
 *     `merge_group.base_sha`, the head of the group ahead: a group then holds every entry ahead of
 *     it to the ratchet too), and the same commit on a `workflow_dispatch` of a merge-group ref
 *     (`refs/heads/gh-readonly-queue/...`), not its `migration-base`, which the base script
 *     accepts when it is older and which could hold a copy
 *     main has since removed; the first parent of a pull request's merge ref (on `pull_request` or
 *     `pull_request_review`), the commit any other `workflow_dispatch` names in ci.yaml's
 *     `migration-base` input, read from the event payload (the bypass check of
 *     .github/workflows/main-bypass-check.yaml passes the commit main pointed at before a push that
 *     skipped the merge queue), and HEAD itself on a `schedule` run and on a `workflow_dispatch`
 *     that names none; and on a local run (no GITHUB_EVENT_NAME)
 *     `git merge-base HEAD origin/main`. A pull request's or a dispatch's base commit that the
 *     checkout does not hold is refused by name: a CI job's step that runs
 *     .github/scripts/fetch-main-history.sh after actions/checkout leaves HEAD's and main's whole
 *     history in the checkout without the files, and the gate makes no fetch of its own; a base
 *     file such a checkout lacks, git fetches from origin as the ratchet reads it. A base with no
 *     baseline passes. With the no-base fact CI_COMPARISON_KIND=none the ratchet compares
 *     nothing and says so, and the scan, the marks and the head's own baseline are checked as
 *     ever.
 *
 * `--update-baseline` first rewrites the baseline from the tree on disk (jscpd's own
 * `--update-baseline`), then runs the three parts, so in a run with a base the ratchet still
 * refuses a baseline that grew; in a run with no base the ratchet compares nothing. Run it after
 * removing a copy and commit the file it writes; never edit the file by hand.
 *
 * It exits 0 when every part passes, 1 when a part failed (a fault, a read that failed, or a scan
 * that read no file), and 2 with a usage line on an argument it does not know.
 */
import {
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  type Stats,
  statSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { extname, isAbsolute, join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";

import type { runJscpd } from "jscpd";

/** packages/dispatch, where jscpd and git run; its real path, as git and jscpd print paths. */
const PACKAGE_DIR = realpathSync(resolve(import.meta.dir, "..", ".."));

const BASELINE = "web/scripts/jscpd-baseline.json";

const SCAN_ROOTS = ["web/src", "../proof-editor/src"] as const;

/** jscpd 5.4.3 reads `.ts`, `.mts` and `.cts` as typescript and `.tsx` as tsx, and compares the
 *  two formats with each other only under `--cross-formats`. */
const SCAN_EXTENSIONS: ReadonlySet<string> = new Set([".ts", ".mts", ".cts", ".tsx"]);

const SCAN_IGNORE = ["**/*.test.*", "**/__tests__/**"] as const;

const MAX_FILE_BYTES = 4 * 1024 * 1024;

/** The options of every jscpd run here, the gate's and `--update-baseline`'s: one list, so the
 *  baseline is recorded with the options it is read with. `--min-lines` is jscpd's default,
 *  written out so it cannot drift. jscpd's default `--max-size` of 1 MiB skips the files of 1 to
 *  2 MiB that Biome's 2 MiB `files.maxSize` admits, so MAX_FILE_BYTES is set above Biome's limit
 *  and `scanFiles` refuses a larger file. `--absolute` gives full paths that `repoPath` turns into
 *  paths below the repository's root. */
const JSCPD_OPTIONS: readonly string[] = [
  "--min-tokens",
  "50",
  "--min-lines",
  "5",
  "--format",
  "typescript,tsx",
  "--cross-formats",
  "typescript,tsx",
  "--no-colors",
  "--max-size",
  String(MAX_FILE_BYTES),
  "--absolute",
  "--fail-on-empty",
  "--baseline",
  BASELINE,
];

/** The mark that opens a copy kept on purpose; the closing one is `jscpd:ignore-end`. */
const MARK_START = "jscpd:ignore-start";

const USAGE = "usage: bun run check:clones [--base <rev>] [--update-baseline]";

/** The script, below the repository's root, that finds main's commit under a merge group. */
const BASE_SCRIPT = ".github/scripts/edited-migrations-base.sh";

/** What to do about a new copy, in each fault that names one. */
const ADVICE =
  "remove the copy, or put it between a `jscpd:ignore-start` mark that says why on its line and a `jscpd:ignore-end` mark; an edit inside a copy the baseline holds reads as a new copy too, and passes only in the same two ways";

/** What to do about a baseline that grew, in each fault that names a fingerprint. */
const RATCHET_ADVICE =
  "the baseline only shrinks, and an edit inside a copy it holds makes a new fingerprint: remove the copy, or put it between a `jscpd:ignore-start` mark that says why on its line and a `jscpd:ignore-end` mark; after removing a copy, write the baseline again with `bun run check:clones --update-baseline`";

/** A baseline as jscpd writes it: `{"version": 1, "fingerprints": {"<fingerprint>": <count>}}`. */
interface Baseline {
  readonly version: 1;
  readonly fingerprints: ReadonlyMap<string, number>;
}

type Fault = (line: string) => void;

interface ScanFile {
  path: string;
  repo: string;
}

interface Ran {
  code: number;
  stdoutBytes: Uint8Array;
  stdout: string;
  stderr: string;
}

/** The ratchet's base: a commit, a fault, or the no-base fact with its reason. */
type Base = { sha: string; what: string } | { error: string } | { none: string };

type Side =
  | { kind: "none" }
  | { kind: "invalid"; why: string }
  | { kind: "read"; baseline: Baseline };

interface CloneFile {
  name: string;
  start: number;
  end: number;
}

interface Clone {
  firstFile: CloneFile;
  secondFile: CloneFile;
  lines: number;
  tokens: number;
  isNew: boolean;
}

interface Report {
  sources: number;
  clones: number;
  newClones: number;
  duplicates: Clone[];
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function oneLine(text: string): string {
  return text.replace(/\s+/g, " ").trim().slice(0, 400);
}

function parseJson(text: string): { value: unknown } | { why: string } {
  try {
    return { value: JSON.parse(text) };
  } catch (error) {
    return { why: `it is not JSON (${oneLine(String(error))})` };
  }
}

/** A GitHub error annotation, `::error file=<path>,line=<n>::<message>`, escaped as the runner
 *  reads one. */
function annotation(message: string, file?: string, line?: number): string {
  const escaped = (text: string): string =>
    text.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A");
  const where =
    file === undefined
      ? ""
      : ` file=${escaped(file).replaceAll(":", "%3A").replaceAll(",", "%2C")}${line === undefined ? "" : `,line=${line}`}`;
  return `::error${where}::${escaped(message)}`;
}

/** `command` run in `cwd` (PACKAGE_DIR unless given) with its output kept, and `env` over this
 *  process's environment. GIT_TERMINAL_PROMPT=0, so a fetch that needs credentials fails by name
 *  rather than waiting on a prompt no one answers. */
function run(command: string[], cwd: string = PACKAGE_DIR, env: Record<string, string> = {}): Ran {
  try {
    const done = Bun.spawnSync({
      cmd: command,
      cwd,
      env: { ...process.env, ...env, GIT_TERMINAL_PROMPT: "0" },
      stdout: "pipe",
      stderr: "pipe",
    });
    return {
      code: done.exitCode,
      stdoutBytes: done.stdout,
      stdout: done.stdout.toString(),
      stderr: done.stderr.toString(),
    };
  } catch (error) {
    return {
      code: -1,
      stdoutBytes: new Uint8Array(),
      stdout: "",
      stderr: `${command[0]} could not be run: ${String(error)}`,
    };
  }
}

function git(args: string[]): Ran {
  return run(["git", ...args]);
}

function said(command: string, done: Ran): string {
  return `${command} exited ${done.code} (${oneLine(done.stderr || done.stdout) || "no output"})`;
}

/** `path` below the repository's root, as `git diff --name-only` names a file, where it is under
 *  that root, and as given otherwise. */
function repoPath(top: string, path: string): string {
  const below = relative(top, path);
  return below.startsWith("..") || isAbsolute(below) ? path : below;
}

/** jscpd's `runJscpd` (its package's `index.js`), which starts this platform's jscpd binary as
 *  `child_process.spawnSync` starts a command. */
type Jscpd = typeof runJscpd;

/** jscpd's `runJscpd`, from the package that the `jscpd` link `bun install` made belongs to
 *  (packages/dispatch's link, else the repository root's), or why it is not there. The gate calls
 *  it in its own process and never runs the link: the link's script starts Node to call it, and
 *  first reads Node's diagnostic report to tell glibc from musl. That report lists the host's
 *  network interfaces, and glibc's `getifaddrs` starts its netlink dump again each time the set
 *  of interfaces changes during it, so on a host whose containers keep adding and removing
 *  interfaces one report can take minutes. `runJscpd` reads the report too, in this process:
 *  Bun 1.4.4's report leaves the list of interfaces empty on Linux (a stub there), so a Bun that
 *  fills it brings the wait back; the row "this Bun's diagnostic report lists no network
 *  interface" of clone-gate.test.ts fails on such a Bun. */
function findJscpd(top: string): Jscpd | string {
  const bins = [join(PACKAGE_DIR, "node_modules", ".bin"), join(top, "node_modules", ".bin")];
  const link = Bun.which("jscpd", { PATH: bins.join(":") });
  if (link === null) {
    return "jscpd is in neither packages/dispatch/node_modules/.bin nor the repository root's: run `bun install`";
  }
  try {
    const loaded: unknown = createRequire(realpathSync(link))("jscpd");
    if (isObject(loaded) && typeof loaded.runJscpd === "function") {
      // The package's own index.d.ts types the export this checks.
      return loaded.runJscpd as Jscpd;
    }
    return `the jscpd package of ${link} exports no runJscpd`;
  } catch (error) {
    return `the jscpd package of ${link} could not be loaded (${oneLine(String(error))})`;
  }
}

/** jscpd with `args`, run in PACKAGE_DIR: its output kept, as `run` keeps a command's, or, given
 *  `inherit`, printed as it comes and not kept. A jscpd a signal ended has the code -1 and the
 *  signal's name as its stderr. */
function runKept(jscpd: Jscpd, args: readonly string[], stdio: "pipe" | "inherit" = "pipe"): Ran {
  try {
    const done = jscpd(args, { cwd: PACKAGE_DIR, stdio, maxBuffer: Number.POSITIVE_INFINITY });
    if (done.error) throw done.error;
    const stdout = stdio === "pipe" ? done.stdout : Buffer.alloc(0);
    const stderr = stdio === "pipe" ? done.stderr.toString() : "";
    return {
      code: done.status ?? -1,
      stdoutBytes: stdout,
      stdout: stdout.toString(),
      stderr: done.signal === null ? stderr : `ended by ${done.signal}; ${stderr}`,
    };
  } catch (error) {
    return {
      code: -1,
      stdoutBytes: new Uint8Array(),
      stdout: "",
      stderr: `jscpd could not be run: ${String(error)}`,
    };
  }
}

function parseBaseline(text: string): Baseline | string {
  const parsed = parseJson(text);
  if ("why" in parsed) return parsed.why;
  const { value } = parsed;
  if (!isObject(value)) return "it is not a JSON object";
  const keys = Object.keys(value).sort();
  if (keys.join(",") !== "fingerprints,version") {
    return `its keys are ${JSON.stringify(keys)}, where jscpd writes "version" and "fingerprints"`;
  }
  if (value.version !== 1) return `its version is ${JSON.stringify(value.version)}, not 1`;
  if (!isObject(value.fingerprints)) return "its fingerprints are not a JSON object";
  const fingerprints = new Map<string, number>();
  for (const [fingerprint, count] of Object.entries(value.fingerprints)) {
    if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 1) {
      return `fingerprint ${fingerprint} counts ${JSON.stringify(count)}, not a positive integer`;
    }
    fingerprints.set(fingerprint, count);
  }
  return { version: 1, fingerprints };
}

/** What a baseline holds, as the ratchet's line prints it: `none`, or the sum of its counts with
 *  its count of fingerprints. */
function describeBaseline(baseline: Baseline | null): string {
  if (baseline === null) return "none";
  let clones = 0;
  for (const count of baseline.fingerprints.values()) clones += count;
  return `${clones} clones (${baseline.fingerprints.size} fingerprints)`;
}

/** The ratchet: one fault for each fingerprint of the head that the base does not hold, and one
 *  for each the head counts more times than the base does. Fewer or lower entries pass, and a
 *  base with no baseline (null) passes any head. */
function compareBaselines(base: Baseline | null, head: Baseline): string[] {
  if (base === null) return [];
  const faults: string[] = [];
  for (const [fingerprint, count] of head.fingerprints) {
    const was = base.fingerprints.get(fingerprint);
    if (was === undefined) {
      faults.push(`fingerprint ${fingerprint} is new: the base's baseline does not hold it`);
    } else if (count > was) {
      faults.push(`fingerprint ${fingerprint} counts ${count} clones, above the base's ${was}`);
    }
  }
  return faults;
}

function parseReport(text: string): Report | string {
  const parsed = parseJson(text);
  if ("why" in parsed) return parsed.why;
  const { value } = parsed;
  if (!isObject(value) || !isObject(value.statistics) || !isObject(value.statistics.total)) {
    return "it has no statistics.total";
  }
  const { sources, clones, newClones } = value.statistics.total;
  if (typeof sources !== "number" || typeof clones !== "number" || typeof newClones !== "number") {
    return "its statistics.total has no numeric sources, clones and newClones";
  }
  if (!Array.isArray(value.duplicates)) return "it has no duplicates list";
  const isFile = (file: unknown): file is CloneFile =>
    isObject(file) &&
    typeof file.name === "string" &&
    typeof file.start === "number" &&
    typeof file.end === "number";
  const duplicates: Clone[] = [];
  for (const clone of value.duplicates) {
    if (
      !isObject(clone) ||
      !isFile(clone.firstFile) ||
      !isFile(clone.secondFile) ||
      typeof clone.lines !== "number" ||
      typeof clone.tokens !== "number" ||
      typeof clone.isNew !== "boolean"
    ) {
      return `a duplicate lacks firstFile, secondFile, lines, tokens or isNew: ${oneLine(JSON.stringify(clone))}`;
    }
    duplicates.push({
      firstFile: clone.firstFile,
      secondFile: clone.secondFile,
      lines: clone.lines,
      tokens: clone.tokens,
      isNew: clone.isNew,
    });
  }
  return { sources, clones, newClones, duplicates };
}

/** Files for both the scan and the marks: relative to PACKAGE_DIR for jscpd and readFileSync,
 *  paired with their repository paths for SCAN_IGNORE and fault output. */
function scanFiles(top: string, fault: Fault): ScanFile[] | null {
  const done = git([
    "ls-files",
    "-z",
    "--cached",
    "--others",
    "--exclude-standard",
    "--",
    ...SCAN_ROOTS,
  ]);
  if (done.code !== 0) {
    fault(annotation(`clone gate: could not list files: ${said("git ls-files", done)}`));
    return null;
  }
  // git's names are read as bytes, so a name that is not UTF-8 is told from one that spells U+FFFD.
  const utf8 = new TextDecoder("utf-8", { fatal: true });
  const lossy = new TextDecoder();
  const unscanned = SCAN_IGNORE.map((pattern) => new Bun.Glob(pattern));
  const seen = new Set<string>();
  const files: ScanFile[] = [];
  const bytes = done.stdoutBytes;
  let start = 0;
  while (start < bytes.length) {
    const nul = bytes.indexOf(0, start);
    const end = nul === -1 ? bytes.length : nul;
    const name = bytes.subarray(start, end);
    start = end + 1;
    if (name.length === 0) continue;
    let path: string;
    try {
      path = utf8.decode(name);
    } catch {
      const repo = repoPath(top, resolve(PACKAGE_DIR, lossy.decode(name)));
      if (SCAN_EXTENSIONS.has(extname(repo)) && !unscanned.some((glob) => glob.match(repo))) {
        fault(
          annotation(
            `clone gate: listed path ${repo} holds non-UTF-8 bytes and cannot be scanned: rename it with a UTF-8 name`,
            repo
          )
        );
      }
      continue;
    }
    if (seen.has(path)) continue;
    seen.add(path);
    if (!SCAN_EXTENSIONS.has(extname(path))) continue;
    const abs = resolve(PACKAGE_DIR, path);
    const repo = repoPath(top, abs);
    if (unscanned.some((glob) => glob.match(repo))) continue;
    let stat: Stats;
    try {
      stat = statSync(abs);
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code;
      if (code === "ENOENT" || code === "ENOTDIR") continue;
      fault(annotation(`clone gate: could not stat ${repo}: ${oneLine(String(error))}`, repo));
      continue;
    }
    if (!stat.isFile()) continue;
    if (stat.size > MAX_FILE_BYTES) {
      fault(
        annotation(
          `clone gate: ${repo} is ${stat.size} bytes, above the ${MAX_FILE_BYTES}-byte limit that jscpd scans`,
          repo
        )
      );
      continue;
    }
    files.push({ path, repo });
  }
  return files;
}

/** `body` given JSCPD_OPTIONS with `--config` naming an empty configuration file, and the
 *  directory that holds it, removed after `body`. Without `--config`, jscpd merges a `.jscpd.json`
 *  and the `jscpd` key of a `package.json` in packages/dispatch into the options it is given. */
function inRunDirectory(body: (options: readonly string[], dir: string) => void): void {
  const dir = mkdtempSync(join(tmpdir(), "clone-gate-"));
  try {
    const config = join(dir, "jscpd.json");
    writeFileSync(config, "{}");
    body([...JSCPD_OPTIONS, "--config", config], dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

/** `--update-baseline`: jscpd rewrites the baseline from the tree on disk and prints how many
 *  fingerprints it added and removed. */
function updateBaseline(
  jscpd: Jscpd,
  paths: readonly string[],
  baselinePath: string,
  fault: Fault
): void {
  inRunDirectory((options) => {
    const done = runKept(
      jscpd,
      [...paths, ...options, "--update-baseline", "--reporters", "silent"],
      "inherit"
    );
    if (done.code !== 0) {
      fault(
        annotation(
          `clone baseline: ${said("jscpd --update-baseline", done)}, so ${baselinePath} may not hold this tree's clones`,
          baselinePath
        )
      );
    }
  });
}

/** Part (1): jscpd over the listed files with the baseline on disk; each new clone is a fault. */
function scan(jscpd: Jscpd, paths: readonly string[], top: string, fault: Fault): void {
  inRunDirectory((options, out) => {
    // Paths after `--fail-on-new-clones` would be read as its optional number, so they come first.
    const done = runKept(jscpd, [
      ...paths,
      ...options,
      "--reporters",
      "json",
      "--output",
      out,
      "--fail-on-new-clones",
    ]);
    let report: Report | string;
    try {
      report = parseReport(readFileSync(join(out, "jscpd-report.json"), "utf8"));
    } catch (error) {
      report = `it could not be read (${oneLine(String(error))})`;
    }
    if (typeof report === "string") {
      fault(
        annotation(
          `clone scan: jscpd's json report is unreadable: ${report}; ${said("jscpd", done)}`
        )
      );
      return;
    }
    console.log(
      `clone scan: read ${report.sources} files; found ${report.clones} clones, ${report.newClones} new`
    );
    if (report.sources === 0) {
      fault(
        `UNKNOWN: jscpd read no file under ${SCAN_ROOTS.join(" or ")} (from packages/dispatch), so no copy of code was looked for`
      );
    }
    const fresh = report.duplicates.filter((clone) => clone.isNew);
    for (const clone of fresh) {
      const first = repoPath(top, clone.firstFile.name);
      const second = repoPath(top, clone.secondFile.name);
      fault(
        annotation(
          `new copy of code: ${first}:${clone.firstFile.start}-${clone.firstFile.end} ~ ${second}:${clone.secondFile.start}-${clone.secondFile.end} (${clone.lines} lines, ${clone.tokens} tokens): ${ADVICE}`,
          first,
          clone.firstFile.start
        )
      );
    }
    if (done.code !== 0 && fresh.length === 0) {
      fault(
        annotation(
          `clone scan: jscpd exited ${done.code} with no new clone in its report; its stderr follows`
        )
      );
      console.error(done.stderr.trimEnd());
    }
  });
}

/** Part (2): each `jscpd:ignore-start` mark in the listed files says why on its own line. */
function marks(files: readonly ScanFile[], fault: Fault): void {
  const utf8 = new TextDecoder("utf-8", { fatal: true });
  let found = 0;
  let bare = 0;
  for (const file of files) {
    let bytes: Uint8Array;
    try {
      bytes = readFileSync(resolve(PACKAGE_DIR, file.path));
    } catch (error) {
      fault(
        annotation(`clone marks: could not read ${file.repo}: ${oneLine(String(error))}`, file.repo)
      );
      continue;
    }
    let text: string;
    try {
      text = utf8.decode(bytes);
    } catch {
      fault(
        annotation(
          `clone marks: ${file.repo} is not valid UTF-8, so jscpd would skip it`,
          file.repo
        )
      );
      continue;
    }
    const lines = text.split(/\r?\n/);
    for (let index = 0; index < lines.length; index += 1) {
      const content = lines[index] ?? "";
      const at = content.indexOf(MARK_START);
      if (at === -1) continue;
      const after = content.slice(at + MARK_START.length);
      const close = after.indexOf("*/");
      const reason = close === -1 ? after : after.slice(0, close);
      found += 1;
      if (!/[\p{L}\p{N}]/u.test(reason)) {
        bare += 1;
        fault(
          annotation(
            `${file.repo}:${index + 1}: this ${MARK_START} mark gives no reason on its own line: write why the copy it opens stays on the mark's line, inside its comment, as \`// ${MARK_START} -- <why>\``,
            file.repo,
            index + 1
          )
        );
      }
    }
  }
  if (found === 0) {
    console.log(`clone marks: no ${MARK_START} mark`);
    return;
  }
  console.log(`clone marks: ${found} ${MARK_START} marks, ${bare} without a reason`);
}

/** A commit the checkout holds, or a refusal naming it. The look runs with lazy fetching off, so
 *  a partial clone answers with the commits it holds rather than fetching this one from origin. */
function held(sha: string, what: string): Base {
  const look = run(["git", "cat-file", "-e", `${sha}^{commit}`], PACKAGE_DIR, {
    GIT_NO_LAZY_FETCH: "1",
  });
  if (look.code === 0) return { sha, what };
  return {
    error: `${what} is no commit this checkout holds: a CI job's step that runs .github/scripts/fetch-main-history.sh fetches HEAD's and main's whole history, and the base is a commit of it`,
  };
}

function eventPayload(event: string): { path: string; payload: unknown } | { error: string } {
  const path = process.env.GITHUB_EVENT_PATH;
  if (path === undefined || path === "")
    return { error: `a ${event} run has no GITHUB_EVENT_PATH` };
  try {
    return { path, payload: JSON.parse(readFileSync(path, "utf8")) };
  } catch (error) {
    return { error: `could not read the event payload at ${path}: ${oneLine(String(error))}` };
  }
}

function headBase(why: string): Base {
  const done = git(["rev-parse", "--verify", "HEAD^{commit}"]);
  if (done.code !== 0) return { error: `could not read HEAD: ${said("git rev-parse", done)}` };
  const sha = done.stdout.trim();
  console.log(`clone baseline: ${why}, so the head commit ${sha.slice(0, 12)} is its own base`);
  return { sha, what: `HEAD (${sha})` };
}

/** Main's commit under this merge group: the merge base of HEAD with origin's main, which
 *  BASE_SCRIPT prints, run from the repository's root, out of the history the checkout holds:
 *  HEAD's whole history and main's at refs/remotes/origin/main. Its messages are printed as they
 *  came; its stdout is the base. */
function mergeGroupBase(top: string): Base {
  const what = "main's commit under this merge group";
  const head = git(["rev-parse", "--verify", "HEAD^{commit}"]);
  if (head.code !== 0) return { error: `could not read HEAD: ${said("git rev-parse", head)}` };
  const done = run([join(top, BASE_SCRIPT)], top, {
    GITHUB_EVENT_NAME: "merge_group",
    GITHUB_SHA: head.stdout.trim(),
  });
  if (done.stderr !== "") process.stderr.write(done.stderr);
  const sha = done.stdout.trim();
  if (done.code !== 0 || sha === "" || /\s/.test(sha)) {
    return { error: `could not read ${what}: ${said(BASE_SCRIPT, done)}` };
  }
  return { sha, what: `${what} (${sha})` };
}

/** The commit the ratchet reads the base's baseline at; see the header's part (3). */
function baseCommit(given: string | undefined, top: string): Base {
  const comparison = process.env.CI_COMPARISON_KIND;
  if (comparison !== undefined) {
    if (comparison !== "none") {
      return {
        error: `CI_COMPARISON_KIND is "${comparison}": a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND`,
      };
    }
    if (given !== undefined) {
      return {
        error: `--base ${given} names a base, and CI_COMPARISON_KIND=none says this run has none`,
      };
    }
    return { none: "this run has no base (CI_COMPARISON_KIND=none)" };
  }
  if (given !== undefined) {
    // Lazy fetching off, as in `held`: a partial clone answers with the commits it holds.
    const done = run(
      ["git", "rev-parse", "--verify", "--end-of-options", `${given}^{commit}`],
      PACKAGE_DIR,
      { GIT_NO_LAZY_FETCH: "1" }
    );
    if (done.code !== 0)
      return {
        error: `--base ${given} names no commit this checkout holds: ${said("git rev-parse", done)}`,
      };
    return { sha: done.stdout.trim(), what: `--base ${given}` };
  }
  const event = process.env.GITHUB_EVENT_NAME;
  if (event === undefined || event === "") {
    const done = git(["merge-base", "HEAD", "origin/main"]);
    if (done.code !== 0) {
      return {
        error: `a local run's base is \`git merge-base HEAD origin/main\`, and ${said("git merge-base", done)}: name the base with --base <rev>`,
      };
    }
    return { sha: done.stdout.trim(), what: "the merge base of HEAD and origin/main" };
  }
  if (event === "merge_group") return mergeGroupBase(top);
  if (event === "pull_request" || event === "pull_request_review") {
    // The parents are read off the commit object, which `git cat-file commit HEAD` prints as it
    // stands, so they are the merge ref's own however the checkout's refs stand. A merge ref is a
    // merge commit, so a HEAD with fewer than two parents is no merge ref.
    const what = "the commit GitHub built this pull request's merge ref on";
    const done = git(["cat-file", "commit", "HEAD"]);
    if (done.code !== 0) return { error: `could not read ${what}: ${said("git cat-file", done)}` };
    const parents = (done.stdout.split("\n\n", 1)[0] ?? "")
      .split("\n")
      .filter((line) => line.startsWith("parent "))
      .map((line) => line.slice("parent ".length).trim());
    const [first] = parents;
    if (parents.length < 2 || first === undefined) {
      return {
        error: `could not read ${what}: HEAD names ${parents.length} parent(s), so this checkout is not the merge ref GitHub builds a pull request's run on`,
      };
    }
    return held(first, `${what} (${first})`);
  }
  if (event === "schedule") return headBase("a schedule run names no base");
  if (event === "workflow_dispatch") {
    if (process.env.GITHUB_REF?.startsWith("refs/heads/gh-readonly-queue/"))
      return mergeGroupBase(top);
    const read = eventPayload(event);
    if ("error" in read) return read;
    const { path, payload } = read;
    if (!isObject(payload)) return { error: `the event payload at ${path} is not a JSON object` };
    const sha = isObject(payload.inputs) ? payload.inputs["migration-base"] : undefined;
    if (typeof sha === "string" && sha !== "") {
      return held(
        sha,
        `the commit main pointed at before the push this dispatch checks (migration-base, ${sha})`
      );
    }
    return headBase("a workflow_dispatch run that names no migration-base names no base");
  }
  return {
    error: `GITHUB_EVENT_NAME is ${event}, an event this gate reads no base for: it runs on pull_request, pull_request_review, merge_group, schedule and workflow_dispatch, or with --base <rev>`,
  };
}

function sideOf(text: string): Side {
  const baseline = parseBaseline(text);
  return typeof baseline === "string"
    ? { kind: "invalid", why: baseline }
    : { kind: "read", baseline };
}

function describeSide(side: Side): string {
  if (side.kind === "invalid") return "an unreadable baseline";
  return describeBaseline(side.kind === "read" ? side.baseline : null);
}

/** The base's baseline, read from git at `sha` by its path below the repository's root. */
function baseSide(sha: string, path: string, fault: Fault): Side | null {
  const listed = git(["ls-tree", "--full-tree", sha, "--", path]);
  if (listed.code !== 0) {
    fault(
      annotation(
        `clone baseline: could not list ${path} at the base: ${said("git ls-tree", listed)}`,
        path
      )
    );
    return null;
  }
  if (listed.stdout.trim() === "") return { kind: "none" };
  const blob = git(["cat-file", "blob", `${sha}:${path}`]);
  if (blob.code !== 0) {
    fault(
      annotation(
        `clone baseline: could not read ${path} at the base: ${said("git cat-file", blob)}`,
        path
      )
    );
    return null;
  }
  return sideOf(blob.stdout);
}

/** The baseline on disk: the working tree's, not HEAD's blob. */
function headSide(path: string): Side {
  try {
    return sideOf(readFileSync(join(PACKAGE_DIR, BASELINE), "utf8"));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return { kind: "none" };
    return { kind: "invalid", why: `${path} could not be read (${oneLine(String(error))})` };
  }
}

/** The faults of the head's own baseline, which the ratchet reads with a base or without one. */
function headFaults(head: Side, path: string, fault: Fault): void {
  if (head.kind === "none") {
    fault(
      annotation(
        `clone baseline: the head has no baseline at ${path}: write it with \`bun run check:clones --update-baseline\``,
        path
      )
    );
  }
  if (head.kind === "invalid") {
    fault(annotation(`clone baseline: the head's baseline is unreadable: ${head.why}`, path));
  }
}

function ratchet(given: string | undefined, path: string, top: string, fault: Fault): void {
  const base = baseCommit(given, top);
  const head = headSide(path);
  if ("none" in base) {
    console.log(
      `clone baseline: ${base.none}, so the ratchet compares no base's baseline; head holds ${describeSide(head)}`
    );
    headFaults(head, path, fault);
    return;
  }
  const baseRead = "error" in base ? null : baseSide(base.sha, path, fault);
  const baseText =
    "error" in base || baseRead === null
      ? "the base could not be read"
      : `base ${base.sha.slice(0, 12)} holds ${describeSide(baseRead)}`;
  console.log(`clone baseline: ${baseText}; head holds ${describeSide(head)}`);
  if ("error" in base) {
    fault(annotation(`clone baseline: could not read the base: ${base.error}`, path));
  } else if (baseRead?.kind === "invalid") {
    fault(
      annotation(
        `clone baseline: the baseline at ${base.what} is unreadable: ${baseRead.why}`,
        path
      )
    );
  }
  headFaults(head, path, fault);
  if (head.kind !== "read" || baseRead === null || baseRead.kind === "invalid") return;
  const baseline = baseRead.kind === "read" ? baseRead.baseline : null;
  for (const line of compareBaselines(baseline, head.baseline)) {
    fault(annotation(`clone baseline: ${line}: ${RATCHET_ADVICE}`, path));
  }
}

function main(given: string | undefined, update: boolean): number {
  let faults = 0;
  const fault: Fault = (line) => {
    faults += 1;
    console.error(line);
  };
  const topRun = git(["rev-parse", "--show-toplevel"]);
  if (topRun.code !== 0) {
    fault(
      annotation(
        `clone gate: could not find the repository's root: ${said("git rev-parse", topRun)}`
      )
    );
    return 1;
  }
  const top = topRun.stdout.trim();
  const baselinePath = repoPath(top, join(PACKAGE_DIR, BASELINE));
  const files = scanFiles(top, fault);
  if (files !== null && files.length === 0) {
    fault(
      `UNKNOWN: no file found under ${SCAN_ROOTS.join(" or ")} (from packages/dispatch), so no copy of code was looked for`
    );
  }
  const jscpd = findJscpd(top);
  if (typeof jscpd === "string") {
    fault(annotation(`clone gate: ${jscpd}`));
  } else {
    const version = runKept(jscpd, ["--version"]);
    if (version.code === 0) {
      console.log(`clone gate: ${version.stdout.trim()}`);
    } else {
      fault(
        annotation(
          `clone gate: could not read jscpd's version: ${said("jscpd --version", version)}`
        )
      );
    }
    if (files !== null && files.length > 0) {
      const paths = files.map((file) => file.path);
      if (update) updateBaseline(jscpd, paths, baselinePath, fault);
      scan(jscpd, paths, top, fault);
    }
  }
  if (files !== null) marks(files, fault);
  ratchet(given, baselinePath, top, fault);
  return faults === 0 ? 0 : 1;
}

/** The command line, or the usage and exit 2: `parseArgs` refuses an unknown flag and a flag
 *  whose value is missing. */
function readArguments(): { base: string | undefined; update: boolean } {
  try {
    const { values } = parseArgs({
      args: process.argv.slice(2),
      options: { base: { type: "string" }, "update-baseline": { type: "boolean" } },
      strict: true,
      allowPositionals: false,
    });
    return { base: values.base, update: values["update-baseline"] === true };
  } catch {
    console.error(USAGE);
    process.exit(2);
  }
}

if (import.meta.main) {
  const { base, update } = readArguments();
  process.exit(main(base, update));
}
