// Fault sweeps of the reader refresh and of the publication (PagesLead's rules A and B; PRCReview at 015d7508). A
// preload counts the file-system calls that the process makes under the checkout or the pod store, the flock(1) spawns
// of its locks and the layer's loads, and stops the process at the Nth, one N per round:
// - "eio": that call fails with EIO (existsSync returns false, as an error reads there);
// - "gc-kill": a gc pass runs just before that call, then the process is killed. Past the process's first read of the
//   index's pointer, the reader records are aged past the grace period first, as if the 24 hours ran out at that moment
//   (PRCReview's "collection after reading the old header" at 015d7508): from that read on, the process acts on what it
//   read. Before it, the process has read nothing, and a base that gc collects then is the documented loss of a checkout
//   that moved and went unread for the grace period.
// After each stop: the checkout's index answers a direct query, a read through the image's launcher runs, the records
// age past the grace period, gc runs, and the index still answers. A refresh or publication that read an error as "no
// container", or decided a record outside the store lock, loses the base at some N. A refresh that failed with an I/O
// error before its base-reader file leaves the reader records as they were, text and times: the record's move is
// complete or absent (PagesLead's rule B; PRCReview at b94886c7, an error at the pointer's read after the new record).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { isDeepStrictEqual } from "node:util";
import { collectRepository, READER_GRACE_MS } from "../lib/podstore.mjs";
import { expireReaders, pathEnv, query, repositoryStore } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, git, repo, run, TOOL, tmpdir } from "./helpers.mjs";
import { launcherQuery } from "./kill-points.mjs";
import { seedDirect } from "./store-helpers.mjs";

const PRELOAD = `const fs = require("node:fs");
const cp = require("node:child_process");
const env = process.env;
if (env.FAULT_CMD && process.argv.slice(2).includes(env.FAULT_CMD)) {
  const prefixes = JSON.parse(env.FAULT_PREFIXES);
  const at = Number(env.FAULT_AT || 0);
  const append = fs.appendFileSync;
  const utimes = fs.utimesSync;
  const readdir = fs.readdirSync;
  const spawnSync = cp.spawnSync;
  let counting = !env.FAULT_START;
  let n = 0;
  const fds = new Set();
  const inScope = (p) => typeof p === "string" && prefixes.some((x) => p === x || p.startsWith(x + "/"));
  const name = (p) => {
    let s = String(p);
    prefixes.forEach((x, i) => {
      if (s === x || s.startsWith(x + "/")) s = "$" + i + s.slice(x.length);
    });
    return s.replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g, "<gen>").replace(/[0-9a-f]{32,64}/g, "*").replace(/\\.[0-9]+\\.tmp$/, ".<pid>.tmp");
  };
  const hit = (site) => {
    n++;
    if (env.FAULT_LOG) append(env.FAULT_LOG, n + " " + site + "\\n");
    if (n !== at) return false;
    if (env.FAULT_MODE === "gc-kill") {
      if (env.FAULT_AGE === "1") {
        const then = new Date(Date.now() - ${READER_GRACE_MS} - 60000);
        for (const dir of JSON.parse(env.FAULT_READERS)) {
          let names = [];
          try { names = readdir(dir); } catch {}
          for (const f of names) try { utimes(dir + "/" + f, then, then); } catch {}
        }
      }
      const gc = spawnSync(process.execPath, [env.FAULT_TOOL, "gc"], {
        env: { ...env, NODE_OPTIONS: "", FAULT_CMD: "", CODEGRAPH_BASES_STORE_LOCK_WAIT_SECONDS: "0.1" },
        encoding: "utf8",
      });
      if (env.FAULT_LOG) append(env.FAULT_LOG, "gc " + gc.status + " " + String(gc.stdout || "").trim().split("\\n").at(-1) + "\\n");
      process.kill(process.pid, "SIGKILL");
    }
    return true;
  };
  const eio = (site) => Object.assign(new Error("injected EIO at " + site), { code: "EIO" });
  for (const fn of ["openSync", "readFileSync", "writeFileSync", "renameSync", "rmSync", "unlinkSync", "statSync",
    "lstatSync", "readdirSync", "mkdirSync", "utimesSync", "linkSync", "copyFileSync", "rmdirSync", "opendirSync"]) {
    const f = fs[fn];
    fs[fn] = function (...args) {
      const subject = inScope(args[0]) ? args[0]
        : ["renameSync", "linkSync", "copyFileSync"].includes(fn) && inScope(args[1]) ? args[1] : null;
      if (counting && subject !== null && hit(fn + " " + name(subject))) throw eio(fn);
      const r = f.apply(this, args);
      if (fn === "openSync" && subject !== null) fds.add(r);
      if (!counting && fn === "writeFileSync" && args[0] === env.FAULT_START) counting = true;
      return r;
    };
  }
  const exists = fs.existsSync;
  fs.existsSync = function (p) {
    if (counting && inScope(p) && hit("existsSync " + name(p))) return false;
    return exists.call(this, p);
  };
  for (const fn of ["readSync", "writeSync", "fsyncSync", "fstatSync", "ftruncateSync", "closeSync"]) {
    const f = fs[fn];
    fs[fn] = function (fd, ...args) {
      if (counting && fds.has(fd) && hit(fn)) throw eio(fn);
      if (fn === "closeSync") fds.delete(fd);
      return f.call(this, fd, ...args);
    };
  }
  const spawn = cp.spawn;
  cp.spawn = function (command, args, ...rest) {
    const file = Array.isArray(args) ? args.find(inScope) : undefined;
    if (counting && command === "flock" && file && hit("spawn flock " + name(file))) throw eio("spawn");
    return spawn.call(this, command, args, ...rest);
  };
  const { DatabaseSync } = require("node:sqlite");
  const load = DatabaseSync.prototype.loadExtension;
  DatabaseSync.prototype.loadExtension = function (...args) {
    if (counting && hit("loadExtension")) throw eio("loadExtension");
    return load.apply(this, args);
  };
  require("node:module").syncBuiltinESMExports();
}
`;

function preloadFile() {
  const file = path.join(tmpdir("cgb-fault."), "fault.cjs");
  fs.writeFileSync(file, PRELOAD);
  return file;
}

// The environment that stops command at call at (0: count only), logging each call to log.
function faultEnv(env, { command, prefixes, at, mode, log, age, start, preload }) {
  return {
    ...env,
    NODE_OPTIONS: `--require="${preload}"`,
    FAULT_CMD: command,
    FAULT_PREFIXES: JSON.stringify(prefixes),
    FAULT_AT: String(at),
    FAULT_MODE: mode,
    FAULT_LOG: log,
    FAULT_TOOL: TOOL,
    FAULT_READERS: JSON.stringify([path.join(repositoryStore(env, ENGINE, ID), "readers")]),
    FAULT_AGE: age ? "1" : "",
    ...(start ? { FAULT_START: start } : {}),
  };
}

const lines = (log) =>
  fs.existsSync(log) ? fs.readFileSync(log, "utf8").split("\n").filter(Boolean) : [];

// The calls of a counting run: their sites; the number of the first flock(1) spawn of a lock in the store (lock), where
// the process starts to hold its store lock; and that of its first read of the index's pointer (reads).
function counted(log) {
  const sites = lines(log).map((line) => line.slice(line.indexOf(" ") + 1));
  const lock = sites.findIndex((site) => site.startsWith("spawn flock $1/locks/")) + 1;
  const reads = sites.indexOf("openSync $0/.codegraph/codegraph.db") + 1;
  return { sites, lock, reads };
}

// After a stop: a direct query, a read through the launcher, the records past the grace period, gc, and a query.
async function survives(env, checkout) {
  const direct = query(checkout);
  const read = launcherQuery(env, checkout);
  expireReaders(env);
  const gc = await collectRepository(env.CODEGRAPH_BASES_STORE, REPO, ID);
  const after = query(checkout);
  return direct.code === 0 && read.code === 0 && after.code === 0
    ? null
    : {
        direct: direct.code,
        read: read.code,
        deleted: gc.deleted.map((base) => base.generation.slice(0, 8)),
        query: after.code,
        out: after.out.trim().slice(0, 160),
      };
}

const MODE = { eio: "an I/O error", "gc-kill": "a gc pass and a kill" };

// REPO's reader records in the store: the name, text and modification time (in whole milliseconds) of each.
function recordsState(env) {
  const dir = path.join(repositoryStore(env, ENGINE, ID), "readers");
  const names = fs.existsSync(dir) ? fs.readdirSync(dir) : [];
  return names
    .filter((name) => name.endsWith(".json") && !name.startsWith("."))
    .sort()
    .map((name) => {
      const file = path.join(dir, name);
      return {
        name,
        text: fs.readFileSync(file, "utf8"),
        mtime: Math.floor(fs.statSync(file).mtimeMs),
      };
    });
}

// The reader refresh of a moved checkout, stopped at each of its calls in turn: the calls of this part (part of parts,
// every parts-th call).
export function refreshSweep(mode, part, parts) {
  test(`a reader refresh stopped by ${MODE[mode]} at each of its calls (part ${part} of ${parts}) leaves a moved checkout's index readable through gc`, async (t) => {
    const env = pathEnv();
    const store = env.CODEGRAPH_BASES_STORE;
    const { dir, commits } = repo(HISTORY);
    assert.equal(publish(env, dir, commits[0]).code, 0);
    let checkout = checkoutAt(dir, commits[3]);
    const first = run(["prepare", checkout], env);
    assert.equal(first.code, 0, first.stdout + first.stderr);
    assert.equal(first.json.baseRef, "path", "CONTROL: a path-mode index");
    const next = publish(env, dir, commits[1]);
    assert.equal(next.code, 0, next.stderr);
    await seedDirect(env, next.json.generation, store);
    const preload = preloadFile();
    const logs = tmpdir("cgb-fault-logs.");
    const stop = (at, age) => {
      const moved = path.join(tmpdir("cgb-fault."), "checkout");
      fs.renameSync(checkout, moved);
      checkout = moved;
      const log = path.join(logs, `${at}.log`);
      const index = path.join(moved, ".codegraph");
      const result = run(
        ["reader", index],
        faultEnv(env, { command: "reader", prefixes: [moved, store], at, mode, log, age, preload })
      );
      return { result, log, moved };
    };
    const whole = stop(0, false);
    assert.equal(whole.result.code, 0, whole.result.stderr);
    const { sites, lock, reads } = counted(whole.log);
    assert.ok(
      sites.length >= 5 && lock > 0 && reads > 0,
      `CONTROL: the refresh made ${sites.length} calls`
    );
    assert.equal(await survives(env, whole.moved), null, "CONTROL: an unstopped refresh");
    if (part === 1)
      t.diagnostic(
        `${sites.length} calls, the store lock at ${lock}, the pointer's first read at ${reads}: ${sites.join(", ")}`
      );
    const failures = [];
    let rounds = 0;
    let errors = 0;
    for (let at = part; at <= sites.length; at += parts) {
      rounds++;
      const before = recordsState(env);
      const { result, log, moved } = stop(at, at > reads);
      const reached = lines(log).filter((line) => /^\d+ /.test(line)).length;
      assert.ok(reached >= at, `CONTROL: the refresh reached call ${at} (${sites[at - 1]})`);
      if (mode === "eio") {
        assert.equal(result.code, 0, result.stderr);
        if (
          result.stderr.includes("codegraph-base reader:") &&
          !sites[at - 1].includes("/.codegraph/base-reader")
        ) {
          errors++;
          if (!isDeepStrictEqual(recordsState(env), before))
            failures.push({ at, site: sites[at - 1], records: "changed by a refresh that failed" });
        }
      }
      const lost = await survives(env, moved);
      // The rounds share one world, so a lost base ends the sweep.
      if (lost) {
        failures.push({ at, site: sites[at - 1], ...lost });
        break;
      }
    }
    t.diagnostic(`${rounds} stops, ${errors} failed before the base-reader file`);
    if (mode === "eio")
      assert.ok(errors > 0, "CONTROL: some stop failed the refresh before its base-reader file");
    assert.deepEqual(failures, [], `of ${rounds} stops`);
  });
}

// A publication that replaces a moved checkout's path-mode index with a newer base, stopped at each of its calls from
// publishIndex on, in turn: the calls of this part (part of parts, every parts-th call). Each stop has a world of its
// own (a restored copy would give the base a new inode, which the container refuses): a store, and a checkout whose
// first prepare picked REPO's base at commits[0], then moved to commits[3], which the newer base's commit is an
// ancestor of, with the newer base in the store, and then moved to another path with no read since.
export function publishSweep(mode, part, parts) {
  test(`a publication stopped by ${MODE[mode]} at each of its calls (part ${part} of ${parts}) leaves a moved checkout's index readable through gc`, async (t) => {
    const shared = pathEnv();
    const { dir, commits } = repo(HISTORY);
    const older = publish(shared, dir, commits[0]);
    assert.equal(older.code, 0, older.stderr);
    const next = publish(shared, dir, commits[1]);
    assert.equal(next.code, 0, next.stderr);
    const world = async () => {
      const env = { ...shared, CODEGRAPH_BASES_STORE: pathEnv().CODEGRAPH_BASES_STORE };
      const origin = checkoutAt(dir, commits[0]);
      const first = run(["prepare", origin], env);
      assert.equal(first.code, 0, first.stdout + first.stderr);
      assert.equal(first.json.baseRef, "path", "CONTROL: a path-mode index");
      assert.equal(first.json.generation, older.json.generation, "CONTROL: the older base");
      await seedDirect(env, next.json.generation, env.CODEGRAPH_BASES_STORE);
      git(origin, "checkout", "--quiet", "--detach", commits[3]);
      const checkout = path.join(tmpdir("cgb-fault."), "checkout");
      fs.renameSync(origin, checkout);
      return { env, checkout };
    };
    const preload = preloadFile();
    const logs = tmpdir("cgb-fault-logs.");
    const stop = async (at, age) => {
      const { env, checkout } = await world();
      const store = env.CODEGRAPH_BASES_STORE;
      const pause = tmpdir("cgb-fault-pause.");
      fs.writeFileSync(path.join(pause, "publish.go"), "");
      const log = path.join(logs, `${at}.log`);
      const result = run(["prepare", checkout], {
        ...faultEnv(env, {
          command: "prepare",
          prefixes: [checkout, store],
          at,
          mode,
          log,
          age,
          preload,
          start: path.join(pause, "publish.reached"),
        }),
        CODEGRAPH_BASES_TEST_PAUSE_DIR: pause,
        CODEGRAPH_BASES_TEST_PAUSE_AT: "publish",
      });
      return { result, log, env, checkout };
    };
    const whole = await stop(0, false);
    assert.equal(whole.result.code, 0, whole.result.stdout + whole.result.stderr);
    assert.equal(whole.result.json.generation, next.json.generation, "CONTROL: a replacement");
    const { sites, lock, reads } = counted(whole.log);
    assert.ok(
      sites.length >= 20 && lock > 0 && reads > 0,
      `CONTROL: the publication made ${sites.length} calls`
    );
    assert.equal(
      await survives(whole.env, whole.checkout),
      null,
      "CONTROL: an unstopped publication"
    );
    if (part === 1)
      t.diagnostic(
        `${sites.length} calls, the store lock at ${lock}, the pointer's first read at ${reads}: ${sites.join(", ")}`
      );
    const failures = [];
    let rounds = 0;
    for (let at = part; at <= sites.length; at += parts) {
      rounds++;
      const { result, log, env, checkout } = await stop(at, at > reads);
      const reached = lines(log).filter((line) => /^\d+ /.test(line)).length;
      assert.ok(reached >= at, `CONTROL: the publication reached call ${at} (${sites[at - 1]})`);
      const lost = await survives(env, checkout);
      if (lost) failures.push({ at, site: sites[at - 1], code: result.code, ...lost });
    }
    t.diagnostic(`${rounds} stops`);
    assert.deepEqual(failures, [], `of ${rounds} stops`);
  });
}
