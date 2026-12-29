// Measures the anonymous memory the two Oh My Pi plugins, pi-envoy and pi-legion, add to an omp
// process at start. Each measured start runs omp in RPC mode from a fresh HOME and a scrubbed
// environment, with no plugin or with the plugins, and probe.ts last; the probe reads the
// process's memory 25 s after the spawn. The work is split into subcommands, so that each command
// starts at most four omp processes, one after the other. prime, pair and round are short; pack
// installs and builds the commit's tree, and can take several minutes:
//
// pack       packs both plugins from a commit of this repository as the worker image packs them;
// prime      starts omp once with both plugins to fill Oh My Pi's parse cache, checks it, keeps it;
// pair       measures one pair of starts, the no-plugin arm and the plugin arm, in the given order;
// combine    takes thirteen pairs and prints each arm's median and the difference the plugins make;
// combine-sets takes five warm combine summaries and prints the median of their differences;
// round      measures one four-arm round: no plugin, pi-envoy, pi-legion, both, in a fixed order;
// attribute  takes thirteen rounds and prints each arm's median, each plugin's part, the overlap.
//
// README.md beside this file gives every option, the protocol these implement, what the output
// means and the refusals.
//
//   bun scripts/plugin-start-memory/plugin-start-memory.ts <subcommand> [options]

import { Database } from "bun:sqlite";
import {
  accessSync,
  constants,
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, extname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { parseArgs } from "node:util";
import type { Subprocess } from "bun";
import { READING_AT_MS, type Reading } from "./probe.ts";

const REPO = resolve(import.meta.dir, "..", "..");
const PROBE = join(import.meta.dir, "probe.ts");
const DEFAULT_OMP = "/opt/omp/bin/omp.real";
/** The fixed model; the harness sends no RPC request, and startup has only a dummy API key. */
const MODEL = "anthropic/claude-opus-5-5";
const OMP_FLAGS = ["--mode", "rpc", "--no-session", "--no-extensions", "--model", MODEL];
/** The only variables a started omp gets; the probe reads the last two. */
const ENV_NAMES = [
  "PATH",
  "HOME",
  "TMPDIR",
  "ANTHROPIC_API_KEY",
  "PLUGIN_START_MEMORY_SPAWNED_AT",
  "PLUGIN_START_MEMORY_OUT",
] as const;
/** A reading taken later than this past READING_AT_MS means omp's load ran past the reading time. */
const LATE_MS = 1_000;
/** How long after the spawn a start waits for its reading. */
const DEADLINE_MS = 60_000;
const POLL_MS = 200;
/** How long omp gets to end after SIGTERM before SIGKILL. */
const TERM_GRACE_MS = 5_000;
/** The default bound for a set difference or the median of five set differences, in MiB. */
const DEFAULT_BOUND_MIB = 45;
const STDERR_TAIL_LINES = 20;
/** The line omp's extension loader writes for an extension it could not import or start. */
const LOAD_FAILURE = "Failed to load extension";
/** Where under HOME Oh My Pi keeps its extension parse cache, and the cache's files. */
const PARSE_CACHE_DIR = join(".omp", "cache");
const PARSE_CACHE_DB = "legacy-pi-extension-cache.db";
const PARSE_CACHE_TABLE = "extension_parse_cache";
const PARSE_CACHE_FILES = [PARSE_CACHE_DB, `${PARSE_CACHE_DB}-wal`, `${PARSE_CACHE_DB}-shm`];
/** What pack writes beside the plugins, and what prime writes beside the cache it checked. */
const PACKED_JSON = "packed.json";
const PRIMED_JSON = "primed.json";

/** Each plugin: its directory name in a plugins directory, its package and its packed bundle. */
const PLUGINS = [
  { dir: "pi-envoy", source: "packages/pi-envoy", entry: "dist/envoy.js", declaresContract: false },
  {
    dir: "pi-legion",
    source: "packages/pi-legion",
    entry: "dist/legion.js",
    declaresContract: true,
  },
] as const;
type PluginDir = (typeof PLUGINS)[number]["dir"];

/** The plugins each plugin arm loads, in load order; the probe loads after them. */
const PLUGIN_ARMS = {
  both: ["pi-envoy", "pi-legion"],
  envoy: ["pi-envoy"],
  legion: ["pi-legion"],
} as const satisfies Record<string, readonly PluginDir[]>;
type PluginArm = keyof typeof PLUGIN_ARMS;
/** A measured start's arm: `none` loads the probe alone. */
type Arm = "none" | PluginArm;

const ORDERS = ["none-first", "both-first"] as const;
type Order = (typeof ORDERS)[number];
/** The orders of the thirteen pairs combine takes, pair 1 first: the no-plugin arm first in the odd
 *  pairs, the plugin arm first in the even ones. */
const PAIR_ORDERS: readonly Order[] = Array.from({ length: 13 }, (_, i) =>
  i % 2 === 0 ? "none-first" : "both-first"
);

/** The four arms of a round, in the order attribute prints them. */
const ARMS = ["none", "envoy", "legion", "both"] as const satisfies readonly Arm[];
/** The four start orders of a round; taken in turn, each four rounds put each arm once in each
 *  place. */
const START_ORDERS: readonly (readonly Arm[])[] = [
  ["none", "envoy", "legion", "both"],
  ["envoy", "legion", "both", "none"],
  ["legion", "both", "none", "envoy"],
  ["both", "none", "envoy", "legion"],
];
/** The start order of each of the thirteen rounds attribute takes, round 1 first, fixed before any
 *  set runs: the four orders in turn, so rounds 5, 9 and 13 take round 1's order again. */
const ROUND_ORDERS: readonly (readonly Arm[])[] = Array.from(
  { length: 13 },
  (_, i) => START_ORDERS[i % START_ORDERS.length]
);
/** The values of round's --round, "1" to "13". */
const ROUNDS = ROUND_ORDERS.map((_, i) => String(i + 1));

const READING_COLUMNS = [
  "arm",
  "anonMiB",
  "rssMiB",
  "heapMiB",
  "heapCapacityMiB",
  "extraMiB",
  "functions",
  "moduleRecords",
  "msAfterSpawn",
];

/** A bad subcommand, option or option value: exit 2. */
class UsageError extends Error {}

/** A build, a start or a cache that measured or kept nothing: exit 1. */
class RunFailure extends Error {}

/** A plugins directory: its path, each plugin's name@version, and the commit pack recorded. */
interface Plugins {
  dir: string;
  versions: Record<PluginDir, string>;
  packedCommit: string | null;
}

/** A file omp parses at start, with the content hash its parse cache key ends with. */
interface StartFile {
  path: string;
  hash: string;
}

/** packed.json. */
interface Packed {
  commit: string;
  plugins: Record<PluginDir, string>;
  time: string;
}

/** primed.json. */
interface Primed {
  plugins: string;
  commit: string | null;
  omp: string;
  ompSha256: string;
  files: StartFile[];
  time: string;
}

/** What pair writes, a pair that a failed start ended included. */
interface PairResult {
  conditions: {
    omp: string;
    ompSha256: string;
    plugins: string;
    versions: Record<PluginDir, string>;
    packedCommit: string | null;
    pluginArm: PluginArm;
    parseCache: { dir: string; primed: Primed } | null;
    order: Order;
    argv: Record<string, string[]>;
    env: readonly string[];
    readingAtMs: number;
    lateMs: number;
    time: string;
  };
  /** Each accepted reading in the order the starts ran. */
  readings: Array<{ arm: Arm; reading: Reading }>;
  /** The plugin arm's anonKiB less the no-plugin arm's, in MiB, or null when a start failed. */
  differenceMiB: number | null;
  /** The start that failed and ended the pair, or null when both gave a reading. */
  failure: {
    arm: Arm;
    /** null when the harness itself failed before the start ended, such as a failed cache copy. */
    spawnedAtMs: number | null;
    reason: string;
    /** What the probe wrote, if anything: a late reading, or one beside a load failure. */
    reading: Reading | null;
  } | null;
}

/** A warm summary combine writes, validated before combine-sets consumes it. */
interface CombineSummary {
  conditions: {
    ompSha256: string;
    versions: Record<PluginDir, string>;
    packedCommit: string | null;
    pluginArm: PluginArm;
    primed: Primed;
  };
  pairs: Array<{
    pair: number;
    file: string;
    order: Order;
    noneAnonKiB: number;
    pluginAnonKiB: number;
    differenceMiB: number;
  }>;
  medians: {
    noneAnonKiB: number;
    noneAnonMiB: number;
    pluginAnonKiB: number;
    pluginAnonMiB: number;
  };
  difference: { mib: number; boundMiB: number; pass: boolean };
  time: string;
}

/** What round writes, a round that a failed start ended included. */
interface RoundResult {
  conditions: {
    omp: string;
    ompSha256: string;
    plugins: string;
    versions: Record<PluginDir, string>;
    packedCommit: string | null;
    /** The probe's and both plugins' start files, with the hashes read before the starts. */
    files: StartFile[];
    parseCache: { dir: string; primed: Primed };
    round: number;
    order: readonly Arm[];
    argv: Record<Arm, string[]>;
    env: readonly string[];
    readingAtMs: number;
    lateMs: number;
    time: string;
  };
  /** Each accepted start's arm, spawn time (epoch ms) and reading, in the order the starts ran. */
  readings: Array<{ arm: Arm; spawnedAtMs: number; reading: Reading }>;
  /** The start that failed and ended the round, or null when all four gave a reading. */
  failure: {
    arm: Arm;
    /** null when the harness itself failed before the start ended, such as a failed cache copy. */
    spawnedAtMs: number | null;
    reason: string;
    /** What the probe wrote, if anything: a late reading, or one beside a load failure. */
    reading: Reading | null;
  } | null;
}

interface Launch {
  /** Epoch ms of the spawn. */
  spawnedAtMs: number;
  reading: Reading | null;
  /** How omp ended when it ended before its reading arrived, else null. */
  endedEarly: string | null;
  stderr: string;
}

/** Every scratch path not yet removed, and the omp now running: a signal removes and ends them. */
const scratch = new Set<string>();
let running: Subprocess | undefined;
let recordInterrupted: ((signal: string) => void) | undefined;

const progress = (line: string) => console.error(`plugin-start-memory: ${line}`);
const mib = (kib: number) => (kib / 1024).toFixed(1);
const now = () => new Date().toISOString();

/**
 * Parses one subcommand's options: every option takes a value, at most once, and none may be
 * empty. Positionals are refused unless `positionals` is set.
 */
function parse(
  command: string,
  argv: string[],
  names: string[],
  positionals = false
): { values: Record<string, string | undefined>; positionals: string[] } {
  try {
    const parsed = parseArgs({
      args: argv,
      options: Object.fromEntries(names.map((name) => [name, { type: "string" as const }])),
      strict: true,
      allowPositionals: positionals,
      tokens: true,
    });
    const seen = new Set<string>();
    for (const token of parsed.tokens) {
      if (token.kind !== "option") continue;
      if (seen.has(token.name)) throw new UsageError(`${command}: --${token.name} is given twice`);
      seen.add(token.name);
    }
    const values = parsed.values as Record<string, string | undefined>;
    for (const [name, value] of Object.entries(values)) {
      if (value === "") throw new UsageError(`${command}: --${name} must not be empty`);
    }
    return { values, positionals: parsed.positionals };
  } catch (error) {
    // parseArgs throws a TypeError naming the option for an unknown one or a missing value.
    throw error instanceof UsageError
      ? error
      : new UsageError(`${command}: ${(error as Error).message}`);
  }
}

function required(command: string, values: Record<string, string | undefined>, name: string) {
  const value = values[name];
  if (value === undefined) throw new UsageError(`${command} needs --${name}`);
  return value;
}

function oneOf<T extends string>(option: string, value: string, allowed: readonly T[]): T {
  if (!(allowed as readonly string[]).includes(value)) {
    throw new UsageError(`${option} must be one of ${allowed.join(", ")}: ${value}`);
  }
  return value as T;
}

function ompOption(value: string): string {
  const omp = resolve(value);
  let executable = false;
  try {
    executable = statSync(omp).isFile();
    accessSync(omp, constants.X_OK);
  } catch {
    executable = false;
  }
  if (!executable) throw new UsageError(`--omp ${omp} is not an executable file`);
  return omp;
}

/** The directory `value` names, refused unless it does not exist or is empty. */
function freshDir(option: string, value: string): string {
  const path = resolve(value);
  if (existsSync(path) && (!statSync(path).isDirectory() || readdirSync(path).length > 0)) {
    throw new UsageError(`${option} ${path} exists and is not an empty directory`);
  }
  return path;
}

/** The file `value` names, refused when it exists or its parent is not a directory. */
function newFile(option: string, value: string): string {
  const path = resolve(value);
  if (existsSync(path)) throw new UsageError(`${option} ${path} already exists`);
  if (!existsSync(dirname(path)) || !statSync(dirname(path)).isDirectory()) {
    throw new UsageError(`${option} ${path}: its parent is not a directory`);
  }
  return path;
}

/**
 * Why a plugin's manifest would make omp load nothing, or null when its entries name real files.
 * omp silently skips a missing manifest entry, unlike a missing file passed with -e: stderr's
 * load-failure check cannot catch it.
 */
function unloadable(dir: string): string | null {
  const path = join(dir, "package.json");
  if (!existsSync(path)) return `${path} is not there`;
  let manifest: { omp?: { extensions?: unknown } };
  try {
    manifest = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    return `${path} is not JSON: ${(error as Error).message}`;
  }
  const entries = manifest.omp?.extensions;
  if (!Array.isArray(entries) || entries.length === 0) {
    return `${path} names no omp.extensions, so omp would load no plugin`;
  }
  for (const entry of entries) {
    if (typeof entry !== "string") return `${path}: omp.extensions has a non-string entry`;
    const file = join(dir, entry);
    if (!existsSync(file) || !statSync(file).isFile()) {
      return `${path}: omp.extensions names ${entry}, not a file, so omp would skip it and the start would measure nothing`;
    }
  }
  return null;
}

/** Each plugin's `name@version` from its package.json in plugins directory `dir`. */
function pluginVersions(dir: string): Record<PluginDir, string> {
  const versions: Partial<Record<PluginDir, string>> = {};
  for (const plugin of PLUGINS) {
    const { name, version } = JSON.parse(
      readFileSync(join(dir, plugin.dir, "package.json"), "utf8")
    );
    versions[plugin.dir] = `${name}@${version}`;
  }
  return versions as Record<PluginDir, string>;
}

/** The plugins directory `value` names, refused unless both plugins in it would load. */
function readPlugins(value: string): Plugins {
  const dir = resolve(value);
  for (const plugin of PLUGINS) {
    const why = unloadable(join(dir, plugin.dir));
    if (why !== null) throw new UsageError(`--plugins ${dir}: ${why}`);
  }
  let packedCommit: string | null = null;
  const packedPath = join(dir, PACKED_JSON);
  if (existsSync(packedPath)) {
    let commit: unknown;
    try {
      commit = (JSON.parse(readFileSync(packedPath, "utf8")) as Partial<Packed>).commit;
    } catch {
      commit = undefined;
    }
    if (typeof commit !== "string" || !/^[0-9a-f]{40}$/.test(commit)) {
      throw new UsageError(`--plugins ${dir}: ${packedPath} names no full commit sha`);
    }
    packedCommit = commit;
  }
  return { dir, versions: pluginVersions(dir), packedCommit };
}

function within(dir: string, path: string): boolean {
  const rel = relative(dir, path);
  return rel !== "" && rel !== ".." && !rel.startsWith(`..${sep}`) && !isAbsolute(rel);
}

/**
 * The files omp parses at a start of the named plugins in `dir`, each with its content hash: the
 * probe, which every start loads, the no-plugin arm's too; every manifest entry; and every file
 * such a file imports, transitively, by a relative literal specifier (`import`, `export ... from`,
 * `import("./...")`). A packed plugin loads only `.js` files under its dist/, so a file elsewhere
 * is refused rather than left unchecked.
 */
async function startFiles(dir: string, plugins: readonly PluginDir[]): Promise<StartFile[]> {
  const transpiler = new Bun.Transpiler({ loader: "js" });
  // Oh My Pi keys a parsed file by its extension and Bun.hash of its text.
  const probeText = await Bun.file(PROBE).text();
  const files: StartFile[] = [{ path: PROBE, hash: Bun.hash(probeText).toString(16) }];
  for (const plugin of plugins) {
    const root = join(dir, plugin);
    const dist = join(root, "dist");
    const manifest = JSON.parse(readFileSync(join(root, "package.json"), "utf8")) as {
      omp: { extensions: string[] };
    };
    const queue = manifest.omp.extensions.map((entry) => ({
      path: join(root, entry),
      from: `${join(root, "package.json")} omp.extensions entry ${entry}`,
    }));
    for (let i = 0; i < queue.length; i++) {
      const { path, from } = queue[i];
      if (files.some((file) => file.path === path)) continue;
      if (!within(dist, path) || extname(path) !== ".js") {
        throw new UsageError(
          `--plugins ${dir}: ${from} names ${path}, not a .js file under ${dist}, so the parse cache check would not cover it`
        );
      }
      if (!existsSync(path) || !statSync(path).isFile()) {
        throw new UsageError(`--plugins ${dir}: ${from} names ${path}, which is not a file`);
      }
      const text = await Bun.file(path).text();
      files.push({ path, hash: Bun.hash(text).toString(16) });
      let imports: Bun.Import[];
      try {
        imports = transpiler.scanImports(text);
      } catch (error) {
        throw new UsageError(`--plugins ${dir}: ${path} does not parse: ${String(error)}`);
      }
      for (const { kind, path: specifier } of imports) {
        if (kind !== "import-statement" && kind !== "dynamic-import") continue;
        if (!specifier.startsWith("./") && !specifier.startsWith("../")) continue;
        queue.push({
          path: resolve(dirname(path), specifier),
          from: `${path} imports ${specifier}`,
        });
      }
    }
  }
  return files;
}

/** Copies the parse cache files present in `from` into `to`, and returns their names. */
function copyCache(from: string, to: string): string[] {
  mkdirSync(to, { recursive: true });
  const copied: string[] = [];
  for (const name of PARSE_CACHE_FILES) {
    if (!existsSync(join(from, name))) continue;
    copyFileSync(join(from, name), join(to, name));
    copied.push(name);
  }
  return copied;
}

/**
 * One line for each of `files` the parse cache in `dir` holds no key for, or one line saying why
 * the cache cannot be read; none when it holds them all. It reads a copy, since SQLite can refuse
 * a database another process holds open.
 */
async function cacheGaps(dir: string, files: StartFile[]): Promise<string[]> {
  return withScratch("psm-cache-", async (copy) => {
    let hashes: Set<string>;
    try {
      copyCache(dir, copy);
      const db = new Database(join(copy, PARSE_CACHE_DB));
      try {
        const rows = db.query(`SELECT cache_key FROM ${PARSE_CACHE_TABLE}`).all() as Array<{
          cache_key: string;
        }>;
        // A key is `<version>:<extension>:<hash>`.
        hashes = new Set(
          rows.map(({ cache_key }) => cache_key.slice(cache_key.lastIndexOf(":") + 1))
        );
      } finally {
        db.close();
      }
    } catch (error) {
      return [`${join(dir, PARSE_CACHE_DB)} cannot be read: ${(error as Error).message}`];
    }
    return files
      .filter(({ hash }) => !hashes.has(hash))
      .map(({ path, hash }) => `${path}: no key ends with :${hash}`);
  });
}

function resolveCommit(rev: string): string {
  const parsed = Bun.spawnSync([
    "git",
    "-C",
    REPO,
    "rev-parse",
    "--verify",
    "--quiet",
    `${rev}^{commit}`,
  ]);
  const sha = parsed.stdout.toString().trim();
  if (parsed.exitCode !== 0 || !/^[0-9a-f]{40}$/.test(sha)) {
    throw new UsageError(`--commit ${rev} names no commit of ${REPO}`);
  }
  return sha;
}

async function sha256(path: string): Promise<string> {
  const hasher = new Bun.CryptoHasher("sha256");
  for await (const chunk of Bun.file(path).stream()) hasher.update(chunk);
  return hasher.digest("hex");
}

/** Runs one build step with this process's environment, and returns its stdout. */
async function step(argv: string[], cwd: string): Promise<string> {
  progress(`${argv.join(" ")}  (in ${cwd})`);
  const child = Bun.spawn(argv, { cwd, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) {
    const output = `${stdout}${stderr}`.trimEnd().split("\n").slice(-40).join("\n");
    throw new RunFailure(`${argv.join(" ")} exited ${code} in ${cwd}; its output ends:\n${output}`);
  }
  return stdout;
}

/**
 * Packs both plugins from commit `sha` into `stage/<plugin dir>` with the steps of the worker
 * image's plugin stage (packages/daemon/docker/worker.Dockerfile): the commit's tree, its frozen
 * install without lifecycle scripts, each manifest pointed at its packed bundle (and pi-legion's
 * given the tree's contract number), `bun pm pack`, and the tarball unpacked. The tree is removed
 * once both are unpacked.
 */
async function packPlugins(sha: string, work: string, stage: string): Promise<void> {
  const tree = join(work, "tree");
  mkdirSync(tree);
  progress(`git archive ${sha} | tar -x -C ${tree}`);
  const archive = Bun.spawn(["git", "-C", REPO, "archive", sha], { stdout: "pipe" });
  const untar = Bun.spawn(["tar", "-x", "-C", tree], { stdin: archive.stdout });
  const [archived, untarred] = await Promise.all([archive.exited, untar.exited]);
  if (archived !== 0 || untarred !== 0) {
    throw new RunFailure(`git archive ${sha} exited ${archived}, and tar -x exited ${untarred}`);
  }
  await step(["bun", "install", "--frozen-lockfile", "--ignore-scripts"], tree);
  const contract = (await step(["bash", "scripts/daemon-contract.sh"], tree)).trim();
  if (!/^\d+$/.test(contract)) {
    throw new RunFailure(`scripts/daemon-contract.sh printed no contract number: "${contract}"`);
  }
  for (const plugin of PLUGINS) {
    const dir = join(tree, plugin.source);
    const manifestPath = join(dir, "package.json");
    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as {
      omp: { extensions: string[] };
      legion?: Record<string, unknown>;
    };
    manifest.omp.extensions = [plugin.entry];
    if (plugin.declaresContract) {
      manifest.legion = { ...manifest.legion, daemonApiVersion: Number(contract) };
    }
    writeFileSync(manifestPath, `${JSON.stringify(manifest, null, 2)}\n`);
    await step(["bun", "pm", "pack"], dir);
    const packed = readdirSync(dir).filter((name) => name.endsWith(".tgz"));
    if (packed.length !== 1) {
      throw new RunFailure(`bun pm pack left ${packed.length} tarballs in ${dir}, not one`);
    }
    const into = join(stage, plugin.dir);
    mkdirSync(into);
    await step(["tar", "xzf", join(dir, packed[0]), "-C", into, "--strip-components=1"], dir);
  }
  rmSync(tree, { recursive: true, force: true });
}

/** The command line of one start: the plugins in `extensions`, in that order, then the probe. */
function ompArgv(omp: string, extensions: string[]): string[] {
  return [omp, ...OMP_FLAGS, ...extensions.flatMap((dir) => ["-e", dir]), "-e", PROBE];
}

/** The command line of a start of `arm` with the plugins of plugins directory `dir`. */
function armArgv(omp: string, dir: string, arm: Arm): string[] {
  return ompArgv(omp, arm === "none" ? [] : PLUGIN_ARMS[arm].map((plugin) => join(dir, plugin)));
}

/**
 * Starts omp once, with command line `argv` and HOME and TMPDIR at `home`, waits for the probe's
 * reading or omp's end, then ends omp (SIGTERM, SIGKILL after TERM_GRACE_MS) and waits for its
 * exit. With `readAfterLoad` the probe is told omp was spawned READING_AT_MS earlier, so it reads
 * as soon as it has loaded.
 */
async function launch(argv: string[], home: string, readAfterLoad: boolean): Promise<Launch> {
  const out = join(home, "reading.json");
  const stderrPath = join(home, "omp.stderr");
  const cwd = join(home, "work");
  mkdirSync(cwd);
  const spawnedAt = Date.now();
  const child = Bun.spawn(argv, {
    cwd,
    // Built from nothing: no role configuration, no LEGION_, ENVOY_ or DISPATCH_ variable, so
    // Envoy is unreachable and every arm starts the same way.
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      TMPDIR: home,
      ANTHROPIC_API_KEY: "x",
      PLUGIN_START_MEMORY_SPAWNED_AT: String(readAfterLoad ? spawnedAt - READING_AT_MS : spawnedAt),
      PLUGIN_START_MEMORY_OUT: out,
    } satisfies Record<(typeof ENV_NAMES)[number], string>,
    // omp's RPC mode runs while its stdin is open; nothing is ever written to it.
    stdin: "pipe",
    stdout: Bun.file(join(home, "omp.stdout")),
    stderr: Bun.file(stderrPath),
  });
  running = child;
  const ended = () => child.exitCode !== null || child.signalCode !== null;
  while (!ended() && !existsSync(out) && Date.now() < spawnedAt + DEADLINE_MS) {
    await Bun.sleep(POLL_MS);
  }
  const endedEarly = !ended()
    ? null
    : child.exitCode !== null
      ? `exited with code ${child.exitCode}`
      : `was killed by ${child.signalCode}`;
  if (!ended()) {
    child.kill("SIGTERM");
    await Promise.race([child.exited, Bun.sleep(TERM_GRACE_MS)]);
    if (!ended()) child.kill("SIGKILL");
  }
  await child.exited;
  child.stdin.end();
  running = undefined;
  return {
    spawnedAtMs: spawnedAt,
    reading: existsSync(out) ? (JSON.parse(readFileSync(out, "utf8")) as Reading) : null,
    endedEarly,
    stderr: readFileSync(stderrPath, "utf8"),
  };
}

/** The launch's reading; a start that loaded no extension, read nothing or read late is refused. */
function accept(label: string, launched: Launch, checkLateness: boolean): Reading {
  const tail = launched.stderr.trimEnd().split("\n").slice(-STDERR_TAIL_LINES).join("\n");
  const stderr = `\nomp's stderr, last ${STDERR_TAIL_LINES} lines:\n${tail || "(empty)"}`;
  const failures = launched.stderr.split("\n").filter((line) => line.includes(LOAD_FAILURE));
  if (failures.length > 0) {
    throw new RunFailure(
      `${label}: omp did not load an extension, so the start measures nothing:\n${failures.join("\n")}${stderr}`
    );
  }
  const { reading } = launched;
  if (reading === null) {
    const why =
      launched.endedEarly === null
        ? `within ${DEADLINE_MS} ms of the spawn`
        : `before omp ${launched.endedEarly}`;
    throw new RunFailure(`${label}: no reading ${why}${stderr}`);
  }
  if (checkLateness && reading.msAfterSpawn > READING_AT_MS + LATE_MS) {
    throw new RunFailure(
      `${label}: the reading is late: taken ${reading.msAfterSpawn} ms after the spawn, more than ${LATE_MS} ms after ${READING_AT_MS} ms (omp's load ran past the reading time)${stderr}`
    );
  }
  return reading;
}

/** Runs `body` with a new scratch directory, and removes the directory after it. */
async function withScratch<T>(prefix: string, body: (dir: string) => Promise<T>): Promise<T> {
  const dir = mkdtempSync(join(tmpdir(), prefix));
  scratch.add(dir);
  try {
    return await body(dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
    scratch.delete(dir);
  }
}

/**
 * Runs one measured start of command line `argv` in a fresh HOME, which first gets a copy of the
 * parse cache in `cache`, when there is one, and returns what the start left.
 */
async function measure(label: string, argv: string[], cache: string | null): Promise<Launch> {
  return withScratch("psm-", async (home) => {
    // Every arm's HOME gets the same cache, the no-plugin arm's too, so no arm parses at start.
    if (cache !== null) copyCache(cache, join(home, PARSE_CACHE_DIR));
    progress(`${label}: measuring`);
    return launch(argv, home, false);
  });
}

function unreturnedReading(): Pick<Launch, "spawnedAtMs" | "reading"> | null {
  for (const dir of scratch) {
    const path = join(dir, "reading.json");
    if (!existsSync(path)) continue;
    const reading = JSON.parse(readFileSync(path, "utf8")) as Reading;
    return { spawnedAtMs: reading.takenAtMs - reading.msAfterSpawn, reading };
  }
  return null;
}

function median(values: number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

/**
 * One table row: the first `left` cells left-aligned, the rest right-aligned under `columns`. A
 * left-aligned cell is at least 10 wide, room for an order such as `none-first`.
 */
function row(columns: string[], cells: Array<string | number>, left = 1): string {
  return cells
    .map((cell, i) => {
      const width = Math.max(columns[i].length, i < left ? 10 : 6);
      return i < left ? String(cell).padEnd(width) : String(cell).padStart(width);
    })
    .join(" ");
}

/** A start's line under READING_COLUMNS. */
function readingRow(arm: Arm, reading: Reading): string {
  return row(READING_COLUMNS, [
    arm,
    mib(reading.anonKiB),
    mib(reading.rssKiB),
    mib(reading.heapSize / 1024),
    mib(reading.heapCapacity / 1024),
    mib(reading.extraMemorySize / 1024),
    reading.functions,
    reading.moduleRecords,
    reading.msAfterSpawn,
  ]);
}

function printPlugins(plugins: Plugins): void {
  console.log(`commit: ${plugins.packedCommit ?? `none (no ${PACKED_JSON} in ${plugins.dir})`}`);
  for (const { dir } of PLUGINS) {
    console.log(`${dir}: ${plugins.versions[dir]} ${join(plugins.dir, dir)}`);
  }
}

async function pack(argv: string[]): Promise<void> {
  const { values } = parse("pack", argv, ["commit", "out"]);
  const sha = resolveCommit(required("pack", values, "commit"));
  const out = freshDir("--out", required("pack", values, "out"));
  await withScratch("psm-build-", async (work) => {
    const stage = join(work, "stage");
    mkdirSync(stage);
    await packPlugins(sha, work, stage);
    for (const plugin of PLUGINS) {
      const why = unloadable(join(stage, plugin.dir));
      if (why !== null) throw new RunFailure(`the plugins packed from ${sha}: ${why}`);
    }
    mkdirSync(out, { recursive: true });
    for (const plugin of PLUGINS) {
      cpSync(join(stage, plugin.dir), join(out, plugin.dir), {
        recursive: true,
        preserveTimestamps: true,
        verbatimSymlinks: true,
      });
    }
  });
  const packed: Packed = { commit: sha, plugins: pluginVersions(out), time: now() };
  writeFileSync(join(out, PACKED_JSON), `${JSON.stringify(packed, null, 2)}\n`);
  printPlugins({ dir: out, versions: packed.plugins, packedCommit: sha });
  progress(`wrote ${join(out, PACKED_JSON)}`);
}

async function prime(argv: string[]): Promise<void> {
  const { values } = parse("prime", argv, ["omp", "plugins", "out"]);
  const omp = ompOption(values.omp ?? DEFAULT_OMP);
  const plugins = readPlugins(required("prime", values, "plugins"));
  const out = freshDir("--out", required("prime", values, "out"));
  const files = await startFiles(plugins.dir, PLUGIN_ARMS.both);
  const ompSha256 = await sha256(omp);
  console.log(`omp: ${omp} sha256 ${ompSha256}`);
  printPlugins(plugins);

  const copied = await withScratch("psm-prime-", async (home) => {
    progress("priming the parse cache: one omp start with both plugins, read once they load");
    const extensions = PLUGIN_ARMS.both.map((dir) => join(plugins.dir, dir));
    accept("the priming start", await launch(ompArgv(omp, extensions), home, true), false);
    // launch returns once omp has exited, so the cache's files are whole.
    const cache = join(home, PARSE_CACHE_DIR);
    if (!existsSync(join(cache, PARSE_CACHE_DB))) {
      throw new RunFailure(`the priming start left no ${join(PARSE_CACHE_DIR, PARSE_CACHE_DB)}`);
    }
    mkdirSync(out, { recursive: true });
    return copyCache(cache, out);
  });
  const gaps = await cacheGaps(out, files);
  if (gaps.length > 0) {
    for (const name of copied) rmSync(join(out, name), { force: true });
    throw new RunFailure(
      `the parse cache the priming start left lacks files omp parses at start, so a measured start would parse them; ${out} keeps nothing:\n${gaps.join("\n")}`
    );
  }
  const primed: Primed = {
    plugins: plugins.dir,
    commit: plugins.packedCommit,
    omp,
    ompSha256,
    files,
    time: now(),
  };
  writeFileSync(join(out, PRIMED_JSON), `${JSON.stringify(primed, null, 2)}\n`);
  for (const { path, hash } of files) console.log(`cached: ${path} ${hash}`);
  console.log(`primed: ${out} (${copied.join(", ")})`);
  progress(`wrote ${join(out, PRIMED_JSON)}`);
}

/**
 * The parse cache directory `value` names, refused unless prime wrote it and it holds a key for
 * every file in `files`.
 */
async function readParseCache(
  value: string,
  files: StartFile[]
): Promise<{ dir: string; primed: Primed }> {
  const dir = resolve(value);
  if (!existsSync(join(dir, PARSE_CACHE_DB))) {
    throw new UsageError(`--parse-cache ${dir} holds no ${PARSE_CACHE_DB}; prime writes one`);
  }
  let primed: Primed;
  try {
    primed = JSON.parse(readFileSync(join(dir, PRIMED_JSON), "utf8"));
  } catch (error) {
    throw new UsageError(
      `--parse-cache ${dir}: ${PRIMED_JSON} cannot be read (${(error as Error).message}); prime writes it once it has checked the cache`
    );
  }
  const gaps = await cacheGaps(dir, files);
  if (gaps.length > 0) {
    throw new UsageError(
      `--parse-cache ${dir} lacks files the plugin arm parses at start, so that start would parse them:\n${gaps.join("\n")}`
    );
  }
  return { dir, primed };
}

async function pair(argv: string[]): Promise<void> {
  const { values } = parse("pair", argv, [
    "omp",
    "plugins",
    "order",
    "out",
    "parse-cache",
    "plugin-arm",
  ]);
  const omp = ompOption(values.omp ?? DEFAULT_OMP);
  const plugins = readPlugins(required("pair", values, "plugins"));
  const order = oneOf("--order", required("pair", values, "order"), ORDERS);
  const pluginArm = oneOf(
    "--plugin-arm",
    values["plugin-arm"] ?? "both",
    Object.keys(PLUGIN_ARMS) as PluginArm[]
  );
  const out = newFile("--out", required("pair", values, "out"));
  const cacheValue = values["parse-cache"];
  const parseCache =
    cacheValue === undefined
      ? null
      : await readParseCache(cacheValue, await startFiles(plugins.dir, PLUGIN_ARMS[pluginArm]));
  const ompSha256 = await sha256(omp);
  const arms: Arm[] = order === "none-first" ? ["none", pluginArm] : [pluginArm, "none"];
  const argvs: Record<string, string[]> = {};
  for (const arm of arms) argvs[arm] = armArgv(omp, plugins.dir, arm);

  console.log(`omp: ${omp} sha256 ${ompSha256}`);
  printPlugins(plugins);
  console.log(
    `parse cache: ${parseCache === null ? "cold (each start's HOME is empty)" : `${parseCache.dir} (primed ${parseCache.primed.time})`}`
  );
  console.log(
    `order: ${order}; plugin arm: ${pluginArm} (${PLUGIN_ARMS[pluginArm].join(", ")}); reading at ${READING_AT_MS} ms after spawn`
  );
  console.log(row(READING_COLUMNS, READING_COLUMNS));

  const conditions: Omit<PairResult["conditions"], "time"> = {
    omp,
    ompSha256,
    plugins: plugins.dir,
    versions: plugins.versions,
    packedCommit: plugins.packedCommit,
    pluginArm,
    parseCache,
    order,
    argv: argvs,
    env: ENV_NAMES,
    readingAtMs: READING_AT_MS,
    lateMs: LATE_MS,
  };
  const readings: PairResult["readings"] = [];
  const write = (failure: PairResult["failure"], differenceMiB: number | null) => {
    const result: PairResult = {
      conditions: { ...conditions, time: now() },
      readings,
      differenceMiB,
      failure,
    };
    // "wx" refuses a file that appeared while the starts ran.
    writeFileSync(out, `${JSON.stringify(result, null, 2)}\n`, { flag: "wx" });
    progress(
      failure === null
        ? `wrote ${out}`
        : `wrote ${out}: the ${readings.length} readings before arm ${failure.arm} failed, and its failure`
    );
  };
  const writeFailure = (
    arm: Arm,
    launched: Pick<Launch, "spawnedAtMs" | "reading"> | null,
    reason: string
  ) => {
    try {
      write(
        {
          arm,
          spawnedAtMs: launched?.spawnedAtMs ?? null,
          reason,
          reading: launched?.reading ?? null,
        },
        null
      );
    } catch (writeError) {
      progress(`${out} was not written: ${(writeError as Error).message}`);
    }
  };
  for (const arm of arms) {
    const label = `arm ${arm}`;
    let launched: Launch | null = null;
    recordInterrupted = (signal) =>
      writeFailure(arm, launched ?? unreturnedReading(), `${label}: interrupted by ${signal}`);
    try {
      launched = await measure(label, argvs[arm], parseCache?.dir ?? null);
      const reading = accept(label, launched, true);
      readings.push({ arm, reading });
      console.log(readingRow(arm, reading));
    } catch (error) {
      writeFailure(arm, launched, error instanceof Error ? error.message : String(error));
      throw error;
    }
  }
  recordInterrupted = undefined;
  const anonKiB = Object.fromEntries(readings.map(({ arm, reading }) => [arm, reading.anonKiB]));
  const differenceMiB = (anonKiB[pluginArm] - anonKiB.none) / 1024;
  console.log(`difference (${pluginArm} - none): ${differenceMiB.toFixed(1)} MiB`);
  write(null, differenceMiB);
}

/** The pair file at `path`, refused unless it holds what pair writes. */
function readPair(path: string): PairResult {
  let result: PairResult;
  try {
    result = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    throw new UsageError(`${path} cannot be read as JSON: ${(error as Error).message}`);
  }
  if (result?.failure) {
    throw new UsageError(
      `${path} ended when its start of arm ${result.failure.arm} failed; run that pair again into a new file. The failure: ${String(result.failure.reason).split("\n")[0]}`
    );
  }
  const conditions = result?.conditions;
  const anonKiB = new Map(
    (Array.isArray(result?.readings) ? result.readings : []).map((r) => [
      r?.arm,
      r?.reading?.anonKiB,
    ])
  );
  if (
    typeof conditions?.ompSha256 !== "string" ||
    typeof conditions.versions !== "object" ||
    !Object.hasOwn(PLUGIN_ARMS, conditions.pluginArm) ||
    !(ORDERS as readonly string[]).includes(conditions.order) ||
    typeof anonKiB.get("none") !== "number" ||
    typeof anonKiB.get(conditions.pluginArm) !== "number"
  ) {
    throw new UsageError(`${path} is not a file pair wrote`);
  }
  return result;
}

/** The conditions the thirteen pairs must share, by the name a refusal gives each. */
function shared(result: PairResult): Record<string, unknown> {
  const { conditions } = result;
  return {
    "omp sha256": conditions.ompSha256,
    "plugin versions": conditions.versions,
    "packed commit": conditions.packedCommit,
    "plugin arm": conditions.pluginArm,
    "parse cache (its primed.json, or null when cold)": conditions.parseCache?.primed ?? null,
  };
}

async function combine(argv: string[]): Promise<void> {
  const { values, positionals } = parse("combine", argv, ["bound-mib", "out"], true);
  const boundText = values["bound-mib"] ?? String(DEFAULT_BOUND_MIB);
  if (!/^\d+$/.test(boundText) || Number(boundText) < 1 || !Number.isFinite(Number(boundText))) {
    throw new UsageError(`--bound-mib must be an integer of at least 1: ${boundText}`);
  }
  const boundMiB = Number(boundText);
  const out = values.out === undefined ? undefined : newFile("--out", values.out);
  if (positionals.length !== PAIR_ORDERS.length) {
    throw new UsageError(
      `combine takes exactly ${PAIR_ORDERS.length} pair files, pair 1 first; it was given ${positionals.length}`
    );
  }
  const files = positionals.map((value) => resolve(value));
  const pairs = files.map(readPair);
  pairs.forEach((result, i) => {
    if (result.conditions.order !== PAIR_ORDERS[i]) {
      throw new UsageError(
        `pair ${i + 1}, ${files[i]}, ran ${result.conditions.order}; the pairs must have run ${PAIR_ORDERS.join(", ")}, in the order given`
      );
    }
  });
  const first = shared(pairs[0]);
  pairs.forEach((result, i) => {
    for (const [name, value] of Object.entries(shared(result))) {
      if (JSON.stringify(value) !== JSON.stringify(first[name])) {
        throw new UsageError(
          `pair ${i + 1}, ${files[i]}, differs from pair 1 in its ${name}: ${JSON.stringify(value)}, not ${JSON.stringify(first[name])}`
        );
      }
    }
  });

  const { conditions } = pairs[0];
  const pluginArm = conditions.pluginArm;
  const rows = pairs.map((result, i) => {
    // readPair has checked that both arms' readings are there.
    const anonKiB = new Map(result.readings.map(({ arm, reading }) => [arm, reading.anonKiB]));
    const none = anonKiB.get("none") ?? Number.NaN;
    const plugin = anonKiB.get(pluginArm) ?? Number.NaN;
    return {
      pair: i + 1,
      file: files[i],
      order: result.conditions.order,
      noneAnonKiB: none,
      pluginAnonKiB: plugin,
      differenceMiB: (plugin - none) / 1024,
    };
  });
  const medianNone = median(rows.map((r) => r.noneAnonKiB));
  const medianPlugin = median(rows.map((r) => r.pluginAnonKiB));
  const differenceMiB = (medianPlugin - medianNone) / 1024;
  const pass = differenceMiB <= boundMiB;

  const columns = [
    "pair",
    "order",
    "none anonMiB",
    `${pluginArm} anonMiB`,
    `${pluginArm} - none MiB`,
  ];
  console.log(`omp sha256: ${conditions.ompSha256}`);
  console.log(`commit: ${conditions.packedCommit ?? "none (no packed.json)"}`);
  for (const { dir } of PLUGINS) console.log(`${dir}: ${conditions.versions[dir]}`);
  console.log(
    `plugin arm: ${pluginArm} (${PLUGIN_ARMS[pluginArm].join(", ")}); parse cache: ${conditions.parseCache === null ? "cold" : `primed ${conditions.parseCache.primed.time}`}`
  );
  console.log(row(columns, columns, 2));
  for (const r of rows) {
    const cells = [r.pair, r.order, mib(r.noneAnonKiB), mib(r.pluginAnonKiB)];
    console.log(row(columns, [...cells, r.differenceMiB.toFixed(1)], 2));
  }
  console.log(`median anonMiB none: ${mib(medianNone)}`);
  console.log(`median anonMiB ${pluginArm}: ${mib(medianPlugin)}`);
  console.log(`difference (${pluginArm} - none medians): ${differenceMiB.toFixed(1)} MiB`);
  console.log(`bound ${boundMiB} MiB: ${pass ? "pass" : "fail"}`);

  if (out !== undefined) {
    const summary = {
      conditions: {
        ompSha256: conditions.ompSha256,
        versions: conditions.versions,
        packedCommit: conditions.packedCommit,
        pluginArm,
        primed: conditions.parseCache?.primed ?? null,
      },
      pairs: rows,
      medians: {
        noneAnonKiB: medianNone,
        noneAnonMiB: Number(mib(medianNone)),
        pluginAnonKiB: medianPlugin,
        pluginAnonMiB: Number(mib(medianPlugin)),
      },
      difference: { mib: differenceMiB, boundMiB, pass },
      time: now(),
    };
    writeFileSync(out, `${JSON.stringify(summary, null, 2)}\n`, { flag: "wx" });
    progress(`wrote ${out}`);
  }
}

/** A warm combine summary, refused before any of its fields are consumed as typed values. */
function readCombineSummary(path: string): CombineSummary {
  let result: unknown;
  try {
    result = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    throw new UsageError(`${path} cannot be read as JSON: ${(error as Error).message}`);
  }
  const object = (value: unknown): value is Record<string, unknown> =>
    typeof value === "object" && value !== null && !Array.isArray(value);
  const text = (value: unknown): value is string => typeof value === "string" && value !== "";
  const finite = (value: unknown): value is number =>
    typeof value === "number" && Number.isFinite(value);
  const memory = (value: unknown) => finite(value) && value >= 0;
  const sha256 = (value: unknown) => text(value) && /^[0-9a-f]{64}$/.test(value);
  const commit = (value: unknown) =>
    value === null || (text(value) && /^[0-9a-f]{40}$/.test(value));
  const startFiles = (value: unknown) =>
    Array.isArray(value) &&
    value.length > 0 &&
    value.every(
      (file: unknown) =>
        object(file) && text(file.path) && text(file.hash) && /^[0-9a-f]+$/.test(file.hash)
    );
  if (!object(result) || !object(result.conditions)) {
    throw new UsageError(`${path} is not a summary combine wrote`);
  }
  const { conditions, pairs, medians, difference } = result;
  const { primed, versions } = conditions;
  const checks: Array<[string, boolean]> = [
    ["conditions.ompSha256, the binary's sha256", sha256(conditions.ompSha256)],
    [
      "conditions.versions, each plugin's name@version",
      object(versions) && PLUGINS.every(({ dir }) => text(versions[dir])),
    ],
    ["conditions.packedCommit, a full commit sha or null", commit(conditions.packedCommit)],
    [
      "conditions.pluginArm, the plugin arm",
      text(conditions.pluginArm) && Object.hasOwn(PLUGIN_ARMS, conditions.pluginArm),
    ],
    [
      "conditions.primed, a nonnull warm-cache priming record",
      object(primed) &&
        text(primed.plugins) &&
        commit(primed.commit) &&
        text(primed.omp) &&
        sha256(primed.ompSha256) &&
        startFiles(primed.files) &&
        text(primed.time),
    ],
    [
      "medians, each arm's anonymous KiB and MiB",
      object(medians) &&
        memory(medians.noneAnonKiB) &&
        memory(medians.noneAnonMiB) &&
        memory(medians.pluginAnonKiB) &&
        memory(medians.pluginAnonMiB),
    ],
    [
      "difference, its finite mib, positive integer boundMiB and boolean pass",
      object(difference) &&
        finite(difference.mib) &&
        finite(difference.boundMiB) &&
        Number.isInteger(difference.boundMiB) &&
        difference.boundMiB >= 1 &&
        typeof difference.pass === "boolean",
    ],
    ["time, when combine wrote the summary", text(result.time)],
  ];
  const defect = checks.find(([, held]) => !held)?.[0];
  if (defect !== undefined) {
    throw new UsageError(`${path} has no usable ${defect}, which combine writes`);
  }
  if (!Array.isArray(pairs) || pairs.length !== PAIR_ORDERS.length) {
    throw new UsageError(`${path} must hold exactly ${PAIR_ORDERS.length} pair rows`);
  }
  pairs.forEach((pair: unknown, i) => {
    if (!object(pair) || pair.pair !== i + 1 || pair.order !== PAIR_ORDERS[i]) {
      throw new UsageError(
        `${path} pair row ${i + 1} must hold pair ${i + 1} with order ${PAIR_ORDERS[i]}`
      );
    }
    if (
      !text(pair.file) ||
      !isAbsolute(pair.file) ||
      !memory(pair.noneAnonKiB) ||
      !memory(pair.pluginAnonKiB) ||
      !finite(pair.differenceMiB)
    ) {
      throw new UsageError(`${path} pair row ${i + 1} has no usable file or memory readings`);
    }
  });
  // Every field of the warm producer contract has been checked above.
  return result as unknown as CombineSummary;
}

/** The identities all five sets share; each set has its own priming time. */
function combineSetShared(result: CombineSummary): Record<string, unknown> {
  const { conditions } = result;
  return {
    "omp sha256": conditions.ompSha256,
    "plugin versions": PLUGINS.map(({ dir }) => conditions.versions[dir]),
    "packed commit": conditions.packedCommit,
    "plugin arm": conditions.pluginArm,
    "primed files": conditions.primed.files.map(({ path, hash }) => ({ path, hash })),
  };
}

async function combineSets(argv: string[]): Promise<void> {
  const { values, positionals } = parse("combine-sets", argv, ["bound-mib", "out"], true);
  const boundText = values["bound-mib"] ?? String(DEFAULT_BOUND_MIB);
  const boundMiB = Number(boundText);
  if (!/^\d+$/.test(boundText) || !Number.isFinite(boundMiB) || boundMiB < 1) {
    throw new UsageError(`--bound-mib must be an integer of at least 1: ${boundText}`);
  }
  const out = values.out === undefined ? undefined : newFile("--out", values.out);
  if (positionals.length !== 5) {
    throw new UsageError(
      `combine-sets takes exactly 5 combine summary files; it was given ${positionals.length}`
    );
  }
  const files = positionals.map((value) => resolve(value));
  const sets = files.map(readCombineSummary);
  const first = combineSetShared(sets[0]);
  const primingTimes = new Set<string>();
  const pairFiles = new Set<string>();
  sets.forEach((result, i) => {
    const label = `set ${i + 1}, ${files[i]},`;
    for (const [name, value] of Object.entries(combineSetShared(result))) {
      if (JSON.stringify(value) !== JSON.stringify(first[name])) {
        throw new UsageError(
          `${label} differs from set 1 in its ${name}: ${JSON.stringify(value)}, not ${JSON.stringify(first[name])}`
        );
      }
    }
    const time = result.conditions.primed.time;
    if (primingTimes.has(time)) {
      throw new UsageError(`${label} repeats primed.time ${time}; each set needs its own prime`);
    }
    primingTimes.add(time);
    for (const pair of result.pairs) {
      const file = resolve(pair.file);
      if (pairFiles.has(file)) {
        throw new UsageError(
          `${label} repeats pair file ${file}; no pair file may contribute twice`
        );
      }
      pairFiles.add(file);
    }
  });

  const rows = sets.map((record, i) => ({
    set: i + 1,
    file: files[i],
    differenceMiB: record.difference.mib,
    record,
  }));
  const differenceMiB = median(rows.map((set) => set.differenceMiB));
  const pass = differenceMiB <= boundMiB;
  const { conditions } = sets[0];
  console.log(`omp sha256: ${conditions.ompSha256}`);
  console.log(`commit: ${conditions.packedCommit ?? "none (no packed.json)"}`);
  for (const { dir } of PLUGINS) console.log(`${dir}: ${conditions.versions[dir]}`);
  console.log(
    `plugin arm: ${conditions.pluginArm} (${PLUGIN_ARMS[conditions.pluginArm].join(", ")})`
  );
  const columns = ["set", "primed".padEnd(24), "difference MiB", "summary file"];
  console.log(row(columns, columns, 2));
  for (const set of rows) {
    console.log(
      row(
        columns,
        [set.set, set.record.conditions.primed.time, set.differenceMiB.toFixed(1), set.file],
        2
      )
    );
  }
  console.log(`median of set differences: ${differenceMiB.toFixed(1)} MiB`);
  console.log(`bound ${boundMiB} MiB: ${pass ? "pass" : "fail"}`);

  if (out !== undefined) {
    const summary = {
      conditions: {
        ompSha256: conditions.ompSha256,
        versions: conditions.versions,
        packedCommit: conditions.packedCommit,
        pluginArm: conditions.pluginArm,
        primedFiles: conditions.primed.files,
      },
      sets: rows,
      difference: { mib: differenceMiB, boundMiB, pass },
      time: now(),
    };
    writeFileSync(out, `${JSON.stringify(summary, null, 2)}\n`, { flag: "wx" });
    progress(`wrote ${out}`);
  }
}

async function round(argv: string[]): Promise<void> {
  const { values } = parse("round", argv, ["omp", "plugins", "parse-cache", "round", "out"]);
  const omp = ompOption(values.omp ?? DEFAULT_OMP);
  const plugins = readPlugins(required("round", values, "plugins"));
  const index = Number(oneOf("--round", required("round", values, "round"), ROUNDS));
  const out = newFile("--out", required("round", values, "out"));
  // The both arm parses every file the other arms parse, so its files cover the whole round.
  const files = await startFiles(plugins.dir, PLUGIN_ARMS.both);
  const parseCache = await readParseCache(required("round", values, "parse-cache"), files);
  const ompSha256 = await sha256(omp);
  const order = ROUND_ORDERS[index - 1];
  const argvs = Object.fromEntries(
    ARMS.map((arm) => [arm, armArgv(omp, plugins.dir, arm)])
  ) as Record<Arm, string[]>;

  console.log(`omp: ${omp} sha256 ${ompSha256}`);
  printPlugins(plugins);
  console.log(`parse cache: ${parseCache.dir} (primed ${parseCache.primed.time})`);
  console.log(`round ${index}: ${order.join(", ")}; reading at ${READING_AT_MS} ms after spawn`);
  console.log(row(READING_COLUMNS, READING_COLUMNS));

  const conditions: Omit<RoundResult["conditions"], "time"> = {
    omp,
    ompSha256,
    plugins: plugins.dir,
    versions: plugins.versions,
    packedCommit: plugins.packedCommit,
    files,
    parseCache,
    round: index,
    order,
    argv: argvs,
    env: ENV_NAMES,
    readingAtMs: READING_AT_MS,
    lateMs: LATE_MS,
  };
  const readings: RoundResult["readings"] = [];
  const write = (failure: RoundResult["failure"]) => {
    const result: RoundResult = { conditions: { ...conditions, time: now() }, readings, failure };
    // "wx" refuses a file that appeared while the starts ran.
    writeFileSync(out, `${JSON.stringify(result, null, 2)}\n`, { flag: "wx" });
    progress(
      failure === null
        ? `wrote ${out}`
        : `wrote ${out}: the ${readings.length} readings before arm ${failure.arm} failed, and its failure`
    );
  };
  const writeFailure = (
    arm: Arm,
    launched: Pick<Launch, "spawnedAtMs" | "reading"> | null,
    reason: string
  ) => {
    try {
      write({
        arm,
        spawnedAtMs: launched?.spawnedAtMs ?? null,
        reason,
        reading: launched?.reading ?? null,
      });
    } catch (writeError) {
      progress(`${out} was not written: ${(writeError as Error).message}`);
    }
  };
  for (const arm of order) {
    const label = `round ${index} arm ${arm}`;
    let launched: Launch | null = null;
    recordInterrupted = (signal) =>
      writeFailure(arm, launched ?? unreturnedReading(), `${label}: interrupted by ${signal}`);
    try {
      launched = await measure(label, argvs[arm], parseCache.dir);
      const reading = accept(label, launched, true);
      readings.push({ arm, spawnedAtMs: launched.spawnedAtMs, reading });
      console.log(readingRow(arm, reading));
    } catch (error) {
      writeFailure(arm, launched, error instanceof Error ? error.message : String(error));
      throw error;
    }
  }
  recordInterrupted = undefined;
  write(null);
}

/**
 * The first condition round writes that `conditions` lacks or holds in a form round never writes,
 * by its field and what it is, or null when it holds each. attribute checks this before it
 * compares the rounds, since a condition that every file lacks would compare as shared.
 */
function roundConditionDefect(conditions: RoundResult["conditions"]): string | null {
  const text = (value: unknown) => typeof value === "string" && value !== "";
  const texts = (value: unknown) => Array.isArray(value) && value.length > 0 && value.every(text);
  const sha256 = (value: unknown) => typeof value === "string" && /^[0-9a-f]{64}$/.test(value);
  const commit = (value: unknown) =>
    value === null || (typeof value === "string" && /^[0-9a-f]{40}$/.test(value));
  const startFiles = (value: unknown) =>
    Array.isArray(value) &&
    value.length > 0 &&
    value.every((file) => text(file?.path) && /^[0-9a-f]+$/.test(String(file?.hash)));
  const { argv, parseCache } = conditions;
  const primed = parseCache?.primed;
  const checks: Array<[string, boolean]> = [
    ["omp, the binary's path", text(conditions.omp)],
    ["ompSha256, the binary's sha256", sha256(conditions.ompSha256)],
    ["plugins, the plugins directory", text(conditions.plugins)],
    [
      "versions, each plugin's name@version",
      PLUGINS.every(({ dir }) => text(conditions.versions?.[dir])),
    ],
    ["packedCommit, a full commit sha or null", commit(conditions.packedCommit)],
    ["files, each start file's path and hash", startFiles(conditions.files)],
    ["parseCache.dir, the parse cache directory", text(parseCache?.dir)],
    [
      "parseCache.primed, the content of primed.json",
      typeof primed === "object" &&
        primed !== null &&
        text(primed.plugins) &&
        commit(primed.commit) &&
        text(primed.omp) &&
        sha256(primed.ompSha256) &&
        startFiles(primed.files) &&
        text(primed.time),
    ],
    [
      "argv, the omp command line of each of the four arms and no other",
      typeof argv === "object" &&
        argv !== null &&
        Object.keys(argv).length === ARMS.length &&
        ARMS.every((arm) => texts(argv[arm])),
    ],
    ["env, the names of the variables omp got", texts(conditions.env)],
    [
      "readingAtMs, the reading time",
      Number.isFinite(conditions.readingAtMs) && conditions.readingAtMs > 0,
    ],
    ["lateMs, the lateness limit", Number.isFinite(conditions.lateMs) && conditions.lateMs >= 0],
    ["time, when round wrote the file", text(conditions.time)],
  ];
  return checks.find(([, held]) => !held)?.[0] ?? null;
}

/**
 * The round file at `path`, given as round `position`, refused unless round wrote it whole: every
 * condition round writes, that round's fixed order, no failure, and one reading of each arm in that
 * order, each with its spawn time and an anonKiB that is a finite number of at least 0.
 */
function readRound(path: string, position: number): RoundResult {
  let result: RoundResult;
  try {
    result = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    throw new UsageError(`${path} cannot be read as JSON: ${(error as Error).message}`);
  }
  const conditions = result?.conditions;
  if (
    typeof conditions !== "object" ||
    conditions === null ||
    !Array.isArray(conditions.order) ||
    !Array.isArray(result.readings) ||
    result.failure === undefined
  ) {
    throw new UsageError(`${path} is not a file round wrote`);
  }
  const label = `round ${position}, ${path},`;
  if (conditions.round !== position) {
    throw new UsageError(
      `${label} holds round ${JSON.stringify(conditions.round)}; the files must be rounds 1 to ${ROUND_ORDERS.length}, in that order`
    );
  }
  if (result.failure !== null) {
    throw new UsageError(
      `${label} ended when its start of arm ${result.failure.arm} failed, so it lacks a reading; run round ${position} again into a new file. The failure: ${String(result.failure.reason).split("\n")[0]}`
    );
  }
  const defect = roundConditionDefect(conditions);
  if (defect !== null) {
    throw new UsageError(`${label} has no usable conditions.${defect}, which round writes`);
  }
  const order = ROUND_ORDERS[position - 1];
  if (JSON.stringify(conditions.order) !== JSON.stringify(order)) {
    throw new UsageError(
      `${label} ran ${conditions.order.join(", ")}; round ${position} runs ${order.join(", ")}`
    );
  }
  const arms = result.readings.map((entry) => String(entry?.arm));
  if (JSON.stringify(arms) !== JSON.stringify(order)) {
    throw new UsageError(
      `${label} holds readings of ${arms.join(", ") || "no arm"}; it must hold one reading of each arm, in the order ${order.join(", ")}`
    );
  }
  for (const { arm, spawnedAtMs, reading } of result.readings) {
    if (!Number.isFinite(spawnedAtMs)) {
      throw new UsageError(`${label} arm ${arm} has no usable spawnedAtMs, which round writes`);
    }
    const kib: unknown = reading?.anonKiB;
    if (typeof kib !== "number" || !Number.isFinite(kib) || kib < 0) {
      throw new UsageError(
        `${label} arm ${arm}'s anonKiB is ${typeof kib === "number" ? kib : JSON.stringify(kib)}, not a finite number of at least 0`
      );
    }
  }
  return result;
}

/** The conditions the thirteen rounds must share, by the name a refusal gives each. */
function roundShared(result: RoundResult): Record<string, unknown> {
  const { conditions } = result;
  return {
    "omp sha256": conditions.ompSha256,
    "omp command lines": conditions.argv,
    "plugin versions": conditions.versions,
    "packed commit": conditions.packedCommit,
    "start files and their hashes": conditions.files,
    "parse cache (its primed.json)": conditions.parseCache.primed,
    "environment variable names": conditions.env,
    "reading time and lateness limit": [conditions.readingAtMs, conditions.lateMs],
  };
}

async function attribute(argv: string[]): Promise<void> {
  const { values, positionals } = parse("attribute", argv, ["out"], true);
  const out = newFile("--out", required("attribute", values, "out"));
  if (positionals.length !== ROUND_ORDERS.length) {
    throw new UsageError(
      `attribute takes exactly ${ROUND_ORDERS.length} round files, round 1 first; it was given ${positionals.length}`
    );
  }
  const files = positionals.map((value) => resolve(value));
  const rounds = files.map((file, i) => readRound(file, i + 1));
  const first = roundShared(rounds[0]);
  rounds.forEach((result, i) => {
    for (const [name, value] of Object.entries(roundShared(result))) {
      if (JSON.stringify(value) !== JSON.stringify(first[name])) {
        throw new UsageError(
          `round ${i + 1}, ${files[i]}, differs from round 1 in its ${name}: ${JSON.stringify(value)}, not ${JSON.stringify(first[name])}`
        );
      }
    }
  });

  const rows = rounds.map((result, i) => ({
    round: i + 1,
    file: files[i],
    order: result.conditions.order,
    // readRound has checked that the round holds one reading of each arm.
    anonKiB: Object.fromEntries(
      result.readings.map(({ arm, reading }) => [arm, reading.anonKiB])
    ) as Record<Arm, number>,
    record: result,
  }));
  const medians = Object.fromEntries(
    ARMS.map((arm) => [arm, median(rows.map((r) => r.anonKiB[arm]))])
  ) as Record<Arm, number>;
  // Each part is taken from the unrounded median KiB; the three add up to both less none.
  const attribution = {
    envoyMiB: (medians.envoy - medians.none) / 1024,
    legionMiB: (medians.legion - medians.none) / 1024,
    overlapMiB: (medians.both - medians.envoy - medians.legion + medians.none) / 1024,
    bothLessNoneMiB: (medians.both - medians.none) / 1024,
  };

  const { conditions } = rounds[0];
  const columns = ["round", ...ARMS.map((arm) => `${arm} anonMiB`), "start order"];
  console.log(`omp sha256: ${conditions.ompSha256}`);
  console.log(`commit: ${conditions.packedCommit ?? "none (no packed.json)"}`);
  for (const { dir } of PLUGINS) console.log(`${dir}: ${conditions.versions[dir]}`);
  console.log(`parse cache: primed ${conditions.parseCache.primed.time}`);
  console.log(row(columns, columns));
  for (const r of rows) {
    const cells = ARMS.map((arm) => mib(r.anonKiB[arm]));
    console.log(row(columns, [r.round, ...cells, r.order.join(",")]));
  }
  for (const arm of ARMS) console.log(`median anonMiB ${arm}: ${mib(medians[arm])}`);
  console.log(`envoy (envoy - none medians): ${attribution.envoyMiB.toFixed(1)} MiB`);
  console.log(`legion (legion - none medians): ${attribution.legionMiB.toFixed(1)} MiB`);
  console.log(
    `overlap (both - envoy - legion + none medians): ${attribution.overlapMiB.toFixed(1)} MiB`
  );
  console.log(`sum (both - none medians): ${attribution.bothLessNoneMiB.toFixed(1)} MiB`);

  const summary = {
    conditions: {
      ompSha256: conditions.ompSha256,
      argv: conditions.argv,
      versions: conditions.versions,
      packedCommit: conditions.packedCommit,
      files: conditions.files,
      primed: conditions.parseCache.primed,
      env: conditions.env,
      readingAtMs: conditions.readingAtMs,
      lateMs: conditions.lateMs,
    },
    rounds: rows,
    medians: Object.fromEntries(
      ARMS.map((arm) => [arm, { anonKiB: medians[arm], anonMiB: Number(mib(medians[arm])) }])
    ),
    attribution,
    time: now(),
  };
  writeFileSync(out, `${JSON.stringify(summary, null, 2)}\n`, { flag: "wx" });
  progress(`wrote ${out}`);
}

const COMMANDS: Record<string, (argv: string[]) => Promise<void>> = {
  pack,
  prime,
  pair,
  combine,
  "combine-sets": combineSets,
  round,
  attribute,
};

async function main(argv: string[]): Promise<void> {
  const [command, ...rest] = argv;
  if (command === undefined || !Object.hasOwn(COMMANDS, command)) {
    const given = command === undefined ? "none was given" : `"${command}" is none`;
    throw new UsageError(`the subcommand is one of ${Object.keys(COMMANDS).join(", ")}; ${given}`);
  }
  await COMMANDS[command](rest);
}

function removeScratch(): void {
  for (const path of scratch) rmSync(path, { recursive: true, force: true });
  scratch.clear();
}

if (import.meta.main) {
  for (const [signal, code] of [
    ["SIGINT", 130],
    ["SIGTERM", 143],
  ] as const) {
    process.on(signal, () => {
      running?.kill("SIGKILL");
      recordInterrupted?.(signal);
      removeScratch();
      process.exit(code);
    });
  }
  let code = 0;
  try {
    await main(Bun.argv.slice(2));
  } catch (error) {
    if (error instanceof UsageError) {
      console.error(
        `plugin-start-memory: ${error.message} (scripts/plugin-start-memory/README.md)`
      );
      code = 2;
    } else {
      console.error(error instanceof RunFailure ? `plugin-start-memory: ${error.message}` : error);
      code = 1;
    }
  } finally {
    removeScratch();
  }
  process.exit(code);
}
