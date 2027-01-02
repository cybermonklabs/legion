// c-r20's release arms: a paused query resumed an hour after the mark reads the marks again and releases nothing; a
// generation marked only in the other bucket stops answering; a withdrawn base that gc deleted reports base-withdrawn.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { chainKey } from "../lib/marks.mjs";
import { indexName } from "../lib/model.mjs";
import { repositoryDir } from "../lib/podstore.mjs";
import { bucketsOf, ENGINE, ID, REPO } from "./flow-helpers.mjs";
import { run, TOOL, tmpdir } from "./helpers.mjs";
import {
  age,
  fourBases,
  lastLine,
  marksFile,
  query,
  ready,
  receipt,
  withdraw,
} from "./withdraw-helpers.mjs";

test("a paused query resumed one hour after the mark reads the marks again and releases no answer byte", async () => {
  const { e, source, gens } = await fourBases();
  const G4 = gens[3];
  const worktree = ready(e, source, source.commits[3]);
  assert.equal(receipt(worktree).generation, G4);
  assert.equal(run(["marks"], e).code, 0, "a clean marks read");
  const hold = path.join(tmpdir(), "hold");
  fs.writeFileSync(hold, "");
  const child = spawn(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", TOOL, "read", worktree, "--", "files", worktree],
    {
      env: { ...e, CODEGRAPH_BASES_TEST_HOLD_BEFORE_OUTPUT: hold },
    }
  );
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (c) => (stdout += c));
  child.stderr.on("data", (c) => (stderr += c));
  const exited = new Promise((resolve) => child.on("close", resolve));
  const deadline = Date.now() + 60_000;
  while (!fs.existsSync(`${hold}.reached`) && Date.now() < deadline)
    await new Promise((r) => setTimeout(r, 20));
  assert.ok(fs.existsSync(`${hold}.reached`), "the query reached its pause before output");
  assert.equal(withdraw(e, G4).code, 0);
  const readBefore = JSON.parse(fs.readFileSync(marksFile(e), "utf8"))[chainKey(REPO, ID, ENGINE)]
    .west.readAt;
  age(e, 61);
  fs.rmSync(hold);
  const code = await exited;
  assert.equal(code, 6, stderr);
  assert.equal(stdout, "", "no answer bytes");
  assert.match(lastLine(stderr), /base-withdrawn/);
  const readAfter = JSON.parse(fs.readFileSync(marksFile(e), "utf8"))[chainKey(REPO, ID, ENGINE)]
    .west.readAt;
  assert.ok(readAfter > readBefore - 61 * 60_000, "a new marks read");
});

test("a generation from the other bucket, marked only in that bucket's index, stops answering", async () => {
  const { e, source, gens } = await fourBases();
  const backend = createFileBackend(bucketsOf(e));
  const name = indexName(REPO, ID, ENGINE);
  // west lists no base, so the pod step takes central's.
  const west = await backend.read("west", name);
  await backend.upload(
    "west",
    name,
    { data: Buffer.from(JSON.stringify({ ...JSON.parse(west.data), entries: [] })) },
    { ifGenerationMatch: west.generation }
  );
  const worktree = ready(e, source, source.commits[3]);
  assert.deepEqual([receipt(worktree).bucket, receipt(worktree).generation], ["central", gens[3]]);
  const central = await backend.read("central", name);
  const marked = JSON.parse(central.data);
  marked.withdrawn = [gens[3]];
  await backend.upload(
    "central",
    name,
    { data: Buffer.from(JSON.stringify(marked)) },
    { ifGenerationMatch: central.generation }
  );
  age(e, 61);
  const r = query(e, worktree);
  assert.match(r.stderr, /base-withdrawn/);
  assert.notEqual(receipt(worktree).generation, gens[3]);
});

test("after gc deletes a withdrawn base that a worktree used, a query reports base-withdrawn, not base-missing", async () => {
  const { e, source, gens } = await fourBases();
  const worktree = ready(e, source, source.commits[0]);
  const G = gens[0];
  assert.equal(receipt(worktree).generation, G);
  assert.equal(withdraw(e, G).code, 0);
  assert.equal(run(["marks"], e).code, 0);
  // gc deletes the base from the store; no other base is an ancestor... and every other base is withdrawn too.
  for (const g of gens.slice(1)) assert.equal(withdraw(e, g).code, 0);
  assert.equal(run(["marks"], e).code, 0);
  fs.rmSync(path.join(repositoryDir(e.CODEGRAPH_BASES_STORE, ENGINE, REPO, ID), "bases", G), {
    recursive: true,
    force: true,
  });
  const r = query(e, worktree);
  assert.equal(r.code, 6, r.stderr);
  assert.equal(r.stdout, "");
  assert.match(lastLine(r.stderr), /base-withdrawn/);
  assert.doesNotMatch(lastLine(r.stderr), /base-missing/);
});
