// c-r4-chains negative control: a trigger that ignores a change of the default branch (it builds the listed
// branch, whatever HEAD names) builds the old branch, and the chain fails there.
import assert from "node:assert/strict";
import { test } from "node:test";
import { readHead } from "../trigger.mjs";
import { chain } from "./trigger-world.mjs";

const listedBranch =
  ({ env }) =>
  async (source) => ({
    ...(await readHead({ repo: source.repo, env })),
    branch: source.defaultBranch,
  });

test("c-r4-chains fails at the new default branch when the trigger builds the listed branch", async () => {
  await assert.rejects(chain({ readTip: listedBranch }), (error) => {
    assert.match(String(error), /arm 6: /);
    return true;
  });
});
