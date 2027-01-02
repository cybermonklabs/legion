// A download of a generation that the store already holds (the store's record names the other bucket, which is down):
// the stored database that path-mode checkouts read stays at its path, with its inode, whatever the download does. A
// database with the same raw digest is the same base, so only its records change; one with another digest, or whose
// record does not parse, is never removed.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { pathEnv, query, repositoryStore } from "./cow.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, tmpdir } from "./helpers.mjs";
import { seedDirect, start } from "./store-helpers.mjs";

function westDown(env) {
  const west = path.join(bucketsOf(env), "west");
  fs.renameSync(west, `${west}.off`);
}

// A base published to both buckets and one path-mode checkout prepared from the west bucket's copy, which the store
// now holds; then the west bucket goes down, so the next prepare downloads the same generation from central.
function preparePath() {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[3]);
  const published = publish(env, dir, commits[0]);
  assert.equal(published.code, 0, published.stderr);
  const first = run(["prepare", checkout], env);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  assert.equal(first.json.bucket, "west");
  assert.equal(query(checkout).code, 0, "control: the existing checkout reads its base");
  const generation = first.json.generation;
  const base = path.join(repositoryStore(env, ENGINE, ID), "bases", generation);
  westDown(env);
  return { env, dir, commits, checkout, generation, base };
}

// The same store with no checkout: the west bucket's copy put there as a pod step's download leaves it.
async function storeBase() {
  const env = pathEnv();
  const { dir, commits } = repo(HISTORY);
  const published = publish(env, dir, commits[0]);
  assert.equal(published.code, 0, published.stderr);
  const generation = await seedDirect(env, published.json.generation, env.CODEGRAPH_BASES_STORE);
  westDown(env);
  const base = path.join(repositoryStore(env, ENGINE, ID), "bases", generation);
  return { env, dir, commits, base };
}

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

function record(base) {
  return JSON.parse(fs.readFileSync(path.join(base, "entry.json"), "utf8"));
}

test("a killed re-download from the other bucket leaves existing path-mode readers usable", async () => {
  const { env, dir, commits, checkout, base } = preparePath();
  const pause = tmpdir();
  const otherCheckout = checkoutAt(dir, commits[3]);
  const command = start(["prepare", otherCheckout], {
    ...env,
    CODEGRAPH_BASES_TEST_PAUSE_DIR: pause,
    CODEGRAPH_BASES_TEST_PAUSE_AT: "before-install-rename",
  });
  try {
    const finished = await waitFor(path.join(pause, "before-install-rename.reached"), command);
    const beforeKill = query(checkout).code;
    // The kill must land at the rename, or the row tests nothing about a killed download.
    assert.equal(finished, null, "control: the re-download reached before-install-rename");
    command.child.kill("SIGKILL");
    assert.equal((await command.done).signal, "SIGKILL");
    const stored = fs.existsSync(path.join(base, "codegraph.db"));
    const afterKill = query(checkout);
    assert.equal(
      afterKill.code,
      0,
      `query before kill: ${beforeKill}; base exists after kill: ${stored}; query: ${afterKill.out.trim()}`
    );
  } finally {
    if (command.child.exitCode === null && command.child.signalCode === null)
      command.child.kill("SIGKILL");
    await command.done;
  }
});

test("a re-download of a stored generation keeps the stored database and records the other bucket's entry", () => {
  const { env, dir, commits, checkout, generation, base } = preparePath();
  const db = path.join(base, "codegraph.db");
  const inode = fs.statSync(db).ino;
  const otherCheckout = checkoutAt(dir, commits[3]);
  const second = run(["prepare", otherCheckout], env);
  assert.equal(second.code, 0, second.stdout + second.stderr);
  assert.equal(
    second.json.source,
    "bucket",
    "control: the second prepare downloaded the generation again"
  );
  assert.equal(second.json.bucket, "central");
  assert.equal(second.json.generation, generation);
  assert.equal(
    fs.statSync(db).ino,
    inode,
    "the stored database is the one the first checkout reads"
  );
  assert.equal(
    record(base).bucket,
    "central",
    "the store's record names the entry that the download verified"
  );
  assert.equal(record(base).entry.raw.sha256, second.json.rawSha256);
  assert.deepEqual(
    fs.readdirSync(path.dirname(base)).filter((name) => name.startsWith(".")),
    [],
    "no staging directory is left"
  );
  assert.equal(query(checkout).code, 0);
  assert.equal(query(otherCheckout).code, 0);
});

// A stored database that the download cannot show to be the same base: its record names another raw digest. The
// download refuses the candidate and leaves the directory as it was. (A record that does not parse makes the directory
// an unreadable entry, which gc removes before any download: #22265 review 3-4.)
for (const [what, tamper] of [
  [
    "names another raw digest",
    (base) => {
      const r = record(base);
      r.entry.raw.sha256 = "f".repeat(64);
      fs.writeFileSync(path.join(base, "entry.json"), JSON.stringify(r));
    },
  ],
]) {
  test(`a re-download never removes a stored database whose record ${what}`, async () => {
    const { env, dir, commits, base } = await storeBase();
    tamper(base);
    const db = path.join(base, "codegraph.db");
    const inode = fs.statSync(db).ino;
    const entry = fs.readFileSync(path.join(base, "entry.json"), "utf8");
    const second = run(["prepare", checkoutAt(dir, commits[3])], env);
    assert.notEqual(second.json.state, "ready", second.stdout + second.stderr);
    assert.deepEqual(
      second.json.refused.map(({ bucket, reason }) => ({ bucket, reason })),
      [{ bucket: "central", reason: "generation-conflict" }]
    );
    assert.equal(fs.statSync(db).ino, inode, "the stored database stays");
    assert.equal(fs.readFileSync(path.join(base, "entry.json"), "utf8"), entry, "its record stays");
    assert.deepEqual(
      fs.readdirSync(path.dirname(base)).filter((name) => name.startsWith(".")),
      [],
      "no staging directory is left"
    );
  });
}
