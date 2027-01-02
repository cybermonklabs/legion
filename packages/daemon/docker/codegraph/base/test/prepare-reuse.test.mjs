// When prepare takes a base from the pod store: only when the store's record of it names the bucket and the entry's
// whole integrity record as that bucket's index names it now: the object generations, the compressed object's and the
// manifest's size and SHA-256, and the raw size and SHA-256 (R14; reviews H4 and 1), and only when the stored database
// still has that raw SHA-256 as prepare copies it (review 3-1). Else it downloads the entry, with its digest checks.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, index, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run, tmpdir } from "./helpers.mjs";

const INDEX = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;

// Rewrites the newest entry of bucket's index with change(entry, backend).
async function editEntry(e, bucket, change) {
  const backend = createFileBackend(bucketsOf(e));
  const current = await backend.read(bucket, INDEX);
  const idx = JSON.parse(current.data);
  await change(idx.entries.at(-1), backend);
  await backend.upload(
    bucket,
    INDEX,
    { data: Buffer.from(JSON.stringify(idx)) },
    { ifGenerationMatch: current.generation }
  );
}

// A store that holds the base of commits[1], read from the bucket by a first checkout.
function stocked() {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const first = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(first.code, 0, first.stderr);
  assert.equal(first.json.source, "bucket");
  assert.equal(first.json.bucket, "west");
  return { e, dir, commits };
}

test("a cached base is not reused when the bucket index names another raw size: prepare downloads and refuses it", async () => {
  const { e, dir, commits } = stocked();
  for (const bucket of ["west", "central"])
    await editEntry(e, bucket, (entry) => {
      entry.raw.size += 10_000_000;
    });
  const checkout = checkoutAt(dir, commits[2]);
  const result = run(["prepare", checkout], e);
  assert.notEqual(result.json.source, "store", "the cached base was reused");
  assert.equal(result.code, 5, result.stdout);
  assert.equal(result.json.state, "check-failed");
  assert.ok(
    result.json.refused.some((r) => r.reason === "raw-digest"),
    JSON.stringify(result.json.refused)
  );
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
});

test("a cached base is not reused when the bucket index names another object generation: prepare downloads that one", async () => {
  const { e, dir, commits } = stocked();
  for (const bucket of ["west", "central"])
    await editEntry(e, bucket, async (entry, backend) => {
      // The same bytes at a new object generation: the entry now names that one.
      const old = await backend.read(bucket, entry.database.object, {
        generation: entry.database.objectGeneration,
      });
      const put = await backend.upload(
        bucket,
        entry.database.object,
        { data: old.data },
        { ifGenerationMatch: entry.database.objectGeneration }
      );
      entry.database.objectGeneration = put.generation;
    });
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.source, "bucket", "the cached base was reused");
  const idx = JSON.parse((await createFileBackend(bucketsOf(e)).read("west", INDEX)).data);
  assert.equal(result.json.objectGeneration, idx.entries.at(-1).database.objectGeneration);
});

test("a cached base is not reused from another bucket than the one whose index prepare selects", async () => {
  const { e, dir, commits } = stocked();
  // The regional index is gone, so prepare selects the other bucket's entry of the same generation.
  fs.rmSync(path.join(bucketsOf(e), "west", "objects", INDEX), { recursive: true, force: true });
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.bucket, "central");
  assert.equal(result.json.source, "bucket", "the base recorded from west was reused");
});

// One SHA-256 in hex with its last digit changed.
const otherDigest = (hex) => `${hex.slice(0, -1)}${hex.endsWith("0") ? "1" : "0"}`;

// One wrong value in the entry that both buckets' indexes name for the stored generation, and the refusal the download
// gives it in each bucket. The store's copy was recorded under the right values, so it must not stand for the entry:
// the warm run gives what a cold store gives, the two refusals and check-failed (exit 5).
for (const [fault, change, reason] of [
  [
    "compressed SHA-256",
    (entry) => {
      entry.database.sha256 = otherDigest(entry.database.sha256);
    },
    "compressed-digest",
  ],
  [
    "compressed size",
    (entry) => {
      entry.database.size += 1;
    },
    "compressed-digest",
  ],
  [
    "manifest SHA-256",
    (entry) => {
      entry.manifest.sha256 = otherDigest(entry.manifest.sha256);
    },
    "manifest-digest",
  ],
])
  test(`a cached base is not reused when the bucket index names another ${fault}: prepare refuses it, as a cold store does`, async () => {
    const { e, dir, commits } = stocked();
    for (const bucket of ["west", "central"]) await editEntry(e, bucket, change);
    const cold = run(["prepare", checkoutAt(dir, commits[2])], {
      ...e,
      CODEGRAPH_BASES_STORE: tmpdir("cgb-cold-store."),
    });
    assert.equal(cold.code, 5, `CONTROL: a cold store refuses the entry: ${cold.stdout}`);
    const checkout = checkoutAt(dir, commits[2]);
    const warm = run(["prepare", checkout], e);
    assert.notEqual(warm.json.source, "store", `the cached base was reused: ${warm.stdout}`);
    assert.equal(warm.code, 5, warm.stdout);
    assert.equal(warm.json.state, "check-failed");
    assert.deepEqual(
      warm.json.refused.map((r) => [r.bucket, r.reason]),
      [
        ["west", reason],
        ["central", reason],
      ]
    );
    assert.deepEqual(warm.json.refused, cold.json.refused, "the warm run refuses as the cold run");
    assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
  });

const sha256 = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

// The content hash of path's row in the files table of the database at file.
function rowHash(file, row) {
  const handle = new DatabaseSync(file, { readOnly: true });
  try {
    return handle.prepare("SELECT content_hash FROM files WHERE path = ?").get(row)?.content_hash;
  } finally {
    handle.close();
  }
}

// Changes one byte inside the row of a.ts in the store's database of generation, keeping the file's size: a.ts is the
// same at the base's commit (commits[1]) and at commits[2], so a checkout at commits[2] keeps that row as the copy it
// starts from has it (its sync skips the file). Returns { db, good, bad, size }: the database file, the row's hash
// before and after, and the file's size.
function spoilStoredRow(e, generation) {
  const base = path.join(
    e.CODEGRAPH_BASES_STORE,
    ENGINE,
    ...REPO.split("/"),
    String(ID),
    "bases",
    generation
  );
  const file = path.join(base, "codegraph.db");
  const good = rowHash(file, "a.ts");
  const bytes = fs.readFileSync(file);
  const at = bytes.indexOf(Buffer.from(good));
  assert.ok(
    at >= 0 && bytes.indexOf(Buffer.from(good), at + 1) < 0,
    "CONTROL: the hash is in the file once"
  );
  bytes[at] = good.startsWith("0") ? 0x31 : 0x30;
  fs.chmodSync(file, 0o600);
  fs.writeFileSync(file, bytes);
  fs.chmodSync(file, 0o400);
  const bad = rowHash(file, "a.ts");
  assert.notEqual(bad, good, "CONTROL: the stored row changed");
  return { db: file, good, bad, size: bytes.length };
}

test("a cached base whose database changed at the same size is not installed: prepare refuses the stored copy and downloads the entry (review 3-1)", async () => {
  const { e, dir, commits } = stocked();
  const entry = (await index(e, "west")).entries.at(-1);
  const spoiled = spoilStoredRow(e, entry.generation);
  assert.equal(spoiled.size, entry.raw.size, "CONTROL: the stored database kept the raw size");
  assert.notEqual(
    sha256(fs.readFileSync(spoiled.db)),
    entry.raw.sha256,
    "CONTROL: its digest changed"
  );
  const checkout = checkoutAt(dir, commits[2]);
  const result = run(["prepare", checkout], e);
  const installed = path.join(checkout, ".codegraph", "codegraph.db");
  assert.equal(
    fs.existsSync(installed) && rowHash(installed, "a.ts"),
    spoiled.good,
    `the changed stored database was installed: ${result.stdout}`
  );
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.state, "ready");
  assert.equal(result.json.source, "bucket", "the changed stored copy was reused");
  assert.deepEqual(
    result.json.refused,
    [{ generation: entry.generation, source: "store", bucket: "west", reason: "raw-digest" }],
    "the stored copy is refused for its raw digest, then the bucket's entry of the same generation is tried"
  );
  assert.equal(
    sha256(fs.readFileSync(spoiled.db)),
    entry.raw.sha256,
    "the store holds the bucket's verified bytes again"
  );
});

test("a cached base whose database changed at the same size, with no object left in either bucket, is refused and removed (review 3-1)", async () => {
  const { e, dir, commits } = stocked();
  const entry = (await index(e, "west")).entries.at(-1);
  const spoiled = spoilStoredRow(e, entry.generation);
  for (const bucket of ["west", "central"])
    fs.rmSync(path.join(bucketsOf(e), bucket, "objects", entry.database.object), {
      recursive: true,
      force: true,
    });
  const checkout = checkoutAt(dir, commits[2]);
  const result = run(["prepare", checkout], e);
  assert.equal(
    fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")),
    false,
    `the changed stored database was installed: ${result.stdout}`
  );
  assert.equal(result.code, 5, result.stdout);
  assert.equal(result.json.state, "check-failed");
  assert.deepEqual(
    result.json.refused.map((r) => [r.source, r.bucket, r.reason]),
    [
      ["store", "west", "raw-digest"],
      ["bucket", "west", "object-missing"],
      ["bucket", "central", "object-missing"],
    ]
  );
  assert.equal(
    fs.existsSync(path.dirname(spoiled.db)),
    false,
    "the store still holds the changed copy"
  );
});
