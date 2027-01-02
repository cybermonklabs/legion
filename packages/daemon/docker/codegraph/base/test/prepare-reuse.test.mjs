// When prepare takes a base from the pod store: only when the store's record of it names the bucket, the object
// generations, the raw size and the raw SHA-256 of the entry the bucket index names now (review H4). Else it downloads
// the entry, with its digest checks.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run } from "./helpers.mjs";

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
