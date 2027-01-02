import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { indexName, ROLE_NAME, usableEntries } from "../lib/model.mjs";
import { readJson } from "../lib/store.mjs";
import { commitWithdrawn, generationRecorded, withdrawnCommitName } from "../lib/withdraw.mjs";
import { env as toolEnv } from "./helpers.mjs";
import {
  BUCKETS,
  createFileBackend,
  fakeClock,
  fakeManager,
  image,
  LEGION,
  publishEntry,
  triggerOver,
  withdrawalMade,
  withdrawRunner,
} from "./trigger-world.mjs";

const E1 = "1".repeat(64);
const E2 = "2".repeat(64);
const C = "c".repeat(40);
const G1 = "0b5c6a52-5d1e-4c1a-9f7e-2d4b8c1e0f31";
const REGIONS = [BUCKETS.west, BUCKETS.central];
const onC = (engine, attempt) => ({ engine, commit: C, attempt });
const onG1 = (attempt) => ({ engine: E1, generation: G1, attempt });

const commitItem = (engine = E1) => ({
  repositoryId: String(LEGION.repositoryId),
  engine,
  commit: C,
  reason: "c-r20 trigger row",
  requestedBy: "tester",
});
const generationItem = (generation) => ({
  repositoryId: String(LEGION.repositoryId),
  engine: E1,
  generation,
  reason: "c-r20 trigger row",
  requestedBy: "tester",
});

// The production pair as files, legion's tip at C, and no engine to build: each pass runs the withdrawal items alone.
async function world(t) {
  const manager = await fakeManager({ clock: fakeClock() });
  t.after(() => manager.close());
  const e = toolEnv();
  const buckets = e.CODEGRAPH_BASES_BACKEND.slice("file://".length);
  const backend = createFileBackend(buckets);
  for (const bucket of REGIONS)
    await backend.upload(
      bucket,
      ROLE_NAME,
      { data: Buffer.from(`${JSON.stringify({ role: "production" })}\n`) },
      { ifGenerationMatch: 0 }
    );
  const runner = withdrawRunner({ buckets, env: e });
  return {
    backend,
    buckets,
    // One pass: what each Job it made withdraws, with its attempt, and its log events.
    async pass(withdrawals) {
      const before = manager.created.length;
      const records = [];
      await triggerOver({
        sources: [LEGION],
        engines: [],
        manager,
        backend,
        readTip: async () => ({ branch: "main", commit: C }),
        withdrawals,
        withdrawImage: image("9"),
        log: (record) => records.push(record),
      }).tick();
      return {
        made: manager.created.slice(before).map((made) => withdrawalMade(made.job)),
        events: records.map((record) => record.event),
      };
    },
    // Runs every active Job with the real withdraw: their outcomes.
    run: async () => (await manager.run(runner)).map((ran) => ran.type),
  };
}

const usable = async (backend, bucket, engine) =>
  usableEntries(
    (await readJson(backend, bucket, indexName(LEGION.repo, LEGION.repositoryId, engine)))?.value
  );

test("a commit withdrawal that wrote both commit marks and failed before the west index is tried again", async (t) => {
  const w = await world(t);
  for (const bucket of REGIONS) await publishEntry(w.backend, bucket, LEGION, E1, C, 1);
  const item = commitItem();
  assert.deepEqual((await w.pass([item])).made, [onC(E1, 1)]);
  // withdraw writes west's commit mark, then fails at west's index, then marks central.
  const westIndex = path.join(
    w.buckets,
    BUCKETS.west,
    "objects",
    indexName(LEGION.repo, LEGION.repositoryId, E1)
  );
  fs.chmodSync(westIndex, 0o555);
  t.after(() => fs.chmodSync(westIndex, 0o755));
  assert.deepEqual(await w.run(), ["Failed"]);
  for (const bucket of REGIONS)
    assert.equal(
      await commitWithdrawn(w.backend, bucket, LEGION.repo, LEGION.repositoryId, C),
      true,
      `${bucket} holds the commit mark`
    );
  assert.equal((await usable(w.backend, BUCKETS.west, E1)).length, 1, "west still lists C usable");
  assert.deepEqual(
    (await w.pass([item])).made,
    [onC(E1, 2)],
    "the next pass makes the next attempt"
  );
  fs.chmodSync(westIndex, 0o755);
  assert.deepEqual(await w.run(), ["Complete"]);
  assert.deepEqual(await w.pass([item]), { made: [], events: ["withdrawn"] });
});

test("a commit mark that one engine's withdrawal wrote leaves another engine's item of that commit to do", async (t) => {
  const w = await world(t);
  for (const engine of [E1, E2])
    for (const bucket of REGIONS) await publishEntry(w.backend, bucket, LEGION, engine, C, 1);
  const first = commitItem(E1);
  const second = commitItem(E2);
  assert.deepEqual((await w.pass([first])).made, [onC(E1, 1)]);
  assert.deepEqual(await w.run(), ["Complete"]);
  assert.equal((await usable(w.backend, BUCKETS.west, E2)).length, 1, "E2 still lists C usable");
  assert.deepEqual(
    await w.pass([first, second]),
    {
      made: [onC(E2, 1)],
      events: ["withdrawn", "withdrawal-created"],
    },
    "the E2 item of C gets its Job"
  );
  assert.deepEqual(await w.run(), ["Complete"]);
  assert.deepEqual(await w.pass([first, second]), { made: [], events: ["withdrawn", "withdrawn"] });
});

for (const [label, item, on, marked, tombstone] of [
  [
    "commit",
    commitItem(),
    (attempt) => onC(E1, attempt),
    (w, bucket) => commitWithdrawn(w.backend, bucket, LEGION.repo, LEGION.repositoryId, C),
    (index) => index.withdrawnCommits.includes(C),
  ],
  [
    "generation",
    generationItem(G1),
    onG1,
    (w, bucket) => generationRecorded(w.backend, bucket, LEGION.repo, LEGION.repositoryId, E1, G1),
    (index) => index.withdrawn.includes(G1),
  ],
])
  test(`a ${label} withdrawal that wrote both marks and no west index, whose west index write failed, is tried again`, async (t) => {
    const w = await world(t);
    const name = indexName(LEGION.repo, LEGION.repositoryId, E1);
    assert.deepEqual((await w.pass([item])).made, [on(1)], "no mark and no index: not done");
    const obstruction = path.join(w.buckets, BUCKETS.west, "objects", name);
    fs.mkdirSync(path.dirname(obstruction), { recursive: true });
    fs.writeFileSync(obstruction, "not an object\n");
    assert.deepEqual(await w.run(), ["Failed"]);
    fs.rmSync(obstruction);
    for (const bucket of REGIONS)
      assert.equal(await marked(w, bucket), true, `${bucket} holds the mark`);
    assert.equal(await readJson(w.backend, BUCKETS.west, name), null, "west has no index");
    assert.ok(
      tombstone((await readJson(w.backend, BUCKETS.central, name)).value),
      "central's index holds the tombstone"
    );
    assert.deepEqual(await w.pass([item]), { made: [on(2)], events: ["withdrawal-created"] });
    assert.deepEqual(await w.run(), ["Complete"]);
    assert.ok(tombstone((await readJson(w.backend, BUCKETS.west, name)).value), "west's index too");
    assert.deepEqual(await w.pass([item]), { made: [], events: ["withdrawn"] });
  });

test("a generation withdrawal writes its tombstone into a bucket that had no index of the engine, and is then done", async (t) => {
  const w = await world(t);
  await publishEntry(w.backend, BUCKETS.west, LEGION, E1, C, 1, G1);
  const item = generationItem(G1);
  assert.deepEqual((await w.pass([item])).made, [onG1(1)]);
  assert.deepEqual(await w.run(), ["Complete"]);
  const central = await readJson(
    w.backend,
    BUCKETS.central,
    indexName(LEGION.repo, LEGION.repositoryId, E1)
  );
  assert.deepEqual(central.value.withdrawn, [G1], "central's new index holds the tombstone");
  assert.deepEqual(await w.pass([item]), { made: [], events: ["withdrawn"] });
  assert.deepEqual(await w.pass([item]), { made: [], events: ["withdrawn"] });
});

test("a generation item is done only where its withdrawal record is written, though no bucket holds an index", async (t) => {
  const w = await world(t);
  const item = generationItem(G1);
  assert.deepEqual(await w.pass([item]), {
    made: [onG1(1)],
    events: ["withdrawal-created"],
  });
  assert.deepEqual(await w.run(), ["Complete"]);
  for (const bucket of REGIONS)
    assert.equal(
      await generationRecorded(w.backend, bucket, LEGION.repo, LEGION.repositoryId, E1, G1),
      true,
      `${bucket} holds the withdrawal record`
    );
  assert.deepEqual(await w.pass([item]), { made: [], events: ["withdrawn"] });
});

test("a stored index that is not an index is a read error, not an empty index", async (t) => {
  const w = await world(t);
  const item = generationItem(G1);
  assert.deepEqual((await w.pass([item])).made, [onG1(1)]);
  assert.deepEqual(await w.run(), ["Complete"]);
  assert.deepEqual(await w.pass([item]), { made: [], events: ["withdrawn"] });
  await w.backend.upload(BUCKETS.west, indexName(LEGION.repo, LEGION.repositoryId, E1), {
    data: Buffer.from('{"unexpected":true}\n'),
  });
  assert.deepEqual(await w.pass([item]), {
    made: [onG1(2)],
    events: ["withdrawn-unreadable", "withdrawal-created"],
  });
});

test("withdraw records the exact reason and requester of the item, through Kubernetes' argument expansion", async (t) => {
  const w = await world(t);
  const item = {
    ...commitItem(),
    reason: `--reason $ $$ $(POD_UID) $$(POD_UID) "double" 'single'\nsecond line $`,
    requestedBy: "--requested-by $(POD_NAMESPACE)$$(x)$",
  };
  assert.deepEqual((await w.pass([item])).made, [onC(E1, 1)]);
  assert.deepEqual(await w.run(), ["Complete"]);
  for (const bucket of REGIONS) {
    const mark = await readJson(
      w.backend,
      bucket,
      withdrawnCommitName(LEGION.repo, LEGION.repositoryId, C)
    );
    assert.deepEqual(
      [mark.value.reason, mark.value.requestedBy],
      [item.reason, item.requestedBy],
      bucket
    );
  }
});
