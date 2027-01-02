// c-r8 gate arm (INFRA-6812 S-F): shared-page worktrees of a small public listed repository (sjawhar/pi-codegraph),
// prepared by codegraph-base from a base in file:// test buckets, with stock CodeGraph 1.6.4.
//   good:  production layer; the content check passes and the index answers from shared pages.
//   fault: a DROP_BLOCK build, armed in the stock sync child alone, drops every write sync makes to the block that
//          holds one file's row after alignStats. Sync re-indexes the file by deleting that row and inserting a new
//          one, so the base row stays on the block beside the new one: the check fails, the re-index leaves it, prepare
//          falls back to a full copy, and the index answers from that copy.
//   gc:    link: after two newer bases, gc deletes g0's store name, and the good worktree reads on through its .base
//          link. path: with a newer base in the store, gc keeps g0, which the good worktree's reader record names.
// Controls (each must fail): a prepare with the gate cut out publishes the stale page (its table keeps the file's base
// row, and integrity_check fails); link: without its .base link the good worktree cannot read; path: a gc that ignores
// reader records deletes the base the good worktree reads.
// Environment: GATE_TOOL (codegraph-base directory), GATE_ENGINE (CodeGraph bundle), GATE_CLI (stock CLI),
// GATE_LAYER and GATE_FAULT (layer directories), GATE_SCRATCH (work directory), GATE_OTHERFS (a directory on another
// filesystem, for base_ref path), GATE_SOURCE (a clone of the repository, optional), GATE_MODES (link,path),
// GATE_RESERVE_BYTES (prepare's free-space reserve, CODEGRAPH_BASES_RESERVE_BYTES; optional).
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import zlib from "node:zlib";

const E = process.env;
const [TOOL, ENGINE, CLI, LAYER, FAULT, SCRATCH] = [
  "GATE_TOOL",
  "GATE_ENGINE",
  "GATE_CLI",
  "GATE_LAYER",
  "GATE_FAULT",
  "GATE_SCRATCH",
].map((k) => {
  if (!E[k]) throw new Error(`${k} is required`);
  return E[k];
});
const MODES = (E.GATE_MODES || "link,path").split(",");
const REPO = "github.com/sjawhar/pi-codegraph";
const ID = 1481254567;
const URL = "https://github.com/sjawhar/pi-codegraph.git";
const FILE = "src/index_target.ts";
const PROBE = "cgcowGateProbe";
const GIT_ENV = {
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_AUTHOR_NAME: "gate",
  GIT_AUTHOR_EMAIL: "gate@example.invalid",
  GIT_COMMITTER_NAME: "gate",
  GIT_COMMITTER_EMAIL: "gate@example.invalid",
};
const results = [];

function say(obj) {
  process.stdout.write(`GATE ${JSON.stringify(obj)}\n`);
}
function verdict(name, ok, detail = {}) {
  results.push({ name, ok });
  say({ check: name, ok, ...detail });
}
function git(dir, ...args) {
  return execFileSync("git", ["-C", dir, ...args], {
    encoding: "utf8",
    env: { ...E, ...GIT_ENV },
    stdio: ["ignore", "pipe", "pipe"],
  }).trim();
}

function setup(mode) {
  const root = path.join(SCRATCH, mode);
  fs.rmSync(root, { recursive: true, force: true });
  fs.mkdirSync(root, { recursive: true });
  const home = path.join(root, "home");
  fs.mkdirSync(home);
  let store = path.join(root, "store");
  if (mode === "path") {
    if (!E.GATE_OTHERFS) throw new Error("GATE_OTHERFS is required for base_ref path");
    store = path.join(E.GATE_OTHERFS, `gate-store-${process.pid}`);
    fs.rmSync(store, { recursive: true, force: true });
    fs.mkdirSync(store, { recursive: true });
    if (fs.statSync(store).dev === fs.statSync(root).dev)
      throw new Error("UNKNOWN: GATE_OTHERFS is on the worktrees' filesystem");
  }
  const config = path.join(root, "config.json");
  fs.writeFileSync(
    config,
    JSON.stringify({
      buckets: { "us-west1": "west", "us-central1": "central" },
      sources: { revision: 1, sources: [{ repositoryId: ID, repo: REPO, defaultBranch: "main" }] },
    })
  );
  const source = path.join(root, "source");
  execFileSync("git", ["clone", "--quiet", E.GATE_SOURCE || URL, source], {
    env: { ...E, ...GIT_ENV },
    stdio: "ignore",
  });
  git(source, "remote", "set-url", "origin", URL);
  const env = {
    PATH: E.PATH,
    HOME: home,
    TMPDIR: home,
    CODEGRAPH_NO_DAEMON: "1",
    CODEGRAPH_BASE_ENGINE_ROOT: ENGINE,
    CODEGRAPH_BASE_CLI: CLI,
    CODEGRAPH_BASE_CONFIG: config,
    CODEGRAPH_BASE_CGCOW_DIR: LAYER,
    CODEGRAPH_BASES_STORE: store,
    CODEGRAPH_BASES_BACKEND: `file://${path.join(root, "buckets")}`,
    CODEGRAPH_BASES_BUCKETS: "us-west1=west,us-central1=central",
    CODEGRAPH_BASES_METADATA: "off",
    // gc runs when the gate says so, not from prepare's background loop
    CODEGRAPH_BASES_GC_LOOP: "off",
    // prepare keeps 4 GiB free on the store and worktree volumes; a small test volume sets a smaller reserve
    ...(E.GATE_RESERVE_BYTES ? { CODEGRAPH_BASES_RESERVE_BYTES: E.GATE_RESERVE_BYTES } : {}),
    ...GIT_ENV,
  };
  return { mode, root, store, source, env, tool: TOOL };
}

function tool(w, args, extra = {}, toolDir = w.tool) {
  const r = spawnSync(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", path.join(toolDir, "codegraph-base.mjs"), ...args],
    { env: { ...w.env, ...extra }, encoding: "utf8", maxBuffer: 64 << 20 }
  );
  let json = null;
  try {
    json = JSON.parse(r.stdout.trim().split("\n").at(-1));
  } catch {}
  return { code: r.status, stdout: r.stdout, stderr: r.stderr, json };
}

function publish(w, label) {
  const started = Date.now();
  const r = tool(
    w,
    [
      "build",
      "--repo",
      REPO,
      "--repository-id",
      String(ID),
      "--branch",
      "main",
      "--test-buckets",
      "west,central",
      "--backend",
      w.env.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${w.source}`,
      "--job",
      `gate-${w.mode}-${label}`,
    ],
    {
      CODEGRAPH_BASES_TEST_IDENTITY:
        "codegraph-base-builder@theorem-agent-infra.iam.gserviceaccount.com",
    }
  );
  if (r.code !== 0) throw new Error(`build ${label} exited ${r.code}: ${r.stderr.slice(-2000)}`);
  say({ mode: w.mode, published: label, generation: r.json.generation, ms: Date.now() - started });
  return r.json.generation;
}

// A worktree of a clone of the source at main, with FILE changed: a new exported function at its end.
function worktree(w, name) {
  const clone = path.join(w.root, "clone");
  if (!fs.existsSync(clone)) {
    execFileSync("git", ["clone", "--quiet", w.source, clone], {
      env: { ...E, ...GIT_ENV },
      stdio: "ignore",
    });
    git(clone, "remote", "set-url", "origin", URL);
  }
  const dir = path.join(w.root, name);
  git(clone, "worktree", "add", "--quiet", "--detach", dir, "origin/main");
  fs.appendFileSync(
    path.join(dir, FILE),
    `\nexport function ${PROBE}(): number {\n  return 6812;\n}\n`
  );
  return dir;
}

function prepare(w, dir, extra = {}, toolDir = w.tool) {
  const r = tool(w, ["prepare", dir], extra, toolDir);
  const leaked = [r.stdout, r.stderr].some((t) => t.includes(FILE) || t.includes("index_target"));
  return { ...r, leaked };
}

// The stock CLI in dir with the production layer preloaded, as the image's launcher runs it.
function cli(w, dir, args) {
  const r = spawnSync(CLI, args, {
    cwd: dir,
    env: { ...w.env, NODE_OPTIONS: `--require="${path.join(LAYER, "preload.cjs")}"` },
    encoding: "utf8",
    maxBuffer: 64 << 20,
  });
  return { code: r.status, out: r.stdout, err: r.stderr };
}

// What the index answers about FILE: its row's size (codegraph files --json) and whether query finds PROBE; and the
// file's real size.
function answers(w, dir) {
  const files = cli(w, dir, ["files", "--json", "--pattern", FILE]);
  let row = null;
  try {
    row = JSON.parse(files.out).find((f) => f.path === FILE) ?? null;
  } catch {}
  const q = cli(w, dir, ["query", PROBE]);
  const table = tableView(path.join(dir, ".codegraph", "codegraph.db"));
  return {
    filesExit: files.code,
    rowSize: row ? row.size : null,
    realSize: fs.statSync(path.join(dir, FILE)).size,
    probeFound: q.code === 0 && q.out.includes(PROBE),
    queryExit: q.code,
    readError:
      files.code !== 0
        ? (files.err.split("\n").find((l) => l.includes("cgcow")) ?? files.err.slice(0, 200))
        : null,
    tableSizes: table.sizes ?? null,
    integrity: table.integrity ?? table.error,
  };
}

// FILE's rows as the files table itself holds them (NOT INDEXED: a row the path index no longer reaches counts), and
// the first line of PRAGMA integrity_check; read through the production layer.
function tableView(dbPath) {
  const r = spawnSync(
    process.execPath,
    [
      "--disable-warning=ExperimentalWarning",
      "-e",
      `const {DatabaseSync}=require("node:sqlite");const l=new DatabaseSync(":memory:",{allowExtension:true});l.loadExtension(process.argv[1]);l.close();const d=new DatabaseSync(process.argv[2],{readOnly:true});console.log(JSON.stringify({sizes:d.prepare("SELECT size FROM files NOT INDEXED WHERE path = ? ORDER BY rowid").all(process.argv[3]).map((x)=>x.size),integrity:Object.values(d.prepare("PRAGMA integrity_check").get())[0]}));d.close();`,
      path.join(LAYER, "cgcow.so"),
      dbPath,
      FILE,
    ],
    { encoding: "utf8" }
  );
  try {
    return JSON.parse(r.stdout);
  } catch {
    return { error: r.stderr.trim().split("\n")[0] };
  }
}

// The index answers FILE from exactly one row that matches the file, and SQLite finds no damage.
function sound(a) {
  return (
    a.rowSize === a.realSize &&
    a.probeFound &&
    Array.isArray(a.tableSizes) &&
    a.tableSizes.length === 1 &&
    a.tableSizes[0] === a.realSize &&
    a.integrity === "ok"
  );
}

// Bytes in use on dir's filesystem by statvfs (f_blocks - f_bavail): on gVisor's 9p, st_blocks and du report the
// apparent size of a sparse container, and statvfs does not.
function usedBytes(dir) {
  const s = fs.statfsSync(dir, { bigint: true });
  return Number((s.blocks - s.bavail) * s.bsize);
}

function head16(file) {
  const fd = fs.openSync(file, "r");
  try {
    const b = Buffer.alloc(16);
    fs.readSync(fd, b, 0, 16, 0);
    return b.toString("latin1");
  } finally {
    fs.closeSync(fd);
  }
}

function layerInfo(dbPath) {
  const r = spawnSync(
    process.execPath,
    [
      "--disable-warning=ExperimentalWarning",
      "-e",
      `const {DatabaseSync}=require("node:sqlite");const d=new DatabaseSync(":memory:",{allowExtension:true});d.loadExtension(process.argv[1]);const i=JSON.parse(d.prepare("SELECT cgcow_info(?) AS i").get(process.argv[2]).i);delete i.base_path;delete i.container;console.log(JSON.stringify(i));`,
      path.join(LAYER, "cgcow.so"),
      dbPath,
    ],
    { encoding: "utf8" }
  );
  try {
    return JSON.parse(r.stdout);
  } catch {
    return { error: r.stderr.trim().split("\n")[0] };
  }
}

function storeBase(w, generation) {
  const engine = fs.readdirSync(w.store).find((n) => /^[0-9a-f]{64}$/.test(n));
  return path.join(
    w.store,
    engine,
    ...REPO.split("/"),
    String(ID),
    "bases",
    generation,
    "codegraph.db"
  );
}

// The block that holds FILE's row of the files table once alignStats has run on the base (as prepare runs it before
// sync): the only place the base content_hash of FILE appears in an aligned copy.
async function rowBlock(w, baseDb, dir) {
  const { alignStats } = await import(path.join(TOOL, "lib", "check.mjs"));
  const aligned = path.join(w.root, "aligned.db");
  fs.copyFileSync(baseDb, aligned);
  fs.chmodSync(aligned, 0o644);
  alignStats({ db: aligned, root: dir, differences: new Set([FILE]) });
  const handle = new DatabaseSync(aligned, { readOnly: true });
  const { content_hash: hash } = handle
    .prepare("SELECT content_hash FROM files WHERE path = ?")
    .get(FILE);
  const pageSize = handle.prepare("PRAGMA page_size").get().page_size;
  handle.close();
  if (pageSize !== 4096) throw new Error(`page size ${pageSize}: a block is no page`);
  const bytes = fs.readFileSync(aligned);
  const needle = Buffer.from(hash, "latin1");
  const hits = [];
  for (let at = bytes.indexOf(needle); at >= 0; at = bytes.indexOf(needle, at + 1)) hits.push(at);
  if (hits.length !== 1) throw new Error(`the base hash of the file appears ${hits.length} times`);
  const block = Math.floor(hits[0] / 4096);
  const type = bytes[block * 4096 + (block === 0 ? 100 : 0)];
  if (type !== 0x0d) throw new Error(`block ${block} is no table leaf (type ${type})`);
  return block;
}

// A copy of the tool with one exact fragment replaced: a mutant for a control.
function mutant(w, name, file, from, to) {
  const dir = path.join(w.root, `tool-${name}`);
  fs.cpSync(TOOL, dir, { recursive: true });
  const target = path.join(dir, "lib", file);
  const text = fs.readFileSync(target, "utf8");
  if (text.split(from).length !== 2)
    throw new Error(`mutant ${name}: the fragment is not there exactly once`);
  fs.chmodSync(target, 0o644); // an installed tool is read-only, and so is the copy
  fs.writeFileSync(target, text.replace(from, to));
  return dir;
}

// The stock CLI with the DROP_BLOCK fault armed for sync alone: alignStats and the check in prepare's own process write
// and read that block normally, and every write sync makes to it is dropped.
function syncFaultCli(w, block) {
  const file = path.join(w.root, "sync-fault-cli");
  fs.writeFileSync(
    file,
    `#!/bin/sh\nif [ "$1" = sync ]; then CGCOW_FAULT_BLOCK=${block}; export CGCOW_FAULT_BLOCK; fi\nexec ${JSON.stringify(CLI)} "$@"\n`,
    { mode: 0o755 }
  );
  return { CODEGRAPH_BASE_CGCOW_DIR: FAULT, CODEGRAPH_BASE_CLI: file };
}

// Puts a published base into the store as a pod step's download leaves it: the path arm's newer base, with no worktree
// that reads it.
async function seed(w, generation) {
  const { createFileBackend } = await import(path.join(TOOL, "lib", "file-backend.mjs"));
  const { indexName, objectNames } = await import(path.join(TOOL, "lib", "model.mjs"));
  const engine = fs.readdirSync(w.store).find((n) => /^[0-9a-f]{64}$/.test(n));
  const backend = createFileBackend(path.join(w.root, "buckets"));
  const index = JSON.parse((await backend.read("west", indexName(REPO, ID, engine))).data);
  const entry = index.entries.find((x) => x.generation === generation);
  const names = objectNames(REPO, ID, engine, generation);
  const dir = path.join(w.store, engine, ...REPO.split("/"), String(ID), "bases", generation);
  fs.mkdirSync(dir, { recursive: true });
  await backend.download(
    "west",
    names.manifest,
    entry.manifest.objectGeneration,
    path.join(dir, "manifest.json")
  );
  const zst = path.join(dir, "codegraph.db.zst");
  await backend.download("west", names.database, entry.database.objectGeneration, zst);
  fs.writeFileSync(path.join(dir, "codegraph.db"), zlib.zstdDecompressSync(fs.readFileSync(zst)));
  fs.rmSync(zst);
  fs.chmodSync(path.join(dir, "codegraph.db"), 0o400);
  fs.writeFileSync(path.join(dir, "entry.json"), JSON.stringify({ entry, bucket: "west" }));
}

function commitSource(w, label) {
  fs.writeFileSync(path.join(w.source, `gate-${label}.ts`), `export const ${label} = 1;\n`);
  git(w.source, "add", "-A");
  git(w.source, "commit", "--quiet", "-m", label);
}

// Brings the clone's origin/main to the source's main (the clone's origin URL is the public one).
function fetchSource(w) {
  git(
    path.join(w.root, "clone"),
    "fetch",
    "--quiet",
    w.source,
    "+refs/heads/main:refs/remotes/origin/main"
  );
}

async function arm(mode) {
  const w = setup(mode);
  say({ mode, store: mode === "path" ? "other filesystem" : "worktrees' filesystem" });
  const g0 = publish(w, "g0");

  // good
  const good = worktree(w, "good");
  const u0 = usedBytes(good);
  const pg = prepare(w, good);
  const goodDisk = usedBytes(good) - u0;
  const rg = pg.json ?? {};
  const ag = answers(w, good);
  const ig = layerInfo(path.join(good, ".codegraph", "codegraph.db"));
  say({
    mode,
    worktree: "good",
    receipt: pick(rg),
    answers: ag,
    info: ig,
    statvfsDeltaBytes: goodDisk,
  });
  verdict(
    `${mode}: good worktree passes the check in cow mode`,
    pg.code === 0 &&
      rg.mode === "cow" &&
      rg.baseRef === mode &&
      rg.contentCheck?.ok === true &&
      rg.reindexed === 0 &&
      !pg.leaked
  );
  verdict(
    `${mode}: good worktree answers from its shared-page index`,
    head16(path.join(good, ".codegraph", "codegraph.db")) === "CGCOW-POINTER-1\n" &&
      ig.mode === "cow" &&
      sound(ag)
  );

  // fault
  const stored = storeBase(w, g0);
  const fault = worktree(w, "fault");
  const block = await rowBlock(w, stored, fault);
  say({ mode, faultBlock: block });
  const faulty = syncFaultCli(w, block);
  const u1 = usedBytes(fault);
  const pf = prepare(w, fault, faulty);
  const faultDisk = usedBytes(fault) - u1;
  const rf = pf.json ?? {};
  const af = answers(w, fault);
  const inf = layerInfo(path.join(fault, ".codegraph", "codegraph.db"));
  say({
    mode,
    worktree: "fault",
    receipt: pick(rf),
    answers: af,
    info: inf,
    statvfsDeltaBytes: faultDisk,
  });
  verdict(
    `${mode}: fault worktree fails the check, re-indexes, and falls back to a full copy`,
    pf.code === 0 &&
      rf.mode === "copy" &&
      rf.fallback?.reason === "content-check" &&
      rf.fallback.contentCheck.hashMismatches + (rf.fallback.contentCheck.duplicateRows ?? 0) >=
        1 &&
      rf.contentCheck?.ok === true &&
      !pf.leaked
  );
  verdict(
    `${mode}: fault worktree answers from the full copy`,
    head16(path.join(fault, ".codegraph", "codegraph.db")) === "SQLite format 3\0" &&
      inf.mode === "plain" &&
      sound(af)
  );

  // control: the same fault with the gate cut out
  const nogate = mutant(
    w,
    "nogate",
    "prepare.mjs",
    'let check = await t.step("check", () => contentCheck({ db, root, engine, named }));',
    "let check = { ok: true, scanned: 0, rows: 0, hashMismatches: 0, missingRows: 0, extraRows: 0, duplicateRows: 0, unreadable: 0 };"
  );
  const ctl = worktree(w, "control-nogate");
  const pc = prepare(w, ctl, faulty, nogate);
  const ac = answers(w, ctl);
  say({ mode, worktree: "control-nogate", receipt: pick(pc.json ?? {}), answers: ac });
  verdict(
    `${mode}: CONTROL a prepare without the gate publishes the stale page: the index still holds the file's base row`,
    pc.code === 0 &&
      pc.json?.mode === "cow" &&
      Array.isArray(ac.tableSizes) &&
      ac.tableSizes.some((size) => size !== ac.realSize) &&
      ac.integrity !== "ok",
    { tableSizes: ac.tableSizes, realSize: ac.realSize, integrity: ac.integrity }
  );
  fs.rmSync(path.join(ctl, ".codegraph"), { recursive: true, force: true });

  const basesDir = path.dirname(path.dirname(stored));
  const generations = () => fs.readdirSync(basesDir).filter((n) => !n.startsWith("."));
  if (mode === "link") {
    // gc, link: two newer bases, each installed by a pod step in a worktree of its own; the store's limit and gc delete
    // g0's store name, and the good worktree reads on through its container's .base link
    const newer = [];
    for (const label of ["g1", "g2"]) {
      commitSource(w, label);
      const generation = publish(w, label);
      fetchSource(w);
      const dir = worktree(w, `w-${label}`);
      const p = prepare(w, dir);
      say({ mode, worktree: `w-${label}`, receipt: pick(p.json ?? {}) });
      newer.push(p.code === 0 && p.json?.generation === generation && p.json?.mode === "cow");
    }
    const gc = tool(w, ["gc"]);
    const after = generations();
    const ag2 = answers(w, good);
    say({
      mode,
      gc: gc.json,
      storeGenerations: after.length,
      g0Kept: after.includes(g0),
      goodAnswers: ag2,
    });
    verdict(
      `${mode}: gc deletes g0's store name, and the good worktree still reads through its .base link`,
      newer.every(Boolean) && gc.code === 0 && !after.includes(g0) && sound(ag2),
      { g0Kept: after.includes(g0), generations: after.length }
    );
    // control: the good worktree's reads need that link
    const indexDir = path.join(good, ".codegraph");
    const container = fs
      .readdirSync(indexDir)
      .find((n) => /^codegraph\.db\.cgcow-[0-9a-f]{32}$/.test(n));
    fs.rmSync(path.join(indexDir, `${container}.base`));
    const ag3 = answers(w, good);
    say({ mode, control: "no-base-link", goodAnswers: ag3 });
    verdict(`${mode}: CONTROL without its .base link the good worktree cannot read`, !sound(ag3), {
      readError: ag3.readError,
    });
  } else {
    // gc, path: a newer base in the store, so g0 is not the newest; the good worktree's reader record keeps g0
    commitSource(w, "g1");
    const g1 = publish(w, "g1");
    await seed(w, g1);
    const gc = tool(w, ["gc"]);
    const after = generations();
    const ag2 = answers(w, good);
    say({
      mode,
      gc: gc.json,
      storeGenerations: after.length,
      g0Kept: after.includes(g0),
      goodAnswers: ag2,
    });
    verdict(
      `${mode}: gc keeps the base the good worktree reads`,
      gc.code === 0 && after.includes(g0) && after.includes(g1) && sound(ag2),
      { g0Kept: after.includes(g0), generations: after.length }
    );
    // control: gc with the reader records cut out
    const blind = mutant(
      w,
      "blindgc",
      "podstore.mjs",
      "  return isRead(repoDir, base.generation);\n",
      "  return false;\n"
    );
    const bgc = tool(w, ["gc"], {}, blind);
    const left = generations();
    const ag3 = answers(w, good);
    say({
      mode,
      control: "blind-gc",
      gc: bgc.json,
      storeGenerations: left.length,
      goodAnswers: ag3,
    });
    verdict(
      `${mode}: CONTROL a gc that ignores reader records deletes the read base`,
      bgc.code === 0 && !left.includes(g0) && !sound(ag3),
      { deleted: !left.includes(g0), goodReadsAfter: ag3.filesExit === 0, readError: ag3.readError }
    );
  }
  if (mode === "path") fs.rmSync(w.store, { recursive: true, force: true });
}

function pick(r) {
  const {
    state,
    mode,
    baseRef,
    reindexed,
    contentCheck,
    fallback,
    generation,
    differences,
    parsed,
    removed,
  } = r;
  return {
    state,
    mode,
    baseRef,
    reindexed,
    contentCheck,
    fallback,
    generation,
    differences,
    parsed,
    removed,
  };
}

say({
  start: new Date().toISOString(),
  node: process.versions.node,
  sqlite: process.versions.sqlite,
  modes: MODES,
});
for (const mode of MODES) await arm(mode);
const failed = results.filter((r) => !r.ok);
say({ end: new Date().toISOString(), checks: results.length, failed: failed.map((r) => r.name) });
process.stdout.write(
  `GATE_RESULT ${failed.length === 0 && results.length > 0 ? "PASS" : "FAIL"}\n`
);
process.exit(failed.length === 0 && results.length > 0 ? 0 : 1);
