import { randomUUID } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { isAbsolute, join, posix, relative } from "node:path";
import type TypeScript from "typescript";

const ROOT = join(import.meta.dir, "..", "..");
const MATCHER = ".github/biome/no-test-sleep.grit";
const LIST = ".github/biome/bun-sleep-allowlist.json";
const BIOME = "node_modules/.bin/biome";
const SUFFIXES = [".test.ts", ".test.tsx", ".e2e.ts"];
const LEFT_OUT = ["packages/dispatch/e2e", "packages/dispatch/web/src"];
const OWN_CONFIGURATIONS = ["packages/claude-envoy", "packages/test-fixtures"];
const SCOPE_EXCLUSIONS = [...LEFT_OUT, ...OWN_CONFIGURATIONS].map((dir) => `${dir}/**`);
const CATEGORIES = ["outside-process-or-server", "timing-as-subject"];
const PENDING_CATEGORY = "converted-by-pull-request";
const LEAST_REASON_WORDS = 8;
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
const ADDED: ReadonlyMap<string, string> = new Map([
  ["packages/pi-legion/scripts/skill-scenarios/model-standin.test.ts", "timing-as-subject"],
]);
const PENDING: ReadonlyMap<string, string> = new Map([
  ["packages/claude-envoy/tests/codex-delivery.test.ts", "#8671"],
  ["packages/claude-envoy/tests/mod-link.test.ts", "#8671"],
  ["packages/claude-envoy/tests/mod.test.ts", "#8671"],
]);
const BOUNDARY = `the fixed boundary (${SEED.size} seed paths, ${ADDED.size} added, ${PENDING.size} pending)`;
const SUPPRESSION =
  /\bbiome-ignore(?:-all|-start)?(?:\s+[^\s:(]+(?:\([^)]*\))?)*?\s+lint(?:\/plugin(?:\/no-test-sleep)?)?(?=[\s:(]|$)/;
const GLOB = /[*?[\]{}]/;
const ARGUMENT_BYTES = 100_000;
const CANARY = [
  'import { test } from "bun:test";',
  "",
  'test("canary", async () => {',
  "  await Bun.sleep(1);",
  "});",
  "",
].join("\n");
const RULE_MESSAGE = "no-test-sleep: ";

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

function said(done: Run): string {
  const text = done.stderr.trim() || done.stdout.trim() || `exit ${done.exitCode}`;
  return text.replace(/\s*\n\s*/g, " ");
}

function git(args: readonly string[], what: string, cwd = ROOT): string {
  const done = run(["git", ...args], cwd);
  if (done.exitCode !== 0) throw new Unreadable(`could not ${what}: ${said(done)}`);
  return done.stdout.trim();
}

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

function readIfPresent(path: string): string | undefined {
  try {
    return readFileSync(join(ROOT, path), "utf8");
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;
    throw error;
  }
}

function readConfigs(tracked: ReadonlySet<string>, ts: typeof TypeScript): Map<string, Config> {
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
    configs.set(dir, { path, dir, json: parseConfig(path, text, ts) });
  }
  return configs;
}

function ownerOf(file: string, configs: ReadonlyMap<string, Config>): Config | undefined {
  let dir = posix.dirname(file);
  for (;;) {
    const key = dir === "." ? "" : dir;
    const config = configs.get(key);
    if (config !== undefined || key === "") return config;
    dir = posix.dirname(dir);
  }
}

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

function includes(patterns: unknown, path: string): boolean {
  const all = strings(patterns);
  const kept = all.filter((pattern) => !pattern.startsWith("!"));
  const dropped = all.filter((pattern) => pattern.startsWith("!")).map((p) => p.replace(/^!+/, ""));
  return (
    kept.some((pattern) => matches(pattern, path)) &&
    !dropped.some((pattern) => matches(pattern, path))
  );
}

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
  const scopePaths = `the root's scope paths (${SCOPE_EXCLUSIONS.join(", ")})`;
  const leftOut = new Map<string, number>();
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

function commentRanges(ts: typeof TypeScript, file: TypeScript.SourceFile): [number, number][] {
  const text = file.text;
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

function diagnosticFile(diagnostic: Json): string {
  const location = isObject(diagnostic.location) ? diagnostic.location : {};
  const named = isObject(location.path) ? location.path.file : location.path;
  if (typeof named !== "string" || named === "") return "";
  return posix.normalize(isAbsolute(named) ? relative(ROOT, named) : named);
}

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

function patternDir(pattern: string): string {
  const bare = pattern.replace(/^\.\//, "");
  const glob = bare.search(GLOB);
  const literal = glob < 0 ? bare : bare.slice(0, glob);
  const slash = literal.lastIndexOf("/");
  return slash < 0 ? "" : literal.slice(0, slash);
}

function filesInclude(json: Json, path: string): boolean {
  const files = isObject(json.files) ? json.files : {};
  return !Array.isArray(files.includes) || includes(files.includes, path);
}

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
      writeFileSync(join(ROOT, path), CANARY, { flag: "wx" });
      written.push(path);
    }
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

function resolveBase(): Base | undefined {
  const explicit = process.env.BIOME_SLEEP_BASE ?? "";
  if (explicit === "") return undefined;
  const label = `BIOME_SLEEP_BASE=${explicit}`;
  const done = run([
    "git",
    "rev-parse",
    "--verify",
    "--quiet",
    "--end-of-options",
    `${explicit}^{commit}`,
  ]);
  if (done.exitCode !== 0) {
    throw new Unreadable(`could not read the base, ${label}: this checkout holds no such commit`);
  }
  return { sha: done.stdout.trim(), label };
}

function checkBase(entries: Json): string {
  const base = resolveBase();
  if (base === undefined) {
    return `bound by ${BOUNDARY} alone, with no base (no BIOME_SLEEP_BASE), so this run proves no shrink-only result`;
  }
  const at = `commit ${base.sha} (${base.label})`;
  const held = git(["ls-tree", "-z", "--name-only", base.sha, "--", LIST], `read ${LIST} at ${at}`);
  if (held === "") {
    return `compared with ${BOUNDARY} alone: ${at} holds no list, so the boundary is the limit`;
  }
  const shown = run(["git", "show", `${base.sha}:${LIST}`]);
  if (shown.exitCode !== 0) throw new Unreadable(`could not read ${LIST} at ${at}: ${said(shown)}`);
  const before = readList(shown.stdout, `${LIST} at ${at}`);
  for (const key of Object.keys(entries)) {
    if (!Object.hasOwn(before, key)) {
      problem(LIST, `${key}: not on the list at ${at}; the list only gets shorter`);
    }
  }
  return `compared with ${BOUNDARY} and with the list at ${at}`;
}

function printProblems(): void {
  for (const found of problems) {
    console.log(`check-biome-sleeps: ${found}`);
  }
}

function main(ts: typeof TypeScript): number {
  if (!existsSync(join(ROOT, MATCHER))) throw new Unreadable(`${MATCHER} is missing`);
  const listText = readIfPresent(LIST);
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
