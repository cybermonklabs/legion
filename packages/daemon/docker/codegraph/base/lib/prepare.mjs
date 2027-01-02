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
import { cowAttach, cowChildEnv, cowEnabled } from "./cow.mjs";
import { digestFile } from "./digest.mjs";
import { codegraphCli, engineRoot, loadEngine, readEngine } from "./engine.mjs";
import { metadataRegion } from "./gcs.mjs";
import {
  entryWithdrawn,
  manifestEngineHash,
  newestSources,
  objectNames,
  SOURCES_NAME,
  usableEntries,
} from "./model.mjs";
import { classify } from "./origin.mjs";
import {
  basesDir,
  freeBytes,
  recordReader,
  removeTree,
  repositoryDir,
  retainNewest,
  storedBases,
  storeRoot,
  withLock,
} from "./podstore.mjs";
import { openBackend, readJson } from "./store.mjs";

export const EXIT = {
  ready: 0,
  error: 2,
  "base-missing": 3,
  "disk-low": 4,
  "check-failed": 5,
  unlisted: 10,
};
const RESERVE = 4 * 1024 ** 3;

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

// The repository list: the newest by revision of the regional bucket's v1/sources.json (else the other's), the copy
// baked into the image and the one this pod read before (held in the store). Never Dispatch or the scheduler.
export async function readSources({ backend, order, config, root }) {
  const held = path.join(root, "sources.json");
  let best = config.sources;
  try {
    best = newestSources(best, JSON.parse(fs.readFileSync(held, "utf8")));
  } catch {}
  for (const { bucket } of order) {
    try {
      const got = await readJson(backend, bucket, SOURCES_NAME);
      if (!got) continue;
      const newer = newestSources(best, got.value);
      if (newer !== best) {
        best = newer;
        fs.mkdirSync(root, { recursive: true });
        fs.writeFileSync(`${held}.tmp`, JSON.stringify(best));
        fs.renameSync(`${held}.tmp`, held);
      }
      break;
    } catch {}
  }
  return best;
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

// Whether commit is an ancestor of HEAD, fetching it from origin once when the checkout lacks it.
function isAncestor(root, commit) {
  let result = git(root, ["merge-base", "--is-ancestor", commit, "HEAD"]);
  if (result.status === 0) return true;
  if (result.status === 1) return false;
  git(root, ["fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", commit]);
  result = git(root, ["merge-base", "--is-ancestor", commit, "HEAD"]);
  return result.status === 0;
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
    const m = await backend.download(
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
    const d = await backend.download(
      bucket,
      names.database,
      entry.database.objectGeneration,
      compressed
    );
    if (d.size !== entry.database.size || d.sha256 !== entry.database.sha256)
      throw new Outcome("refused", { reason: "compressed-digest" });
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
    fs.writeFileSync(path.join(staging, "entry.json"), JSON.stringify({ entry, bucket }));
    for (const name of ["codegraph.db", "manifest.json", "entry.json"])
      fsyncPath(path.join(staging, name));
    fsyncPath(staging);
    const final = path.join(bases, entry.generation);
    removeTree(final);
    fs.renameSync(staging, final);
    fsyncPath(bases);
    return { dir: final, db: path.join(final, "codegraph.db") };
  } catch (error) {
    removeTree(staging);
    throw error;
  }
}

// The candidates newest first: the usable entries of the first bucket (regional first) that has any, with the bases
// already in the store; those whose commit is an ancestor of HEAD before the others.
async function candidates({ backend, order, repo, repositoryId, engineHash, repoDir, root }) {
  const name = objectNames(
    repo,
    repositoryId,
    engineHash,
    "00000000-0000-4000-8000-000000000000"
  ).index;
  let fromBucket = [];
  let index = null;
  let bucket = null;
  let region = null;
  for (const o of order) {
    try {
      const got = await readJson(backend, o.bucket, name);
      if (!got) continue;
      const usable = usableEntries(got.value);
      if (usable.length === 0) continue;
      fromBucket = usable;
      index = got.value;
      bucket = o.bucket;
      region = o.region;
      break;
    } catch {}
  }
  const byGeneration = new Map();
  for (const entry of fromBucket)
    byGeneration.set(entry.generation, { entry, bucket, region, stored: null });
  for (const base of storedBases(repoDir)) {
    if (
      index &&
      (entryWithdrawn(index, base.entry) ||
        (index.entries ?? []).some((e) => e.generation === base.generation && e.withdrawn))
    )
      continue;
    const known = byGeneration.get(base.generation);
    if (known) known.stored = base;
    else
      byGeneration.set(base.generation, {
        entry: base.entry,
        bucket: base.bucket,
        region: null,
        stored: base,
      });
  }
  const all = [...byGeneration.values()].sort(
    (a, b) =>
      (b.entry.runSequence ?? 0) - (a.entry.runSequence ?? 0) ||
      Date.parse(b.entry.created) - Date.parse(a.entry.created)
  );
  const ancestors = [];
  const others = [];
  for (const c of all) (isAncestor(root, c.entry.commit) ? ancestors : others).push(c);
  return [...ancestors, ...others];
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

// Moves the staged index directory into place: the old index directory (a database without CodeGraph's schema, an empty
// directory, the write holder) goes aside first, as a directory rename cannot replace a directory that holds files.
function publishIndex(staging, indexDir) {
  const aside = path.join(
    path.dirname(indexDir),
    `.codegraph-replaced-${crypto.randomBytes(8).toString("hex")}`
  );
  let moved = false;
  try {
    fs.renameSync(indexDir, aside);
    moved = true;
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
  }
  try {
    fs.renameSync(staging, indexDir);
  } catch (error) {
    if (moved) fs.renameSync(aside, indexDir);
    throw error;
  }
  if (moved) fs.rmSync(aside, { recursive: true, force: true });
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
// CodeGraph's scan skips) with fill(staging, name); when fill returns a receipt, writes it there and renames the
// directory into place. So the index directory holds no index or a ready one, never a base that sync has not finished
// (review H5). The staging directory never outlives the call.
async function staged(indexDir, fill) {
  const name = `.codegraph-staging-${crypto.randomBytes(8).toString("hex")}`;
  const staging = path.join(path.dirname(indexDir), name);
  try {
    fs.mkdirSync(staging, { mode: 0o755 });
    // The .gitignore first: Git then lists no file of the directory but it.
    fs.writeFileSync(path.join(staging, ".gitignore"), GITIGNORE);
    const result = await fill(staging, name);
    if (result.receipt) {
      fs.writeFileSync(
        path.join(staging, "base-receipt.json"),
        `${JSON.stringify(result.receipt)}\n`
      );
      publishIndex(staging, indexDir);
    }
    return result;
  } finally {
    fs.rmSync(staging, { recursive: true, force: true });
  }
}

function checkCounts(check) {
  const { ok, scanned, rows, hashMismatches, missingRows, extraRows, duplicateRows, unreadable } = check;
  return { ok, scanned, rows, hashMismatches, missingRows, extraRows, duplicateRows, unreadable };
}

// Cow mode: the staged codegraph.db becomes a pointer to a container over the stored base (cgcow_attach), and
// alignStats and stock sync run through the layer. A container that names its base by the store path (the checkout and
// the store on two filesystems) gets a reader record, so retention keeps that base. The content check is a gate (spec
// v41 R8): when it fails, the rows of the files it names get modified_at 0 and stock sync runs again; when the check
// fails again, { fallback, forced } sends prepare to the full copy with those files forced. Otherwise { receipt }.
async function cowInstall({ c, where, env, t, root, indexDir, repoDir, d, finish }, staging, name) {
  const db = path.join(staging, "codegraph.db");
  const fail = (reason, forced = new Set()) => ({
    fallback: { from: "cow", reason, forced: forced.size },
    forced,
  });
  let engine;
  let attached;
  let aligned;
  try {
    engine = loadEngine(engineRoot(env), env);
    attached = await t.step("install", () => cowAttach(db, where.db, env));
  } catch {
    return fail("attach");
  }
  if (attached.base_ref === "path")
    recordReader(repoDir, {
      generation: c.entry.generation,
      container: path.join(indexDir, attached.container),
    });
  try {
    aligned = await t.step("install", () => alignStats({ db, root, differences: d }));
    const first = await stockSync({ env, t, root, name });
    if (first.status !== 0) return fail("sync");
    const named = new Set();
    let check = await t.step("check", () => contentCheck({ db, root, engine, named }));
    const reindexed = named.size;
    if (!check.ok) {
      forceReindex(db, named);
      if ((await stockSync({ env, t, root, name })).status !== 0) return fail("sync", named);
      const still = new Set();
      check = await t.step("check", () => contentCheck({ db, root, engine, named: still }));
      if (!check.ok) {
        const forced = new Set([...named, ...still]);
        return {
          fallback: {
            from: "cow",
            reason: "content-check",
            forced: forced.size,
            contentCheck: checkCounts(check),
          },
          forced,
        };
      }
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
    return fail("error");
  }
}

// Copy mode, and the fallback from cow mode: the stored base is copied, aligned with the forced files' rows
// invalidated, and synced. After a fallback the receipt holds the content check of the copy.
async function copyInstall({ where, env, t, root, d, forced, fallback, finish }, staging, name) {
  const db = path.join(staging, "codegraph.db");
  const aligned = await t.step("install", () => {
    fs.copyFileSync(where.db, db, fs.constants.COPYFILE_FICLONE);
    fs.chmodSync(db, 0o644);
    return alignStats({ db, root, differences: d, forced });
  });
  const sync = await stockSync({ env, t, root, name });
  if (sync.status !== 0)
    throw new Outcome("error", { reason: `stock sync exited ${sync.status}` });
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
  }
  return { receipt: finish(fields) };
}

// Installs candidate c into the checkout, under the index's write holder: as shared pages where the layer is installed
// (cowInstall), else, or when cow mode falls back, as a copy (copyInstall); each in a staging directory published by
// staged. Returns the receipt that finish(fields) returns, or throws an Outcome.
async function install(args) {
  const { c, env, t, root, indexDir } = args;
  const d = await t.step("differences", () => differences(root, c.entry.commit));
  fs.mkdirSync(indexDir, { recursive: true });
  if (!fs.existsSync(path.join(indexDir, ".gitignore")))
    fs.writeFileSync(path.join(indexDir, ".gitignore"), GITIGNORE);
  const release = acquireWriteHolder(indexDir);
  try {
    let fallback = null;
    let forced = new Set();
    if (cowEnabled(env)) {
      const cow = await staged(indexDir, (staging, name) =>
        cowInstall({ ...args, d }, staging, name)
      );
      if (cow.receipt) return cow.receipt;
      ({ fallback, forced } = cow);
    }
    const copy = await staged(indexDir, (staging, name) =>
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
    const sources = await t.step("lists", () => readSources({ backend, order, config, root }));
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
    const repoDir = repositoryDir(root, engine.hash, where.repo, where.repositoryId);
    const refused = [];
    receipt.refused = refused;
    return await withLock(path.join(repoDir, ".lock"), async () => {
      const list = await t.step("select", () =>
        candidates({
          backend,
          order,
          repo: where.repo,
          repositoryId: where.repositoryId,
          engineHash: engine.hash,
          repoDir,
          root: where.root,
        })
      );
      if (list.length === 0) return { ...receipt, state: "base-missing", timesMs: t.total() };
      for (const c of list) {
        const reserve = env.CODEGRAPH_BASES_RESERVE_BYTES
          ? Number(env.CODEGRAPH_BASES_RESERVE_BYTES)
          : RESERVE;
        const need = c.entry.raw.size + reserve;
        const volumes = c.stored ? [where.root] : [where.root, repoDir];
        if (volumes.some((v) => freeBytes(v) < need))
          return { ...receipt, state: "disk-low", needBytes: need, timesMs: t.total() };
        try {
          if (!hasCommit(where.root, c.entry.commit))
            git(where.root, [
              "fetch",
              "--quiet",
              "--no-tags",
              "--no-write-fetch-head",
              "origin",
              c.entry.commit,
            ]);
          if (!hasCommit(where.root, c.entry.commit))
            throw new Outcome("refused", { reason: "commit-missing" });
          const stored =
            c.stored ??
            (await t.step("download", () =>
              download({
                backend,
                bucket: c.bucket,
                repo: where.repo,
                engineHash: engine.hash,
                entry: c.entry,
                repoDir,
              })
            ));
          const names = objectNames(
            where.repo,
            where.repositoryId,
            engine.hash,
            c.entry.generation
          );
          const ready = await install({
            c,
            where: stored,
            env,
            t,
            root: where.root,
            indexDir: where.indexDir,
            repoDir,
            finish: (fields) => {
              Object.assign(receipt, {
                state: "ready",
                source: c.stored ? "store" : "bucket",
                bucket: c.bucket,
                region: c.region,
                object: names.database,
                objectGeneration: c.entry.database.objectGeneration,
                compressedSha256: c.entry.database.sha256,
                rawSha256: c.entry.raw.sha256,
                rawSize: c.entry.raw.size,
                generation: c.entry.generation,
                baseCommit: c.entry.commit,
                ...fields,
              });
              receipt.timesMs = t.total();
              return receipt;
            },
          });
          retainNewest(repoDir, { protect: [c.entry.generation] });
          return ready;
        } catch (error) {
          if (!(error instanceof Outcome)) throw error;
          if (error.state !== "refused")
            return { ...receipt, state: error.state, ...error.fields, timesMs: t.total() };
          refused.push({ generation: c.entry.generation, ...error.fields });
        }
      }
      return {
        ...receipt,
        state: "check-failed",
        reason: "no candidate passed its digest checks",
        timesMs: t.total(),
      };
    });
  } catch (error) {
    return {
      ...receipt,
      state: "error",
      reason: error instanceof Outcome ? error.fields.reason : String(error.message || error),
      timesMs: t.total(),
    };
  }
}

export function stateLine(receipt) {
  const engine = receipt.engineHash ? receipt.engineHash.slice(0, 12) : "unknown";
  return `CodeGraph base: ${receipt.state} for ${receipt.repo ?? "this checkout"} (engine ${engine}); no local full build runs (INFRA-6812)`;
}
