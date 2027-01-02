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
  if (!cli || !Number.isInteger(EXTRACTION_VERSION) || !Number.isInteger(CURRENT_SCHEMA_VERSION)) throw new Error(`cannot read the engine's version at ${root}`);
  const engine = { cli, extraction: EXTRACTION_VERSION, kind: "stock", schema: CURRENT_SCHEMA_VERSION, settings: {} };
  return { engine, hash: hashOf(engine) };
}

function usable(index) {
  const withdrawn = new Set(index?.withdrawn ?? []);
  return (index?.entries ?? []).filter((e) => e && !e.withdrawn && !withdrawn.has(e.generation));
}

export function createBucketReader({ buckets, endpoint = "https://storage.googleapis.com", tokenSource, engine }) {
  const base = endpoint.replace(/\/$/, "");
  const prefix = (repo, id) => `v1/${repo}/repositories/${id}/engines/${engine.hash}/`;

  async function get(bucket, name, { generation, sink } = {}) {
    const token = await tokenSource();
    if (!token) return null;
    const query = new URLSearchParams({ alt: "media" });
    if (generation !== undefined) query.set("generation", String(generation));
    const api = generation !== undefined ? "download/storage/v1" : "storage/v1";
    const url = `${base}/${api}/b/${encodeURIComponent(bucket)}/o/${encodeURIComponent(name)}?${query}`;
    const res = await request(url, { headers: { Authorization: `Bearer ${token}` }, sink, timeoutMs: 30 * 60_000 });
    return res.status === 200 ? res : null;
  }

  async function readIndex(bucket, repo, id) {
    try {
      const res = await get(bucket, `${prefix(repo, id)}index.json`);
      const index = res ? json(res) : null;
      return index && index.engine?.hash === engine.hash ? index : null;
    } catch {
      return null;
    }
  }

  // The newest usable entry (in index order) that names commit, from the first bucket that has one; else null.
  async function findEntry({ repo, repositoryId, commit }) {
    for (const bucket of buckets) {
      const entry = usable(await readIndex(bucket, repo, repositoryId))
        .filter((e) => e.commit === commit)
        .at(-1);
      if (entry) return { bucket, entry };
    }
    return null;
  }

  async function newestEntry({ repo, repositoryId }) {
    for (const bucket of buckets) {
      const entry = usable(await readIndex(bucket, repo, repositoryId)).at(-1);
      if (entry) return { bucket, entry };
    }
    return null;
  }

  // Downloads entry's database to dest after checking the manifest, the compressed and the raw digests against the
  // entry. Returns the raw { sha256, size }; throws (leaving no file) on any difference.
  async function download({ bucket, entry, repo, dest }) {
    const p = prefix(repo, entry.repositoryId);
    const names = { manifest: `${p}generations/${entry.generation}/manifest.json`, database: `${p}generations/${entry.generation}/codegraph.db.zst` };
    if (entry.manifest?.object !== names.manifest || entry.database?.object !== names.database) throw new Error("the entry names other objects");
    const packed = `${dest}.zst.part`;
    const part = `${dest}.part`;
    try {
      const m = await get(bucket, names.manifest, { generation: entry.manifest.objectGeneration });
      if (!m) throw new Error("the manifest cannot be read");
      if (m.body.length !== entry.manifest.size || crypto.createHash("sha256").update(m.body).digest("hex") !== entry.manifest.sha256)
        throw new Error("the manifest's digest differs from the entry");
      const manifest = json(m);
      if (
        !manifest ||
        manifest.repo !== repo ||
        manifest.repositoryId !== entry.repositoryId ||
        manifest.generation !== entry.generation ||
        manifest.commit !== entry.commit ||
        manifest.tree !== entry.tree ||
        hashOf(manifest.engine) !== engine.hash
      )
        throw new Error("the manifest names another base");
      const d = await get(bucket, names.database, { generation: entry.database.objectGeneration, sink: packed });
      if (!d) throw new Error("the database cannot be read");
      const got = sha256File(packed);
      if (got.size !== entry.database.size || got.sha256 !== entry.database.sha256) throw new Error("the compressed digest differs from the entry");
      const hash = crypto.createHash("sha256");
      let size = 0;
      const count = new Transform({
        transform(chunk, _enc, done) {
          hash.update(chunk);
          size += chunk.length;
          done(null, chunk);
        },
      });
      await pipeline(fs.createReadStream(packed), zlib.createZstdDecompress(), count, fs.createWriteStream(part, { mode: 0o600 }));
      const raw = { sha256: hash.digest("hex"), size };
      if (raw.size !== entry.raw.size || raw.sha256 !== entry.raw.sha256) throw new Error("the raw SHA-256 or size differs from the entry");
      fs.renameSync(part, dest);
      return raw;
    } finally {
      fs.rmSync(packed, { force: true });
      fs.rmSync(part, { force: true });
    }
  }

  return { findEntry, newestEntry, download, engineHash: engine.hash };
}
