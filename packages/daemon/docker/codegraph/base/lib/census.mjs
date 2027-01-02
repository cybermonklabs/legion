// The pod's own report for the f2 census (INFRA-6812 c-r10-count, and c-r19's census arm, after the rollout). Each
// pass of the gc loop writes one line per repository to the pod's container log, where `codegraph-base census`
// (lib/census-collect.mjs) reads it with `kubectl logs`, with no exec into the pod:
//
//   codegraph-census/1 at=<pass time> pod-start=<time> repo=<repository ID> engine=<12 hex> full-builds=<n>
//     worktrees=<n> read=<n> earlier=<n> named-unread=<n> receipts=<n> walk=complete|incomplete walk-ms=<n>
//     walk-dirs=<n> bytes=<n> limit=<n> over=0|1 exception=0|1
//
// The line holds counts, times and IDs, never a path, a repository name or a file name (the log rule). A field the
// pass could not work out is UNKNOWN. A pass that finds no repository writes one line with repo=none, so a pod that
// reports nothing differs from a pod whose loop never ran.
//
// - pod-start: the start of the pod as the pass sees it, the earlier of /etc/hostname's time (kubelet writes that file
//   when it makes the pod's sandbox) and the start of PID 1. It is the --since of count-full-builds.
// - worktrees: the checkouts of the repository that the walk finds now. The walk goes through every directory under
//   /legion, /work and HOME (CODEGRAPH_BASES_CENSUS_ROOTS, colon-separated, names others), whatever their names, and
//   stops at a checkout's top level (a directory that holds .git). It skips node_modules, .git, the index directories,
//   the tool caches (.cache, .npm, .bun, .cargo, .rustup: most of a pod's directories, and no agent's checkout), the
//   store and this report's own directory, and directories that the pod's user cannot list. It adds each linked
//   worktree that a found clone's `git worktree list` names, also outside the roots. It runs once per pass, in the
//   loop's low CPU and IO priority (lib/gc.mjs). walk=incomplete: the walk ran out of time or directories
//   (CODEGRAPH_BASES_CENSUS_WALK_MS, 120 s, which bounds the worktree listing too; CODEGRAPH_BASES_CENSUS_WALK_DIRS,
//   1000000). walk-ms and walk-dirs: what the walk cost, its time and the directories it read.
// - read: those whose every index count-full-builds could read. A checkout with no index directory at all holds no
//   full build, and reads as 0.
// - earlier: checkouts that an earlier pass read and that are gone now. A checkout's count is the largest that any pass
//   found for it, so a full build stays counted after its index or its checkout goes.
// - full-builds: the sum of those counts over read and earlier.
// - named-unread: checkouts that the pod step's receipts or the launcher's state lines name (noteNamed) and that this
//   pass did not read, and no earlier pass read before they went.
// - receipts: checkouts of the repository that the pod step named.
// - bytes, limit, over: the store's census of the repository (store-state): counted bytes, R19's limit, bytes > limit.
// - exception: over the limit within R19's exception: a read holds a base or a download is in progress, or did so
//   less than one hour before the pass.
//
// Where the line goes: CODEGRAPH_BASES_CENSUS_LOG names a file (tests), "off" writes none (the control pod), and the
// default is /proc/1/fd/2, the error output of the pod's first process as the loop sees it, which reaches the container
// log in each kind of consumer pod: in session pods and session job pods PID 1 writes both its outputs to the
// container's TTY; in a Legion issue pod on a microVM /proc/1 is the launcher, whose error output is the container's;
// in a Legion issue pod on gVisor /proc/1 is the role's role-init, whose error output the launcher copies to its own
// with the prefix "<role>: ". Not /proc/1/fd/1: in a gVisor role that runs its agent over the agent protocol,
// role-init's output is the protocol's pipe. On a terminal (terminalLine) the line goes inside an operating system
// command sequence that a terminal ignores, so a person attached to the pod sees nothing and the log keeps the bytes;
// elsewhere it is a line of its own.
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import tty from "node:tty";
import { ClassifyError, classify } from "./origin.mjs";
import { storeRoot } from "./podstore.mjs";

export const PREFIX = "codegraph-census/1";
export const FIELDS = [
  "at",
  "pod-start",
  "repo",
  "engine",
  "full-builds",
  "worktrees",
  "read",
  "earlier",
  "named-unread",
  "receipts",
  "walk",
  "walk-ms",
  "walk-dirs",
  "bytes",
  "limit",
  "over",
  "exception",
];
const HOLD_GRACE_MS = 60 * 60 * 1000;
const WALK_MS = 120_000;
const WALK_DIRS = 1_000_000;
const PRUNE = new Set(["node_modules", ".git", ".cache", ".npm", ".bun", ".cargo", ".rustup"]);

// The report's own directory, beside the store and not in it: the store's bytes are R19's accounting.
export function censusDir(env = process.env) {
  return env.CODEGRAPH_BASES_CENSUS_DIR || `${storeRoot(env)}.census`;
}

function keyOf(checkout) {
  return crypto.createHash("sha256").update(checkout).digest("hex").slice(0, 32);
}

function readJson(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return null;
  }
}

function writeJson(file, value) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, `${JSON.stringify(value)}\n`);
  fs.renameSync(tmp, file);
}

function real(dir) {
  try {
    return fs.realpathSync(dir);
  } catch {
    return null;
  }
}

// Records that the pod step (source "receipt") or the launcher's state line (source "state-line") named a checkout of
// a listed repository. The record stays in the pod (it holds the checkout's path); the report counts it. Never throws:
// the pod step and the launcher go on whatever happens here.
export function noteNamed(env, checkout, repositoryId, source) {
  try {
    if (!checkout || !Number.isSafeInteger(Number(repositoryId))) return;
    const top = real(checkout) ?? path.resolve(checkout);
    const file = path.join(censusDir(env), "named", `${keyOf(top)}.json`);
    const old = readJson(file);
    const sources = [...new Set([...(old?.sources ?? []), source])].sort();
    if (old && old.sources?.length === sources.length) return;
    writeJson(file, {
      checkout: top,
      repositoryId: Number(repositoryId),
      sources,
      at: old?.at ?? new Date().toISOString(),
    });
  } catch {}
}

function records(dir) {
  let names = [];
  try {
    names = fs.readdirSync(dir).filter((n) => n.endsWith(".json"));
  } catch {}
  return names.map((n) => readJson(path.join(dir, n))).filter((r) => r?.checkout);
}

// The pod's start as the pod sees it, in ms: the earlier of /etc/hostname's modification time and PID 1's start
// (/proc/stat btime plus /proc/1/stat field 22), or null when neither can be read. CODEGRAPH_BASES_POD_START (RFC
// 3339) stands in for both in tests.
export function podStart(env = process.env, { hostname = "/etc/hostname", proc = "/proc" } = {}) {
  if (env.CODEGRAPH_BASES_POD_START) {
    const t = Date.parse(env.CODEGRAPH_BASES_POD_START);
    return Number.isFinite(t) ? t : null;
  }
  const found = [];
  try {
    found.push(fs.statSync(hostname).mtimeMs);
  } catch {}
  try {
    const btime = Number(
      fs
        .readFileSync(path.join(proc, "stat"), "utf8")
        .split("\n")
        .find((l) => l.startsWith("btime "))
        ?.split(" ")[1]
    );
    const text = fs.readFileSync(path.join(proc, "1", "stat"), "utf8");
    const ticks = Number(text.slice(text.lastIndexOf(")") + 2).split(" ")[19]);
    const hz = Number(execFileSync("getconf", ["CLK_TCK"], { encoding: "utf8" }).trim()) || 100;
    if (Number.isFinite(btime) && Number.isFinite(ticks))
      found.push(btime * 1000 + (ticks / hz) * 1000);
  } catch {}
  return found.length ? Math.floor(Math.min(...found)) : null;
}

function walkRoots(env) {
  if (env.CODEGRAPH_BASES_CENSUS_ROOTS)
    return env.CODEGRAPH_BASES_CENSUS_ROOTS.split(":").filter(Boolean);
  return ["/legion", "/work", env.HOME].filter(Boolean);
}

// The checkouts under roots: { tops: [real paths], complete, dirs, ms }: dirs the directories it read, ms its time.
// See the header for what it skips and when it stops; the time bound covers the listing of linked worktrees too.
export function walkCheckouts(
  roots,
  { skip = [], deadlineMs = WALK_MS, maxDirs = WALK_DIRS } = {}
) {
  const started = Date.now();
  const skipped = new Set(skip.map(real).filter(Boolean));
  const queue = [];
  const seen = new Set();
  for (const root of roots) {
    const r = real(root);
    if (r && !seen.has(r) && !skipped.has(r)) {
      seen.add(r);
      queue.push(r);
    }
  }
  const tops = new Set();
  let complete = true;
  let dirs = 0;
  const late = () => Date.now() - started > deadlineMs;
  for (let i = 0; i < queue.length; i++) {
    if (i >= maxDirs || late()) {
      complete = false;
      break;
    }
    const dir = queue[i];
    let names;
    dirs++;
    try {
      names = fs.readdirSync(dir, { withFileTypes: true });
    } catch {
      continue;
    }
    if (names.some((d) => d.name === ".git")) {
      tops.add(dir);
      continue;
    }
    for (const d of names) {
      if (!d.isDirectory() || PRUNE.has(d.name) || d.name.startsWith(".codegraph")) continue;
      const child = path.join(dir, d.name);
      if (seen.has(child) || skipped.has(child)) continue;
      seen.add(child);
      queue.push(child);
    }
  }
  // The linked worktrees of each clone found, wherever they are.
  for (const top of [...tops]) {
    if (!isDir(path.join(top, ".git"))) continue;
    if (late()) {
      complete = false;
      break;
    }
    let out = "";
    try {
      out = execFileSync("git", ["-C", top, "worktree", "list", "--porcelain"], {
        encoding: "utf8",
        stdio: ["ignore", "pipe", "ignore"],
        timeout: 10_000,
      });
    } catch {}
    for (const line of out.split("\n"))
      if (line.startsWith("worktree ")) {
        const r = real(line.slice("worktree ".length));
        if (r && isDir(r)) tops.add(r);
      }
  }
  return { tops: [...tops].sort(), complete, dirs, ms: Date.now() - started };
}

function isDir(dir) {
  try {
    return fs.statSync(dir).isDirectory();
  } catch {
    return false;
  }
}

// The per-repository lines of one pass: [{ field: value }], in FIELDS order. store is store-state's result (or null
// when it failed), engineHash gc's own engine (or null), sources the list (localSources). count.mjs loads here, not at
// the top: the pod step and every command import this module (noteNamed), and the counter stays out of their module
// graph, as codegraph-base.mjs keeps each command's module out of the others'.
export async function censusLines({ env, store, engineHash, sources, now = Date.now() }) {
  const { countCheckout } = await import("./count.mjs");
  const dir = censusDir(env);
  const start = podStart(env);
  const at = new Date(now).toISOString();
  const walk = walkCheckouts(walkRoots(env), {
    skip: [storeRoot(env), dir],
    deadlineMs: Number(env.CODEGRAPH_BASES_CENSUS_WALK_MS) || WALK_MS,
    maxDirs: Number(env.CODEGRAPH_BASES_CENSUS_WALK_DIRS) || WALK_DIRS,
  });
  const repos = new Map();
  const repo = (id) => {
    if (!repos.has(id))
      repos.set(id, { worktrees: 0, read: 0, earlier: 0, fullBuilds: 0, unread: 0, receipts: 0 });
    return repos.get(id);
  };
  // What earlier passes read, by checkout: { checkout, repositoryId, fullBuilds, at }.
  const readDir = path.join(dir, "read");
  const before = new Map(records(readDir).map((r) => [r.checkout, r]));
  const readNow = new Set();
  for (const top of walk.tops) {
    let where;
    try {
      where = classify(top, sources, env);
    } catch (error) {
      if (!(error instanceof ClassifyError)) throw error;
      continue;
    }
    if (where.state !== "listed" || where.root !== top) continue;
    const r = repo(where.repositoryId);
    r.worktrees++;
    if (start === null) continue;
    const counted = countCheckout(top, start, env);
    const n = counted.indexes.length === 0 ? 0 : counted.fullBuilds;
    if (n === "UNKNOWN") continue;
    const most = Math.max(n, before.get(top)?.fullBuilds ?? 0);
    r.read++;
    r.fullBuilds += most;
    readNow.add(top);
    if (before.get(top)?.fullBuilds !== most || !before.has(top))
      writeJson(path.join(readDir, `${keyOf(top)}.json`), {
        checkout: top,
        repositoryId: where.repositoryId,
        fullBuilds: most,
        at,
      });
  }
  const gone = (checkout) => !fs.existsSync(checkout);
  for (const [checkout, record] of before)
    if (!readNow.has(checkout) && gone(checkout)) {
      const r = repo(record.repositoryId);
      r.earlier++;
      r.fullBuilds += record.fullBuilds;
    }
  for (const named of records(path.join(dir, "named"))) {
    const r = repo(named.repositoryId);
    if (named.sources?.includes("receipt")) r.receipts++;
    const readEarlier = before.has(named.checkout) && gone(named.checkout);
    if (!readNow.has(named.checkout) && !readEarlier) r.unread++;
  }
  const byStore = new Map((store?.repositories ?? []).map((s) => [s.repositoryId, s]));
  const failed = new Set((store?.failed ?? []).map((f) => f.repositoryId));
  for (const id of byStore.keys()) repo(id);
  for (const id of failed) repo(id);
  const holds = readJson(path.join(dir, "holds.json")) ?? {};
  const lines = [];
  const common = {
    at,
    "pod-start": start === null ? "UNKNOWN" : new Date(start).toISOString(),
    engine: engineHash ? engineHash.slice(0, 12) : "UNKNOWN",
    walk: walk.complete ? "complete" : "incomplete",
    "walk-ms": walk.ms,
    "walk-dirs": walk.dirs,
  };
  for (const [id, r] of [...repos].sort(([a], [b]) => a - b)) {
    const s = byStore.get(id);
    let bytes = 0;
    let limit = 0;
    let over = 0;
    let exception = 0;
    if (store === null || failed.has(id)) bytes = limit = over = exception = "UNKNOWN";
    else if (s) {
      bytes = s.bytes;
      limit = s.limitBytes;
      over = s.overLimit ? 1 : 0;
      const heldNow = s.bases.some((b) => b.held) || s.staging.some((x) => x.live);
      if (heldNow) holds[id] = at;
      const last = Date.parse(holds[id] ?? "");
      exception = over && (heldNow || now - last < HOLD_GRACE_MS) ? 1 : 0;
    }
    lines.push(
      lineOf({
        ...common,
        repo: id,
        "full-builds": r.fullBuilds,
        worktrees: r.worktrees,
        read: r.read,
        earlier: r.earlier,
        "named-unread": r.unread,
        receipts: r.receipts,
        bytes,
        limit,
        over,
        exception,
      })
    );
  }
  try {
    writeJson(path.join(dir, "holds.json"), holds);
  } catch {}
  if (lines.length === 0)
    lines.push(
      lineOf({
        ...common,
        repo: "none",
        "full-builds": 0,
        worktrees: 0,
        read: 0,
        earlier: 0,
        "named-unread": 0,
        receipts: 0,
        bytes: 0,
        limit: 0,
        over: 0,
        exception: 0,
      })
    );
  return lines;
}

function lineOf(values) {
  return Object.fromEntries(FIELDS.map((f) => [f, values[f]]));
}

// A value of a line: digits, letters and the characters of an RFC 3339 time, nothing else.
const VALUE = /^[A-Za-z0-9:.-]+$/;

export function formatLine(fields) {
  const parts = [PREFIX];
  for (const f of FIELDS) {
    const v = String(fields[f]);
    if (!VALUE.test(v))
      throw new Error(`census field ${f} has a value outside the line's alphabet`);
    parts.push(`${f}=${v}`);
  }
  return parts.join(" ");
}

// Every line of the report in text (a container log, which may hold terminal control sequences and a Legion role's
// "<role>: " prefix): [{ field: value }], in order. A line missing a field is left out.
export function parseLines(text) {
  const found = [];
  const pattern = /codegraph-census\/1((?: [a-z-]+=[A-Za-z0-9:.-]+)+)/g;
  for (const m of String(text).matchAll(pattern)) {
    const fields = {};
    for (const pair of m[1].trim().split(" ")) {
      const at = pair.indexOf("=");
      fields[pair.slice(0, at)] = pair.slice(at + 1);
    }
    if (FIELDS.every((f) => f in fields)) found.push(fields);
  }
  return found;
}

// A line as it goes to a terminal: save the cursor, up one row, the line inside an operating system command sequence
// (OSC 6812, which a terminal ignores), a newline, restore the cursor. The container runtime ends a log record only at
// a newline, so without one the line waits in the runtime's buffer until another writer prints one: in a session job
// pod six passes waited six minutes. Up first, so the newline returns to the row it left and never scrolls; the
// restore puts back the row and the column that the newline's carriage return moved. omp's own image placement uses
// the same save, up and restore. One write, so no other writer's bytes land between the save and the restore.
export function terminalLine(line) {
  return `\x1b7\x1b[A\x1b]6812;${line}\x1b\\\n\x1b8`;
}

// Writes all of text to fd: a write that stops short is followed at once by one for the rest.
export function writeWhole(fd, text, write = fs.writeSync) {
  const bytes = Buffer.from(text);
  for (let done = 0; done < bytes.length; ) {
    const wrote = write(fd, bytes, done, bytes.length - done);
    if (!(wrote > 0))
      throw Object.assign(new Error("a write made no progress"), { code: "ESHORT" });
    done += wrote;
  }
}

// Writes the lines where CODEGRAPH_BASES_CENSUS_LOG says (see the header): { route, lines } or { route, error }. One
// write(2) per line, each far below PIPE_BUF. On a pipe that write is whole or refused, and never blocks. A terminal
// is opened again without O_NONBLOCK: Linux holds a terminal's write lock for all of one write(2) (iterate_tty_write
// in drivers/tty/tty_io.c), and a blocking write waits for room in a full output queue under that lock, where a
// nonblocking one would stop short or be refused. So the line goes out whole, never inside another writer's write
// (omp drawing a frame on the same terminal), and no other write lands inside it. Only a signal can still cut it short
// (writeWhole sends the rest).
export function writeReport(lines, env = process.env) {
  const target = env.CODEGRAPH_BASES_CENSUS_LOG || "/proc/1/fd/2";
  if (target === "off") return { route: "off", lines: 0 };
  const { O_WRONLY, O_APPEND, O_CREAT, O_NONBLOCK, O_NOCTTY } = fs.constants;
  let fd;
  try {
    fd = fs.openSync(target, O_WRONLY | O_APPEND | O_CREAT | O_NONBLOCK | O_NOCTTY, 0o600);
  } catch (error) {
    return { route: "none", error: error.code ?? "error" };
  }
  try {
    const terminal = tty.isatty(fd);
    if (terminal) {
      const blocking = fs.openSync(target, O_WRONLY | O_NOCTTY);
      fs.closeSync(fd);
      fd = blocking;
    }
    for (const fields of lines) {
      const line = formatLine(fields);
      writeWhole(fd, terminal ? terminalLine(line) : `${line}\n`);
    }
    return { route: terminal ? "terminal" : "stream", lines: lines.length };
  } catch (error) {
    return { route: "none", error: error.code ?? "error" };
  } finally {
    fs.closeSync(fd);
  }
}
