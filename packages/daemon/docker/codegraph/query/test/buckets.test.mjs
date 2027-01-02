// Bucket reads of f1's bases (f1-design "Object layout and schemas"): the stock engine's hash names the chain, an entry
// that names the exact commit is downloaded at its object generations, and the manifest, compressed and raw digests
// must match the entry. A bucket that cannot be read is no base, never an error.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import { canonicalJson, createBucketReader, readEngine } from "../src/buckets.mjs";
import { fakeGcs, STOCK_ROOT, tmpdir } from "./helpers.mjs";

const REPO = "github.com/cybermonklabs/legion";
const ID = 1146927990;
const CENTRAL = "bases-us-central1";
const WEST = "bases-us-west1";
const sha256 = (b) => crypto.createHash("sha256").update(b).digest("hex");

let gcs;
let engine;
const COMMIT = "c".repeat(40);
const RAW = Buffer.from("SQLite format 3\u0000 a sealed database of commit ccc");

// fault: one field of the entry made wrong (database.objectGeneration names a generation the object does not have).
function publish(
  bucket,
  {
    commit = COMMIT,
    raw = RAW,
    corrupt = null,
    fault = null,
    withdrawn = false,
    generation = crypto.randomUUID(),
  } = {}
) {
  const prefix = `v1/${REPO}/repositories/${ID}/engines/${engine.hash}/`;
  const manifest = Buffer.from(
    JSON.stringify({
      repo: REPO,
      repositoryId: ID,
      generation,
      parent: null,
      commit,
      tree: "d".repeat(40),
      engine: engine.engine,
    })
  );
  const packed = zlib.zstdCompressSync(raw);
  const manifestGen = gcs.put(bucket, `${prefix}generations/${generation}/manifest.json`, manifest);
  const dbGen = gcs.put(
    bucket,
    `${prefix}generations/${generation}/codegraph.db.zst`,
    corrupt === "compressed" ? Buffer.concat([packed, Buffer.from("x")]) : packed
  );
  const entry = {
    repositoryId: ID,
    generation,
    parent: null,
    commit,
    tree: "d".repeat(40),
    created: "2027-01-02T00:00:00Z",
    runSequence: 1,
    kind: "full",
    manifest: {
      object: `${prefix}generations/${generation}/manifest.json`,
      objectGeneration: manifestGen,
      size: manifest.length,
      sha256: sha256(manifest),
    },
    database: {
      object: `${prefix}generations/${generation}/codegraph.db.zst`,
      objectGeneration: dbGen,
      size: packed.length,
      sha256: sha256(packed),
    },
    raw: { size: raw.length, sha256: corrupt === "raw" ? "0".repeat(64) : sha256(raw) },
    withdrawn,
  };
  if (fault === "database.objectGeneration") entry.database.objectGeneration = dbGen + 1000;
  if (fault === "database.size") entry.database.size += 1;
  if (fault === "database.sha256") entry.database.sha256 = sha256(Buffer.from("another object"));
  if (fault === "raw.size") entry.raw.size += 1;
  if (fault === "raw.sha256") entry.raw.sha256 = sha256(Buffer.from("another database"));
  if (fault === "manifest.sha256") entry.manifest.sha256 = sha256(Buffer.from("another manifest"));
  return entry;
}

function writeIndex(bucket, entries) {
  const name = `v1/${REPO}/repositories/${ID}/engines/${engine.hash}/index.json`;
  gcs.put(
    bucket,
    name,
    JSON.stringify({
      engine: { hash: engine.hash, release: engine.engine.cli, settings: {} },
      entries,
      withdrawn: [],
      retired: [],
    })
  );
}

before(async () => {
  gcs = await fakeGcs({ denied: ["denied-bucket"] });
  engine = readEngine(STOCK_ROOT);
});
after(() => gcs.close());

const reader = (buckets, token = "gcs-token") =>
  createBucketReader({ buckets, endpoint: gcs.endpoint, tokenSource: async () => token, engine });

test("the stock engine's identity and hash are f1's: sorted compact JSON of cli, extraction, kind, schema, settings", () => {
  assert.equal(
    engine.engine.cli,
    JSON.parse(fs.readFileSync(path.join(STOCK_ROOT, "package.json"), "utf8")).version
  );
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
  assert.ok(
    gcs.requests.some(
      (q) =>
        q.startsWith("/download/storage/v1/") &&
        q.includes(`generation=${found.entry.database.objectGeneration}`)
    )
  );
  assert.equal(await r.findEntry({ repo: REPO, repositoryId: ID, commit: "e".repeat(40) }), null);
});

test("an unreadable first bucket gives way to the second; no readable bucket is no base", async () => {
  writeIndex(WEST, [publish(WEST)]);
  const found = await reader(["denied-bucket", WEST]).findEntry({
    repo: REPO,
    repositoryId: ID,
    commit: COMMIT,
  });
  assert.equal(found.bucket, WEST);
  assert.equal(
    await reader(["denied-bucket"]).findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT }),
    null
  );
  assert.equal(
    await reader([CENTRAL], "wrong-token").findEntry({
      repo: REPO,
      repositoryId: ID,
      commit: COMMIT,
    }),
    null
  );
  const noToken = createBucketReader({
    buckets: [CENTRAL],
    endpoint: gcs.endpoint,
    tokenSource: async () => null,
    engine,
  });
  assert.equal(await noToken.findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT }), null);
});

test("a withdrawn entry is no base", async () => {
  const bucket = "withdrawn-bucket";
  writeIndex(bucket, [publish(bucket, { withdrawn: true })]);
  assert.equal(
    await reader([bucket]).findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT }),
    null
  );
});

test("a compressed or raw digest that differs from the entry is refused and leaves no file", async () => {
  for (const corrupt of ["compressed", "raw"]) {
    const bucket = `corrupt-${corrupt}`;
    writeIndex(bucket, [publish(bucket, { corrupt })]);
    const r = reader([bucket]);
    const found = await r.findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT });
    const dest = path.join(tmpdir("cgq-base."), "codegraph.db");
    await assert.rejects(r.download({ ...found, repo: REPO, dest }), (error) =>
      ["database.size", "raw.sha256"].includes(error.field)
    );
    assert.ok(!fs.existsSync(dest));
  }
});

test("each faulty field of an entry refuses the base by that field's name alone, and leaves no file", async () => {
  for (const fault of [
    "database.objectGeneration",
    "database.size",
    "database.sha256",
    "raw.size",
    "raw.sha256",
    "manifest.sha256",
  ]) {
    const bucket = `fault-${fault}`;
    writeIndex(bucket, [publish(bucket, { fault })]);
    const r = reader([bucket]);
    const found = await r.findEntry({ repo: REPO, repositoryId: ID, commit: COMMIT });
    const dest = path.join(tmpdir("cgq-base."), "codegraph.db");
    await assert.rejects(r.download({ ...found, repo: REPO, dest }), (error) => {
      assert.equal(error.field, fault);
      assert.doesNotMatch(error.message, /\//, "the refusal names the field, never an object path");
      return true;
    });
    assert.deepEqual(fs.readdirSync(path.dirname(dest)), [], `${fault}: a file is left`);
  }
});

test("an entry that names the older version of its object installs that version", async () => {
  const bucket = "two-versions";
  const entry = publish(bucket);
  gcs.put(
    bucket,
    entry.database.object,
    zlib.zstdCompressSync(Buffer.from("a newer version of the same name"))
  );
  writeIndex(bucket, [entry]);
  const r = reader([bucket]);
  const dest = path.join(tmpdir("cgq-base."), "codegraph.db");
  assert.deepEqual(await r.download({ bucket, entry, repo: REPO, dest }), {
    sha256: sha256(RAW),
    size: RAW.length,
  });
  assert.ok(fs.readFileSync(dest).equals(RAW));
});

test("a storage answer of another generation than the entry's is refused as database.objectGeneration", async () => {
  const lax = await fakeGcs({ ignoreGeneration: true });
  try {
    const bucket = "lax";
    const saved = gcs;
    gcs = lax;
    let entry;
    try {
      entry = publish(bucket);
      lax.put(bucket, entry.database.object, zlib.zstdCompressSync(RAW));
    } finally {
      gcs = saved;
    }
    const r = createBucketReader({
      buckets: [bucket],
      endpoint: lax.endpoint,
      tokenSource: async () => "gcs-token",
      engine,
    });
    const dest = path.join(tmpdir("cgq-base."), "codegraph.db");
    await assert.rejects(
      r.download({ bucket, entry, repo: REPO, dest }),
      (error) => error.field === "database.objectGeneration"
    );
    assert.ok(!fs.existsSync(dest));
  } finally {
    await lax.close();
  }
});

test("the newest usable entry of a repository is the last one", async () => {
  const bucket = "newest-bucket";
  writeIndex(bucket, [
    publish(bucket, { commit: "1".repeat(40) }),
    publish(bucket, { commit: "2".repeat(40) }),
    publish(bucket, { commit: "3".repeat(40), withdrawn: true }),
  ]);
  const found = await reader([bucket]).newestEntry({ repo: REPO, repositoryId: ID });
  assert.equal(found.entry.commit, "2".repeat(40));
});
