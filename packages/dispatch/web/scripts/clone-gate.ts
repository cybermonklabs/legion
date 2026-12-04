/**
 * The clone gate of dispatch://INFRA-7675 (finding F-dispatch-web-137): it refuses a new copy of
 * code, 50 tokens or more, in the production `.ts`, `.mts`, `.cts` and `.tsx` files of the
 * dashboard (`packages/dispatch/web/src`) and of the proof editor (`packages/proof-editor/src`),
 * and it refuses any growth of the committed baseline, `web/scripts/jscpd-baseline.json`, which
 * holds the copies that were there before the gate. A copy kept on purpose sits between a
 * `jscpd:ignore-start` mark whose comment says why and a `jscpd:ignore-end` mark. The removal of a
 * copy the baseline holds passes.
 *
 * `bun run check:clones [--base <rev>] [--update-baseline]`, from packages/dispatch; the script
 * runs jscpd and git in packages/dispatch whatever the caller's directory. It runs jscpd, the
 * version package.json pins, which it prints, with one list of options (JSCPD_OPTIONS) for the
 * gate and for `--update-baseline`, so the baseline is recorded with the options it is read with.
 * Each run does the three parts below and prints every fault it finds, each (but the `UNKNOWN`
 * line) as a GitHub annotation that reads as plain text off CI too:
 *
 * (1) The scan: jscpd reads the baseline on disk with `--fail-on-new-clones`. A clone whose
 *     fingerprint the baseline does not hold is new, and its line names both files by their paths
 *     below the repository's root, with their lines. A scan that read no file prints a line that
 *     starts `UNKNOWN`: it looked for no copy, so it fails.
 * (2) The marks: it reads each `jscpd:ignore-start` in the `.ts`, `.mts`, `.cts` and `.tsx` files
 *     under the two `src` folders that git tracks, or that are untracked and not ignored by git,
 *     less the files the scan's SCAN_IGNORE patterns leave out (the tests), and each mark it reads
 *     carries a reason in its own comment: a letter or a digit in the text after the mark, up to
 *     the end of that comment where the mark sits in a block comment (or to the end of the line,
 *     where the comment does not close on it), and to the end of the line in a line comment.
 * (3) The ratchet: the baseline on disk holds no fingerprint that the base's baseline does not
 *     hold, and no fingerprint more times than the base's does, so the file only shrinks. A swap
 *     of one fingerprint for a new one at the same total fails. Without it, `--update-baseline`
 *     would record a new copy and the scan would pass it. The base is `--base <rev>` where given;
 *     on CI, by GITHUB_EVENT_NAME, the merge group's `merge_group.base_sha`, the first parent of a
 *     pull request's merge ref (on `pull_request`, and on `pull_request_review`, the event of the
 *     approval-time run that .github/workflows/large-pr-lanes.yaml calls ci.yaml under), and HEAD
 *     itself on a schedule or workflow_dispatch run, which names no base; and on a local run (no
 *     GITHUB_EVENT_NAME) `git merge-base HEAD origin/main`. A base
 *     commit the checkout lacks is fetched from origin as
 *     .github/scripts/check-daemon-api-contract.sh fetches one. A base with no baseline passes.
 *
 * `--update-baseline` first rewrites the baseline from the tree on disk (jscpd's own
 * `--update-baseline`), then runs the three parts, so the ratchet still refuses a baseline that
 * grew. Run it after removing a copy and commit the file it writes; never edit the file by hand.
 *
 * It exits 0 when every part passes, 1 when a part failed (a fault, a read that failed, or a scan
 * that read no file), and 2 with a usage line on an argument it does not know.
 */
import { mkdtempSync, readFileSync, realpathSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { isAbsolute, join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";

/** packages/dispatch, where jscpd and git run; its real path, as git and jscpd print paths. */
const PACKAGE_DIR = realpathSync(resolve(import.meta.dir, "..", ".."));

/** The baseline, below PACKAGE_DIR. */
const BASELINE = "web/scripts/jscpd-baseline.json";

/** The folders scanned, below PACKAGE_DIR. */
const SCAN_ROOTS = ["web/src", "../proof-editor/src"] as const;

/** The extensions of the files the scan reads: jscpd 5.4.3 reads `.ts`, `.mts` and `.cts` as
 *  typescript and `.tsx` as tsx. The gate passes them to jscpd as `--pattern`, so the scan reads
 *  no file of an extension this list does not name, and the marks' read takes the same list. */
const SCAN_EXTENSIONS = ["ts", "mts", "cts", "tsx"] as const;

/** The files the scan leaves out, the tests; jscpd's `--ignore` and the marks' read both take
 *  this list, so a mark in a file the scan does not read is no mark the gate reads. */
const SCAN_IGNORE = ["**/*.test.*", "**/__tests__/**"] as const;

/** The options of every jscpd run here, the gate's and `--update-baseline`'s: one list, so the
 *  baseline is recorded with the options it is read with. The paths come first, since
 *  `--fail-on-new-clones` takes an optional number. `--absolute`: jscpd prints a path below the
 *  folder it scanned, so `web/src/lib/x.ts` and `../proof-editor/src/lib/x.ts` both print as
 *  `lib/x.ts`; an absolute path is turned into a path below the repository's root instead. */
const JSCPD_OPTIONS: readonly string[] = [
  ...SCAN_ROOTS,
  "--min-tokens",
  "50",
  "--format",
  "typescript,tsx",
  "--pattern",
  `**/*.{${SCAN_EXTENSIONS.join(",")}}`,
  "--ignore",
  SCAN_IGNORE.join(","),
  "--no-colors",
  "--absolute",
  "--fail-on-empty",
  "--baseline",
  BASELINE,
];

/** The mark that opens a copy kept on purpose; the closing one is `jscpd:ignore-end`. */
const MARK_START = "jscpd:ignore-start";

const USAGE = "usage: bun run check:clones [--base <rev>] [--update-baseline]";

/** What to do about a new copy, in each fault that names one. */
const ADVICE =
  "remove the copy, or keep it between a `// jscpd:ignore-start -- <why>` line that says why and a `// jscpd:ignore-end` line";

/** What to do about a baseline that grew, in each fault that names a fingerprint. */
const RATCHET_ADVICE =
  "the baseline only shrinks: remove the new copy or mark it, then write the baseline again with `bun run check:clones --update-baseline`";

/** A baseline as jscpd writes it: `{"version": 1, "fingerprints": {"<fingerprint>": <count>}}`. */
interface Baseline {
  readonly version: 1;
  readonly fingerprints: ReadonlyMap<string, number>;
}

/** A fault, printed at once and counted: a whole line, an annotation or an `UNKNOWN` line. */
type Fault = (line: string) => void;

interface Ran {
  code: number;
  stdout: string;
  stderr: string;
}

/** A base commit and what it is, or why none could be read. */
type Base = { sha: string; what: string } | { error: string };

/** One side's baseline: absent, unreadable (and why), or read. */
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

/** `text` parsed as JSON, or why it is not JSON. */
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

/** `command` run in PACKAGE_DIR with its output kept. GIT_TERMINAL_PROMPT=0, so a fetch that needs
 *  credentials fails by name rather than waiting on a prompt no one answers. */
function run(command: string[]): Ran {
  try {
    const done = Bun.spawnSync({
      cmd: command,
      cwd: PACKAGE_DIR,
      env: { ...process.env, GIT_TERMINAL_PROMPT: "0" },
      stdout: "pipe",
      stderr: "pipe",
    });
    return { code: done.exitCode, stdout: done.stdout.toString(), stderr: done.stderr.toString() };
  } catch (error) {
    return { code: -1, stdout: "", stderr: `${command[0]} could not be run: ${String(error)}` };
  }
}

function git(args: string[]): Ran {
  return run(["git", ...args]);
}

/** How a command that failed failed, on one line. */
function said(command: string, done: Ran): string {
  return `${command} exited ${done.code} (${oneLine(done.stderr || done.stdout) || "no output"})`;
}

/** `path` below the repository's root, as `git diff --name-only` names a file, where it is under
 *  that root, and as given otherwise. */
function repoPath(top: string, path: string): string {
  const below = relative(top, path);
  return below.startsWith("..") || isAbsolute(below) ? path : below;
}

/** The jscpd that `bun install` linked: packages/dispatch's, else the repository root's. */
function findJscpd(top: string): string | null {
  const bins = [join(PACKAGE_DIR, "node_modules", ".bin"), join(top, "node_modules", ".bin")];
  return Bun.which("jscpd", { PATH: bins.join(":") });
}

/** A baseline's text read as jscpd writes it, or why it is not one. */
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

/** jscpd's json report, or why it is not one this script reads. */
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

/** `--update-baseline`: jscpd rewrites the baseline from the tree on disk and prints how many
 *  fingerprints it added and removed. */
function updateBaseline(jscpd: string, baselinePath: string, fault: Fault): void {
  const done = Bun.spawnSync({
    cmd: [jscpd, ...JSCPD_OPTIONS, "--update-baseline", "--reporters", "silent"],
    cwd: PACKAGE_DIR,
    stdout: "inherit",
    stderr: "inherit",
  });
  if (done.exitCode !== 0) {
    fault(
      annotation(
        `clone baseline: jscpd --update-baseline exited ${done.exitCode}, so ${baselinePath} may not hold this tree's clones`,
        baselinePath
      )
    );
  }
}

/** Part (1): jscpd over the two folders with the baseline on disk; each new clone is a fault. */
function scan(jscpd: string, top: string, fault: Fault): void {
  const out = mkdtempSync(join(tmpdir(), "clone-gate-"));
  try {
    const done = run([
      jscpd,
      ...JSCPD_OPTIONS,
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
  } finally {
    rmSync(out, { recursive: true, force: true });
  }
}

/** Part (2): each `jscpd:ignore-start` mark under the two folders, in a file the scan reads, says
 *  why in its own comment. */
function marks(fault: Fault): void {
  const pathspecs = SCAN_ROOTS.flatMap((root) => SCAN_EXTENSIONS.map((ext) => `${root}/*.${ext}`));
  const unscanned = SCAN_IGNORE.map((pattern) => new Bun.Glob(pattern));
  const done = git([
    "grep",
    "-z",
    "-n",
    "-I",
    "--untracked",
    "--full-name",
    "-e",
    MARK_START,
    "--",
    ...pathspecs,
  ]);
  // git grep exits 1 when no line matches.
  if (done.code !== 0 && done.code !== 1) {
    fault(annotation(`clone marks: could not read the marks: ${said("git grep", done)}`));
    return;
  }
  let found = 0;
  let bare = 0;
  for (const record of done.stdout.split("\n")) {
    if (record === "") continue;
    const [path = "", line = "", ...text] = record.split("\0");
    if (unscanned.some((glob) => glob.match(path))) continue;
    const content = text.join("\0");
    const at = content.indexOf(MARK_START);
    const before = content.slice(0, at);
    const after = content.slice(at + MARK_START.length);
    // A mark inside a block comment says why up to that comment's `*/`, or to the line's end
    // where the comment does not close on it; a mark in a line comment, in the rest of its line.
    const open = before.lastIndexOf("/*");
    const inBlock = open !== -1 && !before.includes("*/", open + 2);
    const close = inBlock ? after.indexOf("*/") : -1;
    const reason = close === -1 ? after : after.slice(0, close);
    found += 1;
    if (!/[\p{L}\p{N}]/u.test(reason)) {
      bare += 1;
      fault(
        annotation(
          `${path}:${line}: this ${MARK_START} mark gives no reason: write in its comment why the copy it opens stays, as \`// ${MARK_START} -- <why>\``,
          path,
          Number(line)
        )
      );
    }
  }
  if (found === 0) {
    console.log(`clone marks: no ${MARK_START} mark`);
    return;
  }
  console.log(`clone marks: ${found} ${MARK_START} marks, ${bare} without a reason`);
}

/** A commit of the checkout's, or a fetch of it from origin where the checkout lacks it: one
 *  commit deep in a shallow checkout, and in any case without blobs, so it carries its trees and
 *  a blob read later is fetched alone. */
function fetched(sha: string, what: string): Base {
  const commit = `${sha}^{commit}`;
  if (git(["cat-file", "-e", commit]).code === 0) return { sha, what };
  const shallow = git(["rev-parse", "--is-shallow-repository"]);
  if (shallow.code !== 0) {
    return {
      error: `could not read whether this checkout is shallow: ${said("git rev-parse", shallow)}`,
    };
  }
  const depth = shallow.stdout.trim() === "true" ? ["--depth=1"] : [];
  const done = git(["fetch", "--no-tags", "--filter=blob:none", ...depth, "origin", sha]);
  if (done.code !== 0) return { error: `could not fetch ${what}: ${said("git fetch", done)}` };
  if (git(["cat-file", "-e", commit]).code !== 0)
    return { error: `origin's fetch did not bring ${what}` };
  return { sha, what };
}

/** The commit the ratchet reads the base's baseline at; see the header's part (3). */
function baseCommit(given: string | undefined): Base {
  if (given !== undefined) {
    const done = git(["rev-parse", "--verify", "--end-of-options", `${given}^{commit}`]);
    if (done.code !== 0)
      return { error: `--base ${given} names no commit: ${said("git rev-parse", done)}` };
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
  if (event === "merge_group") {
    const path = process.env.GITHUB_EVENT_PATH;
    if (path === undefined || path === "")
      return { error: "a merge_group run has no GITHUB_EVENT_PATH" };
    let payload: unknown;
    try {
      payload = JSON.parse(readFileSync(path, "utf8"));
    } catch (error) {
      return { error: `could not read the event payload at ${path}: ${oneLine(String(error))}` };
    }
    const sha =
      isObject(payload) && isObject(payload.merge_group) ? payload.merge_group.base_sha : undefined;
    if (typeof sha !== "string" || sha === "") {
      return { error: `the event payload at ${path} has no merge_group.base_sha` };
    }
    return fetched(sha, `the commit the queue built this group on (${sha})`);
  }
  if (event === "pull_request" || event === "pull_request_review") {
    // The checkout is one commit deep, which grafts HEAD's parents away: `git rev-parse HEAD^1`
    // answers as if the merge ref had none. The commit object keeps them. A merge ref is a merge
    // commit, so a HEAD with fewer than two parents is no merge ref.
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
    return fetched(first, `${what} (${first})`);
  }
  if (event === "schedule" || event === "workflow_dispatch") {
    const done = git(["rev-parse", "--verify", "HEAD^{commit}"]);
    if (done.code !== 0) return { error: `could not read HEAD: ${said("git rev-parse", done)}` };
    const sha = done.stdout.trim();
    console.log(
      `clone baseline: a ${event} run names no base, so the head commit ${sha.slice(0, 12)} is its own base`
    );
    return { sha, what: `HEAD (${sha})` };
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

/** Part (3): the baseline on disk holds nothing the base's does not, as `compareBaselines` says. */
function ratchet(given: string | undefined, path: string, fault: Fault): void {
  const base = baseCommit(given);
  const head = headSide(path);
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

  const jscpd = findJscpd(top);
  if (jscpd === null) {
    fault(
      annotation(
        "clone gate: jscpd is in neither packages/dispatch/node_modules/.bin nor the repository root's: run `bun install`"
      )
    );
  } else {
    const version = run([jscpd, "--version"]);
    if (version.code === 0) {
      console.log(`clone gate: ${version.stdout.trim()}`);
    } else {
      fault(
        annotation(
          `clone gate: could not read jscpd's version: ${said("jscpd --version", version)}`
        )
      );
    }
    if (update) updateBaseline(jscpd, baselinePath, fault);
    scan(jscpd, top, fault);
  }
  marks(fault);
  ratchet(given, baselinePath, fault);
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
