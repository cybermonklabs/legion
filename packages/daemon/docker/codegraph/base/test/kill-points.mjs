// The kill-point test of cow-kill-points-<scenario>.test.mjs, one file per publish so each stays well inside the 60 s
// limit of its Bazel target. Every rename point of a path-mode prepare, in turn (PagesLead; PRCReview at 23523518,
// 7225c75f, 7a317207 and 015d7508): the prepare is killed right after its Nth rename, the checkout's index answers a
// direct query (in a first publish, once its pointer is in place), the checkout moves, a read runs through the image's
// launcher, the reader records age past the grace period, every base that is read has a newer one beside it, and gc
// runs. The checkout's index still answers each time. Three publishes: a checkout's first (PRCReview at 7225c75f); one
// that replaces a path-mode index of REPO with REPO's newer base (at 23523518); and one that replaces it after the
// checkout's origin changed to MIRROR, another listed repository (at 7a317207). A refresh that joined the receipt, the
// base-reader file and the pointer chose another base or repository at some of these points. A live reader holds the
// replaced index throughout (liveReader), so the renames include the set-aside of its log's mirror (PRCReview at
// 015d7508).
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";
import { collectRepository, READER_GRACE_MS } from "../lib/podstore.mjs";
import { pointedContainer } from "../lib/pointer.mjs";
import { layerDir, pathEnv, query } from "./cow.mjs";
import { BUILDER, ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, FAKE_CLI, git, repo, run, tmpdir, writeConfig } from "./helpers.mjs";
import { REAL } from "./mutant.mjs";
import { start } from "./store-helpers.mjs";
import { launcherImage } from "./stub-argv/rows.mjs";

const COW_LIB = pathToFileURL(
  path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "lib", "cow.mjs")
).href;
export const MIRROR = "github.com/example/legion-mirror";
export const MIRROR_ID = 81950;

const repoDirOf = (e, repo, id) =>
  path.join(e.CODEGRAPH_BASES_STORE, ENGINE, ...repo.split("/"), String(id));

// Counts the renames of the prepare process (not of its children), logging each destination's file name, and kills
// it right after the Nth when KILL_AT is N.
const PRELOAD = `const fs = require("node:fs");
const path = require("node:path");
if (process.argv.slice(2).includes("prepare")) {
  let n = 0;
  const after = (to) => {
    n++;
    if (process.env.RENAMES_LOG) fs.appendFileSync(process.env.RENAMES_LOG, path.basename(String(to)) + "\\n");
    if (String(n) === process.env.KILL_AT) process.kill(process.pid, "SIGKILL");
  };
  const renameSync = fs.renameSync;
  fs.renameSync = (from, to) => {
    renameSync(from, to);
    after(to);
  };
  const rename = fs.promises.rename;
  fs.promises.rename = async (from, to) => {
    await rename(from, to);
    after(to);
  };
}
`;

// A world with REPO's base at commits[0] and MIRROR's at commits[1] in the buckets, and a config that lists both; for
// "replace", REPO's base at commits[1] is published after the first checkout's first prepare (checkout).
export function world() {
  const config = writeConfig(tmpdir(), {
    revision: 2,
    sources: [
      { repo: REPO, repositoryId: ID, defaultBranch: "main" },
      { repo: MIRROR, repositoryId: MIRROR_ID, defaultBranch: "main" },
    ],
  });
  const e = pathEnv({ CODEGRAPH_BASE_CONFIG: config });
  const { dir, commits } = repo(HISTORY);
  const older = publish(e, dir, commits[0]);
  assert.equal(older.code, 0, older.stderr);
  git(dir, "update-ref", "refs/heads/main", commits[1]);
  const mirror = run(
    [
      "build",
      "--repo",
      MIRROR,
      "--repository-id",
      String(MIRROR_ID),
      "--branch",
      "main",
      "--test-buckets",
      "west,central",
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${dir}`,
      "--job",
      "cgb-test",
    ],
    { ...e, CODEGRAPH_BASES_TEST_IDENTITY: BUILDER }
  );
  assert.equal(mirror.code, 0, mirror.stdout + mirror.stderr);
  const preload = path.join(tmpdir("cgb-kill."), "renames.cjs");
  fs.writeFileSync(preload, PRELOAD);
  return { e, dir, commits, preload, older: older.json.generation, newer: null };
}

// A reader of the index in dir that stays open, as a CodeGraph server's does, through the layer in write-ahead-log
// mode as stock CodeGraph opens it, after one commit: the container's log and the log's mirror beside the pointer
// stay while it lives, so a publish folds the log and sets the pointer's sidecars aside. Resolves to its process.
async function liveReader(e, dir) {
  const db = path.join(dir, ".codegraph", "codegraph.db");
  const child = spawn(
    process.execPath,
    [
      "--disable-warning=ExperimentalWarning",
      "--input-type=module",
      "-e",
      `import { openDatabase } from ${JSON.stringify(COW_LIB)};
const handle = openDatabase(${JSON.stringify(db)}, {}, process.env);
handle.exec("PRAGMA journal_mode=WAL");
handle.exec("CREATE TABLE IF NOT EXISTS live_reader(x)");
console.log("ready");
setInterval(() => handle.prepare("SELECT count(*) FROM sqlite_master").get(), 60_000);`,
    ],
    { env: e, stdio: ["ignore", "pipe", "inherit"] }
  );
  const ready = await new Promise((resolve) => {
    child.stdout.once("data", () => resolve(true));
    child.once("exit", () => resolve(false));
  });
  assert.ok(ready, "CONTROL: the reader opened the index");
  assert.ok(fs.statSync(`${db}-wal`).size > 0, "CONTROL: the reader's log has a mirror");
  return child;
}

// A checkout in a store of its own; for "replace" and "switch", with a path-mode index of REPO's base at commits[0],
// and then REPO's newer base in the buckets ("replace") or MIRROR as its origin ("switch"). The "replace" checkout
// starts at commits[0], whose own base its first prepare picks, and then moves its HEAD to commits[3], which the newer
// base's commit is an ancestor of.
function checkout(w, scenario) {
  const e = { ...w.e, CODEGRAPH_BASES_STORE: pathEnv().CODEGRAPH_BASES_STORE };
  const dir = checkoutAt(w.dir, w.commits[scenario === "replace" ? 0 : 3]);
  if (scenario !== "first") {
    const first = run(["prepare", dir], e);
    assert.equal(first.code, 0, first.stdout + first.stderr);
    assert.equal(first.json.baseRef, "path");
    assert.equal(first.json.generation, w.older, "CONTROL: the index reads REPO's older base");
  }
  if (scenario === "replace") {
    if (!w.newer) {
      const newer = publish(w.e, w.dir, w.commits[1]);
      assert.equal(newer.code, 0, newer.stderr);
      w.newer = newer.json.generation;
    }
    git(dir, "checkout", "--quiet", "--detach", w.commits[3]);
  }
  if (scenario === "switch") git(dir, "remote", "set-url", "origin", `https://${MIRROR}.git`);
  return { e, dir };
}

// The prepare of dir with the rename preload: killed after rename killAt, or counting into log. Where dir has an
// index, a live reader holds it until the prepare ends (liveReader).
async function prepare(w, e, dir, { killAt, log } = {}) {
  const reader = fs.existsSync(path.join(dir, ".codegraph", "codegraph.db"))
    ? await liveReader(e, dir)
    : null;
  try {
    return await start(["prepare", dir], {
      ...e,
      NODE_OPTIONS: `--require="${w.preload}"`,
      ...(killAt ? { KILL_AT: String(killAt) } : {}),
      ...(log ? { RENAMES_LOG: log } : {}),
    }).done;
  } finally {
    reader?.kill("SIGKILL");
  }
}

// The image's codegraph (the launcher) with the fake CLI as CodeGraph's and the layer in libexec/cgcow.
export function launcherQuery(e, cwd) {
  const { codegraph, lock } = launcherImage(REAL.root);
  const libexec = path.join(path.dirname(path.dirname(codegraph)), "libexec");
  fs.rmSync(path.join(libexec, "codegraph"));
  fs.symlinkSync(FAKE_CLI, path.join(libexec, "codegraph"));
  fs.mkdirSync(path.join(libexec, "cgcow"));
  for (const name of ["cgcow.so", "preload.cjs"])
    fs.symlinkSync(path.join(layerDir(), name), path.join(libexec, "cgcow", name));
  const r = spawnSync(codegraph, ["query", cwd], {
    cwd,
    env: { ...e, CODEGRAPH_BASE_NODE: process.execPath, CODEGRAPH_BUILD_LOCK: lock },
    encoding: "utf8",
  });
  return { code: r.status, out: `${r.stdout}${r.stderr}` };
}

// Ages every reader record past the grace period, and puts a newer copy beside each repository's newest base, so only
// a record keeps a base that an index reads.
function pressure(e) {
  const then = new Date(Date.now() - READER_GRACE_MS - 60_000);
  for (const [r, id] of [
    [REPO, ID],
    [MIRROR, MIRROR_ID],
  ]) {
    const repoDir = repoDirOf(e, r, id);
    const readers = path.join(repoDir, "readers");
    for (const name of fs.existsSync(readers) ? fs.readdirSync(readers) : [])
      fs.utimesSync(path.join(readers, name), then, then);
    const bases = path.join(repoDir, "bases");
    const newest = (fs.existsSync(bases) ? fs.readdirSync(bases) : [])
      .filter((name) => !name.startsWith("."))
      .map((name) => ({
        name,
        record: JSON.parse(fs.readFileSync(path.join(bases, name, "entry.json"))),
      }))
      .sort((a, b) => (b.record.entry.runSequence ?? 0) - (a.record.entry.runSequence ?? 0))[0];
    if (!newest) continue;
    const generation = "ffffffff-ffff-4fff-8fff-ffffffffffff";
    fs.cpSync(path.join(bases, newest.name), path.join(bases, generation), { recursive: true });
    const record = newest.record;
    record.entry = {
      ...record.entry,
      generation,
      runSequence: (record.entry.runSequence ?? 0) + 1,
    };
    fs.writeFileSync(path.join(bases, generation, "entry.json"), JSON.stringify(record));
  }
}

// The test of scenario ("first", "replace" or "switch").
export function killPointsTest(scenario) {
  test(`a prepare killed after each of its renames (${scenario} publish) leaves an index that a moved checkout keeps through gc`, async (t) => {
    const w = world();
    const counted = checkout(w, scenario);
    const log = path.join(tmpdir("cgb-renames."), "log");
    const whole = await prepare(w, counted.e, counted.dir, { log });
    assert.equal(whole.code, 0, whole.stdout + whole.stderr);
    assert.equal(whole.json.baseRef, "path", "CONTROL: a path-mode publish");
    if (scenario === "replace")
      assert.equal(whole.json.generation, w.newer, "CONTROL: the publish replaces the older base");
    const names = fs.readFileSync(log, "utf8").split("\n").filter(Boolean);
    const renames = names.length;
    assert.ok(renames >= 4, `CONTROL: the prepare renamed ${renames} times`);
    if (scenario !== "first")
      assert.ok(
        names.includes("codegraph.db.old-wal"),
        "CONTROL: the log's mirror is a kill point"
      );
    // Container names end in a random id, and staging directories in a random suffix.
    t.diagnostic(
      `${renames} kill points: ${names.map((name) => name.replace(/-[0-9a-f]{32}$|\.[A-Za-z0-9]{6}$/, "-*")).join(", ")}`
    );
    const failures = [];
    let committed = 0;
    for (let killAt = 1; killAt <= renames; killAt++) {
      const { e, dir } = checkout(w, scenario);
      const killed = await prepare(w, e, dir, { killAt });
      assert.equal(
        killed.signal,
        "SIGKILL",
        `CONTROL: killed at rename ${killAt}: ${killed.stderr}`
      );
      // The index answers at every kill point before anything can repair it: the old pointer or the new one. A first
      // publish has no index before its pointer moves in.
      const pointer = pointedContainer(path.join(dir, ".codegraph", "codegraph.db")) !== null;
      if (pointer) committed++;
      const direct = query(dir);
      const answers = direct.code === 0 || (scenario === "first" && !pointer);
      const moved = path.join(tmpdir("cgb-moved."), "checkout");
      fs.renameSync(dir, moved);
      const read = launcherQuery(e, moved);
      pressure(e);
      const collected = [];
      for (const [r, id] of [
        [REPO, ID],
        [MIRROR, MIRROR_ID],
      ])
        collected.push((await collectRepository(e.CODEGRAPH_BASES_STORE, r, id)).deleted.length);
      const after = query(moved);
      if (!answers || read.code !== 0 || after.code !== 0)
        failures.push({
          killAt,
          direct: { code: direct.code, pointer, out: direct.out.trim().slice(0, 200) },
          read: read.code,
          deleted: collected,
          query: after.code,
          out: after.out.trim().slice(0, 200),
        });
    }
    if (scenario === "first")
      assert.ok(
        committed > 0 && committed < renames,
        `CONTROL: ${committed} of ${renames} kill points come after the pointer's rename`
      );
    assert.deepEqual(failures, [], `of ${renames} kill points`);
  });
}
