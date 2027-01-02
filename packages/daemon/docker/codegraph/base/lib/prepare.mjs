// prepare: a new checkout of a listed repository starts from the newest usable base of its default branch that passes
// the digest checks (R14); stock sync then parses the checkout's own differences. No local full build runs, whatever
// happens. Where the image installs the shared-page layer (cow.mjs), the index shares the stored base's unchanged pages
// and the content check is a gate (spec v41 R8); in copy mode the content check is the check command's.
import { execFileSync, spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { pipeline } from "node:stream/promises";
import zlib from "node:zlib";
import { alignStats, contentCheck, differences, forceReindex } from "./check.mjs";
import { bucketOrder, loadConfig } from "./config.mjs";
import { cowAttach, cowChildEnv, cowEnabled, openDatabase } from "./cow.mjs";
import { withDeadline } from "./deadline.mjs";
import { copyDigest, digestFile } from "./digest.mjs";
import { codegraphCli, engineRoot, loadEngine, readEngine } from "./engine.mjs";
import { ensureGcLoop } from "./gc.mjs";
import { metadataRegion } from "./gcs.mjs";
import { isHeld, lockFile } from "./holds.mjs";
import {
  indexName,
  manifestEngineHash,
  newestSources,
  objectNames,
  SOURCES_NAME,
  usableEntries,
} from "./model.mjs";
import { classify } from "./origin.mjs";
import {
  basesDir,
  claimCandidate,
  forgetReader,
  forgetReadersIn,
  recordReader,
  removeTree,
  removeUnreadBase,
  repositoryDir,
  storedBases,
  storeLockPath,
  storeRoot,
  withLock,
} from "./podstore.mjs";
import { pointedContainer, reapContainers } from "./pointer.mjs";
import { keepBase, markPending, markReader } from "./reader.mjs";
import { errorReason } from "./reason.mjs";
import { openBackend, readJson } from "./store.mjs";
import { pausePoint } from "./testhooks.mjs";

export const EXIT = {
  ready: 0,
  error: 2,
  "base-missing": 3,
  "disk-low": 4,
  "check-failed": 5,
  unlisted: 10,
};
const RESERVE = 4 * 1024 ** 3;

// Bounds that keep a cold prepare within R16's 5 minutes (300 s from the start of the pod step). The base of HEAD, the
// case R16 names, is tried first and needs no fetch; an older candidate's commit may need one.
// - FETCH_TIMEOUT_MS: one `git fetch` of one commit. A fetch of one commit from GitHub takes a few seconds; 20 s cuts a
//   hung connection.
// - FETCH_BUDGET_MS: all fetches of one prepare together. Past 40 s, a candidate whose commit the checkout lacks is
//   refused as commit-missing, with no fetch.
// - LOCK_WAIT_S: the wait for the repository's store lock, which another prepare in this pod holds while it downloads
//   and installs its base. 120 s; the store's copy, the sync and the reads of the lists, the metadata server and the
//   indexes take the rest of the 300 s.
// CODEGRAPH_BASES_FETCH_TIMEOUT_MS, CODEGRAPH_BASES_FETCH_BUDGET_MS and CODEGRAPH_BASES_LOCK_WAIT_S replace them (tests).
const FETCH_TIMEOUT_MS = 20_000;
const FETCH_BUDGET_MS = 40_000;
const LOCK_WAIT_S = 120;

function bound(value, fallback) {
  const n = Number(value);
  return value !== undefined && value !== "" && Number.isFinite(n) && n > 0 ? n : fallback;
}

// CodeGraph 1.6.4's .gitignore for its directory (directory.js GITIGNORE_CONTENT).
export const GITIGNORE = `# CodeGraph data files — local to each machine, not for committing.
# Ignore everything in .codegraph/ except this file itself, so transient
# files (the database, daemon.pid, sockets, logs) never show up in git.
*
!.gitignore
`;

class Outcome extends Error {
  constructor(state, fields = {}) {
    super(state);
    this.state = state;
    this.fields = fields;
  }
}

function timer() {
  const times = {};
  const start = Date.now();
  return {
    times,
    async step(name, fn) {
      const t = Date.now();
      try {
        return await fn();
      } finally {
        times[name] = (times[name] ?? 0) + (Date.now() - t);
      }
    },
    total() {
      times.total = Date.now() - start;
      return times;
    },
  };
}

const LIST_TIMEOUT_MS = 5000;
// The wait for the store's list lock. The holder only reads and renames one small file.
const LIST_LOCK_WAIT_S = 10;

const validList = (list) =>
  Boolean(list) && Number.isSafeInteger(list.revision) && Array.isArray(list.sources);

// v1/sources.json of bucket within timeoutMs: the list, or null when it is missing, unreadable, late or malformed. A
// late read is aborted, with its storage request.
async function readList(backend, bucket, timeoutMs) {
  try {
    const got = await withDeadline(
      (signal) => readJson(backend, bucket, SOURCES_NAME, { signal }),
      timeoutMs
    );
    return validList(got?.value) ? got.value : null;
  } catch {
    return null;
  }
}

function readHeld(root) {
  try {
    const list = JSON.parse(fs.readFileSync(path.join(root, "sources.json"), "utf8"));
    return validList(list) ? list : null;
  } catch {
    return null;
  }
}

// Writes list as the held copy <root>/sources.json only when the held copy has a lower revision (or there is none),
// comparing and writing under the store's list lock, so a reader that fetched an older revision never puts it back over
// a newer one that another reader wrote meanwhile. Returns the held list after.
async function holdList(root, list) {
  try {
    fs.mkdirSync(root, { recursive: true });
    return await withLock(
      path.join(root, "sources.json.lock"),
      async () => {
        const held = readHeld(root);
        if (held && held.revision >= list.revision) return held;
        const file = path.join(root, "sources.json");
        const tmp = `${file}.${process.pid}.${crypto.randomBytes(4).toString("hex")}.tmp`;
        fs.writeFileSync(tmp, JSON.stringify(list));
        fsyncPath(tmp);
        fs.renameSync(tmp, file);
        return list;
      },
      { waitSeconds: LIST_LOCK_WAIT_S }
    );
  } catch {
    return readHeld(root);
  }
}

// The repository list and where it came from: the newest by revision of the bucket's v1/sources.json (the regional
// bucket's, else the other's, each read within timeoutMs), the held copy and the baked copy; a tie goes to the bucket,
// then the held copy. A newer bucket list becomes the held copy (holdList). Never Dispatch or the scheduler (R15).
async function listFrom({ backend, order, config, root, timeoutMs = LIST_TIMEOUT_MS, env }) {
  let fetched = null;
  for (const { bucket } of order) {
    fetched = await readList(backend, bucket, timeoutMs);
    if (fetched) break;
  }
  await pausePoint("refresh-fetched", env);
  const held = fetched ? await holdList(root, fetched) : readHeld(root);
  let best = { sources: config.sources, from: "baked" };
  for (const [from, list] of [
    ["held", held],
    ["bucket", fetched],
  ])
    if (validList(list) && list.revision >= best.sources.revision) best = { sources: list, from };
  return best;
}

// The list prepare classifies with (listFrom's).
export async function readSources(options) {
  return (await listFrom(options)).sources;
}

// The list before a full build of a checkout that the held or baked list does not name (R10): { sources, from }, from
// "bucket", "held" or "baked", as listFrom reads it from the pod region's bucket pair within timeoutMs per bucket.
export async function refreshSources(env = process.env, { timeoutMs = LIST_TIMEOUT_MS } = {}) {
  const config = loadConfig(env);
  const backend = openBackend(env.CODEGRAPH_BASES_BACKEND || "gcs", env);
  const order = bucketOrder(config.buckets, await metadataRegion(env));
  return listFrom({ backend, order, config, root: storeRoot(env), timeoutMs, env });
}

// The list without a bucket read: the baked copy or the one this pod read before, whichever is newer.
export function localSources(env, config) {
  try {
    return newestSources(
      config.sources,
      JSON.parse(fs.readFileSync(path.join(storeRoot(env), "sources.json"), "utf8"))
    );
  } catch {
    return config.sources;
  }
}

function git(root, args, options = {}) {
  return spawnSync("git", ["-C", root, ...args], {
    encoding: "utf8",
    stdio: ["ignore", "pipe", "ignore"],
    timeout: 120_000,
    ...options,
  });
}

// A fetcher of base commits for the checkout at root: fetch(commit) is whether the checkout holds commit, after at most
// one `git fetch` from origin within the per-fetch bound and what is left of the budget. A commit that one fetch did not
// bring is not fetched again in this prepare (isAncestor and tries both ask for it).
function fetcher(root, env) {
  const timeout = bound(env.CODEGRAPH_BASES_FETCH_TIMEOUT_MS, FETCH_TIMEOUT_MS);
  let left = bound(env.CODEGRAPH_BASES_FETCH_BUDGET_MS, FETCH_BUDGET_MS);
  const failed = new Set();
  return (commit) => {
    if (hasCommit(root, commit)) return true;
    if (failed.has(commit) || left <= 0) return false;
    const started = Date.now();
    // No pipes: a child of git that outlives a killed fetch then holds none of ours open.
    spawnSync(
      "git",
      ["-C", root, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", commit],
      { stdio: "ignore", timeout: Math.min(timeout, left), killSignal: "SIGKILL" }
    );
    left -= Date.now() - started;
    if (hasCommit(root, commit)) return true;
    failed.add(commit);
    return false;
  };
}

// Whether commit is an ancestor of HEAD, fetching it when the checkout lacks it.
function isAncestor(root, commit, fetch) {
  const result = git(root, ["merge-base", "--is-ancestor", commit, "HEAD"]);
  if (result.status === 0) return true;
  if (result.status === 1 || !fetch(commit)) return false;
  return git(root, ["merge-base", "--is-ancestor", commit, "HEAD"]).status === 0;
}

// The order to try candidates (newest first): those whose commit is HEAD, with no ancestry test and no fetch; then
// each whose commit is an ancestor of HEAD, tested only when the ones before it have failed; then the others.
function* tryOrder(list, head, root, fetch) {
  yield* list.filter((c) => c.entry.commit === head);
  const others = [];
  for (const c of list) {
    if (c.entry.commit === head) continue;
    if (isAncestor(root, c.entry.commit, fetch)) yield c;
    else others.push(c);
  }
  yield* others;
}

// Each candidate to try, one per generation and source, in tryOrder and then source order: { generation, commit, kind
// ("store" or "bucket"), bucket, region, entry, base (the store's, for kind store) }. A generation whose commit the
// checkout lacks after a fetch is refused once, as commit-missing, and yields none.
function* tries(list, head, root, fetch, refused) {
  for (const g of tryOrder(list, head, root, fetch)) {
    if (!fetch(g.entry.commit)) {
      refused.push({ generation: g.generation, reason: "commit-missing" });
      continue;
    }
    for (const source of g.sources)
      yield { generation: g.generation, commit: g.entry.commit, ...source };
  }
}

function hasCommit(root, commit) {
  return git(root, ["cat-file", "-e", `${commit}^{commit}`]).status === 0;
}

async function decompress(source, dest) {
  if (typeof zlib.createZstdDecompress === "function") {
    await pipeline(
      fs.createReadStream(source),
      zlib.createZstdDecompress(),
      fs.createWriteStream(dest, { mode: 0o600 })
    );
  } else {
    execFileSync("zstd", ["-q", "-d", "-f", source, "-o", dest], { stdio: "ignore" });
  }
}

function fsyncPath(target) {
  const fd = fs.openSync(target, "r");
  try {
    fs.fsyncSync(fd);
  } finally {
    fs.closeSync(fd);
  }
}

// s2's matchManifest: the manifest names the entry's repository, generation, commit, tree and parent, and its engine
// hashes to the chain's.
function manifestMatches(manifest, repo, engineHash, entry) {
  return (
    manifest.repo === repo &&
    manifest.repositoryId === entry.repositoryId &&
    manifest.generation === entry.generation &&
    manifest.commit === entry.commit &&
    manifest.tree === entry.tree &&
    (manifest.parent ?? null) === (entry.parent ?? null) &&
    manifestEngineHash(manifest.engine) === engineHash
  );
}

// One object generation into dest; a failure to read it (the object is missing, the read fails) is a refusal of this
// candidate in this bucket, so prepare goes on to the other bucket and the next candidate.
async function fetchObject(backend, bucket, name, generation, dest) {
  try {
    return await backend.download(bucket, name, generation, dest);
  } catch (error) {
    const missing = error?.code === "ENOENT" || error?.status === 404;
    throw new Outcome("refused", { reason: missing ? "object-missing" : "download-error" });
  }
}

// Downloads and verifies one base into the store; the verified directory, or throws a refusal reason.
async function download({ backend, bucket, repo, engineHash, entry, repoDir }) {
  const bases = basesDir(repoDir);
  fs.mkdirSync(bases, { recursive: true });
  const staging = path.join(bases, `.staging-${entry.generation}-${process.pid}`);
  removeTree(staging);
  fs.mkdirSync(staging, { recursive: true });
  try {
    const names = objectNames(repo, entry.repositoryId, engineHash, entry.generation);
    if (entry.manifest.object !== names.manifest || entry.database.object !== names.database)
      throw new Outcome("refused", { reason: "object-name" });
    const manifestFile = path.join(staging, "manifest.json");
    const m = await fetchObject(
      backend,
      bucket,
      names.manifest,
      entry.manifest.objectGeneration,
      manifestFile
    );
    if (m.size !== entry.manifest.size || m.sha256 !== entry.manifest.sha256)
      throw new Outcome("refused", { reason: "manifest-digest" });
    let manifest;
    try {
      manifest = JSON.parse(fs.readFileSync(manifestFile, "utf8"));
    } catch {
      throw new Outcome("refused", { reason: "manifest-json" });
    }
    if (!manifestMatches(manifest, repo, engineHash, entry))
      throw new Outcome("refused", { reason: "manifest-identity" });
    const compressed = path.join(staging, "codegraph.db.zst");
    const d = await fetchObject(
      backend,
      bucket,
      names.database,
      entry.database.objectGeneration,
      compressed
    );
    if (d.size !== entry.database.size || d.sha256 !== entry.database.sha256)
      throw new Outcome("refused", { reason: "compressed-digest" });
    await pausePoint("download-staging-partial");
    const db = path.join(staging, "codegraph.db");
    try {
      await decompress(compressed, db);
    } catch {
      throw new Outcome("refused", { reason: "decompress" });
    }
    fs.rmSync(compressed);
    const raw = digestFile(db);
    if (raw.size !== entry.raw.size || raw.sha256 !== entry.raw.sha256)
      throw new Outcome("refused", { reason: "raw-digest" });
    fs.chmodSync(db, 0o400);
    fs.writeFileSync(
      path.join(staging, "entry.json"),
      JSON.stringify({ entry, bucket, identity: { ...fileIdentity(db), sha256: raw.sha256 } })
    );
    for (const name of ["codegraph.db", "manifest.json", "entry.json"])
      fsyncPath(path.join(staging, name));
    fsyncPath(staging);
    const final = path.join(bases, entry.generation);
    const finalDb = path.join(final, "codegraph.db");
    if (fs.existsSync(finalDb)) {
      // The store holds this generation already, verified from a source that is not this candidate's (its record names
      // the other bucket, which is down). Shared-page checkouts read that database by its path (base_ref "path") and
      // hard links share its inode, so it is never removed here: a database with this raw size and digest is the same
      // base, and only its records change, the record last; any other database stays and the candidate is refused.
      let record = null;
      try {
        record = JSON.parse(fs.readFileSync(path.join(final, "entry.json"), "utf8"));
      } catch {}
      const held = record?.entry?.raw;
      if (
        held?.size !== entry.raw.size ||
        held?.sha256 !== entry.raw.sha256 ||
        fs.statSync(finalDb).size !== entry.raw.size
      )
        throw new Outcome("refused", { reason: "generation-conflict" });
      // The new record keeps the stored database's identity only while the database is still that file; else the next
      // shared-page install hashes it again (identityMatches).
      fs.writeFileSync(
        path.join(staging, "entry.json"),
        JSON.stringify({
          entry,
          bucket,
          ...(identityMatches(finalDb, record?.identity) ? { identity: record.identity } : {}),
        })
      );
      fsyncPath(path.join(staging, "entry.json"));
      await pausePoint("before-install-rename");
      for (const name of ["manifest.json", "entry.json"]) {
        fs.renameSync(path.join(staging, name), path.join(final, name));
        fsyncPath(final);
      }
      removeTree(staging);
      fsyncPath(bases);
      return { dir: final, db: finalDb };
    }
    removeTree(final);
    await pausePoint("before-install-rename");
    fs.renameSync(staging, final);
    await pausePoint("after-install-rename");
    fsyncPath(bases);
    return { dir: final, db: finalDb };
  } catch (error) {
    removeTree(staging);
    throw error;
  }
}

// The fields of an entry's integrity record (R14): each object's name, object generation, size and SHA-256, and the raw
// database's size and SHA-256.
const INTEGRITY = [
  ["manifest", "object"],
  ["manifest", "objectGeneration"],
  ["manifest", "size"],
  ["manifest", "sha256"],
  ["database", "object"],
  ["database", "objectGeneration"],
  ["database", "size"],
  ["database", "sha256"],
  ["raw", "size"],
  ["raw", "sha256"],
];

// Whether the store's base may stand for entry of bucket (R14): the store's record of it, written when its download
// passed the digest checks, names that bucket and the entry's whole integrity record, and its database still has the
// raw size. Else prepare downloads the entry and checks it again. The raw database's SHA-256 is checked when install
// copies it, under the base's hold: a copy whose bytes changed at the same size is refused there.
function storedMatches(base, entry, bucket) {
  const record = base.entry ?? {};
  if (base.bucket !== bucket) return false;
  for (const [part, field] of INTEGRITY) {
    const want = entry?.[part]?.[field];
    if (want === undefined || record[part]?.[field] !== want) return false;
  }
  try {
    return fs.statSync(base.db).size === entry.raw.size;
  } catch {
    return false;
  }
}

// The candidates newest first, one per generation, each with its sources in the order to try them: the store's base
// when its record matches the generation's entry in the bucket that the record names (tried as that bucket's source),
// then the generation's entry in each bucket that lists it, regional first. An object failure in one source moves on to
// the next. A generation that a readable index withdraws is no candidate. tryOrder puts them in the order to try.
async function candidates({ backend, order, repo, repositoryId, engineHash, repoDir }) {
  const name = indexName(repo, repositoryId, engineHash);
  const indexes = [];
  for (const o of order) {
    try {
      const got = await readJson(backend, o.bucket, name);
      if (got) indexes.push({ ...o, index: got.value });
    } catch {}
  }
  const withdrawn = (generation) =>
    indexes.some(
      ({ index }) =>
        (index.withdrawn ?? []).includes(generation) ||
        (index.entries ?? []).some((e) => e.generation === generation && e.withdrawn)
    );
  const byGeneration = new Map();
  for (const { bucket, region, index } of indexes)
    for (const entry of usableEntries(index)) {
      if (withdrawn(entry.generation)) continue;
      let c = byGeneration.get(entry.generation);
      if (!c) {
        c = { generation: entry.generation, entry, sources: [] };
        byGeneration.set(entry.generation, c);
      }
      c.sources.push({ kind: "bucket", bucket, region, entry });
    }
  for (const base of storedBases(repoDir)) {
    if (withdrawn(base.generation) || base.entry?.withdrawn) continue;
    const c = byGeneration.get(base.generation);
    if (c) {
      const own = c.sources.find((s) => s.bucket === base.bucket);
      if (own && storedMatches(base, own.entry, own.bucket))
        c.sources.unshift({ ...own, kind: "store", base });
    } else if (storedMatches(base, base.entry, base.bucket))
      byGeneration.set(base.generation, {
        generation: base.generation,
        entry: base.entry,
        sources: [{ kind: "store", base, bucket: base.bucket, region: null, entry: base.entry }],
      });
  }
  return [...byGeneration.values()].sort(
    (a, b) =>
      (b.entry.runSequence ?? 0) - (a.entry.runSequence ?? 0) ||
      Date.parse(b.entry.created) - Date.parse(a.entry.created)
  );
}

function acquireWriteHolder(indexDir) {
  const pidPath = path.join(indexDir, "rebuild.pid");
  const info = `${JSON.stringify({ pid: process.pid, mode: "rebuild", startedAt: Date.now(), ready: false })}\n`;
  for (let attempt = 0; attempt < 2; attempt++) {
    try {
      fs.writeFileSync(pidPath, info, { flag: "wx", mode: 0o600 });
      return () => {
        try {
          if (JSON.parse(fs.readFileSync(pidPath, "utf8")).pid === process.pid)
            fs.unlinkSync(pidPath);
        } catch {}
      };
    } catch (error) {
      if (error.code !== "EEXIST") throw error;
      let holder = null;
      try {
        holder = JSON.parse(fs.readFileSync(pidPath, "utf8")).pid;
      } catch {}
      let alive = false;
      try {
        if (holder) process.kill(holder, 0);
        alive = Boolean(holder);
      } catch (e) {
        alive = e.code === "EPERM";
      }
      if (alive) throw new Outcome("error", { reason: "another process rebuilds this index" });
      fs.rmSync(pidPath, { force: true });
    }
  }
  throw new Outcome("error", { reason: "cannot take rebuild.pid" });
}

function parseSync(stdout) {
  // biome-ignore lint/suspicious/noControlCharactersInRegex: strips the ANSI color codes (ESC [ ... m) that sync prints
  const clean = stdout.replace(/\x1b\[[0-9;]*m/g, "");
  const count = (label) => {
    const m = clean.match(new RegExp(`${label}: ([0-9,]+)`));
    return m ? Number(m[1].replace(/,/g, "")) : 0;
  };
  return { added: count("Added"), modified: count("Modified"), removed: count("Removed") };
}

// The files of the index directory that belong to its database: stock CodeGraph's write-ahead log and its index (db/
// index.js WAL_SIDECAR_SUFFIXES) and a rollback journal. Left beside a new database, SQLite would read them as its own.
// The lock file a staging directory's prepare holds while it fills and publishes it (staged).
const STAGING_OWNER = ".owner.lock";

const SIDECARS = ["-wal", "-shm", "-journal"];

// The sidecars that can hold what the database file does not: a write-ahead log and a rollback journal.
const LOGS = ["-wal", "-journal"];

// Folds the logs of the database at file into it: when it exists and has a write-ahead log or a rollback journal,
// opens it, reads it (which rolls a hot journal back) and checkpoints its write-ahead log into it (TRUNCATE), then
// requires both logs to be absent or empty. So no committed row is only in a file that publication sets aside. Throws
// an Outcome error with reason when the database does not open or a log stays. It opens the database through the
// layer (openDatabase): a pointer needs it, and plain SQLite would apply a container's log over its header.
function foldLog(file, reason, env) {
  if (!fs.existsSync(file) || !LOGS.some((suffix) => fs.existsSync(`${file}${suffix}`))) return;
  try {
    const handle = openDatabase(file, {}, env);
    try {
      handle.prepare("SELECT count(*) FROM sqlite_master").get();
      handle.exec("PRAGMA wal_checkpoint(TRUNCATE)");
    } finally {
      handle.close();
    }
  } catch {
    throw new Outcome("error", { reason });
  }
  for (const suffix of LOGS) {
    const log = `${file}${suffix}`;
    if (fs.existsSync(log) && fs.statSync(log).size > 0) throw new Outcome("error", { reason });
  }
}

// The receipt's name in the index directory.
const RECEIPT = "base-receipt.json";

// The identity of the database file at file that a receipt names: its device and inode numbers, as decimal strings
// (exact past 2^53). A rename keeps both, so the staged database's identity is the published database's.
function databaseId(file) {
  const stat = fs.lstatSync(file, { bigint: true });
  return { dev: String(stat.dev), ino: String(stat.ino) };
}

// The receipt of the index in indexDir: the record in its base-receipt.json that names the device and inode of
// indexDir's codegraph.db, without its previous field; else null. The file holds the receipt and, until the receipt's
// publication commits, the receipt it replaces (previous, one level): between the receipt's rename and the database's,
// the database in place is still the one that previous names. So the committed database's receipt is read, and no
// receipt of another database: not that of a publication that stopped before its commit (it names the staged
// database), nor one of a database that a new file replaced since, as a CodeGraph rebuild does (a new inode; a reused
// inode number aside). Read the receipt through this, never from the file alone.
export function receiptFor(indexDir) {
  try {
    const file = JSON.parse(fs.readFileSync(path.join(indexDir, RECEIPT), "utf8"));
    const live = databaseId(path.join(indexDir, "codegraph.db"));
    const names = (record) =>
      record?.database?.dev === live.dev && record.database.ino === live.ino;
    const record = names(file) ? file : names(file?.previous) ? file.previous : null;
    if (record === null) return null;
    const { previous: _, ...receipt } = record;
    return receipt;
  } catch {
    return null;
  }
}

// Puts the staged index into the index directory with receipt and leaves the directory's other files as they are (the
// .gitignore, the write holder, a daemon's files, a user's files): it folds the logs of the staged database into it
// (foldLog), checks that the receipt can take its path (no directory holds it), folds the logs of the database in
// place into it, so setting its sidecars aside loses none of its rows, writes the receipt with the staged database's
// identity (databaseId) and, as previous, the receipt of the database in place (receiptFor), renames the receipt into
// place, sets the old database's sidecars aside, and renames the database into place (one atomic rename over the old
// one). That last rename is the one commit point: before it, receiptFor reads the old database's receipt (the one in
// place, or previous in the new one); after it, the new database's. It then writes the receipt again without
// previous, so the file names no database but the one in place. So wherever a kill stops publication, receiptFor
// gives the receipt of the database in place or null, never a receipt of another base, and the database in place
// holds all its committed rows. When a rename fails, the old receipt (which a hard link in the staging directory
// keeps until then) and the old database's sidecars go back. The index directory and the write holder in it stay at
// their paths throughout. A shared-page index (cow.mjs) is a pointer that names its container: the container, with
// its SQLite files and .base link, moves in first under its own names, so the pointer in place always names a container
// that is there. After the commit, the containers that the new codegraph.db does not name are removed as the layer
// removes them, except one that a handle still reads, and their reader records go. A shared-page index that names its
// base by path gets its base-reader file (reader.mjs) before its pointer moves in.
async function publishIndex(staging, indexDir, receipt, env) {
  const db = path.join(staging, "codegraph.db");
  foldLog(db, "the staged database's log did not fold into it", env);
  const target = path.join(indexDir, "codegraph.db");
  const placed = path.join(indexDir, RECEIPT);
  let occupied = false;
  try {
    occupied = fs.lstatSync(placed).isDirectory();
  } catch {}
  if (occupied) throw new Outcome("error", { reason: "a directory holds the receipt's path" });
  foldLog(target, "the index in place did not fold its log into it", env);
  const staged = path.join(staging, RECEIPT);
  const record = { ...receipt, database: databaseId(db) };
  const prior = receiptFor(indexDir);
  fs.writeFileSync(staged, `${JSON.stringify(prior ? { ...record, previous: prior } : record)}\n`);
  fsyncPath(staged);
  await pausePoint("publish", env);
  // The pointer's rename is the commit and the last step that can fail: until it, the replaced index's pointer stays in
  // place and names its container, and no rollback puts a pointer back. That container's record is rewritten at this
  // path first, under its repository's store lock (reader.mjs keepBase; PagesLead's rule A): in a checkout that moved
  // with no read since, the record still names the old path and keeps the base only for the grace period, and gc may
  // run before the commit (PRCReview at 5ac387ad and 015d7508). The lock to take first is that of the receipt in place;
  // where there is none, a read of the replaced container's header outside any lock only chooses it, and the header is
  // read again under it. When the replaced index's repository is not the new one's (the checkout's origin changed), the
  // publish holds both repositories' store locks, in keepBase's one global order (PagesLead, PRCReview at b94886c7).
  // keepBase returns the base from the container's header, since reapContainers may remove the container after the
  // commit. When it fails (an I/O error, a lock timeout, a container whose base is gone and that the layer therefore
  // refuses), the records stay as they were and the publish goes on, since it replaces that index: the base-reader file
  // then names no path (markPending), so a kill before the commit leaves the launcher a refresh to run on its next read
  // (rule B).
  const root = storeRoot(env);
  let replaced = null;
  let pending = false;
  try {
    replaced = await keepBase(target, env, {
      lock: prior && { root, repo: prior.repo, repositoryId: prior.repositoryId },
      also: { root, repo: receipt.repo, repositoryId: receipt.repositoryId },
    });
  } catch {
    pending = true;
  }
  // A path-mode index gets its base-reader file before its pointer moves in, and after the replaced record was written,
  // so every kill after the pointer's rename leaves the launcher the file that starts the refresh after a move
  // (PRCReview at 7225c75f). A kill before it, or a rollback, leaves the file beside the index in place, whose record
  // names this path.
  if (pending) markPending(indexDir);
  else if (pathMode(receipt)) markReader(indexDir, true);
  // A container moved in before a failed rename stays unnamed; the next publish removes it (reapContainers).
  for (const name of fs.readdirSync(staging))
    if (name.startsWith("codegraph.db.cgcow-"))
      fs.renameSync(path.join(staging, name), path.join(indexDir, name));
  const oldReceipt = path.join(staging, `${RECEIPT}.old`);
  const old = path.join(staging, "codegraph.db.old");
  let kept = false;
  let renamed = false;
  const aside = [];
  try {
    try {
      fs.linkSync(placed, oldReceipt);
      kept = true;
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
    }
    fs.renameSync(staged, placed);
    renamed = true;
    await pausePoint("between-renames", env);
    for (const suffix of SIDECARS) {
      try {
        fs.renameSync(`${target}${suffix}`, `${old}${suffix}`);
        aside.push(suffix);
      } catch (error) {
        if (error.code !== "ENOENT") throw error;
      }
    }
    await pausePoint("sidecars-aside", env);
    fs.renameSync(db, target);
  } catch (error) {
    for (const suffix of aside) fs.renameSync(`${old}${suffix}`, `${target}${suffix}`);
    if (renamed && kept) fs.renameSync(oldReceipt, placed);
    else if (renamed) fs.rmSync(placed, { force: true });
    throw error;
  }
  await pausePoint("database-renamed", env);
  // Committed, and durable once the directory is synced. Then the receipt again without previous, which names a
  // database no longer in place. That rewrite is best effort: where it fails, the publication stands, and receiptFor
  // reads the receipt itself first, which names the database in place (review pass 4).
  fsyncPath(indexDir);
  if (prior) {
    try {
      fs.writeFileSync(staged, `${JSON.stringify(record)}\n`);
      fsyncPath(staged);
      fs.renameSync(staged, placed);
      fsyncPath(indexDir);
    } catch {}
  }
  // After the commit, each step is best effort: one that fails leaves what it would remove (a container, a record that
  // keeps a base longer, a base-reader file that starts one refresh after a move), and never acts on a read that failed.
  try {
    reapContainers(indexDir);
    const current = pointedContainer(target);
    forgetReadersIn(
      storeRoot(env),
      receipt.repo,
      receipt.repositoryId,
      indexDir,
      current && path.join(indexDir, current)
    );
  } catch {}
  // The replaced container's record, in the repository its header names: after a publish for another repository (the
  // checkout's origin changed), forgetReadersIn does not see it.
  try {
    if (replaced) forgetReader(replaced.repoDir, replaced.container);
    markReader(indexDir, pathMode(receipt));
  } catch {}
}

// Runs stock sync on the staged index directory name (CODEGRAPH_DIR), with the shared-page layer preloaded where it is
// installed: { status, counts }.
async function stockSync({ env, t, root, name }) {
  const sync = await t.step("sync", () =>
    spawnSync(codegraphCli(env), ["sync", root], {
      cwd: root,
      env: { ...cowChildEnv(env), CODEGRAPH_DIR: name },
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
      maxBuffer: 64 << 20,
    })
  );
  return { status: sync.status ?? sync.signal, counts: parseSync(sync.stdout || "") };
}

// Fills a new staging index directory beside the index directory (a name of one component under .codegraph-, which
// CodeGraph's scan skips) with fill(staging, name); when fill returns a receipt, writes it there and publishes the index
// into the index directory (publishIndex). So the index directory holds no index or a ready one, never a base that sync
// has not finished (review H5). The staging directory never outlives the call, and its owner lock (STAGING_OWNER, a
// file in it) is held for all of it: the directory is made under a name ending ".init", which no cleanup reads, its
// lock is taken, then it is renamed, so another prepare's cleanup (install) finds it only while the lock is held
// (PRCReview at 23523518). The lock is a file, not the directory: the layer locks the index directory it attaches in.
// A prepare killed before the rename leaves the .init directory, which count-full-builds does not read.
async function staged(indexDir, env, fill) {
  const name = `.codegraph-staging-${crypto.randomBytes(8).toString("hex")}`;
  const staging = path.join(path.dirname(indexDir), name);
  const init = `${staging}.init`;
  let owner = null;
  try {
    fs.mkdirSync(init, { mode: 0o755 });
    // The .gitignore first: Git then lists no file of the directory but it.
    fs.writeFileSync(path.join(init, ".gitignore"), GITIGNORE);
    owner = await lockFile(path.join(init, STAGING_OWNER), { waitSeconds: 10 });
    if (!owner) throw new Outcome("error", { reason: "cannot lock the staging directory" });
    fs.renameSync(init, staging);
    const result = await fill(staging, name);
    if (result.receipt) {
      await publishIndex(staging, indexDir, result.receipt, env);
      await pausePoint("published", env);
    }
    return result;
  } finally {
    fs.rmSync(init, { recursive: true, force: true });
    fs.rmSync(staging, { recursive: true, force: true });
    await owner?.release();
  }
}

// The identity of a verified database file: device, inode, size and modification time in nanoseconds, as decimal
// strings. Its ctime is left out, since a hard link (link mode) changes it.
function fileIdentity(file) {
  const s = fs.lstatSync(file, { bigint: true });
  return {
    dev: String(s.dev),
    ino: String(s.ino),
    size: String(s.size),
    mtimeNs: String(s.mtimeNs),
  };
}

// The identity that the store's record of the base in dir holds, or null.
function storedIdentity(dir) {
  try {
    return JSON.parse(fs.readFileSync(path.join(dir, "entry.json"), "utf8")).identity ?? null;
  } catch {
    return null;
  }
}

// Whether file is still the file whose identity the store recorded when its download verified its raw digest, and that
// digest is sha256 (when given): a record whose digest changed since stands for no verified bytes.
function identityMatches(file, identity, sha256 = identity?.sha256) {
  if (!identity || identity.sha256 !== sha256) return false;
  try {
    const now = fileIdentity(file);
    return ["dev", "ino", "size", "mtimeNs"].every((k) => now[k] === identity[k]);
  } catch {
    return false;
  }
}

// Whether a receipt is of a shared-page index that names its base by the store's path, which a reader record keeps.
function pathMode(receipt) {
  return receipt?.mode === "cow" && receipt.baseRef === "path";
}

// Refuses a stored base whose bytes are not the candidate's raw database (raw-digest) and deletes it, unless a
// path-mode checkout still reads it by its reader record: that index keeps working, and gc deletes the base once no
// record reads it (PRCReview at 7225c75f).
async function refuseRawDigest(storeLock, repoDir, generation) {
  await removeUnreadBase(storeLock, repoDir, generation);
  throw new Outcome("refused", { reason: "raw-digest" });
}

// Whether file has raw's size and SHA-256 (R14), read in chunks.
function rawMatches(file, raw) {
  if (fs.statSync(file).size !== raw.size) return false;
  const fd = fs.openSync(file, "r");
  const hash = crypto.createHash("sha256");
  const buffer = Buffer.allocUnsafe(8 << 20);
  try {
    for (;;) {
      const n = fs.readSync(fd, buffer, 0, buffer.length, null);
      if (n === 0) break;
      hash.update(buffer.subarray(0, n));
    }
  } finally {
    fs.closeSync(fd);
  }
  return hash.digest("hex") === raw.sha256;
}

function checkCounts(check) {
  const {
    ok,
    scanned,
    rows,
    hashMismatches,
    missingRows,
    extraRows,
    duplicateRows,
    unreadable,
    integrityErrors,
  } = check;
  return {
    ok,
    scanned,
    rows,
    hashMismatches,
    missingRows,
    extraRows,
    duplicateRows,
    unreadable,
    integrityErrors,
  };
}

// Cow mode: the staged codegraph.db becomes a pointer to a container over the stored base (cgcow_attach), and
// alignStats and stock sync run through the layer. A container that names its base by the store path (the checkout and
// the store on two filesystems) gets a reader record, so gc keeps that base (podstore's isRead); a fallback deletes it.
// The content check is a gate (spec v41 R8): when it fails, the rows of the files it names get modified_at 0 and stock
// sync runs again; when the check fails again, { fallback, forced } sends prepare to the full copy with those files
// forced. Otherwise { receipt }.
async function cowInstall(
  { generation, where, raw, env, t, root, indexDir, repoDir, storeLock, d, finish },
  staging,
  name
) {
  const db = path.join(staging, "codegraph.db");
  let recorded = null;
  const fail = (reason, forced = new Set(), fields = {}) => {
    if (recorded) forgetReader(repoDir, recorded);
    return { fallback: { from: "cow", reason, forced: forced.size, ...fields }, forced };
  };
  let engine;
  let attached;
  let aligned;
  // R14 before the store's base serves the checkout: its download verified its raw digest and recorded the database
  // file's identity (fileIdentity) with that digest. While the file keeps that identity and the record that digest, it
  // is those bytes; otherwise it is read once for SHA-256, and a base whose bytes changed at the same size is refused
  // (raw-digest), as copyInstall refuses its copy. A same-size change with its mtime put back takes a deliberate
  // utimensat by a process of the store's owner, which can as well write the container's pages or the engine, so a hash
  // at attach would not stop it; every accidental write changes the mtime.
  if (
    !identityMatches(where.db, storedIdentity(where.dir), raw.sha256) &&
    !rawMatches(where.db, raw)
  )
    await refuseRawDigest(storeLock, repoDir, generation);
  try {
    engine = loadEngine(engineRoot(env), env);
    attached = await t.step("install", () => cowAttach(db, where.db, env));
  } catch {
    return fail("attach");
  }
  if (attached.base_ref === "path") {
    recorded = path.join(indexDir, attached.container);
    recordReader(repoDir, { generation, container: recorded });
  }
  // The files each content check names. The catch forces them too: after a check has named files, an exception (the
  // second check cannot open the database, say) must not send the full copy out without them, since alignStats would
  // then give their stale rows the files' current stats and sync would skip them.
  const named = new Set();
  const still = new Set();
  try {
    aligned = await t.step("install", () => alignStats({ db, root, differences: d }));
    const first = await stockSync({ env, t, root, name });
    if (first.status !== 0) return fail("sync");
    let check = await t.step("check", () => contentCheck({ db, root, engine, named }));
    const reindexed = named.size;
    if (!check.ok) {
      forceReindex(db, named);
      if ((await stockSync({ env, t, root, name })).status !== 0) return fail("sync", named);
      check = await t.step("check", () => contentCheck({ db, root, engine, named: still }));
      if (!check.ok)
        return fail("content-check", new Set([...named, ...still]), {
          contentCheck: checkCounts(check),
        });
    }
    return {
      receipt: finish({
        mode: "cow",
        baseRef: attached.base_ref,
        differences: d.size,
        hidden: aligned.hidden,
        aligned: aligned.aligned,
        parsed: first.counts.added + first.counts.modified,
        removed: first.counts.removed,
        reindexed,
        contentCheck: checkCounts(check),
      }),
    };
  } catch {
    return fail("error", new Set([...named, ...still]));
  }
}

// Copy mode, and the fallback from cow mode: the stored base is copied, aligned with the forced files' rows
// invalidated, and synced. After a fallback the receipt holds the content check of the copy; a copy that fails it is an
// error, never a ready index, since no later step re-indexes the files it names.
async function copyInstall(
  { generation, where, raw, env, t, root, repoDir, storeLock, d, forced, fallback, finish },
  staging,
  name
) {
  const db = path.join(staging, "codegraph.db");
  const aligned = await t.step("install", async () => {
    const copied = copyDigest(where.db, db);
    if (copied.size !== raw.size || copied.sha256 !== raw.sha256)
      await refuseRawDigest(storeLock, repoDir, generation);
    fs.chmodSync(db, 0o644);
    return alignStats({ db, root, differences: d, forced });
  });
  const sync = await stockSync({ env, t, root, name });
  if (sync.status !== 0) throw new Outcome("error", { reason: `stock sync exited ${sync.status}` });
  const fields = {
    mode: "copy",
    differences: d.size,
    hidden: aligned.hidden,
    aligned: aligned.aligned,
    parsed: sync.counts.added + sync.counts.modified,
    removed: sync.counts.removed,
  };
  if (fallback) {
    fields.fallback = fallback;
    const engine = loadEngine(engineRoot(env), env);
    fields.contentCheck = checkCounts(
      await t.step("check", () => contentCheck({ db, root, engine }))
    );
    if (!fields.contentCheck.ok)
      throw new Outcome("error", {
        reason: "content check failed after the full copy",
        fallback,
        contentCheck: fields.contentCheck,
      });
  }
  return { receipt: finish(fields) };
}

// Installs candidate c into the checkout, under the index's write holder: as shared pages where the layer is installed
// (cowInstall), else, or when cow mode falls back, as a copy (copyInstall); each in a staging directory published by
// staged. Returns the receipt that finish(fields) returns, or throws an Outcome.
async function install(args) {
  const { commit, env, t, root, indexDir } = args;
  const d = await t.step("differences", () => differences(root, commit));
  fs.mkdirSync(indexDir, { recursive: true });
  if (!fs.existsSync(path.join(indexDir, ".gitignore")))
    fs.writeFileSync(path.join(indexDir, ".gitignore"), GITIGNORE);
  const release = acquireWriteHolder(indexDir);
  try {
    // A prepare killed while it filled a staging directory (staged) leaves it beside the index directory, with its
    // shared-page container: no gc pass removes it, and count-full-builds reads it as an index. Only one whose owner
    // is gone goes: no process holds its owner lock (staged). A prepare of another index directory of this checkout
    // (another CODEGRAPH_DIR, another engine) holds its own (PRCReview at 23523518).
    const parent = path.dirname(indexDir);
    for (const entry of fs.readdirSync(parent))
      if (
        /^\.codegraph-staging-[0-9a-f]{16}$/.test(entry) &&
        !isHeld(path.join(parent, entry, STAGING_OWNER))
      )
        fs.rmSync(path.join(parent, entry), { recursive: true, force: true });
    let fallback = null;
    let forced = new Set();
    if (cowEnabled(env)) {
      const cow = await staged(indexDir, env, (staging, name) =>
        cowInstall({ ...args, d }, staging, name)
      );
      if (cow.receipt) return cow.receipt;
      ({ fallback, forced } = cow);
    }
    const copy = await staged(indexDir, env, (staging, name) =>
      copyInstall({ ...args, d, forced, fallback }, staging, name)
    );
    return copy.receipt;
  } finally {
    release();
  }
}

export async function prepare(dir, env = process.env) {
  const t = timer();
  const receipt = { state: "error" };
  try {
    const config = loadConfig(env);
    const root = storeRoot(env);
    const backend = openBackend(env.CODEGRAPH_BASES_BACKEND || "gcs", env);
    const region = await t.step("region", () => metadataRegion(env));
    const order = bucketOrder(config.buckets, region);
    const sources = await t.step("lists", () =>
      readSources({
        backend,
        order,
        config,
        root,
        timeoutMs: bound(env.CODEGRAPH_BASES_LIST_TIMEOUT_MS, LIST_TIMEOUT_MS),
        env,
      })
    );
    const where = await t.step("classify", () => classify(dir, sources, env));
    if (where.state !== "listed")
      return { ...receipt, state: "unlisted", repo: where.repo, timesMs: t.total() };
    const engine = readEngine(engineRoot(env), env);
    Object.assign(receipt, {
      repo: where.repo,
      repositoryId: where.repositoryId,
      engineHash: engine.hash,
    });
    const head = git(where.root, ["rev-parse", "HEAD"]).stdout?.trim() || null;
    receipt.head = head;
    ensureGcLoop(env);
    const repoDir = repositoryDir(root, engine.hash, where.repo, where.repositoryId);
    const refused = [];
    receipt.refused = refused;
    const lockWait = bound(env.CODEGRAPH_BASES_LOCK_WAIT_S, LOCK_WAIT_S);
    return await withLock(
      path.join(repoDir, ".lock"),
      async () => {
        const list = await t.step("select", () =>
          candidates({
            backend,
            order,
            repo: where.repo,
            repositoryId: where.repositoryId,
            engineHash: engine.hash,
            repoDir,
          })
        );
        if (list.length === 0) return { ...receipt, state: "base-missing", timesMs: t.total() };
        // The store's copies of the generations not yet tried: a download that does not fit the store limit gives way to
        // them (R19, H7). With none usable, a candidate skipped for the limit is downloaded above it.
        const tried = new Set();
        const skipped = [];
        const cachedLeft = () =>
          list
            .filter((g) => !tried.has(g.generation))
            .flatMap((g) => g.sources.filter((s) => s.kind === "store").map((s) => s.base));
        function* attempts() {
          yield* tries(list, head, where.root, fetcher(where.root, env), refused);
          for (const c of skipped.splice(0)) yield { ...c, aboveLimit: true };
        }
        let low = null;
        for (const c of attempts()) {
          const reserve = env.CODEGRAPH_BASES_RESERVE_BYTES
            ? Number(env.CODEGRAPH_BASES_RESERVE_BYTES)
            : RESERVE;
          tried.add(c.generation);
          let slot = null;
          try {
            // The store's claim: a held stored copy, or a download with its bytes reserved (R5, R7, R19).
            slot = await claimCandidate({
              root,
              repo: where.repo,
              repositoryId: where.repositoryId,
              engineHash: engine.hash,
              candidate: c,
              cached: c.aboveLimit ? [] : cachedLeft(),
              checkoutRoot: where.root,
              reserveBytes: reserve,
              env,
            });
            if (slot.state === "disk-low") {
              low ??= slot.needBytes;
              continue;
            }
            if (slot.state === "skip") {
              skipped.push(c);
              continue;
            }
            const stored =
              slot.state === "stored"
                ? slot.base
                : await t.step("download", () =>
                    download({
                      backend,
                      bucket: c.bucket,
                      repo: where.repo,
                      engineHash: engine.hash,
                      entry: c.entry,
                      repoDir,
                    })
                  );
            const names = objectNames(where.repo, where.repositoryId, engine.hash, c.generation);
            const ready = await install({
              commit: c.commit,
              generation: c.generation,
              where: stored,
              raw: c.entry.raw,
              env,
              t,
              root: where.root,
              indexDir: where.indexDir,
              repoDir,
              storeLock: storeLockPath(root, where.repo, where.repositoryId),
              finish: (fields) => {
                Object.assign(receipt, {
                  state: "ready",
                  source: slot.state === "stored" ? "store" : "bucket",
                  bucket: c.bucket,
                  region: c.region,
                  object: names.database,
                  objectGeneration: c.entry.database.objectGeneration,
                  compressedSha256: c.entry.database.sha256,
                  rawSha256: c.entry.raw.sha256,
                  rawSize: c.entry.raw.size,
                  generation: c.generation,
                  baseCommit: c.commit,
                  ...fields,
                });
                receipt.timesMs = t.total();
                return receipt;
              },
            });
            return ready;
          } catch (error) {
            if (!(error instanceof Outcome)) throw error;
            if (error.state !== "refused")
              return { ...receipt, state: error.state, ...error.fields, timesMs: t.total() };
            refused.push({
              generation: c.generation,
              source: c.kind,
              bucket: c.bucket,
              ...error.fields,
            });
          } finally {
            await slot?.release?.();
          }
        }
        if (low !== null)
          return { ...receipt, state: "disk-low", needBytes: low, timesMs: t.total() };
        return {
          ...receipt,
          state: "check-failed",
          reason: "no candidate passed its digest checks",
          timesMs: t.total(),
        };
      },
      { waitSeconds: lockWait }
    );
  } catch (error) {
    return {
      ...receipt,
      state: "error",
      reason: error instanceof Outcome ? error.fields.reason : errorReason(error),
      timesMs: t.total(),
    };
  }
}

export function stateLine(receipt) {
  const engine = receipt.engineHash ? receipt.engineHash.slice(0, 12) : "unknown";
  return `CodeGraph base: ${receipt.state} for ${receipt.repo ?? "this checkout"} (engine ${engine}); no local full build runs (INFRA-6812)`;
}
