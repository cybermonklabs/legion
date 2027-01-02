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

// A built base in dir and the arguments publish takes for it, of a commit with committer time committerTime.
function built(dir, backend, committerTime) {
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
      commit: crypto.randomBytes(20).toString("hex"),
      tree: crypto.randomBytes(20).toString("hex"),
      committerTime,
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

test("publish appends a newer commit, and gives an older one nothing and removes its objects, at compare-and-swap time", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const newer = built(dir, backend, 2000);
  assert.deepEqual(
    await publish(newer),
    { result: "published", entry: newer.generation },
    "CONTROL: the first base publishes"
  );
  const indexName = newer.names.index;
  // The older commit passed the check before its build; the index changed while it built.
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
