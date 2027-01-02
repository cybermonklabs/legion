// c-r20's gc-loop arm: each pass of the pod store's gc loop reads the withdrawal marks first (lib/gc.mjs loopHooks), so
// gc deletes a stored base withdrawn since the last read in that same pass, while marks.json keeps the mark.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { loopPass } from "../lib/gc.mjs";
import { chainKey, MARKS_FILE } from "../lib/marks.mjs";
import { repositoryDir } from "../lib/podstore.mjs";
import { ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { fourBases, ready, withdraw } from "./withdraw-helpers.mjs";

test("a gc pass reads the marks first and deletes a stored base withdrawn since the last read", async () => {
  const { e, source, gens } = await fourBases();
  ready(e, source, source.commits[1]);
  ready(e, source, source.commits[2]);
  const root = e.CODEGRAPH_BASES_STORE;
  const bases = path.join(repositoryDir(root, ENGINE, REPO, ID), "bases");
  const G2 = gens[2];
  assert.ok(fs.existsSync(path.join(bases, G2)), "the store holds G2");
  assert.equal(withdraw(e, G2).code, 0);
  // Control: a pass without the marks read keeps G2, since the pod has not read its mark.
  const blind = await loopPass({ root, env: e, hooks: [] });
  assert.equal(blind.state, "ok");
  assert.ok(fs.existsSync(path.join(bases, G2)), "no read, no deletion");
  const pass = await loopPass({ root, env: e });
  assert.deepEqual(
    pass.hooks.map((h) => [h.ok, h.result?.state]),
    [[true, "read"]]
  );
  assert.ok(!fs.existsSync(path.join(bases, G2)), "the same pass deleted withdrawn G2");
  const marks = JSON.parse(fs.readFileSync(path.join(root, MARKS_FILE), "utf8"));
  assert.ok(
    marks[chainKey(REPO, ID, ENGINE)].west.withdrawn.includes(G2),
    "marks.json keeps the mark"
  );
});
