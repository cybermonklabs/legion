// A prepare killed while its staging directory (.codegraph-staging-<hex>, with a shared-page container in it) is beside
// the index directory: the next prepare of the checkout removes it, so no retry, gc pass or count-full-builds finds it.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { collectRepository } from "../lib/podstore.mjs";
import { pathEnv, query, readerRecords } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, tmpdir } from "./helpers.mjs";
import { start } from "./store-helpers.mjs";

async function waitFor(file, command) {
  const deadline = Date.now() + 30_000;
  const absent = Symbol();
  do {
    if (fs.existsSync(file)) return null;
    const outcome = await Promise.race([command.done, delay(20, absent)]);
    if (outcome !== absent) return outcome;
  } while (Date.now() < deadline);
  assert.fail(`command did not reach ${path.basename(file)}`);
}

const stagingDirs = (checkout) =>
  fs.readdirSync(checkout).filter((name) => name.startsWith(".codegraph-staging-"));

test("retry removes the abandoned staging container from a killed path-mode prepare", async () => {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(env, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const pause = tmpdir();
  const command = start(["prepare", checkout], {
    ...env,
    CODEGRAPH_BASES_TEST_PAUSE_DIR: pause,
    CODEGRAPH_BASES_TEST_PAUSE_AT: "fake-sync",
  });
  try {
    const reached = path.join(pause, "fake-sync.reached");
    const finished = await waitFor(reached, command);
    assert.equal(finished, null, "control: interrupted prepare reached stock sync");
    const syncPid = Number(fs.readFileSync(reached, "utf8"));
    assert.ok(syncPid > 1);
    assert.equal(
      readerRecords(env, ENGINE, ID).length,
      1,
      "control: the first prepare has recorded its unpublished reader"
    );
    command.child.kill("SIGKILL");
    assert.equal((await command.done).signal, "SIGKILL");
    process.kill(syncPid, "SIGKILL");
    const [abandoned] = stagingDirs(checkout);
    assert.ok(
      fs
        .readdirSync(path.join(checkout, abandoned))
        .some((name) => name.startsWith("codegraph.db.cgcow-")),
      "control: the killed prepare left a staging directory with a container in it"
    );
    const retried = run(["prepare", checkout], env);
    assert.equal(retried.code, 0, retried.stdout + retried.stderr);
    assert.equal(retried.json.mode, "cow");
    assert.equal(query(checkout).code, 0);
    assert.deepEqual(
      stagingDirs(checkout),
      [],
      "the retry removes the abandoned staging directory"
    );
    await collectRepository(env.CODEGRAPH_BASES_STORE, REPO, ID);
    assert.equal(
      readerRecords(env, ENGINE, ID).length,
      1,
      "GC drops the dead prepare’s reader record"
    );
    const counted = run(["count-full-builds", "--since", new Date().toISOString(), checkout], env);
    assert.equal(counted.code, 0, counted.stdout + counted.stderr);
    const unexpected = counted.json.checkouts[0].indexes.filter((index) =>
      index.index.startsWith(".codegraph-staging-")
    );
    assert.deepEqual(unexpected, [], "count-full-builds enumerates an abandoned staging container");
  } finally {
    fs.writeFileSync(path.join(pause, "fake-sync.go"), "");
    if (command.child.exitCode === null && command.child.signalCode === null)
      command.child.kill("SIGKILL");
    await command.done;
  }
});
