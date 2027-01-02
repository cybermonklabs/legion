// A tree installed by an earlier version of the service (its ready record has no current format) is not ready for this
// one: it was made without the checks this version makes before an install (a fresh .codegraph directory, the full
// receipt of a prefetched base, the commit's own tree in Git), so it answers nothing, and a restart removes it. The
// repository's other state stays: head sightings, builds, the longest build, the Git stores (review finding F02).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createStore } from "../src/store.mjs";
import { tmpdir } from "./helpers.mjs";

const ID = 1146927990;
const OLD = "a".repeat(40);
const NEW = "b".repeat(40);

// A tree of commit as an install writes it, with ready as its ready record.
function plantTree(store, commit, ready) {
  const base = store.treeBase(ID, commit);
  fs.mkdirSync(path.join(base, "legion", ".codegraph"), { recursive: true });
  fs.writeFileSync(path.join(base, "legion", ".codegraph", "codegraph.db"), "db");
  fs.writeFileSync(path.join(base, "ready.json"), `${JSON.stringify(ready)}\n`);
}

// A ready record as the service before this change wrote it: no format field.
const earlier = (commit) => ({
  repositoryId: ID,
  commit,
  name: "legion",
  source: "bucket",
  database: { sha256: "0".repeat(64), size: 2 },
  readyAt: new Date(0).toISOString(),
  installId: "11111111-2222-3333-4444-555555555555",
  base: { generation: "1" },
});

function installNew(store, commit) {
  const staging = store.newStaging(ID, commit);
  fs.mkdirSync(path.join(staging, "legion"));
  const dbFile = path.join(staging, "content.db");
  fs.writeFileSync(dbFile, "new");
  return store.install({
    repositoryId: ID,
    commit,
    name: "legion",
    staging,
    dbFile,
    source: "build",
  });
}

test("a tree whose ready record an earlier version wrote is not ready, and a restart removes it alone", async () => {
  const root = tmpdir("cgq-data.");
  const store = createStore({ dataRoot: root });
  plantTree(store, OLD, earlier(OLD));
  installNew(store, NEW);
  store.noteDefaultHead(ID, OLD);
  store.noteBuild(ID, { commit: NEW, ms: 900_000 });
  fs.mkdirSync(path.join(store.objectsPath(ID), "objects"), { recursive: true });
  const kept = ["heads.json", "builds.json", "longest-build.json"].map((n) =>
    path.join(root, "trees", String(ID), n)
  );

  assert.equal(store.readReady(ID, OLD), null, "the earlier version's tree answers nothing");
  assert.deepEqual(
    store.listReady(ID).map((r) => r.commit),
    [NEW],
    "only this version's install is listed as ready"
  );
  assert.equal(
    store.readReady(ID, NEW)?.commit,
    NEW,
    "the control: this version's install is ready"
  );

  const restarted = createStore({ dataRoot: root });
  await restarted.cleanWork();
  assert.equal(
    fs.existsSync(restarted.treeBase(ID, OLD)),
    false,
    "the earlier tree is removed at the restart"
  );
  assert.equal(
    restarted.readReady(ID, NEW)?.commit,
    NEW,
    "this version's install stays ready across the restart"
  );
  for (const file of kept) assert.ok(fs.existsSync(file), `${path.basename(file)} is kept`);
  assert.ok(fs.existsSync(restarted.objectsPath(ID)), "the Git object store is kept");
  assert.equal(restarted.longestBuild(ID)?.ms, 900_000);
  assert.deepEqual(
    restarted.defaultHeads(ID).map((h) => h.commit),
    [OLD],
    "the head sightings are kept"
  );
});

test("an install over an earlier version's tree of the same commit replaces it", () => {
  const store = createStore({ dataRoot: tmpdir("cgq-data.") });
  plantTree(store, OLD, earlier(OLD));
  const ready = installNew(store, OLD);
  assert.equal(ready.source, "build", "the new install, not the earlier record, is returned");
  assert.equal(store.readReady(ID, OLD)?.installId, ready.installId);
  assert.equal(
    fs.readFileSync(
      path.join(store.treeBase(ID, OLD), "legion", ".codegraph", "codegraph.db"),
      "utf8"
    ),
    "new"
  );
});
