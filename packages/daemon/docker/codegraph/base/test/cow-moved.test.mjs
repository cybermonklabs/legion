// A moved checkout whose shared-page index names its base by the store's path (base_ref "path", PRCReview): its reader
// record names the container's old path. gc keeps the base for READER_GRACE_MS after that path went, and the next
// codegraph read through the image's launcher rewrites the record at the new path, so gc keeps the base after the grace
// too. With no read in that time, gc deletes the base, the index fails with "cgcow: base missing", and the next
// prepare installs it again. A read whose rewrite finds the store lock busy through its whole wait says so in one line
// on stderr, and is the same case (PagesLead, PRCReview at b94886c7).
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { collectRepository } from "../lib/podstore.mjs";
import {
  expireReaders,
  layerDir,
  pathEnv,
  query,
  readerRecords,
  storedGenerations,
} from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, FAKE_CLI, repo, run, tmpdir } from "./helpers.mjs";
import { REAL } from "./mutant.mjs";
import { lockStore, seedDirect } from "./store-helpers.mjs";
import { launcherImage } from "./stub-argv/rows.mjs";

// A checkout prepared in path mode from the first commit's base, with a newer base in the store, so only its record
// keeps the first base.
async function prepared() {
  const e = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], e);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const newer = publish(e, dir, commits[1]);
  assert.equal(newer.code, 0, newer.stderr);
  await seedDirect(e, newer.json.generation, e.CODEGRAPH_BASES_STORE);
  const moved = path.join(tmpdir("cgb-moved."), "checkout");
  fs.renameSync(checkout, moved);
  return { e, moved, generation: first.json.generation };
}

// The image's codegraph (the launcher) with the fake CLI as CodeGraph's and the layer in libexec/cgcow.
function codegraph(e) {
  const { codegraph: launcher, lock } = launcherImage(REAL.root);
  const libexec = path.join(path.dirname(path.dirname(launcher)), "libexec");
  fs.rmSync(path.join(libexec, "codegraph"));
  fs.symlinkSync(FAKE_CLI, path.join(libexec, "codegraph"));
  fs.mkdirSync(path.join(libexec, "cgcow"));
  for (const name of ["cgcow.so", "preload.cjs"])
    fs.symlinkSync(path.join(layerDir(), name), path.join(libexec, "cgcow", name));
  return (args, cwd) => {
    const r = spawnSync(launcher, args, {
      cwd,
      env: { ...e, CODEGRAPH_BASE_NODE: process.execPath, CODEGRAPH_BUILD_LOCK: lock },
      encoding: "utf8",
    });
    return { code: r.status, out: `${r.stdout}${r.stderr}` };
  };
}

test("gc right after a path-mode checkout moved keeps the base that its container reads", async () => {
  const { e, moved } = await prepared();
  assert.equal(query(moved).code, 0, "CONTROL: the moved checkout reads its base");
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  const result = query(moved);
  assert.equal(result.code, 0, result.out);
});

test("a codegraph read in the moved checkout rewrites its record, so gc keeps the base past the grace period", async () => {
  const { e, moved, generation } = await prepared();
  const read = codegraph(e)(["query", moved], moved);
  assert.equal(read.code, 0, read.out);
  const records = readerRecords(e, ENGINE, ID);
  assert.deepEqual(
    records.map((r) => [r.generation, path.dirname(path.dirname(r.container))]),
    [[generation, moved]],
    "the read rewrote the record at the new path and deleted the old one"
  );
  assert.equal(
    fs.readFileSync(path.join(moved, ".codegraph", "base-reader"), "utf8"),
    `${path.join(moved, ".codegraph")}\n`
  );
  expireReaders(e);
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  assert.ok(
    storedGenerations(e, ENGINE, ID).includes(generation),
    "gc deleted the base the moved index reads"
  );
  const again = codegraph(e)(["query", moved], moved);
  assert.equal(again.code, 0, again.out);
});

test("with no read in the moved checkout past the grace period, gc deletes the base and the next codegraph read installs it again", async () => {
  const { e, moved, generation } = await prepared();
  expireReaders(e);
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  assert.ok(!storedGenerations(e, ENGINE, ID).includes(generation), "CONTROL: gc deleted the base");
  const broken = query(moved);
  assert.notEqual(broken.code, 0, broken.out);
  assert.match(broken.out, /cgcow: base missing/, "CONTROL: the index no longer reads");
  // The launcher finds no index there (codegraph-base index-ready, #22265 review 3-5) and runs intercept's init.
  const fixed = codegraph(e)(["query", moved], moved);
  assert.equal(fixed.code, 0, fixed.out);
  assert.match(fixed.out, /CodeGraph base: ready for /);
  assert.equal(query(moved).code, 0, "the index reads again");
  assert.equal(readerRecords(e, ENGINE, ID).length, 1, "the new index's record, and no other");
});

test("a read whose record rewrite finds the store lock busy says so; past the grace period and gc, the next read installs the index again", async () => {
  const { e, moved, generation } = await prepared();
  const index = path.join(moved, ".codegraph");
  const marker = fs.readFileSync(path.join(index, "base-reader"), "utf8");
  const held = await lockStore(e.CODEGRAPH_BASES_STORE, REPO, ID);
  let read;
  try {
    read = codegraph(e)(["query", moved], moved);
  } finally {
    held.child.kill("SIGKILL");
    await held.ended;
  }
  assert.equal(read.code, 0, read.out);
  assert.match(read.out, /^codegraph-base reader: the pod store's lock stayed busy for 10 s/m);
  assert.equal(
    fs.readFileSync(path.join(index, "base-reader"), "utf8"),
    marker,
    "the refresh stays to do"
  );
  expireReaders(e);
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  assert.ok(!storedGenerations(e, ENGINE, ID).includes(generation), "control: gc deleted the base");
  // A direct open may now fail (README.md); the read through the launcher installs the index again.
  const fixed = codegraph(e)(["query", moved], moved);
  assert.equal(fixed.code, 0, fixed.out);
  assert.match(fixed.out, /CodeGraph base: ready for /);
  assert.equal(query(moved).code, 0, "the index reads again");
});
