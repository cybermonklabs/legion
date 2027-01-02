// Rows for intercept's decision under the build lock (R10): a checkout that only a bucket's list names gets no full
// build; a checkout that no list names runs CodeGraph's CLI in intercept's place, with intercept's PID; before a read,
// an unlisted checkout runs nothing.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { HISTORY, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo } from "./helpers.mjs";
import {
  bakedWithoutLegion,
  fullBuilds,
  initOrIndex,
  intercept,
  withStub,
} from "./stub-argv/rows.mjs";

test("intercept builds nothing in a checkout that only the buckets' list names", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  // The builder publishes the base and its list, which names legion, to both buckets.
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const stub = withStub(bakedWithoutLegion(e));
  const fresh = checkoutAt(dir, commits[1]);
  const since = new Date().toISOString();
  const result = intercept(["init", "--yes", fresh], stub.env);
  assert.deepEqual(
    initOrIndex(stub.calls()),
    [],
    "intercept ran a stock full build of a checkout that the buckets' list names"
  );
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stderr, new RegExp(`CodeGraph base: ready for ${REPO} `));
  assert.equal(fullBuilds(stub.env, since, fresh), 0);
});

test("intercept execs CodeGraph's CLI with the command as given in a checkout that no list names", () => {
  const e = env();
  const stub = withStub(e);
  const other = repo(HISTORY, { origin: "https://github.com/someone/else.git" });
  const args = ["init", "--yes", other.dir];
  const result = intercept(args, stub.env);
  assert.equal(result.code, 0, result.stderr);
  const calls = stub.calls();
  assert.deepEqual(
    calls.map((c) => c.args),
    [args]
  );
  assert.equal(
    calls[0].pid,
    result.pid,
    "the CLI runs in intercept's place (exec), so the lock helper's signals reach it"
  );
  assert.ok(fs.existsSync(path.join(other.dir, ".codegraph", "codegraph.db")));
});

test("intercept before a read runs nothing in a checkout that no list names", () => {
  const e = env();
  const stub = withStub(e);
  const other = repo(HISTORY, { origin: "https://github.com/someone/else.git" });
  const result = intercept(["init", "--yes", other.dir], {
    ...stub.env,
    CODEGRAPH_BASE_INTERCEPT_READ: "1",
  });
  assert.equal(result.code, 10, result.stderr);
  assert.deepEqual(stub.calls(), []);
  assert.ok(!fs.existsSync(path.join(other.dir, ".codegraph")));
});
