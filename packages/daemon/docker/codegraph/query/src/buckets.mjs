// Reads of f1's stock bases (f1-design "Object layout and schemas" and "Changes"), kept in this one module so it can
// follow f1's final format. The chain is named by the stock engine's hash: SHA-256 of the sorted compact JSON of
// {cli, extraction, kind: "stock", schema, settings}. The service reads only; it never writes a bucket or an index.
import crypto from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { Transform } from "node:stream";
import { pipeline } from "node:stream/promises";
import zlib from "node:zlib";
import { json, request } from "./http.mjs";
import { sha256File } from "./store.mjs";

const require = createRequire(import.meta.url);

export function canonicalJson(value) {
  if (Array.isArray(value)) return `[${value.map(canonicalJson).join(",")}]`;
  if (value && typeof value === "object")
    return `{${Object.keys(value)
      .sort()
      .map((key) => `${JSON.stringify(key)}:${canonicalJson(value[key])}`)
      .join(",")}}`;
  return JSON.stringify(value);
}

const hashOf = (engine) => crypto.createHash("sha256").update(canonicalJson(engine)).digest("hex");

// The engine of the bundle at root. settings is empty: the service's builds run CodeGraph with none of the
// engine-affecting settings (run.mjs codegraphEnv), so only bases built the same way match.
export function readEngine(root = "/opt/codegraph") {
  const dist = path.join(root, "lib", "dist");
  const cli = JSON.parse(fs.readFileSync(path.join(root, "package.json"), "utf8")).version;
  const { EXTRACTION_VERSION } = require(path.join(dist, "extraction", "extraction-version.js"));
  const { CURRENT_SCHEMA_VERSION } = require(path.join(dist, "db", "migrations.js"));
  if (!cli || !Number.isInteger(EXTRACTION_VERSION) || !Number.isInteger(CURRENT_SCHEMA_VERSION))
    throw new Error(`cannot read the engine's version at ${root}`);
  const engine = {
    cli,
    extraction: EXTRACTION_VERSION,
    kind: "stock",
    schema: CURRENT_SCHEMA_VERSION,
    settings: {},
  };
  return { engine, hash: hashOf(engine) };
}

function usable(index) {
  const withdrawn = new Set(index?.withdrawn ?? []);
  return (index?.entries ?? []).filter((e) => e && !e.withdrawn && !withdrawn.has(e.generation));
}

// A base that does not match its index entry. field names the entry's field that the objects contradict (for example
// "database.sha256"); the message holds nothing else, so a log line of it holds no path.
export class BaseRefused extends Error {
  constructor(field) {
    super(`the base's ${field} does not match its index entry`);
    this.field = field;
  }
}

export const REFUSAL_FIELDS = [
  "manifest.object",
  "manifest.objectGeneration",
  "manifest.size",
  "manifest.sha256",
  "database.object",
  "database.objectGeneration",
  "database.size",
  "database.sha256",
  "raw.size",
  "raw.sha256",
  "repo",
  "repositoryId",
  "generation",
  "commit",
  "tree",
  "engine",
];

// The chain of a repository and engine, as f3's marks name it: the index object's name without /index.json.
export function chainKey(repo, repositoryId, engineHash) {
  return `v1/${repo}/repositories/${repositoryId}/engines/${engineHash}`;
}

const INDEX_TIMEOUT_MS = 30_000;

// onIndex({ repo, repositoryId, bucket, index }) sees every index read: index is the parsed object, null when the
// bucket has none (404), undefined when the read failed; the service records its withdrawal marks from it (c-r20).
export function createBucketReader({
  buckets,
  endpoint = "https://storage.googleapis.com",
  tokenSource,
  engine,
  onIndex = () => {},
}) {
  const base = endpoint.replace(/\/$/, "");
  const prefix = (repo, id) => `${chainKey(repo, id, engine.hash)}/`;

  // The answer of a GET (any status), or null with no token.
  async function get(bucket, name, { generation, sink, timeoutMs = 30 * 60_000 } = {}) {
    const token = await tokenSource();
    if (!token) return null;
    const query = new URLSearchParams({ alt: "media" });
    if (generation !== undefined) query.set("generation", String(generation));
    const api = generation !== undefined ? "download/storage/v1" : "storage/v1";
    const url = `${base}/${api}/b/${encodeURIComponent(bucket)}/o/${encodeURIComponent(name)}?${query}`;
    return request(url, { headers: { Authorization: `Bearer ${token}` }, sink, timeoutMs });
  }

  // An object at exactly the generation the entry names: a 404 there, or an answer of another generation, refuses the
  // base by field; a storage error is no refusal, only no base now.
  async function getAt(bucket, name, generation, field, sink) {
    const res = await get(bucket, name, { generation, sink });
    if (!res) throw new Error("no token for the buckets");
    if (res.status === 404) throw new BaseRefused(field);
    if (res.status !== 200) throw new Error(`the bucket answered ${res.status}`);
    if (String(res.headers["x-goog-generation"] ?? "") !== String(generation))
      throw new BaseRefused(field);
    return res;
  }

  // The bucket's index as read (object, null for none, undefined for a failed read), after onIndex saw it.
  async function readIndexRaw(bucket, repo, id) {
    let index;
    try {
      const res = await get(bucket, `${prefix(repo, id)}index.json`, {
        timeoutMs: INDEX_TIMEOUT_MS,
      });
      if (res?.status === 404) index = null;
      else if (res?.status === 200) index = json(res) ?? undefined;
    } catch {
      index = undefined;
    }
    onIndex({ repo, repositoryId: id, bucket, index });
    return index;
  }

  async function readIndex(bucket, repo, id) {
    const index = await readIndexRaw(bucket, repo, id);
    return index && index.engine?.hash === engine.hash ? index : null;
  }

  // Every bucket's index, in order; each read reaches onIndex before any entry is chosen from it.
  async function readAll(repo, id) {
    const out = [];
    for (const bucket of buckets) out.push({ bucket, index: await readIndex(bucket, repo, id) });
    return out;
  }

  // Every usable entry that names commit: the buckets in order, each one's newest entry first.
  async function findEntries({ repo, repositoryId, commit }) {
    const found = [];
    for (const { bucket, index } of await readAll(repo, repositoryId)) {
      const entries = usable(index).filter((e) => e.commit === commit);
      for (const entry of entries.reverse()) found.push({ bucket, entry });
    }
    return found;
  }

  // The newest usable entry (in index order) that names commit, from the first bucket that has one; else null.
  async function findEntry(query) {
    return (await findEntries(query))[0] ?? null;
  }

  // The newest usable entry of the first bucket that has one, after skip(entry) drops entries (withdrawn by another
  // bucket's index, say). Both indexes are read, so their marks are recorded before the choice.
  async function newestEntry({ repo, repositoryId, skip = () => false }) {
    for (const { bucket, index } of await readAll(repo, repositoryId)) {
      const entry = usable(index)
        .filter((e) => !skip(e))
        .at(-1);
      if (entry) return { bucket, entry };
    }
    return null;
  }

  // One read of each bucket's index of the chain, for its marks: [{ bucket, ok }].
  async function readMarks({ repo, repositoryId }) {
    const out = [];
    for (const bucket of buckets)
      out.push({ bucket, ok: (await readIndexRaw(bucket, repo, repositoryId)) !== undefined });
    return out;
  }

  // Downloads entry's database to dest after checking, against the entry, the manifest's object generation, size,
  // SHA-256 and content, and the database's object generation, compressed size, compressed SHA-256, raw size and raw
  // SHA-256. Returns the raw { sha256, size }. Throws BaseRefused (field) on any difference, leaving no file.
  async function download({ bucket, entry, repo, dest }) {
    const p = prefix(repo, entry.repositoryId);
    const names = {
      manifest: `${p}generations/${entry.generation}/manifest.json`,
      database: `${p}generations/${entry.generation}/codegraph.db.zst`,
    };
    if (entry.manifest?.object !== names.manifest) throw new BaseRefused("manifest.object");
    if (entry.database?.object !== names.database) throw new BaseRefused("database.object");
    const packed = `${dest}.zst.part`;
    const part = `${dest}.part`;
    try {
      const m = await getAt(
        bucket,
        names.manifest,
        entry.manifest.objectGeneration,
        "manifest.objectGeneration"
      );
      if (m.body.length !== entry.manifest.size) throw new BaseRefused("manifest.size");
      if (crypto.createHash("sha256").update(m.body).digest("hex") !== entry.manifest.sha256)
        throw new BaseRefused("manifest.sha256");
      const manifest = json(m) ?? {};
      for (const field of ["repo", "repositoryId", "generation", "commit", "tree"]) {
        const want = field === "repo" ? repo : entry[field];
        if (manifest[field] !== want) throw new BaseRefused(field);
      }
      if (!manifest.engine || hashOf(manifest.engine) !== engine.hash)
        throw new BaseRefused("engine");
      await getAt(
        bucket,
        names.database,
        entry.database.objectGeneration,
        "database.objectGeneration",
        packed
      );
      const got = sha256File(packed);
      if (got.size !== entry.database.size) throw new BaseRefused("database.size");
      if (got.sha256 !== entry.database.sha256) throw new BaseRefused("database.sha256");
      const hash = crypto.createHash("sha256");
      let size = 0;
      const count = new Transform({
        transform(chunk, _enc, done) {
          hash.update(chunk);
          size += chunk.length;
          done(null, chunk);
        },
      });
      try {
        await pipeline(
          fs.createReadStream(packed),
          zlib.createZstdDecompress(),
          count,
          fs.createWriteStream(part, { mode: 0o600 })
        );
      } catch {
        throw new BaseRefused("raw.sha256"); // the entry's compressed object is no whole zstd stream
      }
      const raw = { sha256: hash.digest("hex"), size };
      if (raw.size !== entry.raw?.size) throw new BaseRefused("raw.size");
      if (raw.sha256 !== entry.raw?.sha256) throw new BaseRefused("raw.sha256");
      fs.renameSync(part, dest);
      return raw;
    } finally {
      fs.rmSync(packed, { force: true });
      fs.rmSync(part, { force: true });
    }
  }

  return { findEntries, findEntry, newestEntry, readMarks, download, engineHash: engine.hash };
}
