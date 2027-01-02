// gc and the reader records of shared-page containers that name their base by the store path (base_ref "path"): a
// record keeps its base while its container is in place, and a record whose container is not yet in place stays while
// a pod step holds its generation (prepare writes the record before it moves the container into place).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { collectRepository, readersDir, recordReader, repositoryDir } from "../lib/podstore.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { tmpdir } from "./helpers.mjs";
import { fakeBase, gen, generationsIn, holdBase } from "./store-helpers.mjs";

function world() {
  const store = path.join(tmpdir("cgb-readers."), "store");
  for (const n of [1, 2, 3]) fakeBase(store, gen(n), n);
  const container = path.join(
    tmpdir("cgb-checkout."),
    ".codegraph",
    "codegraph.db.cgcow-0123456789abcdef0123456789abcdef"
  );
  return { store, repoDir: repositoryDir(store, ENGINE, REPO, ID), container };
}

function records(repoDir) {
  try {
    return fs.readdirSync(readersDir(repoDir)).filter((n) => n.endsWith(".json"));
  } catch {
    return [];
  }
}

function place(container) {
  fs.mkdirSync(path.dirname(container), { recursive: true });
  fs.writeFileSync(container, "container");
}

test("gc keeps a base that a record names while the record's container is in place, and drops both after it", async () => {
  const { store, repoDir, container } = world();
  place(container);
  recordReader(repoDir, { generation: gen(1), container });
  await collectRepository(store, REPO, ID);
  assert.deepEqual(generationsIn(store), [gen(1), gen(3)], "the newest (3) and the read (1) stay");
  assert.equal(records(repoDir).length, 1);
  fs.rmSync(container);
  await collectRepository(store, REPO, ID);
  assert.deepEqual(
    generationsIn(store),
    [gen(3)],
    "CONTROL: a record whose container is gone keeps nothing"
  );
  assert.deepEqual(records(repoDir), [], "and gc deletes it");
});

test("a record whose container is not yet in place stays while its generation is held, then keeps its base", async () => {
  const { store, repoDir, container } = world();
  recordReader(repoDir, { generation: gen(1), container });
  const hold = await holdBase(store, gen(1));
  try {
    await collectRepository(store, REPO, ID);
    assert.deepEqual(generationsIn(store), [gen(1), gen(3)], "the held (1) stays");
    assert.equal(records(repoDir).length, 1, "the record of a container still in staging stays");
    place(container);
  } finally {
    hold.child.kill("SIGTERM");
    await hold.ended;
  }
  await collectRepository(store, REPO, ID);
  assert.deepEqual(
    generationsIn(store),
    [gen(1), gen(3)],
    "after the hold, the record keeps the base"
  );
  fs.rmSync(container);
  await collectRepository(store, REPO, ID);
  assert.deepEqual(generationsIn(store), [gen(3)]);
  assert.deepEqual(records(repoDir), []);
});
