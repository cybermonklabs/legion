// The f1/f2 instruments. count-full-builds reads CodeGraph's own record: a local full build re-indexes every file in
// this pod, so min(files.indexed_at) is after it started; a base keeps the builder's indexed_at on every unchanged
// file. An index it cannot read, and a run that enumerated no index at all, count UNKNOWN, never 0, and the command
// then exits 1.
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { indexDirName } from "./origin.mjs";

// The checkout's index directories: CODEGRAPH_DIR's when it is set, else every .codegraph or .codegraph-* that is a
// directory or whose target the instrument cannot read (a link whose target is gone, say), with or without a database:
// each that it cannot read counts UNKNOWN, since an index the instrument cannot read is not a zero.
function indexDirs(checkout, env) {
  if (env.CODEGRAPH_DIR?.trim()) return [path.join(checkout, indexDirName(env))];
  let names = [];
  try {
    names = fs
      .readdirSync(checkout)
      .filter((name) => name === ".codegraph" || name.startsWith(".codegraph-"));
  } catch {}
  return names
    .map((name) => path.join(checkout, name))
    .filter((dir) => {
      try {
        return fs.statSync(dir).isDirectory();
      } catch {
        return true;
      }
    });
}

function countIndex(dir, since) {
  const unknown = (reason, files = null) => ({
    index: path.basename(dir),
    fullBuilds: "UNKNOWN",
    files,
    reason,
  });
  try {
    fs.statSync(dir);
  } catch (error) {
    return unknown(`cannot read the index directory (${error.code ?? "error"})`);
  }
  if (!fs.existsSync(path.join(dir, "codegraph.db"))) return unknown("no database");
  try {
    const handle = new DatabaseSync(path.join(dir, "codegraph.db"), { readOnly: true });
    try {
      const row = handle
        .prepare("SELECT MIN(indexed_at) AS first, COUNT(*) AS files FROM files")
        .get();
      if (!row.files) return unknown("no files", 0);
      return {
        index: path.basename(dir),
        fullBuilds: row.first >= since ? 1 : 0,
        files: row.files,
        firstIndexedAt: new Date(row.first).toISOString(),
      };
    } finally {
      handle.close();
    }
  } catch {
    return unknown("cannot read the database");
  }
}

// One checkout's indexes and its full builds since sinceMs: { indexes, fullBuilds }, fullBuilds UNKNOWN when an index
// cannot be read or the checkout has none. The census (lib/census.mjs) reads a checkout with no index as 0.
export function countCheckout(dir, sinceMs, env = process.env) {
  const indexes = indexDirs(dir, env).map((index) => countIndex(index, sinceMs));
  const unknown = indexes.length === 0 || indexes.some((i) => i.fullBuilds === "UNKNOWN");
  return {
    indexes,
    fullBuilds: unknown ? "UNKNOWN" : indexes.reduce((sum, i) => sum + i.fullBuilds, 0),
  };
}

export function countFullBuilds(args, env = process.env) {
  let since = null;
  const dirs = [];
  for (let i = 0; i < args.length; i++) {
    if (args[i] === "--since") since = args[++i];
    else dirs.push(args[i]);
  }
  const sinceMs = Date.parse(since ?? "");
  if (!Number.isFinite(sinceMs))
    return { code: 2, result: { total: "UNKNOWN", reason: "--since needs an RFC 3339 time" } };
  // A checkout is named by its place among the arguments (1 for the first), never by its path (the log rule).
  const checkouts = dirs.map((dir, i) => ({
    argument: i + 1,
    ...countCheckout(dir, sinceMs, env),
  }));
  const unknown = checkouts.length === 0 || checkouts.some((c) => c.fullBuilds === "UNKNOWN");
  return {
    code: unknown ? 1 : 0,
    result: {
      since: new Date(sinceMs).toISOString(),
      checkouts,
      total: unknown ? "UNKNOWN" : checkouts.reduce((sum, c) => sum + c.fullBuilds, 0),
    },
  };
}

// CodeGraph 1.6.4's program options, which bin/codegraph.js:119 filters out of its whole command line before commander
// parses it, wherever they stand (also after a "--").
const PROGRAM_FLAGS = new Set(["--color", "--no-color"]);
// install's options that take a value (bin/codegraph.js: -t/--target, -l/--location, --print-config).
const INSTALL_VALUES = new Set(["--target", "--location", "--print-config"]);
const INSTALL_VALUE_LETTERS = new Set(["t", "l"]);

// Whether install's arguments run init, as commander parses them for 1.6.4: --init, or -i in a group before any t or
// l (whose value is the rest of the group, else the next argument, whatever it is); --refresh, a --print-config whose
// last value is not "", and help return before init. An option 1.6.4 does not know is passed over, so an unknown
// spelling errs toward a recorded build; everything after a "--" is an operand.
function installRunsInit(args) {
  let init = false;
  let returns = false;
  let printConfig = "";
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === "--") break;
    if (arg.startsWith("--")) {
      const eq = arg.indexOf("=");
      const name = eq < 0 ? arg : arg.slice(0, eq);
      if (INSTALL_VALUES.has(name)) {
        const value = eq < 0 ? args[++i] : arg.slice(eq + 1);
        if (name === "--print-config") printConfig = value ?? "";
      } else if (arg === "--init") init = true;
      else if (arg === "--refresh" || arg === "--help") returns = true;
      continue;
    }
    if (!arg.startsWith("-") || arg === "-") continue;
    const letters = arg.slice(1);
    for (let j = 0; j < letters.length; j++) {
      const letter = letters[j];
      if (INSTALL_VALUE_LETTERS.has(letter)) {
        if (j === letters.length - 1) i++;
        break;
      }
      if (letter === "i") init = true;
      else if (letter === "h") returns = true;
    }
  }
  return init && !returns && printConfig === "";
}

// What the arguments after CodeGraph's bin/codegraph.js build in full: "init", "index", "install --init" (install
// with its init flag runs init in the working directory), or null.
export function fullBuildOf(args) {
  const rest = args.filter((arg) => !PROGRAM_FLAGS.has(arg));
  const at = rest[0] === "--" ? 1 : 0;
  const command = rest[at];
  if (command === "init" || command === "index") return command;
  if (command === "install" && installRunsInit(rest.slice(at + 1))) return "install --init";
  return null;
}

// The live-demo instrument: once a second, every process running CodeGraph's CLI with a full build (init, index,
// install with its init flag), printed once per process as a JSON line of its action (fullBuildOf's) and its process
// ID, never its arguments, which can name private checkouts; at the end a summary. --duration 0 runs until killed.
export async function sampleFullBuilds(args) {
  let interval = 1;
  let duration = 0;
  for (let i = 0; i < args.length; i++) {
    if (args[i] === "--interval") interval = Number(args[++i]);
    else if (args[i] === "--duration") duration = Number(args[++i]);
  }
  const seen = new Map();
  const end = duration > 0 ? Date.now() + duration * 1000 : Infinity;
  let samples = 0;
  while (Date.now() < end) {
    samples++;
    for (const name of fs.readdirSync("/proc")) {
      if (!/^\d+$/.test(name)) continue;
      let argv;
      try {
        argv = fs.readFileSync(`/proc/${name}/cmdline`, "utf8").split("\0").slice(0, -1);
      } catch {
        continue;
      }
      const at = argv.findIndex((a) => a.endsWith("/lib/dist/bin/codegraph.js"));
      const action = at < 0 ? null : fullBuildOf(argv.slice(at + 1));
      if (!action) continue;
      let started;
      try {
        started = fs.readFileSync(`/proc/${name}/stat`, "utf8").split(") ")[1].split(" ")[19];
      } catch {
        continue;
      }
      const key = `${name}:${started}`;
      if (seen.has(key)) continue;
      seen.set(key, true);
      process.stdout.write(
        `${JSON.stringify({ at: new Date().toISOString(), pid: Number(name), action })}\n`
      );
    }
    await new Promise((resolve) => setTimeout(resolve, interval * 1000));
  }
  return { code: 0, result: { samples, fullBuildProcesses: seen.size } };
}
