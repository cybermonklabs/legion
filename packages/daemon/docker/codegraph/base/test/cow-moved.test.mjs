// A moved checkout whose shared-page index names its base by the store's path (base_ref "path", PRCReview): its reader
// record names the container's old path. gc keeps the base for READER_GRACE_MS after that path went, and the next
// codegraph read through the image's launcher rewrites the record at the new path, so gc keeps the base after the grace
// too. With no read in that time, gc deletes the base, the index fails with "cgcow: base missing", and the next
// prepare installs it again.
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
import { seedDirect, start } from "./store-helpers.mjs";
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
    `${path.join(moved, ".codegraph")}\n${JSON.stringify({ repo: REPO, repositoryId: ID })}\n`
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

// A first publish killed right after its pointer rename leaves a pointer that reads its base, with its reader record
// and no receipt. Its base-reader file is written before the pointer moves in, so a read after the move still rewrites
// the record (PRCReview at 7225c75f).
test("a read in a moved checkout whose first publish was killed after its pointer rename rewrites its record", async () => {
  const e = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const index = path.join(checkout, ".codegraph");
  const preload = path.join(tmpdir("cgb-kill."), "kill-after-pointer.cjs");
  fs.writeFileSync(
    preload,
    `const fs = require("node:fs");
const rename = fs.renameSync;
fs.renameSync = (from, to) => {
  rename(from, to);
  if (to === ${JSON.stringify(path.join(index, "codegraph.db"))}) process.kill(process.pid, "SIGKILL");
};
`
  );
  const stopped = await start(["prepare", checkout], {
    ...e,
    NODE_OPTIONS: `--require="${preload}"`,
  }).done;
  assert.equal(stopped.signal, "SIGKILL", stopped.stdout + stopped.stderr);
  assert.ok(
    !fs.existsSync(path.join(index, "base-receipt.json")),
    "CONTROL: the kill came before the receipt"
  );
  assert.equal(query(checkout).code, 0, "CONTROL: the pointer reads its base");
  const newer = publish(e, dir, commits[1]);
  assert.equal(newer.code, 0, newer.stderr);
  await seedDirect(e, newer.json.generation, e.CODEGRAPH_BASES_STORE);
  const moved = path.join(tmpdir("cgb-moved."), "checkout");
  fs.renameSync(checkout, moved);
  const read = codegraph(e)(["query", moved], moved);
  assert.equal(read.code, 0, read.out);
  const records = readerRecords(e, ENGINE, ID).map((r) => r.container.startsWith(`${moved}/`));
  expireReaders(e);
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  const after = query(moved);
  assert.equal(
    after.code,
    0,
    `records at the new path: ${JSON.stringify(records)}; query: ${after.out.trim()}`
  );
});
