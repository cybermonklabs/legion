// Store retention with shared pages, path mode: the container names the store path, and prepare records that reference
// in the store; a base a live container names stays, however old it is.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { retainNewest } from "../lib/podstore.mjs";
import { ENGINE, ID } from "./flow-helpers.mjs";
import { run } from "./helpers.mjs";
import { cowEnv, readerRecords, retentionWorld, storedGenerations, storeElsewhere } from "./cow.mjs";

test("retention keeps a base a live container names by path, and drops the record with the container", () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { generations, checkouts, repoDir } = retentionWorld(e);
  assert.equal(readerRecords(e, ENGINE, ID).length, 3);
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(storedGenerations(e, ENGINE, ID).sort(), [...generations].sort());
  assert.equal(run(["check", checkouts[0]], e).code, 0, "the oldest index still reads");
  fs.rmSync(path.join(checkouts[0], ".codegraph"), { recursive: true, force: true });
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    generations.slice(1).sort(),
    "CONTROL: the record of a container that is gone keeps nothing"
  );
  assert.equal(readerRecords(e, ENGINE, ID).length, 2);
});
