// Store gc with shared pages, path mode: the container names the store path, and prepare records that reference in the
// store; gc keeps a base a live container names, however old it is, and a base whose container went for the grace
// period (a moved checkout), then not.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { collectRepository } from "../lib/podstore.mjs";
import {
  expireReaders,
  pathEnv,
  readerRecords,
  retentionWorld,
  storedGenerations,
} from "./cow.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { run } from "./helpers.mjs";

test("gc keeps a base a live container names by path, and drops the record with the container", async () => {
  const e = pathEnv();
  const { generations, checkouts } = retentionWorld(e);
  assert.equal(readerRecords(e, ENGINE, ID).length, 3);
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    [...generations].sort(),
    "every base a container names stays"
  );
  const check = run(["check", checkouts[0]], e);
  assert.equal(check.code, 0, `the oldest index still reads: ${check.stdout}`);
  fs.rmSync(path.join(checkouts[0], ".codegraph"), { recursive: true, force: true });
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    [...generations].sort(),
    "within the grace period, the record of a container that went keeps its base"
  );
  expireReaders(e);
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    generations.slice(1).sort(),
    "CONTROL: past the grace period, the record of a container that went keeps nothing"
  );
  assert.equal(readerRecords(e, ENGINE, ID).length, 2);
});
