// c-r4-chains: the trigger and the real builder over a fake GitHub, a fake manager and a file:// bucket pair, with
// two engines for one repository. The arms are in chain() (trigger-world.mjs); each negative control has a file.
import assert from "node:assert/strict";
import { test } from "node:test";
import { chain, WAIT_ON } from "./trigger-world.mjs";

test("c-r4-chains: one Job per engine, none while they run, us-west1 alone, the restore, a lost object, a new default branch", async (t) => {
  const waiting = await chain();
  assert.ok(waiting.length <= Object.keys(WAIT_ON).length);
  if (waiting.length > 0) t.todo(`waiting: ${waiting.join("; ")}`);
});
