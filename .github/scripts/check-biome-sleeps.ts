// The sleep policy of .github/scripts/check-biome-sleeps.sh, which runs this file after its own run
// of the plugin: what would keep the sleep rule, .github/biome/no-test-sleep.grit, from a test file
// in scope, or let the Bun list, .github/biome/bun-sleep-allowlist.json, grow.
// .github/ci-notes/ci-job-lint.md#the-sleep-rule-of-the-typescript-tests lists each check.
//
// Prints each problem as "check-biome-sleeps: <where>: <what>", then the configurations whose
// canary the plugin reported, and then one line with the count of problems, or that the policy is
// clean, and what the list was compared with. Exits 0 when the policy holds, 1 when it breaks a
// rule, naming each, and 2 when it cannot read the policy, naming why.
//
// The list is compared with the list at the change base, which the repository @biome_sleep_base
// (bazel/change_base.bzl, keyed on LEGION_BASE_SHA) holds as bytes, and whose state file
// BIOME_SLEEP_BASE_STATE names: the test //.github/scripts:check_biome_sleeps runs this check so
// (check-biome-sleeps-ci.sh). With no BIOME_SLEEP_BASE_STATE (a local run), or a repository of the
// no-base fact (CI_COMPARISON_KIND=none), only the fixed boundary below holds.
//
// Run from anywhere, after `bun install`: bun .github/scripts/check-biome-sleeps.ts
import { randomUUID } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, posix, relative } from "node:path";
import type TypeScript from "typescript";

const ROOT = join(import.meta.dir, "..", "..");
const MATCHER = ".github/biome/no-test-sleep.grit";
const LIST = ".github/biome/bun-sleep-allowlist.json";
const BIOME = "node_modules/.bin/biome";
// The suffixes of the test files the rule reads. The test's data holds the tree's files of these
// suffixes alone (families/tree_checks.bzl), and its BIOME_SLEEP_SUFFIXES names them, which
// checkSuffixes holds equal to these.
const SUFFIXES = [".test.ts", ".test.tsx", ".e2e.ts"];
// A test file in scope is a tracked file of one of SUFFIXES outside the two directories of
// LEFT_OUT. This check requires nothing of those two paths.
const LEFT_OUT = ["packages/dispatch/e2e", "packages/dispatch/web/src"];
// The packages whose own configurations run this rule, since a root override does not reach their
// files.
const OWN_CONFIGURATIONS = ["packages/claude-envoy", "packages/test-fixtures"];
// What the root's plugin override leaves out: each directory of LEFT_OUT and OWN_CONFIGURATIONS.
const SCOPE_EXCLUSIONS = [...LEFT_OUT, ...OWN_CONFIGURATIONS].map((dir) => `${dir}/**`);
const CATEGORIES = ["outside-process-or-server", "timing-as-subject"];
// The category of a PENDING entry, and of no other.
const PENDING_CATEGORY = "converted-by-pull-request";
const LEAST_REASON_WORDS = 8;
// The fixed boundary of the list: the keys of SEED, ADDED and PENDING. It is fixed here: no run
// reads it from the list, from a scan or from a commit, and no flag turns it off. Every run refuses
// a key outside it, so a test file that is not here, a new or a renamed one too, converts its
// sleeps rather than joining the list. A file that leaves the list stays here: the list at the
// base keeps it from coming back.
//
// SEED: the 26 test files of the initial seed (INFRA-7799 R12).
const SEED: ReadonlySet<string> = new Set([
  "packages/claude-envoy/tests/answers-hook.test.ts",
  "packages/claude-envoy/tests/channel-fatal-exit.test.ts",
  "packages/claude-envoy/tests/codex-real.test.ts",
  "packages/claude-envoy/tests/codex-reopen.test.ts",
  "packages/claude-envoy/tests/codex-session.test.ts",
  "packages/claude-envoy/tests/codex-shared-real.test.ts",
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
  "packages/test-fixtures/src/fake-clock.test.ts",
  "packages/test-fixtures/src/process-end.test.ts",
  "scripts/e2e/lib/dispatch-thread-pages.test.ts",
  "scripts/e2e/lib/install-model-gateway.test.ts",
  "scripts/sessions/__tests__/message-wait.test.ts",
]);
// ADDED: each test file R12 adds to the boundary after the seed, with the one category its entry
// takes.
const ADDED: ReadonlyMap<string, string> = new Map([
  // Its row tests that the spawned server still answers 11 s after the request, past Bun's
  // default idle timeout of 10 s: the span is the subject, and no fake clock reaches that process.
  ["packages/pi-legion/scripts/skill-scenarios/model-standin.test.ts", "timing-as-subject"],
]);
// PENDING: each test file whose sleeps an open pull request converts, by that pull request's
// number. Its entry takes PENDING_CATEGORY and a reason that names the pull request. The pull
// request removes its own entries, here and in the list, in the change that converts them.
const PENDING: ReadonlyMap<string, string> = new Map([
  ["packages/claude-envoy/tests/codex-delivery.test.ts", "#8671"],
  ["packages/claude-envoy/tests/mod-link.test.ts", "#8671"],
  ["packages/claude-envoy/tests/mod.test.ts", "#8671"],
]);
const BOUNDARY = `the fixed boundary (${SEED.size} seed paths, ${ADDED.size} added, ${PENDING.size} pending)`;
// The comments that would silence the rule: a biome-ignore, biome-ignore-all or biome-ignore-start
// comment that names the category lint, lint/plugin or lint/plugin/no-test-sleep, first or after
// the categories of other rules: Biome 2.5.15 honours each category of
// `biome-ignore lint/suspicious/noExplicitAny lint/plugin: why`. Each category before the colon is
// read as Biome reads it, a name and an optional value in parentheses. Of the nine comments with
// one category, Biome 2.5.15 silences the rule with eight (a range that starts with the category
// lint leaves it standing), and this check refuses all nine. A comment whose categories are all of
// other rules, such as lint/suspicious/noExplicitAny, lint/pluginX or lint/plugin/other, is none.
// The match runs from biome-ignore to the category it found, which the problem line quotes.
const SUPPRESSION =
  /\bbiome-ignore(?:-all|-start)?(?:\s+[^\s:(]+(?:\([^)]*\))?)*?\s+lint(?:\/plugin(?:\/no-test-sleep)?)?(?=[\s:(]|$)/;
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

/** Each entry's problems, a key outside the fixed boundary among them; returns the keys that name
 *  a test file in scope. */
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
      problem(LIST, `${key}: under ${LEFT_OUT.join(" or ")}, which this rule leaves out`);
    }
    const pending = PENDING.get(key);
    if (!SEED.has(key) && !ADDED.has(key) && pending === undefined) {
      problem(LIST, `${key}: outside ${BOUNDARY}, so the list cannot hold it; convert its sleeps`);
    }
    const entry = entries[key];
    if (!isObject(entry)) {
      problem(LIST, `${key}: its entry is not an object`);
      return;
    }
    const category = entry.category === undefined ? "none" : JSON.stringify(entry.category);
    const fixed = ADDED.get(key);
    if (pending !== undefined) {
      if (entry.category !== PENDING_CATEGORY) {
        problem(
          LIST,
          `${key}: category ${category}, where ${pending} converts it: it takes ${PENDING_CATEGORY}`
        );
      }
    } else if (fixed !== undefined) {
      if (entry.category !== fixed) {
        problem(LIST, `${key}: category ${category}, where R12 adds it as ${fixed}`);
      }
    } else if (typeof entry.category !== "string" || !CATEGORIES.includes(entry.category)) {
      problem(LIST, `${key}: category ${category} is neither ${CATEGORIES.join(" nor ")}`);
    }
    if (typeof entry.reason !== "string" || entry.reason.trim() === "") {
      problem(LIST, `${key}: no reason`);
      return;
    }
    const words = entry.reason.trim().split(/\s+/).length;
    if (words < LEAST_REASON_WORDS) {
      problem(
        LIST,
        `${key}: a reason of ${words} words, under the ${LEAST_REASON_WORDS} a reason takes`
      );
    }
    if (pending !== undefined && !new RegExp(`${pending}(?!\\d)`).test(entry.reason)) {
      problem(
        LIST,
        `${key}: its reason does not name ${pending}, the pull request that converts it`
      );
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

function parseConfig(path: string, text: string, ts: typeof TypeScript): Json {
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
function readIfPresent(file: string): string | undefined {
  try {
    return readFileSync(file, "utf8");
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;
    throw error;
  }
}

/** Every tracked Biome configuration, by its directory ("" for the root). */
function readConfigs(tracked: ReadonlySet<string>, ts: typeof TypeScript): Map<string, Config> {
  const configs = new Map<string, Config>();
  const paths = [...tracked].filter((path) => {
    const name = posix.basename(path);
    return name === "biome.json" || name === "biome.jsonc";
  });
  for (const path of paths.sort()) {
    const dir = posix.dirname(path) === "." ? "" : posix.dirname(path);
    if (configs.has(dir)) continue;
    const text = readIfPresent(join(ROOT, path));
    if (text === undefined) continue;
    configs.set(dir, { path, dir, json: parseConfig(path, text, ts) });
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

/** Each test file in scope that the rule does not run on, and each "!" entry of a plugin override
 *  that breaks the rule of the "!" entries: beside the root's scope paths, each "!" entry is a list
 *  key, in the plugin override of the configuration that holds the key's file, and each listed
 *  file in scope has exactly one such entry there. */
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
  const scopePaths = `the root's scope paths (${SCOPE_EXCLUSIONS.join(", ")})`;
  // How many "!" entries of the plugin overrides of its own configuration leave out each list key.
  const leftOut = new Map<string, number>();
  for (const config of configs.values()) {
    // A top-level plugins entry runs the rule on every file the configuration holds, which the
    // test's data, the tree's files of SUFFIXES alone, does not hold.
    if (strings(config.json.plugins).some((plugin) => resolved(config, plugin) === MATCHER)) {
      problem(
        config.path,
        `its top-level plugins name ${MATCHER}, which runs the rule on every file it holds; a plugin override names it, for test files of the rule's suffixes (${SUFFIXES.join(", ")}) alone`
      );
    }
    for (const override of pluginOverrides(config)) {
      const seenScopeExclusions = new Set<string>();
      for (const entry of strings(override.includes)) {
        if (!entry.startsWith("!")) {
          // The test's data holds the tree's files of SUFFIXES alone, so a file of another name
          // that a plugin override took would reach the rule here and not in the test.
          if (!SUFFIXES.some((suffix) => entry.endsWith(suffix))) {
            problem(
              config.path,
              `the plugin override includes "${entry}", which takes files of other names than the rule's suffixes (${SUFFIXES.join(", ")}); a plugin override includes test files of those suffixes alone`
            );
          }
          continue;
        }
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
            `the plugin override leaves out "${entry}", ${kind}; a plugin override leaves out ${scopePaths} and single listed files, and nothing else`
          );
          continue;
        }
        if (!Object.hasOwn(entries, path)) {
          problem(
            config.path,
            `the plugin override leaves out ${path}, which ${LIST} does not list, so the rule skips it with no reason`
          );
          continue;
        }
        const owner = ownerOf(path, configs);
        if (owner !== config) {
          problem(
            config.path,
            `the plugin override leaves out ${path}, which ${owner?.path ?? "no configuration"} holds; a listed file's "!" entry goes in the plugin override of the configuration that holds it`
          );
          continue;
        }
        leftOut.set(path, (leftOut.get(path) ?? 0) + 1);
      }
      if (config.dir !== "") continue;
      for (const exclusion of SCOPE_EXCLUSIONS) {
        if (!seenScopeExclusions.has(exclusion)) {
          problem(
            config.path,
            `the plugin override does not leave out "!${exclusion}", one of ${scopePaths}`
          );
        }
      }
    }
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
      const own = leftOut.get(file) ?? 0;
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

/** Each comment of `file` as TypeScript's own parser finds them, as its start and end, in the
 *  order of the file. A scanner alone cannot tell a regular expression from a division, the `}`
 *  that resumes a template from one that closes a block, or JSX text from code: the parser rescans
 *  each of those. Every comment is trivia before some token, so the comments are the comment
 *  ranges of each token's trivia, trailing and leading, up to where that token starts; JSDoc nodes
 *  are skipped, as their text is the comment itself. So the text of a string, a template or a
 *  regular expression is never read as a comment. */
function commentRanges(ts: typeof TypeScript, file: TypeScript.SourceFile): [number, number][] {
  const text = file.text;
  // Comment start to comment end: a token's trailing and leading ranges can name one comment twice.
  const comments = new Map<number, number>();
  const visit = (node: TypeScript.Node): void => {
    if (node.kind >= ts.SyntaxKind.FirstJSDocNode && node.kind <= ts.SyntaxKind.LastJSDocNode) {
      return;
    }
    const children = node.getChildren(file);
    if (children.length > 0) {
      for (const child of children) visit(child);
      return;
    }
    const start = node.getStart(file);
    for (const range of [
      ...(ts.getTrailingCommentRanges(text, node.pos) ?? []),
      ...(ts.getLeadingCommentRanges(text, node.pos) ?? []),
    ]) {
      if (range.end <= start) comments.set(range.pos, range.end);
    }
  };
  visit(file);
  return [...comments].sort((a, b) => a[0] - b[0]);
}

/** Each comment of a test file in scope that suppresses the rule, read apart from strings that
 *  hold a suppression's text. */
function checkSuppressions(files: readonly string[], ts: typeof TypeScript): void {
  for (const path of files) {
    const text = readFileSync(join(ROOT, path), "utf8");
    if (!text.includes("biome-ignore")) continue;
    const kind = path.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
    const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true, kind);
    for (const [pos, end] of commentRanges(ts, file)) {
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

/** The diagnostics of a lint run's JSON report, or undefined where the run exited non-zero and
 *  printed nothing; throws, naming the run, where it printed a report this check cannot read. */
function reportOf(done: Run, what: string): unknown[] | undefined {
  if (done.exitCode !== 0 && done.stdout.trim() === "") return undefined;
  let report: unknown;
  try {
    report = JSON.parse(done.stdout);
  } catch (error) {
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
 *  configurations whose canary the plugin reported. Biome's own clean run does not show that the
 *  rule ran: Biome 2.5.15 can skip a configured plugin and say nothing (fixed in 2.6.7), and
 *  reports a plugin that fails to run as an info and exits 0 (fixed in 2.6.5). */
function checkCanaries(configs: ReadonlyMap<string, Config>, files: readonly string[]): string[] {
  const name = `check-biome-sleeps-canary-${randomUUID()}`;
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
    // --only=plugin: the canary needs the plugin alone, and the type-aware rules would start a
    // scan of the whole project first.
    done = run([
      BIOME,
      "lint",
      "--only=plugin",
      "--reporter=json",
      "--max-diagnostics=none",
      ...written,
    ]);
  } finally {
    for (const path of written) rmSync(join(ROOT, path), { force: true });
  }
  const what = "Biome's canary run";
  // Biome 2.5.15 prints no report where it cannot load the plugin, as for a matcher it cannot
  // compile: the plugin then reported no canary, which is this check's finding.
  const diagnostics = reportOf(done, what);
  const reported =
    diagnostics === undefined
      ? new Set<string>()
      : pluginFiles(
          diagnostics,
          what,
          (diagnostic) =>
            diagnostic.severity === "error" &&
            typeof diagnostic.message === "string" &&
            diagnostic.message.startsWith(RULE_MESSAGE)
        );
  const why =
    diagnostics === undefined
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
  const dir = mkdtempSync(join(tmpdir(), "check-biome-sleeps-"));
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
      if (diagnostics === undefined) {
        throw new Unreadable(
          `${what} exited ${done.exitCode} and printed no report (${said(done)})`
        );
      }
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

/** Each key of the list that the list at the change base lacks, where the base holds a list;
 *  returns what the list was compared with. The base's list is the bytes of the repository
 *  @biome_sleep_base (bazel/change_base.bzl: its state, its paths and files/<path>), whose state
 *  file BIOME_SLEEP_BASE_STATE names; this check reads no history and fetches nothing.
 *  checkEntries holds every key to the fixed boundary on every run, so with no base, or a base that
 *  holds no list, the boundary is the only limit, and the run proves no shrink-only result. */
function checkBase(entries: Json): string {
  const stateFile = process.env.BIOME_SLEEP_BASE_STATE ?? "";
  if (stateFile === "") {
    return `bound by ${BOUNDARY} alone, with no base (no BIOME_SLEEP_BASE_STATE), so this run proves no shrink-only result`;
  }
  const repository = `the change-base repository of ${stateFile}`;
  const read = (file: string, what: string): string | undefined => {
    try {
      return readIfPresent(file);
    } catch (error) {
      throw new Unreadable(`could not read ${what} of ${repository} (${message(error)})`);
    }
  };
  const state = read(stateFile, "the state")?.trim();
  switch (state) {
    case "base":
      break;
    case "none":
      return `bound by ${BOUNDARY} alone, with no base (the no-base fact CI_COMPARISON_KIND=none), so this run proves no shrink-only result`;
    case "unset":
      throw new Unreadable(
        "no change base: neither LEGION_BASE_SHA nor the no-base fact CI_COMPARISON_KIND=none is in Bazel's environment, which @biome_sleep_base reads. CI's test legs export one (.github/scripts/ci-leg.sh); outside CI, run LEGION_BASE_SHA=<commit> bazel test //.github/scripts:check_biome_sleeps"
      );
    default:
      throw new Unreadable(
        state === undefined
          ? `${repository} holds no state file`
          : `${repository} holds the state "${state}", none of base, none and unset`
      );
  }
  const dir = dirname(stateFile);
  const paths = read(join(dir, "paths"), "the paths");
  if (paths !== `${LIST}\n`) {
    throw new Unreadable(
      `${repository} reads ${paths === undefined ? "no paths file" : JSON.stringify(paths)} at the base, and the list is ${LIST}: name that path, alone, in MODULE.bazel's biome_sleep_base`
    );
  }
  const text = read(join(dir, "files", LIST), "the list");
  if (text === undefined) {
    return `compared with ${BOUNDARY} alone: the change base holds no list, so the boundary is the limit`;
  }
  const before = readList(text, `${LIST} at the change base`);
  for (const key of Object.keys(entries)) {
    if (!Object.hasOwn(before, key)) {
      problem(LIST, `${key}: not on the list at the change base; the list only gets shorter`);
    }
  }
  return `compared with ${BOUNDARY} and with the list at the change base`;
}

/** Where the test names the suffixes its data holds the test files of (BIOME_SLEEP_SUFFIXES), that
 *  they are SUFFIXES: a suffix the data lacks would leave its test files out of the run unread. */
function checkSuffixes(): void {
  const declared = process.env.BIOME_SLEEP_SUFFIXES;
  if (declared === undefined) return;
  const named = declared.split(/\s+/).filter((suffix) => suffix !== "");
  if ([...named].sort().join(" ") !== [...SUFFIXES].sort().join(" ")) {
    throw new Unreadable(
      `the test's data holds the test files of the suffixes ${JSON.stringify(declared)} (BIOME_SLEEP_SUFFIXES), and the rule reads ${SUFFIXES.join(", ")}: the two lists of families/tree_checks.bzl and this file name the same suffixes`
    );
  }
}

function printProblems(): void {
  for (const found of problems) {
    console.log(`check-biome-sleeps: ${found}`);
  }
}

function main(ts: typeof TypeScript): number {
  checkSuffixes();
  if (!existsSync(join(ROOT, MATCHER))) throw new Unreadable(`${MATCHER} is missing`);
  const listText = readIfPresent(join(ROOT, LIST));
  if (listText === undefined) throw new Unreadable(`${LIST} is missing`);
  const entries = readList(listText, LIST);
  const tracked = new Set(git(["ls-files", "-z"], "list the tracked files").split("\0"));
  tracked.delete("");
  const files = [...tracked]
    .filter(
      (path) =>
        SUFFIXES.some((suffix) => path.endsWith(suffix)) &&
        !LEFT_OUT.some((dir) => path.startsWith(`${dir}/`)) &&
        existsSync(join(ROOT, path))
    )
    .sort();
  const listed = checkEntries(entries, tracked, new Set(files));
  const configs = readConfigs(tracked, ts);
  // The first Biome run: a plugin Biome cannot load, as a matcher it cannot compile, stops the
  // verbose and the plugin-only runs, each of which exits 2, and the canaries name each
  // configuration before them.
  const canaried = checkCanaries(configs, files);
  if (files.length > 0) checkDiscovery(files);
  checkConfigurations(configs, files, entries, new Set(listed), tracked);
  checkSuppressions(files, ts);
  if (listed.length > 0) checkStale(listed, configs);
  const compared = checkBase(entries);
  printProblems();
  if (canaried.length > 0) {
    console.log(`check-biome-sleeps: the plugin reported the canary of ${canaried.join(", ")}`);
  }
  if (problems.length > 0) {
    console.log(
      `check-biome-sleeps: the sleep policy found ${problems.length} problem(s); ${compared}`
    );
    return 1;
  }
  console.log(
    `check-biome-sleeps: sleep policy clean: ${files.length} test file(s) in scope, ${listed.length} listed; ${compared}`
  );
  return 0;
}

/** Loads typescript, which this check parses configurations and comments with. The import is
 *  dynamic, inside the try below, because Bun exits 1 for a static import it cannot resolve, before
 *  any code of this file runs: a typescript package that does not load is a policy this check
 *  cannot read, which exits 2. */
async function loadTypeScript(): Promise<typeof TypeScript> {
  try {
    return (await import("typescript")).default;
  } catch (error) {
    throw new Unreadable(
      `could not load typescript, which this check parses configurations and comments with (${message(error)})`
    );
  }
}

try {
  process.exitCode = main(await loadTypeScript());
} catch (error) {
  printProblems();
  const what =
    error instanceof Unreadable
      ? message(error)
      : `${error instanceof Error ? error.stack : error}`;
  console.error(`check-biome-sleeps: the sleep policy cannot be read: ${what}`);
  process.exitCode = 2;
}
