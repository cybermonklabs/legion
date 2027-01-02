// c-r19's tool arm on staging directories (R5, R19): gc deletes the staging directory of a stopped download and keeps
// the one of a running download.
import assert from "node:assert/strict";
import { test } from "node:test";
import { HISTORY, publish } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, run } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import { E2_ENV, ENGINE2, generationsIn, stagingIn, start } from "./store-helpers.mjs";

function built(e, dir, extra, commit) {
  const result = publish({ ...e, ...extra }, dir, commit);
  assert.equal(result.code, 0, result.stderr);
  return result.json.generation;
}

test("c-r19: gc deletes the staging directory of a stopped download and keeps the one of a running download", async () => {
  const e = env({ CODEGRAPH_BASES_GC_LOOP: "off" });
  const store = e.CODEGRAPH_BASES_STORE;
  const { dir, commits } = repo(HISTORY);
  built(e, dir, {}, commits[0]);
  built(e, dir, E2_ENV, commits[0]);
  const stopped = pauseAt("download-staging-partial");
  const running = pauseAt("download-staging-partial");
  const one = start(["prepare", checkoutAt(dir, commits[1])], { ...e, ...stopped.env });
  let two = null;
  try {
    await reached(stopped.dir, "download-staging-partial");
    two = start(["prepare", checkoutAt(dir, commits[1])], { ...e, ...E2_ENV, ...running.env });
    await reached(running.dir, "download-staging-partial");
    assert.equal(stagingIn(store).length, 1, "the first download is in staging");
    assert.equal(stagingIn(store, ENGINE2).length, 1, "the second download is in staging");
    one.child.kill("SIGKILL");
    await one.done;
    const gc = run(["gc"], e);
    assert.equal(gc.code, 0, gc.stderr);
    assert.deepEqual(stagingIn(store), [], "gc deletes the stopped download's staging directory");
    assert.equal(stagingIn(store, ENGINE2).length, 1, "and keeps the running download's");
    assert.equal(gc.json.stagingDeleted, 1);
    release(running.dir, "download-staging-partial");
    const done = await two.done;
    assert.equal(done.code, 0, `${done.stdout}${done.stderr}`);
    assert.deepEqual(stagingIn(store, ENGINE2), []);
    assert.deepEqual(generationsIn(store, ENGINE2), [done.json.generation]);
  } finally {
    release(stopped.dir, "download-staging-partial");
    release(running.dir, "download-staging-partial");
    one.child.kill("SIGKILL");
    two?.child.kill("SIGKILL");
  }
});
