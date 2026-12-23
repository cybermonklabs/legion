import {
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  type Stats,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { extname, isAbsolute, join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";

const PACKAGE_DIR = realpathSync(resolve(import.meta.dir, "..", ".."));

const BASELINE = "web/scripts/jscpd-baseline.json";

const SCAN_ROOTS = ["web/src", "../proof-editor/src"] as const;

const SCAN_EXTENSIONS: ReadonlySet<string> = new Set([".ts", ".mts", ".cts", ".tsx"]);

const SCAN_IGNORE = ["**/*.test.*", "**/__tests__/**"] as const;

const MAX_FILE_BYTES = 4 * 1024 * 1024;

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

const MARK_START = "jscpd:ignore-start";

const USAGE = "usage: bun run check:clones [--base <rev>] [--update-baseline]";

const BASE_SCRIPT = ".github/scripts/edited-migrations-base.sh";

const ADVICE =
  "remove the copy, or put it between a `jscpd:ignore-start` mark that says why on its line and a `jscpd:ignore-end` mark; an edit inside a copy the baseline holds reads as a new copy too, and passes only in the same two ways";

const RATCHET_ADVICE =
  "the baseline only shrinks, and an edit inside a copy it holds makes a new fingerprint: remove the copy, or put it between a `jscpd:ignore-start` mark that says why on its line and a `jscpd:ignore-end` mark; after removing a copy, write the baseline again with `bun run check:clones --update-baseline`";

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

function annotation(message: string, file?: string, line?: number): string {
  const escaped = (text: string): string =>
    text.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A");
  const where =
    file === undefined
      ? ""
      : ` file=${escaped(file).replaceAll(":", "%3A").replaceAll(",", "%2C")}${line === undefined ? "" : `,line=${line}`}`;
  return `::error${where}::${escaped(message)}`;
}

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

function repoPath(top: string, path: string): string {
  const below = relative(top, path);
  return below.startsWith("..") || isAbsolute(below) ? path : below;
}

function findJscpd(top: string): string | null {
  const bins = [join(PACKAGE_DIR, "node_modules", ".bin"), join(top, "node_modules", ".bin")];
  return Bun.which("jscpd", { PATH: bins.join(":") });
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

function describeBaseline(baseline: Baseline | null): string {
  if (baseline === null) return "none";
  let clones = 0;
  for (const count of baseline.fingerprints.values()) clones += count;
  return `${clones} clones (${baseline.fingerprints.size} fingerprints)`;
}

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

function updateBaseline(
  jscpd: string,
  paths: readonly string[],
  baselinePath: string,
  fault: Fault
): void {
  inRunDirectory((options) => {
    const done = Bun.spawnSync({
      cmd: [jscpd, ...paths, ...options, "--update-baseline", "--reporters", "silent"],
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
  });
}

function scan(jscpd: string, paths: readonly string[], top: string, fault: Fault): void {
  inRunDirectory((options, out) => {
    const done = run([
      jscpd,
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

function headSide(path: string): Side {
  try {
    return sideOf(readFileSync(join(PACKAGE_DIR, BASELINE), "utf8"));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return { kind: "none" };
    return { kind: "invalid", why: `${path} could not be read (${oneLine(String(error))})` };
  }
}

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
