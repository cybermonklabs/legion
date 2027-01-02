// The content check as a gate in cow mode (spec v41 R8): after the sync through the layer, a failed check forces the
// named files' rows to be re-indexed (modified_at 0) and syncs again; a second failure falls back to a full copy with
// those files forced, and the receipt says so. The fake CLI's FAKE_SYNC_CORRUPT=cow stores a wrong hash only when
// the index is a pointer, as a layer that loses a page would; FAKE_SYNC_CORRUPT_ONCE=<file> does it once.
import assert from "node:assert/strict";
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
  storeElsewhere,
} from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, tmpdir, write } from "./helpers.mjs";

function setup(e) {
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  write(checkout, { "new.ts": "untracked\n" });
  return { checkout, log: path.join(tmpdir(), "cli.log") };
}

function syncs(log) {
  return fs
    .readFileSync(log, "utf8")
    .trim()
    .split("\n")
    .filter((l) => l.startsWith("sync "));
}

test("a stale row after the cow sync fails the check; prepare re-indexes the named file, syncs again and passes", () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { checkout, log } = setup(e);
  const once = path.join(tmpdir(), "corrupted");
  const result = run(["prepare", checkout], {
    ...e,
    FAKE_CODEGRAPH_LOG: log,
    FAKE_SYNC_CORRUPT: "cow",
    FAKE_SYNC_CORRUPT_ONCE: once,
  });
  assert.equal(result.code, 0, result.stderr);
  const r = result.json;
  assert.ok(fs.existsSync(once), "CONTROL: the fault fired");
  assert.equal(r.mode, "cow");
  assert.equal(r.reindexed, 1, "the one file with a stale row");
  assert.equal(r.contentCheck.ok, true, JSON.stringify(r.contentCheck));
  assert.equal(syncs(log).length, 2);
  assert.equal(head(path.join(checkout, ".codegraph", "codegraph.db")), POINTER_MAGIC);
  const check = run(["check", checkout], e);
  assert.equal(check.code, 0, check.stdout);
});

test("when the re-index leaves a stale row, prepare falls back to a full copy with the named files forced", () => {
  const e = cowEnv({ CODEGRAPH_BASES_STORE: storeElsewhere() });
  const { checkout, log } = setup(e);
  const result = run(["prepare", checkout], {
    ...e,
    FAKE_CODEGRAPH_LOG: log,
    FAKE_SYNC_CORRUPT: "cow",
  });
  assert.equal(result.code, 0, result.stderr);
  const r = result.json;
  assert.equal(r.state, "ready");
  assert.equal(r.mode, "copy");
  assert.equal(r.fallback.from, "cow");
  assert.equal(r.fallback.reason, "content-check");
  assert.equal(r.fallback.forced, 1);
  assert.equal(r.fallback.contentCheck.hashMismatches, 1);
  // The receipt carries every count the check returns, so a reader sees which kind of row failed.
  const counts = [
    "ok",
    "scanned",
    "rows",
    "hashMismatches",
    "missingRows",
    "extraRows",
    "duplicateRows",
    "unreadable",
  ];
  assert.deepEqual(Object.keys(r.fallback.contentCheck).sort(), [...counts].sort());
  assert.deepEqual(Object.keys(r.contentCheck).sort(), [...counts].sort());
  assert.equal(r.contentCheck.ok, true, "the full copy passes");
  assert.equal(syncs(log).length, 3, "cow, cow again, then the copy");
  const indexDir = path.join(checkout, ".codegraph");
  assert.equal(head(path.join(indexDir, "codegraph.db")), "SQLite format 3\0");
  assert.deepEqual(containers(indexDir), []);
  assert.deepEqual(
    fs.readdirSync(checkout).filter((n) => n.startsWith(".codegraph-")),
    [],
    "no staging directory is left"
  );
  assert.equal(
    JSON.parse(fs.readFileSync(path.join(indexDir, "base-receipt.json"), "utf8")).mode,
    "copy"
  );
  assert.deepEqual(readerRecords(e, ENGINE, ID), [], "no record names a container that is gone");
  assert.equal(query(checkout, { bare: true }).code, 0, "a plain database needs no layer");
  assert.equal(run(["check", checkout], e).code, 0);
  for (const text of [result.stdout, result.stderr])
    assert.ok(!/new\.ts|b\.ts|e\.ts|a\.ts/.test(text), "no repository path in the output");
});
