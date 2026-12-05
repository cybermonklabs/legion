// The sleep policy of .github/scripts/check-biome-tree.sh, which runs this file after its own run of
// Biome. That run reports each real-clock sleep the rule .github/biome/no-test-sleep.grit finds in
// a test file, with its file and line. This file checks what would keep the rule from a test file
// it is for, in this order:
//
// 1. the matcher and the Bun list (.github/biome/bun-sleep-allowlist.json) exist, and so does
//    packages/dispatch/biome/fixed-waits.json, the configuration of the fixed-wait rule that holds
//    the two paths this rule leaves out;
// 2. the list parses, its keys are sorted, and each entry names a tracked test file in scope, with
//    one of the two categories and a reason of at least eight words; on every run, each key is one
//    of the 24 paths of the initial seed (SEED below);
// 3. the plugin runs: each configuration whose overrides name it gets a canary in each run, a test
//    file that holds one Bun.sleep call and is no tracked file, at a path that configuration holds
//    (the nearest one up its tree), its plugin override includes and leaves in, the linter is on
//    for, and Biome reads; one lint run of the canaries, under the tree's own configurations, must
//    report the rule's diagnostic on each. Biome 2.5.15 can skip a configured plugin and say
//    nothing (biomejs/biome#12955, fixed in 2.6.7), and reports a plugin that fails to run as an
//    info and exits 0 (#12851, fixed in 2.6.5), so Biome's own clean run does not show that the
//    rule ran. This is the first of this file's Biome runs, since a plugin Biome cannot load stops
//    the later ones. Each canary has a name of its run's own, and is removed before the next check
//    whatever Biome did;
// 4. Biome reads every tracked test file in scope: a verbose lint run over them lists each one
//    under "Files processed:", so no files.includes entry, .gitignore or linter turned off leaves
//    one out;
// 5. every tracked biome.json and biome.jsonc: the configuration of each unlisted test file (the
//    nearest one up its tree) has a plugin override whose includes take the file, and the linter is
//    on for it; the plugin override of each listed file's configuration leaves it out with exactly
//    one "!" entry; the root's plugin override leaves out its four scope paths, no plugin override
//    leaves out any other directory or glob, and the per-file "!" entries are the list's keys;
// 6. no comment of a test file in scope suppresses the rule;
// 7. the rule, alone in a configuration of its own, still reports a sleep in each listed file;
// 8. where the base holds a list, the list holds no key that the list at the base lacks. The base
//    is BIOME_SLEEP_BASE where it is set; on a pull request, the merge base of its head with
//    origin/main; on a merge group, the commit the queue built the group on; on any other event,
//    none. With no base, or a base that holds no list, the seed of item 2 is the only limit: such
//    a run validates the list against the seed alone, and proves no shrink-only result.
//
// A test file in scope is a tracked *.test.ts, *.test.tsx or *.e2e.ts file outside
// packages/dispatch/e2e and packages/dispatch/web/src, which the fixed-wait rule holds.
//
// Prints each problem as "check-biome-tree: <where>: <what>", then the configurations whose canary
// the plugin reported, and then one line with the count of problems, or that the policy is clean,
// and what the list was compared with: the seed alone, or the seed and the list at the base. Exits
// 0 when the policy holds, 1 when it breaks a rule, naming each, and 2 when it cannot read the
// policy: a file missing or not JSON, a base it cannot read, a list at the base that is not JSON,
// or a Biome output it cannot parse. A canary run that exits non-zero and prints no report, as
// Biome 2.5.15 does when it cannot compile the matcher, is a canary the plugin did not report.
//
// Run from anywhere, after `bun install`: bun .github/scripts/check-biome-tree-sleeps.ts
import { randomUUID } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { isAbsolute, join, posix, relative } from "node:path";
import ts from "typescript";

const ROOT = join(import.meta.dir, "..", "..");
const MATCHER = ".github/biome/no-test-sleep.grit";
const LIST = ".github/biome/bun-sleep-allowlist.json";
const FIXED_WAITS = "packages/dispatch/biome/fixed-waits.json";
const BIOME = "node_modules/.bin/biome";
const SUFFIXES = [".test.ts", ".test.tsx", ".e2e.ts"];
const LEFT_TO_FIXED_WAITS = ["packages/dispatch/e2e/", "packages/dispatch/web/src/"];
// The root's plugin override leaves out the two paths of the fixed-wait rule and the two packages
// whose own configurations run this rule, since a root override does not reach their files.
const SCOPE_EXCLUSIONS = [
  "packages/dispatch/e2e/**",
  "packages/dispatch/web/src/**",
  "packages/claude-envoy/**",
  "packages/test-fixtures/**",
];
const CATEGORIES = ["outside-process-or-server", "timing-as-subject"];
const LEAST_REASON_WORDS = 8;
// The initial seed: the 24 test files the Bun list may hold, each the seed path of a row of the
// table "Initial Bun seed" in the spec of dispatch://INFRA-7832, whose evidence is main at
// d679cfeb6efb6d31582c7a8b5ec4502cc63be8fd. It is fixed here: no run reads it from the list, from a
// scan or from that commit, and no flag turns it off. Every run refuses a key outside it, so a test
// file that is not here, a new or a renamed one too, converts its sleeps rather than joining the
// list. A file that leaves the list stays here: the list at the base keeps it from coming back.
const SEED: ReadonlySet<string> = new Set([
  "packages/claude-envoy/tests/answers-hook.test.ts",
  "packages/claude-envoy/tests/channel-fatal-exit.test.ts",
  "packages/claude-envoy/tests/codex-real.test.ts",
  "packages/claude-envoy/tests/codex-reopen.test.ts",
  "packages/claude-envoy/tests/codex-session.test.ts",
  "packages/claude-envoy/tests/envoy-channel-reopen.test.ts",
  "packages/claude-envoy/tests/envoy-channel-start-reopen.test.ts",
  "packages/claude-envoy/tests/open-asks-hook.test.ts",
  "packages/claude-envoy/tests/process-exit.test.ts",
  "packages/envoy-client/src/__tests__/ci-results.live.test.ts",
  "packages/envoy-client/src/__tests__/dispatch-proxy-process.test.ts",
  "packages/envoy-client/src/__tests__/dispatch-proxy.test.ts",
  "packages/envoy-client/src/__tests__/dispatch-token-files.test.ts",
  "packages/envoy-client/src/__tests__/envoy-config.test.ts",
  "packages/envoy-client/src/__tests__/nats-credential.test.ts",
  "packages/envoy-client/src/__tests__/nats-redial.test.ts",
  "packages/envoy-client/src/__tests__/session-reply-grant.test.ts",
  "packages/pi-envoy/extensions/envoy.test.ts",
  "packages/pi-legion/extensions/legion-phase-stall-omp.test.ts",
  "packages/pi-legion/scripts/skill-scenarios/rig.test.ts",
  "packages/test-fixtures/src/process-end.test.ts",
  "scripts/e2e/lib/dispatch-thread-pages.test.ts",
  "scripts/e2e/lib/install-model-gateway.test.ts",
  "scripts/sessions/__tests__/message-wait.test.ts",
]);
const SEEDED = `the initial seed of ${SEED.size} paths`;
// The nine comments that would silence the rule: a biome-ignore, biome-ignore-all or
// a biome-ignore-start comment with the category lint, lint/plugin or lint/plugin/no-test-sleep.
// Biome 2.5.15 silences the rule with eight of them (a range that starts with the category lint
// leaves it standing), and this check refuses all nine. A category of one other rule, such as
// lint/suspicious/noExplicitAny, is none.
const SUPPRESSION =
  /\bbiome-ignore(?:-all|-start)?\s+(?:lint(?:\/plugin(?:\/no-test-sleep)?)?)(?=[\s:(]|$)/;
const GLOB = /[*?[\]{}]/;
// The most bytes of paths one Biome command line takes, well under the kernel's argument limit.
const ARGUMENT_BYTES = 100_000;
// The canary each configuration that runs the plugin gets in each run: a test file with one
// Bun.sleep call, which the rule reports, written as the harness writes its sleepy test files.
const CANARY = [
  'import { test } from "bun:test";',
  "",
  'test("canary", async () => {',
  "  await Bun.sleep(1);",
  "});",
  "",
].join("\n");
// How the message of each diagnostic of the rule starts (register_diagnostic in the matcher).
const RULE_MESSAGE = "no-test-sleep: ";

/** A policy this check cannot read, which it exits 2 for: what it would hold the tree to is unknown. */
class Unreadable extends Error {}

const problems: string[] = [];

function problem(where: string, what: string): void {
  problems.push(`${where}: ${what}`);
}

type Run = { readonly exitCode: number; readonly stdout: string; readonly stderr: string };
type Json = Record<string, unknown>;
type Config = { readonly path: string; readonly dir: string; readonly json: Json };
type Base = { readonly sha: string; readonly label: string };

function isObject(value: unknown): value is Json {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function strings(value: unknown): string[] {
  return Array.isArray(value)
    ? value.filter((item): item is string => typeof item === "string")
    : [];
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function environment(): Record<string, string> {
  const env: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (value !== undefined) env[key] = value;
  }
  env.GIT_TERMINAL_PROMPT = "0";
  return env;
}

function run(argv: readonly string[], cwd = ROOT): Run {
  const done = Bun.spawnSync([...argv], {
    cwd,
    env: environment(),
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    exitCode: done.exitCode,
    stdout: done.stdout.toString(),
    stderr: done.stderr.toString(),
  };
}

/** What a failed command said, on one line, or its exit status where it said nothing. */
function said(done: Run): string {
  const text = done.stderr.trim() || done.stdout.trim() || `exit ${done.exitCode}`;
  return text.replace(/\s*\n\s*/g, " ");
}

/** git's output, trimmed; throws, naming what it could not do, where git fails. */
function git(args: readonly string[], what: string, cwd = ROOT): string {
  const done = run(["git", ...args], cwd);
  if (done.exitCode !== 0) throw new Unreadable(`could not ${what}: ${said(done)}`);
  return done.stdout.trim();
}

/** The batches of `paths` that each fit on one command line. */
function batches(paths: readonly string[]): string[][] {
  const all: string[][] = [];
  let batch: string[] = [];
  let bytes = 0;
  for (const path of paths) {
    if (batch.length > 0 && bytes + path.length + 1 > ARGUMENT_BYTES) {
      all.push(batch);
      batch = [];
      bytes = 0;
    }
    batch.push(path);
    bytes += path.length + 1;
  }
  if (batch.length > 0) all.push(batch);
  return all;
}

function readList(text: string, where: string): Json {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (error) {
    throw new Unreadable(`${where} is not JSON (${message(error)})`);
  }
  const entries = isObject(parsed) ? parsed.entries : undefined;
  if (!isObject(entries)) throw new Unreadable(`${where} holds no "entries" object`);
  return entries;
}

/** Each entry's problems, a key outside the initial seed among them; returns the keys that name a
 *  test file in scope. */
function checkEntries(entries: Json, tracked: ReadonlySet<string>, scope: ReadonlySet<string>) {
  const keys = Object.keys(entries);
  const listed: string[] = [];
  keys.forEach((key, i) => {
    const before = keys[i - 1];
    if (before !== undefined && !(before < key)) {
      problem(LIST, `${key}: listed after ${before}, so the keys are not sorted`);
    }
    if (scope.has(key)) {
      listed.push(key);
    } else if (!tracked.has(key) || !existsSync(join(ROOT, key))) {
      problem(LIST, `${key}: no tracked file`);
    } else if (!SUFFIXES.some((suffix) => key.endsWith(suffix))) {
      problem(LIST, `${key}: no test file of a suffix the rule reads (${SUFFIXES.join(", ")})`);
    } else {
      problem(
        LIST,
        `${key}: under packages/dispatch/e2e or packages/dispatch/web/src, which the fixed-wait rule holds and this rule leaves out`
      );
    }
    if (!SEED.has(key)) {
      problem(LIST, `${key}: outside ${SEEDED}, so the list cannot hold it; convert its sleeps`);
    }
    const entry = entries[key];
    if (!isObject(entry)) {
      problem(LIST, `${key}: its entry is not an object`);
      return;
    }
    if (typeof entry.category !== "string" || !CATEGORIES.includes(entry.category)) {
      const category = entry.category === undefined ? "none" : JSON.stringify(entry.category);
      problem(LIST, `${key}: category ${category} is neither ${CATEGORIES.join(" nor ")}`);
    }
    if (typeof entry.reason !== "string" || entry.reason.trim() === "") {
      problem(LIST, `${key}: no reason`);
    } else {
      const words = entry.reason.trim().split(/\s+/).length;
      if (words < LEAST_REASON_WORDS) {
        problem(
          LIST,
          `${key}: a reason of ${words} words, under the ${LEAST_REASON_WORDS} a reason takes`
        );
      }
    }
  });
  return listed;
}

/** Each test file of `files` that a verbose lint run does not list under "Files processed:". One
 *  rule that reads syntax alone is enough to list them, and leaves out the project scan the
 *  type-aware rules start, which takes most of a run over every test file of the tree. */
function checkDiscovery(files: readonly string[]): void {
  const processed = new Set<string>();
  for (const batch of batches(files)) {
    const done = run([
      BIOME,
      "lint",
      "--verbose",
      "--colors=off",
      "--max-diagnostics=none",
      "--only=suspicious/noDebugger",
      ...batch,
    ]);
    const lines = `${done.stdout}\n${done.stderr}`.split("\n");
    const header = lines.findIndex((line) => line.trimEnd().endsWith("Files processed:"));
    if (header < 0) {
      throw new Unreadable(
        `Biome's verbose run printed no "Files processed:" list (it exited ${done.exitCode}), so this check cannot tell which test files Biome reads`
      );
    }
    for (const line of lines.slice(header + 1)) {
      const item = /^\s*- (.+)$/.exec(line);
      if (item?.[1] !== undefined) {
        processed.add(item[1].trimEnd());
      } else if (line.trim() !== "" && !line.includes("The list is empty.")) {
        break;
      }
    }
  }
  for (const file of files) {
    if (!processed.has(file)) {
      problem(
        file,
        "Biome does not read this test file: a files.includes entry, a .gitignore or a linter turned off leaves it out, so the rule never runs on it"
      );
    }
  }
}

function parseConfig(path: string, text: string): Json {
  let parsed: unknown;
  if (path.endsWith(".jsonc")) {
    const read = ts.parseConfigFileTextToJson(path, text);
    if (read.error !== undefined) {
      throw new Unreadable(
        `${path} is not JSONC (${ts.flattenDiagnosticMessageText(read.error.messageText, " ")})`
      );
    }
    parsed = read.config;
  } else {
    try {
      parsed = JSON.parse(text);
    } catch (error) {
      throw new Unreadable(`${path} is not JSON (${message(error)})`);
    }
  }
  if (!isObject(parsed)) throw new Unreadable(`${path} is not a JSON object`);
  return parsed;
}

/** A file's text, or undefined where it does not exist; any other failure to read it throws. */
function readIfPresent(path: string): string | undefined {
  try {
    return readFileSync(join(ROOT, path), "utf8");
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;
    throw error;
  }
}

/** Every tracked Biome configuration, by its directory ("" for the root). */
function readConfigs(tracked: ReadonlySet<string>): Map<string, Config> {
  const configs = new Map<string, Config>();
  const paths = [...tracked].filter((path) => {
    const name = posix.basename(path);
    return name === "biome.json" || name === "biome.jsonc";
  });
  for (const path of paths.sort()) {
    const dir = posix.dirname(path) === "." ? "" : posix.dirname(path);
    if (configs.has(dir)) continue;
    const text = readIfPresent(path);
    if (text === undefined) continue;
    configs.set(dir, { path, dir, json: parseConfig(path, text) });
  }
  return configs;
}

/** The configuration a file is under: the nearest one up its tree. */
function ownerOf(file: string, configs: ReadonlyMap<string, Config>): Config | undefined {
  let dir = posix.dirname(file);
  for (;;) {
    const key = dir === "." ? "" : dir;
    const config = configs.get(key);
    if (config !== undefined || key === "") return config;
    dir = posix.dirname(dir);
  }
}

/** A path a configuration names, from the repository root. */
function resolved(config: Config, path: string): string {
  return posix.normalize(posix.join(config.dir === "" ? "." : config.dir, path));
}

function overridesOf(json: Json): Json[] {
  return Array.isArray(json.overrides) ? json.overrides.filter(isObject) : [];
}

function pluginOverrides(config: Config): Json[] {
  return overridesOf(config.json).filter((override) =>
    strings(override.plugins).some((plugin) => resolved(config, plugin) === MATCHER)
  );
}

const globs = new Map<string, Bun.Glob>();

/** Whether one pattern of Biome's takes the path: a glob, or a path that names the file itself or
 *  a directory above it. */
function matches(pattern: string, path: string): boolean {
  const bare = pattern.replace(/^\.\//, "");
  if (!GLOB.test(bare)) {
    const named = bare.replace(/\/+$/, "");
    return path === named || path.startsWith(`${named}/`);
  }
  let glob = globs.get(bare);
  if (glob === undefined) {
    glob = new Bun.Glob(bare);
    globs.set(bare, glob);
  }
  return glob.match(path);
}

/** Whether an includes list takes the path: any of its patterns does, and none of its "!" ones. An
 *  override with no includes takes no file, as Biome reads it. */
function includes(patterns: unknown, path: string): boolean {
  const all = strings(patterns);
  const kept = all.filter((pattern) => !pattern.startsWith("!"));
  const dropped = all.filter((pattern) => pattern.startsWith("!")).map((p) => p.replace(/^!+/, ""));
  return (
    kept.some((pattern) => matches(pattern, path)) &&
    !dropped.some((pattern) => matches(pattern, path))
  );
}

/** Whether the linter, and so a plugin, runs on the path under the configuration: its linter (the
 *  root's first, where it extends the root), then every override that takes the path, in order.
 *  An inherited override's globs read the path from the nested configuration's directory. */
function linterOn(config: Config, root: Config | undefined, path: string): boolean {
  const layers =
    config.json.extends === "//" && root !== undefined && root !== config
      ? [root.json, config.json]
      : [config.json];
  let on = true;
  let only: unknown;
  for (const json of layers) {
    const linter = isObject(json.linter) ? json.linter : {};
    if (typeof linter.enabled === "boolean") on = linter.enabled;
    if (Array.isArray(linter.includes)) only = linter.includes;
  }
  for (const json of layers) {
    for (const override of overridesOf(json)) {
      if (!includes(override.includes, path)) continue;
      const linter = isObject(override.linter) ? override.linter : {};
      if (typeof linter.enabled === "boolean") on = linter.enabled;
    }
  }
  return on && (only === undefined || includes(only, path));
}

/** What a "!" entry of a plugin override leaves out where it is not one file: a force-ignore, a
 *  glob or a directory; undefined for one file. */
function exclusionKind(
  body: string,
  path: string,
  directories: ReadonlySet<string>
): string | undefined {
  if (body.startsWith("!")) return "a force-ignore";
  if (GLOB.test(body)) return "a glob";
  if (body.endsWith("/") || directories.has(path)) return "a directory";
  return undefined;
}

function checkConfigurations(
  configs: ReadonlyMap<string, Config>,
  files: readonly string[],
  entries: Json,
  listed: ReadonlySet<string>,
  tracked: ReadonlySet<string>
): void {
  const directories = new Set<string>();
  for (const path of tracked) {
    for (let dir = posix.dirname(path); dir !== "."; dir = posix.dirname(dir)) directories.add(dir);
  }
  // Each per-file "!" entry of a plugin override, from the repository root.
  const leftOut: { readonly path: string; readonly config: Config }[] = [];
  for (const config of configs.values()) {
    for (const override of pluginOverrides(config)) {
      const seenScopeExclusions = new Set<string>();
      for (const entry of strings(override.includes)) {
        if (!entry.startsWith("!")) continue;
        const body = entry.slice(1).replace(/^\.\//, "");
        if (config.dir === "" && SCOPE_EXCLUSIONS.includes(body)) {
          seenScopeExclusions.add(body);
          continue;
        }
        const path = resolved(config, body);
        const kind = exclusionKind(body, path, directories);
        if (kind !== undefined) {
          problem(
            config.path,
            `the plugin override leaves out "${entry}", ${kind}; a plugin override leaves out the root's four scope paths and single listed files, and nothing else`
          );
          continue;
        }
        leftOut.push({ path, config });
      }
      if (config.dir !== "") continue;
      for (const exclusion of SCOPE_EXCLUSIONS) {
        if (!seenScopeExclusions.has(exclusion)) {
          problem(
            config.path,
            `the plugin override does not leave out "!${exclusion}", one of the four paths the root override leaves out`
          );
        }
      }
    }
  }
  const seen = new Set<string>();
  for (const { path, config } of leftOut) {
    if (seen.has(path)) {
      problem(config.path, `the plugin overrides leave out ${path} more than once`);
      continue;
    }
    seen.add(path);
    if (!Object.hasOwn(entries, path)) {
      problem(
        config.path,
        `the plugin override leaves out ${path}, which ${LIST} does not list, so the rule skips it with no reason`
      );
    }
  }
  for (const key of Object.keys(entries)) {
    if (!seen.has(key)) problem(LIST, `${key}: listed, but no plugin override leaves it out`);
  }

  const root = configs.get("");
  for (const file of files) {
    const config = ownerOf(file, configs);
    if (config === undefined) {
      problem(file, "no Biome configuration holds this test file");
      continue;
    }
    const path = config.dir === "" ? file : file.slice(config.dir.length + 1);
    if (listed.has(file)) {
      const own = leftOut.filter((entry) => entry.config === config && entry.path === file).length;
      if (own !== 1) {
        problem(
          file,
          `listed, so the plugin override of ${config.path} must leave it out with exactly one "!${path}" entry, and it has ${own}`
        );
      }
      continue;
    }
    const overrides = pluginOverrides(config);
    if (overrides.length === 0) {
      problem(
        file,
        `${config.path} holds no override whose plugins name ${MATCHER}, so the rule does not run on this file`
      );
    } else if (!overrides.some((override) => includes(override.includes, path))) {
      problem(
        file,
        `no plugin override of ${config.path} includes this file, so the rule does not run on it`
      );
    } else if (!linterOn(config, root, path)) {
      problem(
        file,
        `the linter is off for this file under ${config.path}, so the rule does not run on it`
      );
    }
  }
}

/** The file's parse and each of its comments, as its start and end. TypeScript's parser finds
 *  them as `.github/scripts/ci_citations_code.ts#codeOf` does: the comment ranges of each token's
 *  trivia, the trailing and the leading ones, up to where the token starts, JSDoc nodes skipped.
 *  So the text of a string, a template or a regular expression is never read as a comment. */
function commentsOf(
  path: string,
  text: string
): { readonly file: ts.SourceFile; readonly comments: [number, number][] } {
  const kind = path.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true, kind);
  const comments = new Map<number, number>();
  const visit = (node: ts.Node): void => {
    if (node.kind >= ts.SyntaxKind.FirstJSDocNode && node.kind <= ts.SyntaxKind.LastJSDocNode) {
      return;
    }
    const children = node.getChildren(file);
    if (children.length > 0) {
      for (const child of children) {
        visit(child);
      }
      return;
    }
    const start = node.getStart(file);
    const ranges = [
      ...(ts.getTrailingCommentRanges(text, node.pos) ?? []),
      ...(ts.getLeadingCommentRanges(text, node.pos) ?? []),
    ];
    for (const range of ranges) {
      if (range.end <= start) comments.set(range.pos, range.end);
    }
  };
  visit(file);
  return { file, comments: [...comments] };
}

function checkSuppressions(files: readonly string[]): void {
  for (const path of files) {
    const text = readFileSync(join(ROOT, path), "utf8");
    if (!text.includes("biome-ignore")) continue;
    const { file, comments } = commentsOf(path, text);
    for (const [pos, end] of comments) {
      const found = SUPPRESSION.exec(text.slice(pos, end));
      if (found === null) continue;
      const line = file.getLineAndCharacterOfPosition(pos + found.index).line + 1;
      problem(
        `${path}:${line}`,
        `a comment that suppresses the rule no-test-sleep ("${found[0]}"); convert the wait, or list the file with its reason`
      );
    }
  }
}

/** The file a diagnostic of Biome's JSON report names, from the repository root, or "". */
function diagnosticFile(diagnostic: Json): string {
  const location = isObject(diagnostic.location) ? diagnostic.location : {};
  const named = isObject(location.path) ? location.path.file : location.path;
  if (typeof named !== "string" || named === "") return "";
  return posix.normalize(isAbsolute(named) ? relative(ROOT, named) : named);
}

/** The diagnostics of a lint run's JSON report; throws, naming the run, where it printed no report
 *  or one this check cannot read. */
function reportOf(done: Run, what: string): unknown[] {
  let report: unknown;
  try {
    report = JSON.parse(done.stdout);
  } catch (error) {
    if (done.exitCode !== 0 && done.stdout.trim() === "") {
      throw new Unreadable(`${what} exited ${done.exitCode} and printed no report (${said(done)})`);
    }
    throw new Unreadable(`${what} printed a report that is not JSON (${message(error)})`);
  }
  const diagnostics = isObject(report) ? report.diagnostics : undefined;
  if (!Array.isArray(diagnostics)) {
    throw new Unreadable(`${what} printed a report with no diagnostics list`);
  }
  return diagnostics;
}

/** The file of each plugin diagnostic of a report that `counts` takes; throws, naming the run,
 *  where one of them names no file. */
function pluginFiles(
  diagnostics: readonly unknown[],
  what: string,
  counts: (diagnostic: Json) => boolean
): Set<string> {
  const files = new Set<string>();
  for (const diagnostic of diagnostics) {
    if (!isObject(diagnostic) || diagnostic.category !== "plugin" || !counts(diagnostic)) continue;
    const file = diagnosticFile(diagnostic);
    if (file === "") throw new Unreadable(`${what} printed a plugin diagnostic that names no file`);
    files.add(file);
  }
  return files;
}

/** The directory an includes pattern names before its first glob, from the configuration's
 *  directory: "" where it names none. */
function patternDir(pattern: string): string {
  const bare = pattern.replace(/^\.\//, "");
  const glob = bare.search(GLOB);
  const literal = glob < 0 ? bare : bare.slice(0, glob);
  const slash = literal.lastIndexOf("/");
  return slash < 0 ? "" : literal.slice(0, slash);
}

/** Whether the files.includes of a configuration, where it has one, take the path. */
function filesInclude(json: Json, path: string): boolean {
  const files = isObject(json.files) ? json.files : {};
  return !Array.isArray(files.includes) || includes(files.includes, path);
}

/** Where the canary of a configuration that runs the plugin goes, from the repository root: a path
 *  in a directory that exists, that the configuration holds (the nearest one up its tree), that
 *  one of its plugin overrides includes and none of their "!" entries leaves out, that the linter
 *  is on for, and that Biome reads: the files.includes of the configuration and of the root take
 *  it, and git does not ignore it. The directories tried are the configuration's own, each one a
 *  plugin override's includes name before their first glob, and each one of a test file in scope
 *  that the configuration holds; undefined where none of them holds such a path. */
function canaryPath(
  config: Config,
  configs: ReadonlyMap<string, Config>,
  files: readonly string[],
  name: string
): string | undefined {
  const root = configs.get("");
  const overrides = pluginOverrides(config);
  const dirs = new Set([""]);
  for (const override of overrides) {
    for (const pattern of strings(override.includes)) {
      if (!pattern.startsWith("!")) dirs.add(patternDir(pattern));
    }
  }
  for (const file of files) {
    if (ownerOf(file, configs) !== config) continue;
    const dir = posix.dirname(config.dir === "" ? file : file.slice(config.dir.length + 1));
    dirs.add(dir === "." ? "" : dir);
  }
  for (const dir of dirs) {
    for (const suffix of SUFFIXES) {
      const path = posix.join(dir, `${name}${suffix}`);
      const file = resolved(config, path);
      if (
        ownerOf(file, configs) !== config ||
        !overrides.some((override) => includes(override.includes, path)) ||
        !linterOn(config, root, path) ||
        !filesInclude(config.json, path) ||
        (root !== undefined && root !== config && !filesInclude(root.json, file)) ||
        !existsSync(join(ROOT, posix.dirname(file)))
      ) {
        continue;
      }
      const ignored = run(["git", "check-ignore", "--quiet", "--", file]);
      if (ignored.exitCode === 0) continue;
      if (ignored.exitCode !== 1) {
        throw new Unreadable(`could not ask git whether it ignores ${file}: ${said(ignored)}`);
      }
      return file;
    }
  }
  return undefined;
}

/** Each configuration whose overrides name the plugin, whose canary the plugin does not report:
 *  the test file of CANARY, written for this run at the path canaryPath gives, linted in one run
 *  under the tree's own configurations, and removed before this returns. Returns the
 *  configurations whose canary the plugin reported. */
function checkCanaries(configs: ReadonlyMap<string, Config>, files: readonly string[]): string[] {
  const name = `check-biome-tree-canary-${randomUUID()}`;
  const canaries: { readonly config: Config; readonly path: string }[] = [];
  for (const config of configs.values()) {
    if (pluginOverrides(config).length === 0) continue;
    const path = canaryPath(config, configs, files, name);
    if (path === undefined) {
      problem(
        config.path,
        "no path for the canary of the plugin: none of the directories tried holds a test file path that this configuration holds, its plugin override includes and leaves in, the linter is on for and Biome reads, so this check cannot show that the rule runs on its test files"
      );
      continue;
    }
    canaries.push({ config, path });
  }
  if (canaries.length === 0) return [];
  const written: string[] = [];
  let done: Run;
  try {
    for (const { path } of canaries) {
      // "wx": a file already at the path fails the run, and stays as it was.
      writeFileSync(join(ROOT, path), CANARY, { flag: "wx" });
      written.push(path);
    }
    done = run([BIOME, "lint", "--reporter=json", "--max-diagnostics=none", ...written]);
  } finally {
    for (const path of written) rmSync(join(ROOT, path), { force: true });
  }
  const what = "Biome's canary run";
  // Biome 2.5.15 prints no report where it cannot load the plugin, as for a matcher it cannot
  // compile: the plugin then reported no canary, which is this check's finding.
  const noReport = done.exitCode !== 0 && done.stdout.trim() === "";
  const reported = noReport
    ? new Set<string>()
    : pluginFiles(
        reportOf(done, what),
        what,
        (diagnostic) =>
          diagnostic.severity === "error" &&
          typeof diagnostic.message === "string" &&
          diagnostic.message.startsWith(RULE_MESSAGE)
      );
  const why = noReport
    ? `; Biome exited ${done.exitCode} and printed no report (${said(done)})`
    : "";
  const seen: string[] = [];
  for (const { config, path } of canaries) {
    if (reported.has(path)) {
      seen.push(config.path);
      continue;
    }
    problem(
      config.path,
      `the plugin did not report its canary, ${path}, a test file of this run that holds one Bun.sleep call, so Biome skipped the plugin or the plugin failed to run, and the rule may not run on this configuration's test files${why}`
    );
  }
  return seen;
}

/** Each listed file the rule reports no sleep in: a lint run of the matcher alone, in a
 *  configuration of its own, over the listed files. */
function checkStale(files: readonly string[], configs: ReadonlyMap<string, Config>): void {
  const dir = mkdtempSync(join(tmpdir(), "check-biome-tree-sleeps-"));
  try {
    const rootFiles = configs.get("")?.json.files;
    const config = {
      files: { maxSize: (isObject(rootFiles) ? rootFiles.maxSize : undefined) ?? 2097152 },
      plugins: [join(ROOT, MATCHER)],
      formatter: { enabled: false },
      assist: { enabled: false },
      linter: { enabled: true, rules: { preset: "none" } },
    };
    writeFileSync(join(dir, "biome.json"), `${JSON.stringify(config)}\n`);
    const what = "Biome's plugin-only run";
    const reported = new Set<string>();
    for (const batch of batches(files)) {
      const done = run([
        BIOME,
        "lint",
        `--config-path=${dir}`,
        "--reporter=json",
        "--max-diagnostics=none",
        ...batch,
      ]);
      const diagnostics = reportOf(done, what);
      if (done.exitCode !== 0 && diagnostics.length === 0) {
        throw new Unreadable(`${what} exited ${done.exitCode} with no diagnostic`);
      }
      for (const file of pluginFiles(diagnostics, what, () => true)) reported.add(file);
    }
    for (const file of files) {
      if (reported.has(file)) continue;
      const owner = ownerOf(file, configs)?.path ?? "its configuration";
      problem(
        file,
        `listed, but the rule reports no sleep in it; take it off ${LIST}, and its "!" entry out of ${owner}`
      );
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

// The base, resolved as `packages/dispatch/e2e/tools/census/base.ts#resolveBase` resolves the
// fixed-wait census's: `packages/dispatch/e2e/tools/census/base.ts#ensureCommit` and
// `packages/dispatch/e2e/tools/census/base.ts#mergeBaseWithMain` are copied here, rather than
// imported, so that this file runs alone in a test's miniature repository. Each fetches from origin
// with no credentials, and a shallow checkout never becomes a partial clone: the merge base is
// found in a temporary bare repository of commits without trees.

function commitOf(rev: string): string | undefined {
  const done = run([
    "git",
    "rev-parse",
    "--verify",
    "--quiet",
    "--end-of-options",
    `${rev}^{commit}`,
  ]);
  return done.exitCode === 0 ? done.stdout.trim() : undefined;
}

function shallow(): boolean {
  return (
    git(["rev-parse", "--is-shallow-repository"], "tell whether this checkout is shallow") ===
    "true"
  );
}

/** The commit `rev` names, fetched from origin in one request where this checkout lacks it. */
function ensureCommit(rev: string): string {
  const present = commitOf(rev);
  if (present !== undefined) return present;
  git(
    ["fetch", "--no-tags", ...(shallow() ? ["--depth=1"] : []), "origin", rev],
    `fetch ${rev} from origin`
  );
  const fetched = commitOf(rev);
  if (fetched === undefined) throw new Unreadable(`origin's fetch of ${rev} brought no commit`);
  return fetched;
}

/** The merge base of `head` with origin/main, fetched into this checkout. */
function mergeBaseWithMain(head: string): string {
  const main = "+refs/heads/main:refs/remotes/origin/main";
  if (!shallow()) {
    git(["fetch", "--no-tags", "origin", main], "fetch origin/main");
    ensureCommit(head);
    return git(
      ["merge-base", head, "refs/remotes/origin/main"],
      `find the merge base of ${head} with origin/main`
    );
  }
  const url = git(["remote", "get-url", "origin"], "read the URL of origin");
  const bare = mkdtempSync(join(tmpdir(), "check-biome-tree-base-"));
  try {
    git(["init", "--bare", "--quiet"], "make a temporary bare repository", bare);
    const both = run(["git", "fetch", "--no-tags", "--filter=tree:0", url, main, head], bare);
    if (both.exitCode !== 0) {
      // Main alone first, so that a missing main fails naming main.
      git(["fetch", "--no-tags", "--filter=tree:0", url, main], `fetch main from ${url}`, bare);
      git(["fetch", "--no-tags", "--filter=tree:0", url, head], `fetch ${head} from ${url}`, bare);
    }
    const base = git(
      ["merge-base", head, "refs/remotes/origin/main"],
      `find the merge base of ${head} with origin/main`,
      bare
    );
    return ensureCommit(base);
  } finally {
    rmSync(bare, { recursive: true, force: true });
  }
}

/** A string of the event's payload, at the path of keys given. */
function eventField(...keys: string[]): string {
  const path = process.env.GITHUB_EVENT_PATH ?? "";
  if (path === "")
    throw new Unreadable(
      `GITHUB_EVENT_NAME is ${process.env.GITHUB_EVENT_NAME} but GITHUB_EVENT_PATH is unset`
    );
  let value: unknown;
  try {
    value = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    throw new Unreadable(`could not read the event payload at ${path}: ${message(error)}`);
  }
  for (const key of keys) value = isObject(value) ? value[key] : undefined;
  if (typeof value !== "string" || value.trim() === "") {
    throw new Unreadable(`the event payload at ${path} has no ${keys.join(".")}`);
  }
  return value.trim();
}

function resolveBase(): Base | undefined {
  const explicit = process.env.BIOME_SLEEP_BASE ?? "";
  const event = process.env.GITHUB_EVENT_NAME ?? "";
  let label: string;
  let find: () => string;
  if (explicit !== "") {
    label = `BIOME_SLEEP_BASE=${explicit}`;
    find = () => ensureCommit(explicit);
  } else if (event === "pull_request") {
    const head = eventField("pull_request", "head", "sha");
    label = `the merge base of the pull request's head ${head} with origin/main`;
    find = () => mergeBaseWithMain(head);
  } else if (event === "merge_group") {
    const sha = eventField("merge_group", "base_sha");
    label = "the merge group's base";
    find = () => ensureCommit(sha);
  } else {
    return undefined;
  }
  try {
    return { sha: find(), label };
  } catch (error) {
    throw new Unreadable(`could not read the base, ${label}: ${message(error)}`);
  }
}

/** Each key of the list that the list at the base lacks, where the base holds a list; returns what
 *  the list was compared with. checkEntries holds every key to the seed on every run, so with no
 *  base, or a base that holds no list, the seed is the only limit, and the run proves no
 *  shrink-only result. */
function checkBase(entries: Json): string {
  const base = resolveBase();
  if (base === undefined) {
    return `seed-bound validation only: compared with ${SEEDED}, and with no base (no BIOME_SLEEP_BASE, and the event is no pull_request or merge_group), so this run proves no shrink-only result`;
  }
  const at = `commit ${base.sha} (${base.label})`;
  const held = git(["ls-tree", "-z", "--name-only", base.sha, "--", LIST], `read ${LIST} at ${at}`);
  if (held === "") {
    return `compared with ${SEEDED} alone: ${at} holds no list, so the seed is the limit`;
  }
  const shown = run(["git", "show", `${base.sha}:${LIST}`]);
  if (shown.exitCode !== 0) throw new Unreadable(`could not read ${LIST} at ${at}: ${said(shown)}`);
  const before = readList(shown.stdout, `${LIST} at ${at}`);
  for (const key of Object.keys(entries)) {
    if (!Object.hasOwn(before, key)) {
      problem(LIST, `${key}: not on the list at ${at}; the list only gets shorter`);
    }
  }
  return `compared with ${SEEDED} and with the list at ${at}`;
}

function printProblems(): void {
  for (const found of problems) {
    console.log(`check-biome-tree: ${found}`);
  }
}

function main(): number {
  if (!existsSync(join(ROOT, MATCHER))) throw new Unreadable(`${MATCHER} is missing`);
  const listText = readIfPresent(LIST);
  if (listText === undefined) throw new Unreadable(`${LIST} is missing`);
  if (!existsSync(join(ROOT, FIXED_WAITS))) {
    problem(
      FIXED_WAITS,
      "missing: the fixed-wait rule it configures holds packages/dispatch/e2e and packages/dispatch/web/src, which this rule leaves out"
    );
  }
  const entries = readList(listText, LIST);
  const tracked = new Set(git(["ls-files", "-z"], "list the tracked files").split("\0"));
  tracked.delete("");
  const files = [...tracked]
    .filter(
      (path) =>
        SUFFIXES.some((suffix) => path.endsWith(suffix)) &&
        !LEFT_TO_FIXED_WAITS.some((prefix) => path.startsWith(prefix)) &&
        existsSync(join(ROOT, path))
    )
    .sort();
  const listed = checkEntries(entries, tracked, new Set(files));
  const configs = readConfigs(tracked);
  // The first Biome run: a plugin Biome cannot load, as a matcher it cannot compile, stops the
  // verbose and the plugin-only runs, each of which exits 2, and the canaries name each
  // configuration before them.
  const canaried = checkCanaries(configs, files);
  if (files.length > 0) checkDiscovery(files);
  checkConfigurations(configs, files, entries, new Set(listed), tracked);
  checkSuppressions(files);
  if (listed.length > 0) checkStale(listed, configs);
  const compared = checkBase(entries);
  printProblems();
  if (canaried.length > 0) {
    console.log(`check-biome-tree: the plugin reported the canary of ${canaried.join(", ")}`);
  }
  if (problems.length > 0) {
    console.log(
      `check-biome-tree: the sleep policy found ${problems.length} problem(s); ${compared}`
    );
    return 1;
  }
  console.log(
    `check-biome-tree: sleep policy clean: ${files.length} test file(s) in scope, ${listed.length} listed; ${compared}`
  );
  return 0;
}

try {
  process.exitCode = main();
} catch (error) {
  printProblems();
  const what =
    error instanceof Unreadable
      ? message(error)
      : `${error instanceof Error ? error.stack : error}`;
  console.error(`check-biome-tree: the sleep policy cannot be read: ${what}`);
  process.exitCode = 2;
}
