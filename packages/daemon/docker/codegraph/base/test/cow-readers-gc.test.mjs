// gc and the reader records of shared-page containers that name their base by the store path (base_ref "path"): a
// record keeps its base while the pointer in its container's directory names the container, and for READER_GRACE_MS
// after the container's path went (a moved checkout); a container in place that no pointer names keeps nothing; a
// record whose container is not yet in place stays while a pod step holds its generation (prepare writes the record
// before it publishes the container).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import {
  collectRepository,
  READER_GRACE_MS,
  readersDir,
  recordReader,
  repositoryDir,
} from "../lib/podstore.mjs";
import { POINTER_MAGIC } from "./cow.mjs";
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

// The container in its index directory, and the pointer there that names it.
function place(container) {
  fs.mkdirSync(path.dirname(container), { recursive: true });
  fs.writeFileSync(container, "container");
  const id = container.slice(-32);
  fs.writeFileSync(
    path.join(path.dirname(container), "codegraph.db"),
    `${POINTER_MAGIC}${path.basename(container)}\n${id}\n`
  );
}

// Sets the mtime of every record to just past the grace period, as if gc last saw it live that long ago.
function expire(repoDir) {
  const then = new Date(Date.now() - READER_GRACE_MS - 60_000);
  for (const name of records(repoDir))
    fs.utimesSync(path.join(readersDir(repoDir), name), then, then);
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
    [gen(1), gen(3)],
    "within the grace period, a moved container keeps it"
  );
  expire(repoDir);
  await collectRepository(store, REPO, ID);
  assert.deepEqual(
    generationsIn(store),
    [gen(3)],
    "CONTROL: a record whose container is gone past the grace period keeps nothing"
  );
  assert.deepEqual(records(repoDir), [], "and gc deletes it");
});

test("a container in place that no pointer names keeps nothing: an index replaced it, or its prepare died", async () => {
  const { store, repoDir, container } = world();
  place(container);
  recordReader(repoDir, { generation: gen(1), container });
  fs.writeFileSync(
    path.join(path.dirname(container), "codegraph.db"),
    `${POINTER_MAGIC}codegraph.db.cgcow-${"f".repeat(32)}\n${"f".repeat(32)}\n`
  );
  await collectRepository(store, REPO, ID);
  assert.deepEqual(generationsIn(store), [gen(3)]);
  assert.deepEqual(records(repoDir), []);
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
  expire(repoDir);
  await collectRepository(store, REPO, ID);
  assert.deepEqual(generationsIn(store), [gen(3)]);
  assert.deepEqual(records(repoDir), []);
});
