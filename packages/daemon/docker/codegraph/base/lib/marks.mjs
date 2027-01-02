// Withdrawal marks (INFRA-6812 R20). A generation is withdrawn when any bucket's index of its chain lists it in
// `withdrawn` or marks its entry; the union counts, because a person may mark one bucket before the other. A pod keeps
// what it last read of each index in <store>/marks.json:
//   { "<chain key>": { "<bucket>": { "readAt": <ms>, "withdrawn": [<generation>...], "failedAt": <ms>? } } }
// keyed by chain (repository and engine), not by base, so the marks outlive a base that gc deleted.
import fs from "node:fs";
import path from "node:path";
import { loadConfig } from "./config.mjs";
import { indexName, validEngineHash } from "./model.mjs";
import { storeRoot } from "./podstore.mjs";
import { openBackend, readJson } from "./store.mjs";

export const MARKS_FILE = "marks.json";
export const MAX_AGE_MS = 60 * 60 * 1000;
export const RETRY_MS = 60 * 1000;

export function chainKey(repo, repositoryId, engineHash) {
  return indexName(repo, repositoryId, engineHash).replace(/\/index\.json$/, "");
}

function parseKey(key) {
  const m = key.match(/^v1\/(.+)\/repositories\/([1-9][0-9]*)\/engines\/([a-f0-9]{64})$/);
  return m ? { repo: m[1], repositoryId: Number(m[2]), engineHash: m[3] } : null;
}

// The generations an index withdraws: its withdrawn list and each entry marked withdrawn.
export function indexWithdrawals(index) {
  const out = new Set(Array.isArray(index?.withdrawn) ? index.withdrawn : []);
  for (const entry of index?.entries ?? []) if (entry?.withdrawn) out.add(entry.generation);
  return out;
}

export function loadMarks(root) {
  try {
    const value = JSON.parse(fs.readFileSync(path.join(root, MARKS_FILE), "utf8"));
    return value && typeof value === "object" && !Array.isArray(value) ? value : {};
  } catch {
    return {};
  }
}

function saveMarks(root, marks) {
  fs.mkdirSync(root, { recursive: true });
  const file = path.join(root, MARKS_FILE);
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(marks));
  fs.renameSync(tmp, file);
}

// Merges what one process read into marks.json: for each (chain, bucket) it keeps the newest readAt and the union of
// the withdrawals. Several processes (the gc loop, prepare, read) write it; a slower one never puts an older read time
// back, and no read takes a mark away. The merge holds a lock directory, so no write drops another's.
function merge(root, reads) {
  fs.mkdirSync(root, { recursive: true });
  const lock = path.join(root, `${MARKS_FILE}.lock`);
  const deadline = Date.now() + 10_000;
  for (;;) {
    try {
      fs.mkdirSync(lock);
      break;
    } catch (error) {
      if (error.code !== "EEXIST") throw error;
      try {
        if (Date.now() - fs.statSync(lock).mtimeMs > 10_000) fs.rmdirSync(lock);
      } catch {}
      if (Date.now() > deadline) throw new Error(`${lock} stayed locked`);
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 5);
    }
  }
  try {
    return mergeLocked(root, reads);
  } finally {
    fs.rmdirSync(lock);
  }
}

function mergeLocked(root, reads) {
  const marks = loadMarks(root);
  for (const [key, buckets] of Object.entries(reads)) {
    marks[key] ??= {};
    for (const [bucket, read] of Object.entries(buckets)) {
      const held = marks[key][bucket];
      // A mark once read stays: no later read, of an index rewritten or read from a stale copy, takes it back.
      const withdrawn = [
        ...new Set([...(held?.withdrawn ?? []), ...(read.withdrawn ?? [])]),
      ].sort();
      if (read.readAt !== undefined) {
        marks[key][bucket] = { readAt: Math.max(read.readAt, held?.readAt ?? 0), withdrawn };
      } else if (held) held.failedAt = Math.max(held.failedAt ?? 0, read.failedAt);
      else marks[key][bucket] = { failedAt: read.failedAt, withdrawn: [] };
    }
  }
  saveMarks(root, marks);
  return marks;
}

// The generations withdrawn for a chain in what this pod has read, over all buckets.
export function withdrawnSet(root, repo, repositoryId, engineHash) {
  const held = loadMarks(root)[chainKey(repo, repositoryId, engineHash)] ?? {};
  const out = new Set();
  for (const read of Object.values(held)) for (const g of read.withdrawn ?? []) out.add(g);
  return out;
}

// gc's input: whether this pod has read a withdrawal of the generation.
export function isWithdrawn(root, repo, repositoryId, engineHash, generation) {
  return withdrawnSet(root, repo, repositoryId, engineHash).has(generation);
}

// Records reads that a caller made itself (prepare's selection reads both indexes anyway).
// reads: { bucket: index | null (no index) | undefined (failed) }
export function recordReads(root, repo, repositoryId, engineHash, reads, now = Date.now()) {
  const key = chainKey(repo, repositoryId, engineHash);
  const out = {};
  for (const [bucket, index] of Object.entries(reads))
    out[bucket] =
      index === undefined
        ? { failedAt: now }
        : { readAt: now, withdrawn: [...indexWithdrawals(index)].sort() };
  return merge(root, { [key]: out });
}

// Whether the chain's marks are older than maxAgeMs in any bucket (or were never read), and no failed try of that
// bucket was made in the last RETRY_MS.
export function stale(root, key, buckets, now = Date.now(), maxAgeMs = MAX_AGE_MS) {
  const held = loadMarks(root)[key] ?? {};
  return buckets.some((bucket) => {
    const read = held[bucket];
    if (read?.readAt && now - read.readAt <= maxAgeMs) return false;
    return !(read?.failedAt && now - read.failedAt < RETRY_MS);
  });
}

// Reads the index of each chain in each bucket and records it. Returns { read, failed } counts.
export async function readChains({ backend, buckets, root, keys, now = () => Date.now() }) {
  const reads = {};
  let read = 0;
  let failed = 0;
  for (const key of keys) {
    const chain = parseKey(key);
    if (!chain) continue;
    const name = `${key}/index.json`;
    reads[key] = {};
    for (const bucket of buckets) {
      try {
        const got = await readJson(backend, bucket, name);
        reads[key][bucket] = {
          readAt: now(),
          withdrawn: got ? [...indexWithdrawals(got.value)].sort() : [],
        };
        read++;
      } catch {
        reads[key][bucket] = { failedAt: now() };
        failed++;
      }
    }
  }
  merge(root, reads);
  return { read, failed };
}

// The chains this pod knows: the engine and repository directories of its store, and the keys of marks.json.
export function knownChains(root) {
  const keys = new Set(Object.keys(loadMarks(root)).filter((key) => parseKey(key)));
  let engines = [];
  try {
    engines = fs.readdirSync(root).filter(validEngineHash);
  } catch {}
  for (const engine of engines) {
    const walk = (dir, parts) => {
      let entries = [];
      try {
        entries = fs.readdirSync(dir, { withFileTypes: true });
      } catch {
        return;
      }
      for (const entry of entries) {
        if (!entry.isDirectory() || entry.name.startsWith(".")) continue;
        if (parts.length === 3 && /^[1-9][0-9]*$/.test(entry.name)) {
          keys.add(chainKey(parts.join("/"), Number(entry.name), engine));
          continue;
        }
        if (parts.length < 3) walk(path.join(dir, entry.name), [...parts, entry.name]);
      }
    };
    walk(path.join(root, engine), []);
  }
  return [...keys].sort();
}

// A receipt that names a ready base, else null.
const ready = (r) =>
  r?.state === "ready" && r.generation && r.repo && r.repositoryId && r.engineHash ? r : null;

// The receipts a read checks for the index in indexDir. live is receiptFor(indexDir) (lib/prepare.mjs): the record of
// base-receipt.json that names the index's database in place. Where no record names it (live is null) but the file
// holds ready records, each of them counts, so that a withdrawn generation among them still refuses (fail closed).
// [] when the index came from no base.
export function readReceipts(indexDir, live) {
  if (live) return ready(live) ? [live] : [];
  try {
    const file = JSON.parse(fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8"));
    return [file, file?.previous].map(ready).filter(Boolean);
  } catch {
    return [];
  }
}

export function bucketNames(env) {
  return Object.values(loadConfig(env).buckets);
}

// Reads the chain's marks when they are older than one hour in any bucket (and a failed try is not recent).
async function refresh(receipt, env) {
  const root = storeRoot(env);
  const key = chainKey(receipt.repo, receipt.repositoryId, receipt.engineHash);
  const buckets = bucketNames(env);
  if (!stale(root, key, buckets, Date.now(), MAX_AGE_MS)) return false;
  const backend = openBackend(env.CODEGRAPH_BASES_BACKEND || "gcs", env);
  await readChains({ backend, buckets, root, keys: [key], now: Date.now });
  return true;
}

// Whether the receipt's generation is withdrawn in what the pod has read, after a refresh when the marks are old.
export async function receiptWithdrawn(receipt, env) {
  await refresh(receipt, env);
  return isWithdrawn(
    storeRoot(env),
    receipt.repo,
    receipt.repositoryId,
    receipt.engineHash,
    receipt.generation
  );
}

// The first of receipts (readReceipts) whose generation is withdrawn in what the pod has read, or null.
export async function withdrawnOf(receipts, env) {
  for (const receipt of receipts) if (await receiptWithdrawn(receipt, env)) return receipt;
  return null;
}
