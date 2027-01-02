// Bucket reads of f1's bases (f1-design "Object layout and schemas"): the stock engine's hash names the chain, an entry
// that names the exact commit is downloaded at its object generations, and the manifest, compressed and raw digests
// must match the entry. A bucket that cannot be read is no base, never an error.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import { canonicalJson, createBucketReader, readEngine } from "../buckets.mjs";
import { STOCK_ROOT, tmpdir } from "./helpers.mjs";

const REPO = "github.com/cybermonklabs/legion";
const ID = 1146927990;
const CENTRAL = "bases-us-central1";
const WEST = "bases-us-west1";
const sha256 = (b) => crypto.createHash("sha256").update(b).digest("hex");

// GCS's JSON API for reads: objects by bucket and name with generations; a bucket in denied answers 403.
async function fakeGcs({ token = "gcs-token", denied = [] } = {}) {
  const objects = new Map();
  let generation = 100;
  const requests = [];
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, "http://x");
    requests.push(url.pathname + url.search);
    const m = url.pathname.match(/^\/(?:download\/)?storage\/v1\/b\/([^/]+)\/o\/(.+)$/);
    if (req.headers.authorization !== `Bearer ${token}`) return res.writeHead(401).end();
    if (!m || url.searchParams.get("alt") !== "media") return res.writeHead(400).end();
    const bucket = decodeURIComponent(m[1]);
    if (denied.includes(bucket)) return res.writeHead(403).end();
    const versions = objects.get(`${bucket}/${decodeURIComponent(m[2])}`) ?? [];
    const want = url.searchParams.get("generation");
    const found = want ? versions.find((v) => String(v.generation) === want) : versions.at(-1);
    if (!found) return res.writeHead(404).end();
    res.writeHead(200, { "x-goog-generation": String(found.generation) });
    res.end(found.data);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    endpoint: `http://127.0.0.1:${server.address().port}`,
    requests,
    put(bucket, name, data) {
      const key = `${bucket}/${name}`;
      const versions = objects.get(key) ?? [];
      versions.push({ data: Buffer.from(data), generation: ++generation });
      objects.set(key, versions);
      return generation;
    },
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

let gcs;
let engine;
const COMMIT = "c".repeat(40);
const RAW = Buffer.from("SQLite format 3\u0000 a sealed database of commit ccc");

function publish(bucket, { commit = COMMIT, raw = RAW, corrupt = null, withdrawn = false, generation = crypto.randomUUID() } = {}) {
  const prefix = `v1/${REPO}/repositories/${ID}/engines/${engine.hash}/`;
  const manifest = Buffer.from(JSON.stringify({ repo: REPO, repositoryId: ID, generation, parent: null, commit, tree: "d".repeat(40), engine: engine.engine }));
  const packed = zlib.zstdCompressSync(raw);
  const manifestGen = gcs.put(bucket, `${prefix}generations/${generation}/manifest.json`, manifest);
  const dbGen = gcs.put(bucket, `${prefix}generations/${generation}/codegraph.db.zst`, corrupt === "compressed" ? Buffer.concat([packed, Buffer.from("x")]) : packed);
  return {
    repositoryId: ID,
    generation,
    parent: null,
    commit,
    tree: "d".repeat(40),
    created: "2027-01-02T00:00:00Z",
    runSequence: 1,
    kind: "full",
    manifest: { object: `${prefix}generations/${generation}/manifest.json`, objectGeneration: manifestGen, size: manifest.length, sha256: sha256(manifest) },
    database: { object: `${prefix}generations/${generation}/codegraph.db.zst`, objectGeneration: dbGen, size: packed.length, sha256: sha256(packed) },
    raw: { size: raw.length, sha256: corrupt === "raw" ? "0".repeat(64) : sha256(raw) },
    withdrawn,
  };
}

function writeIndex(bucket, entries) {
  const name = `v1/${REPO}/repositories/${ID}/engines/${engine.hash}/index.json`;
  gcs.put(bucket, name, JSON.stringify({ engine: { hash: engine.hash, release: engine.engine.cli, settings: {} }, entries, withdrawn: [], retired: [] }));
}

before(async () => {
  gcs = await fakeGcs({ denied: ["denied-bucket"] });
  engine = readEngine(STOCK_ROOT);
});
after(() => gcs.close());

const reader = (buckets, token = "gcs-token") => createBucketReader({ buckets, endpoint: gcs.endpoint, tokenSource: async () => token, engine });

test("the stock engine's identity and hash are f1's: sorted compact JSON of cli, extraction, kind, schema, settings", () => {
  assert.equal(engine.engine.cli, JSON.parse(fs.readFileSync(path.join(STOCK_ROOT, "package.json"), "utf8")).version);
  assert.equal(engine.engine.kind, "stock");
  assert.ok(Number.isInteger(engine.engine.extraction) && Number.isInteger(engine.engine.schema));
  assert.deepEqual(engine.engine.settings, {});
  const text = `{"cli":${JSON.stringify(engine.engine.cli)},"extraction":${engine.engine.extraction},"kind":"stock","schema":${engine.engine.schema},"settings":{}}`;
  assert.equal(canonicalJson(engine.engine), text);
  assert.equal(engine.hash, sha256(text));
});

test("an entry that names the commit downloads and checks out to the raw database", async () => {
  writeIndex(CENTRAL, [publish(CENTRAL, { commit: "a".repeat(40) }), publish(CENTRAL)]);
  const r = reader([CENTRAL, WEST]);
  const found = await r.findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT });
  assert.equal(found.bucket, CENTRAL);
  assert.equal(found.entry.commit, COMMIT);
  const dest = path.join(tmpdir("cgq-base."), "codegraph.db");
  const got = await r.download({ ...found, repo: REPO, dest });
  assert.deepEqual(got, { sha256: sha256(RAW), size: RAW.length });
  assert.ok(fs.readFileSync(dest).equals(RAW));
  assert.ok(gcs.requests.some((q) => q.startsWith("/download/storage/v1/") && q.includes(`generation=${found.entry.database.objectGeneration}`)));
  assert.equal(await r.findEntry({ repo: REPO, repositoryId: ID, commit: "e".repeat(40) }), null);
});

test("an unreadable first bucket gives way to the second; no readable bucket is no base", async () => {
  writeIndex(WEST, [publish(WEST)]);
  const found = await reader(["denied-bucket", WEST]).findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT });
  assert.equal(found.bucket, WEST);
  assert.equal(await reader(["denied-bucket"]).findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT }), null);
  assert.equal(await reader([CENTRAL], "wrong-token").findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT }), null);
  const noToken = createBucketReader({ buckets: [CENTRAL], endpoint: gcs.endpoint, tokenSource: async () => null, engine });
  assert.equal(await noToken.findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT }), null);
});

test("a withdrawn entry is no base", async () => {
  const bucket = "withdrawn-bucket";
  writeIndex(bucket, [publish(bucket, { withdrawn: true })]);
  assert.equal(await reader([bucket]).findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT }), null);
});

test("a compressed or raw digest that differs from the entry is refused and leaves no file", async () => {
  for (const corrupt of ["compressed", "raw"]) {
    const bucket = `corrupt-${corrupt}`;
    writeIndex(bucket, [publish(bucket, { corrupt })]);
    const r = reader([bucket]);
    const found = await r.findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT });
    const dest = path.join(tmpdir("cgq-base."), "codegraph.db");
    await assert.rejects(r.download({ ...found, repo: REPO, dest }), /digest|SHA-256|size/);
    assert.ok(!fs.existsSync(dest));
  }
});

test("the newest usable entry of a repository is the last one", async () => {
  const bucket = "newest-bucket";
  writeIndex(bucket, [publish(bucket, { commit: "1".repeat(40) }), publish(bucket, { commit: "2".repeat(40) }), publish(bucket, { commit: "3".repeat(40), withdrawn: true })]);
  const found = await reader([bucket]).newestEntry({ repo: REPO, repositoryId: ID });
  assert.equal(found.entry.commit, "2".repeat(40));
});
