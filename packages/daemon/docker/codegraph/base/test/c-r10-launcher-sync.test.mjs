// c-r10's sync case through the image's launcher and build lock helper, with codegraph-base, the fake engine and the
// argv stub as CodeGraph's CLI: codegraph sync in a fresh checkout of a listed repository, with no index.
//   no base   the launcher reports base-missing (3); CodeGraph runs nothing, neither a full build nor sync; no index.
//   a base    the index comes from the base (ready), then CodeGraph's sync runs on it with the command as given; no
//             full build.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { describe, test } from "node:test";
import { HISTORY, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo } from "./helpers.mjs";
import { REAL } from "./mutant.mjs";
import { fullBuilds, initOrIndex, launcherImage, withStub } from "./stub-argv/rows.mjs";

// A row's image, environment and checkout of HISTORY's second commit; with based, the buckets hold a base of its first.
function scene({ based }) {
  const { codegraph, lock } = launcherImage(REAL.root);
  const stub = withStub(env());
  const e = { ...stub.env, CODEGRAPH_BASE_NODE: process.execPath, CODEGRAPH_BUILD_LOCK: lock };
  const { dir, commits } = repo(HISTORY);
  if (based) {
    assert.equal(publish(e, dir, commits[0]).code, 0, "CONTROL: the base is published");
    // The builder's own full build ran the stub too; the row reads what the pod runs from here on.
    stub.clear();
  }
  const checkout = checkoutAt(dir, commits[1]);
  const since = new Date().toISOString();
  const sync = (args, cwd) => {
    const result = spawnSync(codegraph, args, { env: e, cwd, encoding: "utf8" });
    return { code: result.status, stderr: result.stderr };
  };
  return { stub, e, checkout, since, sync };
}

describe("c-r10 sync through the launcher", { concurrency: 2 }, () => {
  test("codegraph sync in a listed checkout with no index and no base says base-missing and runs nothing", () => {
    const { stub, checkout, sync } = scene({ based: false });
    const result = sync(["sync"], checkout);
    assert.match(
      result.stderr,
      new RegExp(`CodeGraph base: base-missing for ${REPO} `),
      result.stderr
    );
    assert.equal(result.code, 3, result.stderr);
    assert.deepEqual(stub.calls(), [], "CodeGraph ran in a listed checkout with no base");
    assert.ok(
      !fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")),
      "an index appeared in the checkout"
    );
  });

  test("codegraph sync CHECKOUT in a listed checkout with no index prepares it from the base, then runs CodeGraph's sync", () => {
    const { stub, e, checkout, since, sync } = scene({ based: true });
    const elsewhere = path.dirname(checkout);
    const result = sync(["sync", checkout], elsewhere);
    assert.match(result.stderr, new RegExp(`CodeGraph base: ready for ${REPO} `), result.stderr);
    assert.equal(result.code, 0, result.stderr);
    assert.ok(
      fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")),
      "no index in the checkout"
    );
    const calls = stub.calls();
    assert.deepEqual(initOrIndex(calls), [], "CodeGraph built the checkout in full");
    assert.deepEqual(
      calls.at(-1) && { cwd: calls.at(-1).cwd, args: calls.at(-1).args },
      { cwd: elsewhere, args: ["sync", checkout] },
      `the user's sync did not run last as given: ${JSON.stringify(calls)}`
    );
    assert.equal(fullBuilds(e, since, checkout), 0);
  });
});
