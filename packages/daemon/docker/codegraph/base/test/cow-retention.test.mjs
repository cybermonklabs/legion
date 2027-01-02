// Store retention with shared pages, link mode: a base that a live container reads stays, however old it is, because
// the stored database has a second link (the container's .base). Path mode is in cow-retention-path, a replaced
// container in cow-retention-replace: one file each, so each Bazel target stays within the small size's 60 s.
import assert from "node:assert/strict";
import fs from "node:fs";
import { test } from "node:test";
import { retainNewest } from "../lib/podstore.mjs";
import { ENGINE, ID } from "./flow-helpers.mjs";
import { run } from "./helpers.mjs";
import { cowEnv, retentionWorld, storedGenerations } from "./cow.mjs";

test("retention keeps a base a live container reads (link mode) and retires it when the checkout is gone", () => {
  const e = cowEnv();
  const { generations, checkouts, repoDir } = retentionWorld(e);
  assert.deepEqual(storedGenerations(e, ENGINE, ID).sort(), [...generations].sort(), "all three stay");
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    [...generations].sort(),
    "every base a container reads stays, past the keep count"
  );
  assert.equal(run(["check", checkouts[0]], e).code, 0, "the oldest index still reads");
  fs.rmSync(checkouts[0], { recursive: true, force: true });
  retainNewest(repoDir, { keep: 1 });
  assert.deepEqual(
    storedGenerations(e, ENGINE, ID).sort(),
    generations.slice(1).sort(),
    "CONTROL: with no container left, the base is retired"
  );
});
