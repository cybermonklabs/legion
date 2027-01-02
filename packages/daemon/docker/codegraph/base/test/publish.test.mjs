// Rows for publish, the compare-and-swap that appends a built base to one bucket's index.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { publish } from "../lib/build.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { emptyIndex, objectNames } from "../lib/model.mjs";
import { readJson, updateJson } from "../lib/store.mjs";
import { tmpdir } from "./helpers.mjs";

const REPO = "github.com/cybermonklabs/legion";
const ID = 1146927990;
const HASH = "a".repeat(64);
const ENGINE = { cli: "1.6.4", settings: {} };

function sha(bytes) {
  return crypto.createHash("sha256").update(bytes).digest("hex");
}

// A built base in dir and the arguments publish takes for it: commit (a new one when not given), whose tip the builder
// fetched at observedAt (milliseconds).
function built(dir, backend, observedAt, commit = crypto.randomBytes(20).toString("hex")) {
  const generation = crypto.randomUUID();
  const compressed = path.join(dir, `${generation}.zst`);
  const bytes = crypto.randomBytes(64);
  fs.writeFileSync(compressed, bytes);
  const manifestBytes = Buffer.from(`{"generation":"${generation}"}\n`);
  return {
    backend,
    bucket: "west",
    names: objectNames(REPO, ID, HASH, generation),
    manifestBytes,
    manifestDigest: { size: manifestBytes.length, sha256: sha(manifestBytes) },
    compressed,
    packed: { size: bytes.length, sha256: sha(bytes) },
    raw: { size: 128, sha256: "b".repeat(64) },
    tip: {
      commit,
      tree: crypto.randomBytes(20).toString("hex"),
      observedAt,
    },
    generation,
    created: new Date().toISOString(),
    job: "cgb-test",
    opts: { repo: REPO, repositoryId: ID },
    engine: ENGINE,
    hash: HASH,
    config: { sources: { revision: 1, sources: [] } },
  };
}

test("publish appends a later tip fetch, and gives an earlier one nothing and removes its objects, at compare-and-swap time", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const newer = built(dir, backend, 2000);
  assert.deepEqual(
    await publish(newer),
    { result: "published", entry: newer.generation },
    "CONTROL: the first base publishes"
  );
  const indexName = newer.names.index;
  // The earlier fetch passed the check before its build; the index changed while it built.
  const older = built(dir, backend, 1000);
  assert.deepEqual(await publish(older), { result: "superseded" });
  const index = (await readJson(backend, "west", indexName)).value;
  assert.deepEqual(
    index.entries.map((e) => e.generation),
    [newer.generation]
  );
  assert.equal(
    await backend.stat("west", older.names.manifest),
    null,
    "the superseded manifest is removed"
  );
  assert.equal(
    await backend.stat("west", older.names.database),
    null,
    "the superseded database is removed"
  );
  assert.notEqual(
    await backend.stat("west", newer.names.database),
    null,
    "CONTROL: the published database stays"
  );
  const same = built(dir, backend, 2000);
  assert.deepEqual(
    await publish(same),
    { result: "superseded" },
    "an equal runSequence is not newer"
  );
  const newest = built(dir, backend, 3000);
  assert.equal((await publish(newest)).result, "published");
  const after = (await readJson(backend, "west", indexName)).value;
  assert.deepEqual(
    after.entries.map((e) => e.runSequence),
    [2000, 3000]
  );
});

test("publish ignores a withdrawn newer entry when it orders a commit", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const first = built(dir, backend, 2000);
  await publish(first);
  await updateJson(backend, "west", first.names.index, (index) => ({
    ...(index ?? emptyIndex(null)),
    withdrawn: [first.generation],
  }));
  const older = built(dir, backend, 1000);
  assert.equal((await publish(older)).result, "published");
});

test("publish skips at compare-and-swap time when the newest usable entry already names the commit, and removes its objects", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const first = built(dir, backend, 2000);
  assert.equal((await publish(first)).result, "published", "CONTROL: the first base publishes");
  // A second builder fetched the same tip later and passed its check before the first one published.
  const again = built(dir, backend, 3000, first.tip.commit);
  assert.deepEqual(await publish(again), { result: "skipped", entry: first.generation });
  const index = (await readJson(backend, "west", first.names.index)).value;
  assert.deepEqual(
    index.entries.map((e) => e.generation),
    [first.generation]
  );
  assert.equal(await backend.stat("west", again.names.manifest), null, "its manifest is removed");
  assert.equal(await backend.stat("west", again.names.database), null, "its database is removed");
  // A withdrawn entry of the commit is not usable: the same commit publishes again.
  await updateJson(backend, "west", first.names.index, (current) => ({
    ...current,
    withdrawn: [first.generation],
  }));
  const rebuilt = built(dir, backend, 4000, first.tip.commit);
  assert.deepEqual(await publish(rebuilt), { result: "published", entry: rebuilt.generation });
});

// Deletes the object generation of part ("manifest" or "database") of the index entry of built, as a lifecycle rule or
// a lost write leaves it.
async function deleteObject(backend, built, part) {
  const index = (await readJson(backend, "west", built.names.index)).value;
  const entry = index.entries.find((e) => e.generation === built.generation);
  await backend.remove("west", entry[part].object, { generation: entry[part].objectGeneration });
}

test("publish at compare-and-swap time passes over a newest entry whose object is gone: the same commit publishes, and the dead entry moves to retired", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const first = built(dir, backend, 2000);
  assert.equal((await publish(first)).result, "published", "CONTROL: the first base publishes");
  await deleteObject(backend, first, "database");
  // No push: a later Job for the same tip.
  const again = built(dir, backend, 3000, first.tip.commit);
  const before = Date.now();
  assert.deepEqual(await publish(again), { result: "published", entry: again.generation });
  const index = (await readJson(backend, "west", first.names.index)).value;
  assert.deepEqual(
    index.entries.map((e) => e.generation),
    [again.generation],
    "one usable entry of the commit"
  );
  assert.deepEqual(
    index.retired.map((r) => [r.generation, r.runSequence]),
    [[first.generation, 2000]]
  );
  assert.ok(Date.parse(index.retired[0].leftAt) >= before - 1000);
  // CONTROL: an entry whose objects live is still the newest usable one.
  const third = built(dir, backend, 4000, first.tip.commit);
  assert.deepEqual(await publish(third), { result: "skipped", entry: again.generation });
});

test("publish orders against the newest entry whose objects live: a dead later entry supersedes nothing", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const usable = built(dir, backend, 2000);
  assert.equal((await publish(usable)).result, "published");
  const late = built(dir, backend, 9000);
  assert.equal((await publish(late)).result, "published");
  await deleteObject(backend, late, "manifest");
  const next = built(dir, backend, 5000);
  assert.deepEqual(await publish(next), { result: "published", entry: next.generation });
  // CONTROL: against a usable entry from a later fetch, the same build is superseded.
  const alive = built(dir, backend, 9500);
  assert.equal((await publish(alive)).result, "published");
  assert.deepEqual(await publish(built(dir, backend, 7000)), { result: "superseded" });
});
