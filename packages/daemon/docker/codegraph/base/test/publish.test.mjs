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

// A read of the branch (publish's retip) that answers commit at readAt and counts its calls in reads.
function branchAt(commit, readAt, reads = []) {
  return () => {
    reads.push(readAt);
    return { commit, readAt };
  };
}

test("publish reads the branch again before it gives a commit nothing for an entry of a later tip fetch: a branch that still names the commit lists it newest, at the read's time (review finding 2)", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const listed = built(dir, backend, 2000);
  assert.equal((await publish(listed)).result, "published", "CONTROL: the first base publishes");
  // This build took its time (1000) before the listed one's; a read begun at 2500 finds the branch at its commit.
  const late = built(dir, backend, 1000);
  const reads = [];
  assert.deepEqual(await publish({ ...late, retip: branchAt(late.tip.commit, 2500, reads) }), {
    result: "published",
    entry: late.generation,
  });
  assert.equal(reads.length, 1, "one read of the branch");
  const index = (await readJson(backend, "west", listed.names.index)).value;
  assert.deepEqual(
    index.entries.map((e) => [e.generation, e.runSequence]),
    [
      [listed.generation, 2000],
      [late.generation, 2500],
    ]
  );
});

test("publish gives a commit nothing, and removes its objects, when the branch read again names another commit or cannot be read", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const listed = built(dir, backend, 2000);
  assert.equal((await publish(listed)).result, "published", "CONTROL: the first base publishes");
  const moved = built(dir, backend, 1000);
  const elsewhere = branchAt(crypto.randomBytes(20).toString("hex"), 2500);
  assert.deepEqual(await publish({ ...moved, retip: elsewhere }), { result: "superseded" });
  const unread = built(dir, backend, 1000);
  assert.deepEqual(await publish({ ...unread, retip: () => null }), { result: "superseded" });
  for (const base of [moved, unread])
    for (const part of ["manifest", "database"])
      assert.equal(await backend.stat("west", base.names[part]), null, `its ${part} is removed`);
  const index = (await readJson(backend, "west", listed.names.index)).value;
  assert.deepEqual(
    index.entries.map((e) => e.generation),
    [listed.generation]
  );
});

test("publish lists a commit the branch still names above an entry whose runSequence is ahead of the read's clock (review finding 2)", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  // The listed entry's builder had a clock ahead of this one's.
  const listed = built(dir, backend, 9000);
  assert.equal((await publish(listed)).result, "published", "CONTROL: the first base publishes");
  const late = built(dir, backend, 1000);
  assert.deepEqual(await publish({ ...late, retip: branchAt(late.tip.commit, 2500) }), {
    result: "published",
    entry: late.generation,
  });
  const [first, second] = (await readJson(backend, "west", listed.names.index)).value.entries;
  assert.deepEqual([first.generation, second.generation], [listed.generation, late.generation]);
  assert.ok(
    second.runSequence > first.runSequence,
    `the newest entry orders last by runSequence: ${first.runSequence}, ${second.runSequence}`
  );
});

test("publish gives a commit nothing above an entry of another commit from an earlier tip fetch when the branch read again names another commit or cannot be read, and removes its objects (review 3-2)", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const listed = built(dir, backend, 2000);
  assert.equal((await publish(listed)).result, "published", "CONTROL: the first base publishes");
  // These builds' fetches began after the listed one's (3000), and fetched a commit the branch no longer names.
  const stale = built(dir, backend, 3000);
  const reads = [];
  assert.deepEqual(
    await publish({ ...stale, retip: branchAt(listed.tip.commit, 3500, reads) }),
    { result: "superseded" },
    "a branch that names the listed commit"
  );
  assert.equal(reads.length, 1, "one read of the branch");
  const unread = built(dir, backend, 3000);
  assert.deepEqual(
    await publish({ ...unread, retip: () => null }),
    { result: "superseded" },
    "a read that fails"
  );
  for (const base of [stale, unread])
    for (const part of ["manifest", "database"])
      assert.equal(await backend.stat("west", base.names[part]), null, `its ${part} is removed`);
  assert.deepEqual(
    (await readJson(backend, "west", listed.names.index)).value.entries.map((e) => e.generation),
    [listed.generation]
  );
  // CONTROL: a branch that names the build's commit lists it newest, last by runSequence.
  const current = built(dir, backend, 3000);
  assert.deepEqual(await publish({ ...current, retip: branchAt(current.tip.commit, 3500) }), {
    result: "published",
    entry: current.generation,
  });
  const [first, second] = (await readJson(backend, "west", listed.names.index)).value.entries;
  assert.deepEqual([first.generation, second.generation], [listed.generation, current.generation]);
  assert.ok(second.runSequence > first.runSequence, "the newest entry orders last by runSequence");
});

test("publish reads the branch only when the newest usable entry names another commit", async () => {
  const dir = tmpdir();
  const backend = createFileBackend(path.join(dir, "buckets"));
  const reads = [];
  const first = built(dir, backend, 2000);
  assert.equal(
    (await publish({ ...first, retip: branchAt(first.tip.commit, 2500, reads) })).result,
    "published",
    "no index"
  );
  assert.deepEqual(reads, [], "no read of the branch over no index");
  const same = built(dir, backend, 3000, first.tip.commit);
  assert.equal(
    (await publish({ ...same, retip: branchAt(first.tip.commit, 3500, reads) })).result,
    "skipped",
    "the listed commit"
  );
  assert.deepEqual(reads, [], "no read of the branch for the listed commit");
  const later = built(dir, backend, 4000);
  assert.equal(
    (await publish({ ...later, retip: branchAt(later.tip.commit, 4500, reads) })).result,
    "published",
    "a later tip fetch of another commit"
  );
  assert.deepEqual(reads, [4500], "one read of the branch above an entry of another commit");
});
