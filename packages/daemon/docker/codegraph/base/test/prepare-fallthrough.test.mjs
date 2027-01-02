// After an object failure (a missing object, a digest refusal, a download error) prepare goes on to the same
// generation in the other region's bucket, then to the next candidate (review M1).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { bucketsOf, flipByte, HISTORY, index, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run } from "./helpers.mjs";

// Removes the object generation from bucket, as a lifecycle rule or a lost write leaves it.
function removeObject(e, bucket, object, generation) {
  const file = path.join(bucketsOf(e), bucket, "objects", object, String(generation));
  fs.rmSync(file, { force: true });
  fs.rmSync(`${file}.meta`, { force: true });
}

test("a missing database object in the preferred region falls through to the same generation in the other bucket", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const west = (await index(e, "west")).entries.at(-1);
  removeObject(e, "west", west.database.object, west.database.objectGeneration);
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.state, "ready");
  assert.equal(result.json.bucket, "central");
  assert.equal(result.json.region, "us-central1");
  assert.equal(result.json.generation, west.generation);
  assert.deepEqual(
    result.json.refused.map((r) => [r.bucket, r.reason]),
    [["west", "object-missing"]]
  );
});

test("a digest refusal in the preferred region falls through to the other bucket's copy", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const west = (await index(e, "west")).entries.at(-1);
  flipByte(e, "west", west.database.object, west.database.objectGeneration);
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.bucket, "central");
  assert.equal(result.json.generation, west.generation);
  assert.deepEqual(
    result.json.refused.map((r) => [r.bucket, r.reason]),
    [["west", "compressed-digest"]]
  );
});

test("when both regions lack the newest base's object, prepare installs the next candidate", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  for (const bucket of ["west", "central"]) {
    const newest = (await index(e, bucket)).entries.at(-1);
    removeObject(e, bucket, newest.manifest.object, newest.manifest.objectGeneration);
  }
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.baseCommit, commits[0]);
  assert.equal(result.json.refused.length, 2, JSON.stringify(result.json.refused));
});

test("a cached base recorded from the other region's bucket is used when both buckets' database objects are unreadable", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const west = (await index(e, "west")).entries.at(-1);
  const central = (await index(e, "central")).entries.at(-1);
  // The first checkout falls through to central, so the store records its base as central's.
  removeObject(e, "west", west.database.object, west.database.objectGeneration);
  const first = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(first.code, 0, first.stdout);
  assert.equal(first.json.bucket, "central", "CONTROL: the store's copy came from central");
  assert.equal(first.json.source, "bucket");
  removeObject(e, "central", central.database.object, central.database.objectGeneration);
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.state, "ready");
  assert.equal(result.json.source, "store");
  assert.equal(result.json.bucket, "central");
  assert.equal(result.json.region, "us-central1");
  assert.equal(result.json.generation, central.generation);
  assert.equal(result.json.objectGeneration, central.database.objectGeneration);
});
