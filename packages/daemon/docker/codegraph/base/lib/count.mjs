// The f1/f2 instruments. count-full-builds reads CodeGraph's own record: a local full build re-indexes every file in
// this pod, so min(files.indexed_at) is after it started; a base keeps the builder's indexed_at on every unchanged
// file. An index it cannot read, and a run that enumerated no index at all, count UNKNOWN, never 0. It reads a
// shared-page index through the layer (cow.mjs).
import fs from "node:fs";
import path from "node:path";
import { openDatabase } from "./cow.mjs";
import { indexDirName } from "./origin.mjs";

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
    .filter((dir) => fs.existsSync(path.join(dir, "codegraph.db")));
}

function countIndex(dir, since) {
  try {
    const handle = openDatabase(path.join(dir, "codegraph.db"), { readOnly: true });
    try {
      const row = handle
        .prepare("SELECT MIN(indexed_at) AS first, COUNT(*) AS files FROM files")
        .get();
      if (!row.files) return { index: path.basename(dir), fullBuilds: "UNKNOWN", files: 0 };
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
    return { index: path.basename(dir), fullBuilds: "UNKNOWN", files: null };
  }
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
  const checkouts = dirs.map((dir) => {
    const indexes = indexDirs(dir, env).map((index) => countIndex(index, sinceMs));
    const unknown = indexes.length === 0 || indexes.some((i) => i.fullBuilds === "UNKNOWN");
    return {
      checkout: dir,
      indexes,
      fullBuilds: unknown ? "UNKNOWN" : indexes.reduce((sum, i) => sum + i.fullBuilds, 0),
    };
  });
  const unknown = checkouts.length === 0 || checkouts.some((c) => c.fullBuilds === "UNKNOWN");
  return {
    code: 0,
    result: {
      since: new Date(sinceMs).toISOString(),
      checkouts,
      total: unknown ? "UNKNOWN" : checkouts.reduce((sum, c) => sum + c.fullBuilds, 0),
    },
  };
}

// The live-demo instrument: once a second, every process running CodeGraph's CLI with init or index, by argv, printed
// once per process as a JSON line; at the end a summary. --duration 0 runs until killed.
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
        argv = fs.readFileSync(`/proc/${name}/cmdline`, "utf8").split("\0").filter(Boolean);
      } catch {
        continue;
      }
      const at = argv.findIndex((a) => a.endsWith("/lib/dist/bin/codegraph.js"));
      if (at < 0 || !["init", "index"].includes(argv[at + 1])) continue;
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
        `${JSON.stringify({ at: new Date().toISOString(), pid: Number(name), argv })}\n`
      );
    }
    await new Promise((resolve) => setTimeout(resolve, interval * 1000));
  }
  return { code: 0, result: { samples, fullBuildProcesses: seen.size } };
}
