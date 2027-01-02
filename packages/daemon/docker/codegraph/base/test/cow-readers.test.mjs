// codegraph-base's own readers of an index (count-full-builds, check, intercept's indexReady and version probe) open
// it with node:sqlite, so they load the layer first: a pointer reads as "file is not a database" without it.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, tmpdir } from "./helpers.mjs";
import { cowEnv, head, POINTER_MAGIC, storeElsewhere } from "./cow.mjs";

test("count-full-builds, check and intercept read a shared-page index", () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[2]);
  const since = new Date().toISOString();
  const prepared = run(["prepare", checkout], e);
  assert.equal(prepared.code, 0, prepared.stderr);
  assert.equal(head(path.join(checkout, ".codegraph", "codegraph.db")), POINTER_MAGIC);

  const count = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(count.code, 0);
  assert.equal(count.json.total, 0, JSON.stringify(count.json));
  assert.equal(count.json.checkouts[0].indexes[0].files, 4, "a2, b3, d1 and e1");

  const check = run(["check", checkout], e);
  assert.equal(check.code, 0, check.stdout);
  assert.equal(check.json.state, "match");

  const log = path.join(tmpdir(), "cli.log");
  const le = { ...e, FAKE_CODEGRAPH_LOG: log };
  const init = run(["intercept", "init", checkout], le);
  assert.equal(init.code, 0, init.stderr);
  assert.match(init.stderr, /CodeGraph base: present for/, "indexReady reads the pointer");
  fs.rmSync(log, { force: true });
  const index = run(["intercept", "index", checkout], le);
  assert.equal(index.code, 0, index.stderr);
  assert.match(index.stderr, /CodeGraph base: synced for/, "the version probe reads the pointer");
  assert.deepEqual(fs.readFileSync(log, "utf8").trim().split("\n"), [`sync ${checkout}`]);
});
