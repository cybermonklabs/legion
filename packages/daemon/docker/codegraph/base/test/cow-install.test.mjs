// prepare in cow mode (INFRA-6812 S-F): with the shared-page layer installed, the staging index directory holds a
// pointer and a container over the stored base in place of a copy; alignStats and stock sync run through the layer
// there, and the directory is renamed into place, so a reader still sees no index or a ready one (review H5).
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import {
  containers,
  cowEnv,
  head,
  POINTER_MAGIC,
  query,
  readerRecords,
  repositoryStore,
  sha256,
  storeElsewhere,
} from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, TOOL, tmpdir, write } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";

function start(args, environment) {
  const child = spawn(process.execPath, ["--disable-warning=ExperimentalWarning", TOOL, ...args], {
    env: environment,
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (c) => {
    stdout += c;
  });
  child.stderr.on("data", (c) => {
    stderr += c;
  });
  return new Promise((resolve) =>
    child.on("close", (code) => {
      let json = null;
      try {
        json = JSON.parse(stdout.trim().split("\n").at(-1));
      } catch {}
      resolve({ code, stdout, stderr, json });
    })
  );
}

async function prepareCow(e) {
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  write(checkout, { "new.ts": "untracked\n" });
  const log = path.join(tmpdir(), "cli.log");
  const pause = pauseAt("fake-sync");
  const done = start(["prepare", checkout], { ...e, ...pause.env, FAKE_CODEGRAPH_LOG: log });
  try {
    await reached(pause.dir, "fake-sync");
    assert.equal(
      fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")),
      false,
      "no index is visible while sync runs (H5)"
    );
    const staging = fs.readdirSync(checkout).filter((n) => n.startsWith(".codegraph-staging-"));
    assert.equal(staging.length, 1);
    assert.equal(head(path.join(checkout, staging[0], "codegraph.db")), POINTER_MAGIC);
  } finally {
    release(pause.dir, "fake-sync");
  }
  const result = await done;
  assert.equal(result.code, 0, result.stderr);
  return { checkout, log, result, r: result.json };
}

function assertCowIndex(e, { checkout, log, r }) {
  assert.equal(r.state, "ready");
  assert.equal(r.mode, "cow");
  assert.equal(r.reindexed, 0);
  assert.equal(r.contentCheck.ok, true, JSON.stringify(r.contentCheck));
  assert.equal(r.parsed, 3, "b.ts and e.ts modified, new.ts added");
  assert.equal(r.removed, 1);
  const indexDir = path.join(checkout, ".codegraph");
  const db = path.join(indexDir, "codegraph.db");
  assert.equal(fs.statSync(db).size, 4096, "the index is a pointer");
  assert.equal(head(db), POINTER_MAGIC);
  assert.equal(containers(indexDir).length, 1);
  assert.deepEqual(
    fs.readdirSync(checkout).filter((n) => n.startsWith(".codegraph-")),
    [],
    "no staging directory is left"
  );
  assert.equal(fs.existsSync(path.join(indexDir, "rebuild.pid")), false);
  assert.deepEqual(fs.readFileSync(log, "utf8").trim().split("\n"), [`sync ${checkout}`]);
  const receipt = JSON.parse(fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8"));
  assert.equal(receipt.mode, "cow");
  const bare = query(checkout, { bare: true });
  assert.notEqual(
    bare.code,
    0,
    `CONTROL: a reader without the layer read the pointer: ${bare.out}`
  );
  const read = query(checkout);
  assert.equal(read.code, 0, read.out);
  assert.match(read.out, /files: 5/, "a2, b3, d1, e4 and new.ts");
  const check = run(["check", checkout], e);
  assert.equal(check.code, 0, check.stdout + check.stderr);
  assert.equal(check.json.state, "match");
  return {
    indexDir,
    stored: path.join(repositoryStore(e, ENGINE, ID), "bases", r.generation, "codegraph.db"),
  };
}

test("cow, base_ref path: the stored base is attached in staging, synced through the layer and published", async () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const got = await prepareCow(e);
  assert.equal(got.r.baseRef, "path");
  const { indexDir, stored } = assertCowIndex(e, got);
  assert.equal(fs.existsSync(`${path.join(indexDir, containers(indexDir)[0])}.base`), false);
  const readers = readerRecords(e, ENGINE, ID);
  assert.equal(readers.length, 1, "the store records the container that names its base");
  assert.equal(readers[0].generation, got.r.generation);
  assert.equal(readers[0].container, path.join(indexDir, containers(indexDir)[0]));
  assert.equal(sha256(stored), got.r.rawSha256, "the base is never written");
  for (const text of [got.result.stdout, got.result.stderr])
    assert.ok(!/new\.ts|b\.ts|e\.ts/.test(text), "no repository path in the output");
});

test("cow, base_ref link: the .base link moves with the staging directory and the index reads after the rename", async () => {
  const e = cowEnv();
  const got = await prepareCow(e);
  assert.equal(got.r.baseRef, "link");
  const { indexDir, stored } = assertCowIndex(e, got);
  const link = `${path.join(indexDir, containers(indexDir)[0])}.base`;
  assert.equal(fs.statSync(link).ino, fs.statSync(stored).ino, "a hard link to the stored base");
  assert.deepEqual(readerRecords(e, ENGINE, ID), [], "a link needs no record");
  assert.equal(sha256(stored), got.r.rawSha256, "the base is never written");
});

test("with CODEGRAPH_BASES_COW=off, or no layer installed, prepare copies the base as before", async () => {
  for (const e of [
    cowEnv({ CODEGRAPH_BASES_COW: "off" }),
    cowEnv({ CODEGRAPH_BASE_CGCOW_DIR: tmpdir() }),
  ]) {
    const { dir, commits } = repo(HISTORY);
    assert.equal(publish(e, dir, commits[1]).code, 0);
    const checkout = checkoutAt(dir, commits[2]);
    const result = run(["prepare", checkout], e);
    assert.equal(result.code, 0, result.stderr);
    assert.equal(result.json.mode, "copy");
    assert.equal(result.json.fallback, undefined);
    assert.equal(head(path.join(checkout, ".codegraph", "codegraph.db")), "SQLite format 3\0");
  }
});
