// Store gc with shared pages, link mode: gc deletes the store name of an older base, and the index that shares its
// pages still reads, through the container's .base hard link. Path mode is in cow-retention-path, a replaced container
// in cow-retention-replace: one file each, so each Bazel target stays within the small size's 60 s.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { collectRepository } from "../lib/podstore.mjs";
import { containers, cowEnv, readerRecords, retentionWorld, storedGenerations } from "./cow.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { run } from "./helpers.mjs";

test("gc deletes the store name of a base a container reads (link mode); the .base link keeps the index readable", async () => {
  const e = cowEnv();
  const { generations, checkouts } = retentionWorld(e);
  assert.deepEqual(readerRecords(e, ENGINE, ID), [], "a link needs no record");
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID),
    [generations[2]],
    "only the newest store name stays"
  );
  const check = run(["check", checkouts[0]], e);
  assert.equal(check.code, 0, `the oldest index still reads: ${check.stdout}`);
  const indexDir = path.join(checkouts[0], ".codegraph");
  fs.rmSync(`${path.join(indexDir, containers(indexDir)[0])}.base`);
  assert.notEqual(
    run(["check", checkouts[0]], e).code,
    0,
    "CONTROL: without its .base link the oldest index cannot read"
  );
});
