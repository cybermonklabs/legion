// Rows for the store records: object names, the s2 field names of index.json, manifest.json and sources.json, the
// choice of list, retention and the order of candidates.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import {
  applyRetention,
  manifestEngineHash,
  newestSources,
  objectNames,
  runReceiptName,
  usableEntries,
  validGeneration,
} from "../lib/model.mjs";
import { HERE } from "./helpers.mjs";
import { unknownMembers } from "./s2names.mjs";

const E = "a".repeat(64);
const G = "00000000-0000-4000-8000-000000000001";

test("names objects as s2 does", () => {
  const names = objectNames("github.com/cybermonklabs/legion", 1146927990, E, G);
  const prefix = `v1/github.com/cybermonklabs/legion/repositories/1146927990/engines/${E}/`;
  assert.equal(names.index, `${prefix}index.json`);
  assert.equal(names.manifest, `${prefix}generations/${G}/manifest.json`);
  assert.equal(names.database, `${prefix}generations/${G}/codegraph.db.zst`);
  assert.equal(
    runReceiptName(
      "github.com/cybermonklabs/legion",
      1146927990,
      E,
      "cgb-1146927990-1",
      "11111111-2222-4333-8444-555555555555"
    ),
    `runs/v1/github.com/cybermonklabs/legion/repositories/1146927990/${E}/cgb-1146927990-1/11111111-2222-4333-8444-555555555555.json`
  );
  assert.throws(() => objectNames("github.com/a/b", 0, E, G), /repository/);
  assert.throws(() => objectNames("github.com/a/b", 1, "nothex", G), /engine/);
  assert.throws(() => objectNames("github.com/a/../b", 1, E, G), /repository/);
  assert.ok(validGeneration(G));
  assert.ok(!validGeneration("0000"));
});

// A code that errorReason prints (lib/reason.mjs): one token.
const TOKEN = /^[A-Za-z0-9_.-]{1,64}$/;

test("each name check refuses a caller's value with a code and a message that names no part of it (review 3-7)", () => {
  const marker = "/tmp/PRIVATE-PATH-MARKER";
  const repo = "github.com/cybermonklabs/legion";
  for (const [label, call] of [
    ["Job name", () => runReceiptName(repo, 1, E, `${marker}/cgb-job`, G)],
    ["pod UID", () => runReceiptName(repo, 1, E, "cgb-job", `${marker}/uid`)],
    ["receipt engine hash", () => runReceiptName(repo, 1, `${marker}/engine`, "cgb-job", G)],
    ["repository", () => objectNames(`${marker}/a/b`, 1, E, G)],
    ["engine hash", () => objectNames(repo, 1, `${marker}/engine`, G)],
    ["generation", () => objectNames(repo, 1, E, `${marker}/generation`)],
  ]) {
    let thrown = null;
    try {
      call();
    } catch (error) {
      thrown = error;
    }
    assert.ok(thrown, `CONTROL: the ${label} check refuses the value`);
    assert.ok(
      !thrown.message.includes("PRIVATE-PATH-MARKER"),
      `the ${label} check's message names the value: ${thrown.message}`
    );
    assert.ok(
      typeof thrown.code === "string" && TOKEN.test(thrown.code),
      `the ${label} check's error has a code: ${thrown.code}`
    );
  }
});

test("the manifest engine hash is s2's: SHA-256 of the engine's compact JSON in its own key order", () => {
  const engine = { cli: "1.6.4", extraction: 29, kind: "stock", schema: 16, settings: {} };
  const spaced =
    '{ "cli": "1.6.4", "extraction": 29, "kind": "stock", "schema": 16, "settings": {} }';
  assert.equal(manifestEngineHash(spaced), manifestEngineHash(JSON.stringify(engine)));
});

test("a withdrawn entry is not usable, by its own mark or the index's list", () => {
  const index = {
    entries: [
      { generation: "g1", withdrawn: false },
      { generation: "g2", withdrawn: true },
      { generation: "g3", withdrawn: false },
    ],
    withdrawn: ["g3"],
  };
  assert.deepEqual(
    usableEntries(index).map((e) => e.generation),
    ["g1"]
  );
});

test("takes the newer list by revision, the baked copy when the bucket's is older or missing", () => {
  const baked = { revision: 2, sources: [] };
  assert.equal(newestSources(baked, { revision: 3, sources: [] }).revision, 3);
  assert.equal(newestSources(baked, { revision: 1, sources: [] }).revision, 2);
  assert.equal(newestSources(baked, null).revision, 2);
});

test("keeps the newest 20 entries and moves the others to retired with the time they left", () => {
  const now = Date.parse("2027-02-01T12:00:00Z");
  const entries = Array.from({ length: 23 }, (_, n) => ({
    generation: `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`,
    created: "2027-01-01T00:00:00Z",
    runSequence: 1000 + n,
  }));
  const { index, retired } = applyRetention({ entries, withdrawn: [], retired: [] }, now);
  assert.equal(index.entries.length, 20);
  assert.deepEqual(
    index.entries.map((e) => e.runSequence),
    entries.slice(3).map((e) => e.runSequence)
  );
  assert.deepEqual(
    retired.map((r) => r.runSequence),
    [1000, 1001, 1002]
  );
  assert.deepEqual(index.retired[0], {
    generation: entries[0].generation,
    runSequence: 1000,
    leftAt: "2027-02-01T12:00:00.000Z",
  });
  const few = applyRetention({ entries: entries.slice(0, 5), withdrawn: [], retired: [] }, now);
  assert.equal(few.index.entries.length, 5, "an index of 20 or fewer keeps every entry");
});

test("names retirements older than 24 h for deletion", () => {
  const now = Date.parse("2027-06-01T00:00:00Z");
  const index = {
    entries: [
      {
        generation: "00000000-0000-4000-8000-000000000009",
        created: "2026-01-01T00:00:00Z",
        runSequence: 9,
      },
    ],
    withdrawn: [],
    retired: [
      {
        generation: "00000000-0000-4000-8000-000000000001",
        runSequence: 1,
        leftAt: "2027-05-30T00:00:00Z",
      },
      {
        generation: "00000000-0000-4000-8000-000000000002",
        runSequence: 2,
        leftAt: "2027-05-31T12:00:00Z",
      },
    ],
  };
  const result = applyRetention(index, now);
  assert.equal(result.index.entries.length, 1);
  assert.deepEqual(
    result.expired.map((r) => r.runSequence),
    [1]
  );
});

test("the field-name check accepts s2's own golden records and refuses an extra member", () => {
  // The golden files are copies of s2's testdata (packages/envoy/internal/codegraphbases/testdata at 1f9ea982).
  for (const name of ["index", "manifest", "sources"]) {
    const golden = JSON.parse(
      fs.readFileSync(path.join(HERE, "s2-golden", `${name}.golden.json`), "utf8")
    );
    assert.deepEqual(unknownMembers(name, golden), [], name);
  }
  const index = JSON.parse(
    fs.readFileSync(path.join(HERE, "s2-golden", "index.golden.json"), "utf8")
  );
  index.entries[1].fileCount = 3;
  assert.deepEqual(
    unknownMembers("index", index),
    ["/entries/1/fileCount"],
    "CONTROL: an extra member is refused"
  );
});
