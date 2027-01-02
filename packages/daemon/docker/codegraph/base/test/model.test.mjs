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
  validJobName,
} from "../lib/model.mjs";
import { jobName } from "../trigger.mjs";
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

// A Job name's shape: a DNS-1123 subdomain of at most 63 characters (Kubernetes, "Writing a Job spec":
// https://kubernetes.io/docs/concepts/workloads/controllers/job/#writing-a-job-spec; the subdomain format of
// k8s.io/apimachinery pkg/util/validation), and a pod UID's: a lowercase UUID, as k8s.io/apimachinery pkg/util/uuid
// writes it (github.com/google/uuid String()).
test("a Job name is a DNS-1123 subdomain of at most 63 characters, and a pod UID a lowercase UUID (review 3, pass 4)", () => {
  for (const [label, name] of [
    ["a trailing '-'", "cgb-1146927990-1-"],
    ["a trailing '.'", "cgb-1146927990-1."],
    ["a leading '-'", "-cgb-1146927990-1"],
    ["a leading '.'", ".cgb-1146927990-1"],
    ["an uppercase letter", "cgb-1146927990-A"],
    ["an underscore", "cgb_1146927990-1"],
    ["an empty label", "cgb..1"],
    ["a label led by '-'", "cgb.-1"],
    ["a label that ends in '-'", "cgb-.1"],
    ["64 characters", "a".repeat(64)],
    ["254 characters", "a".repeat(254)],
    ["no characters", ""],
  ])
    assert.equal(validJobName(name), false, `${label} is refused: ${name.slice(0, 70)}`);
  const trigger = [1, 12].map((attempt) =>
    jobName({ repositoryId: 1146927990, engine: E, commit: "b".repeat(40), attempt })
  );
  for (const [label, name] of [
    ["63 characters", `cgb-${"1".repeat(59)}`],
    ["labels joined by '.'", "cgb.x-1.y"],
    ["the default", "cgb-manual"],
    ["the trigger's first attempt", trigger[0]],
    ["the trigger's twelfth attempt", trigger[1]],
  ])
    assert.equal(validJobName(name), true, `${label} is accepted: ${name}`);
  assert.equal(
    `cgb-${"1".repeat(59)}`.length,
    63,
    "CONTROL: the long accepted name has 63 characters"
  );
  for (const uid of [
    "11111111-2222-4333-8444-555555555555",
    "0a1b2c3d-4e5f-6a7b-8c9d-0e1f2a3b4c5d",
  ])
    assert.equal(validGeneration(uid), true, `a pod UID is accepted: ${uid}`);
  for (const [label, uid] of [
    ["uppercase", "0A1B2C3D-4E5F-6A7B-8C9D-0E1F2A3B4C5D"],
    ["no dashes", "11111111222243338444555555555555"],
    ["35 characters", "11111111-2222-4333-8444-55555555555"],
    ["37 characters", "11111111-2222-4333-8444-5555555555555"],
    ["braces", "{11111111-2222-4333-8444-555555555555}"],
  ])
    assert.equal(validGeneration(uid), false, `a pod UID with ${label} is refused: ${uid}`);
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
