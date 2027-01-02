// The repository list a pod holds (review H1, R10): refreshSources reads v1/sources.json from the regional bucket, then
// the other, each within a time limit; it writes the held copy only over a lower revision, under the store's list lock;
// it returns the newest of the baked, held and bucket lists. prepare's own read writes the held copy the same way.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { createGcsBackend } from "../lib/gcs.mjs";
import { readSources, refreshSources } from "../lib/prepare.mjs";
import { env, LISTED, tmpdir } from "./helpers.mjs";
import { stalledStorage } from "./stalled-storage.mjs";

const NEWER = { repositoryId: 42, repo: "github.com/theorem-labs/newer", defaultBranch: "main" };
const revision = (n, extra = []) => ({ revision: n, sources: [...LISTED.sources, ...extra] });
const ORDER = [
  { region: "us-west1", bucket: "west" },
  { region: "us-central1", bucket: "central" },
];

function held(root) {
  return JSON.parse(fs.readFileSync(path.join(root, "sources.json"), "utf8"));
}

function hold(root, list) {
  fs.mkdirSync(root, { recursive: true });
  fs.writeFileSync(path.join(root, "sources.json"), JSON.stringify(list));
}

async function publishList(e, bucket, list) {
  const backend = createFileBackend(e.CODEGRAPH_BASES_BACKEND.slice("file://".length));
  const live = await backend.stat(bucket, "v1/sources.json");
  await backend.upload(
    bucket,
    "v1/sources.json",
    { data: Buffer.from(JSON.stringify(list)) },
    { ifGenerationMatch: live ? live.generation : 0 }
  );
}

test("a delayed read of an older list revision does not overwrite a newer held one", async () => {
  const root = tmpdir();
  let answer;
  const gate = new Promise((resolve) => {
    answer = resolve;
  });
  let asked;
  const reading = new Promise((resolve) => {
    asked = resolve;
  });
  // The bucket read of revision 4 is delayed; meanwhile another reader holds revision 5.
  const backend = {
    async read() {
      asked();
      await gate;
      return { data: Buffer.from(JSON.stringify(revision(4))), generation: 1 };
    },
  };
  const pending = readSources({ backend, order: ORDER, config: { sources: LISTED }, root });
  await reading;
  hold(root, revision(5, [NEWER]));
  answer();
  const got = await pending;
  assert.equal(held(root).revision, 5, "the held list went back to revision 4");
  assert.equal(got.revision, 5);
});

test("refreshSources takes a newer bucket list and holds it; an older one changes nothing", async () => {
  const e = env();
  await publishList(e, "west", revision(7, [NEWER]));
  const fresh = await refreshSources(e, { timeoutMs: 5000 });
  assert.equal(fresh.from, "bucket");
  assert.equal(fresh.sources.revision, 7);
  assert.equal(held(e.CODEGRAPH_BASES_STORE).revision, 7);
  await publishList(e, "west", revision(6));
  const older = await refreshSources(e);
  assert.equal(older.from, "held");
  assert.equal(older.sources.revision, 7);
  assert.equal(held(e.CODEGRAPH_BASES_STORE).revision, 7);
});

test("refreshSources reads the other bucket when the regional one has no list", async () => {
  const e = env();
  await publishList(e, "central", revision(3));
  const got = await refreshSources(e);
  assert.equal(got.from, "bucket");
  assert.equal(got.sources.revision, 3);
});

test("with no bucket readable, refreshSources gives the newest of the held and baked lists", async () => {
  const e = env({ CODEGRAPH_BASES_BACKEND: `file://${path.join(tmpdir(), "none")}` });
  const baked = await refreshSources(e);
  assert.equal(baked.from, "baked");
  assert.equal(baked.sources.revision, LISTED.revision);
  hold(e.CODEGRAPH_BASES_STORE, revision(9));
  const kept = await refreshSources(e);
  assert.equal(kept.from, "held");
  assert.equal(kept.sources.revision, 9);
});

test("a bucket read that does not answer within the time limit gives the held list", async () => {
  const root = tmpdir();
  hold(root, revision(4));
  const backend = { read: () => new Promise(() => {}) };
  const started = Date.now();
  const got = await readSources({
    backend,
    order: ORDER,
    config: { sources: LISTED },
    root,
    timeoutMs: 200,
  });
  assert.ok(Date.now() - started < 3000, `took ${Date.now() - started} ms`);
  assert.equal(got.revision, 4);
});

test("a bucket list read past the time limit gives null and closes its storage request", async () => {
  const storage = await stalledStorage();
  try {
    const root = tmpdir();
    hold(root, revision(4));
    const backend = createGcsBackend({ endpoint: storage.endpoint, token: async () => "t" });
    const started = Date.now();
    const got = await readSources({
      backend,
      order: ORDER,
      config: { sources: LISTED },
      root,
      timeoutMs: 200,
    });
    const took = Date.now() - started;
    assert.equal(got.revision, 4, "the held list, since neither bucket answered");
    assert.ok(took < 10_000, `took ${took} ms`);
    assert.deepEqual(
      storage.requests.map((r) => r.split("/o/")[0]),
      ["GET /storage/v1/b/west", "GET /storage/v1/b/central"],
      "one list read of each bucket"
    );
    for (const [i, bucket] of ["west", "central"].entries())
      assert.notEqual(
        await storage.closed(i, 10_000),
        "open",
        `the list read of ${bucket} left its storage request open 10 s past its time limit`
      );
  } finally {
    await storage.close();
  }
});

test("a store the pod cannot write still gives the bucket's list", async () => {
  const blocker = path.join(tmpdir(), "a-file");
  fs.writeFileSync(blocker, "");
  const e = env({ CODEGRAPH_BASES_STORE: path.join(blocker, "store") });
  await publishList(e, "west", revision(8));
  const got = await refreshSources(e);
  assert.deepEqual([got.from, got.sources.revision], ["bucket", 8]);
});
