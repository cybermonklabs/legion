// c-r12's tool arms, continued: a newly listed repository with no base fails the gate; restoring both regions, one at
// an old commit, passes again; an unreadable bucket or the other role's pair never passes; an unchanged engine passes
// at once; an engine source that reads no setting is recorded, and one that reads an unclassified name fails.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { SOURCES_NAME } from "../lib/model.mjs";
import { bucketsOf, ENGINE } from "./flow-helpers.mjs";
import {
  build,
  engineWith,
  gate,
  HISTORY,
  INFRA,
  LEGION,
  passingPair,
  writeIndex,
} from "./gate-helpers.mjs";
import { env, LISTED, repo, run } from "./helpers.mjs";

test("a newly listed repository with no base fails the gate", async () => {
  const { e, backend } = passingPair();
  const sources = {
    revision: LISTED.revision + 1,
    sources: [
      ...LISTED.sources,
      {
        repositoryId: 424242,
        repo: "github.com/theorem-labs/new-test-repo",
        defaultBranch: "main",
      },
    ],
  };
  await backend.upload("central", SOURCES_NAME, { data: Buffer.from(JSON.stringify(sources)) });
  const g = gate(e);
  assert.equal(g.code, 1);
  const rows = g.rows.filter((r) => r.kind === "base" && r.repositoryId === 424242);
  assert.equal(
    rows.length,
    2,
    "both buckets are checked for the repository that one bucket's list adds"
  );
  assert.ok(rows.every((r) => r.state === "missing" && r.reason === "no-base"));
});

test("restored usable bases in both regions, one at an old commit, pass the gate", async () => {
  const e = env();
  const legion = repo(HISTORY);
  const infra = repo(HISTORY, { origin: "https://github.com/theorem-labs/agent-infra.git" });
  build(e, legion.dir, legion.commits[0], LEGION);
  build(e, legion.dir, legion.commits[1], LEGION);
  build(e, infra.dir, infra.commits[1], INFRA);
  const backend = createFileBackend(bucketsOf(e));
  // central keeps only the base of the old commit.
  await writeIndex(backend, "central", LEGION, (index) => ({
    ...index,
    entries: index.entries.slice(0, 1),
  }));
  const g = gate(e);
  assert.equal(g.code, 0, g.stdout + g.stderr);
  const central = g.rows.find(
    (r) => r.kind === "base" && r.repo === LEGION.repo && r.bucket === "central"
  );
  assert.equal(central.commit, legion.commits[0]);
});

test("an unreadable bucket makes the gate fail with unknown, never pass", (t) => {
  const { e } = passingPair();
  const objects = path.join(bucketsOf(e), "central", "objects");
  fs.chmodSync(objects, 0o000);
  t.after(() => fs.chmodSync(objects, 0o755));
  const g = gate(e);
  assert.equal(g.code, 1);
  assert.ok(
    g.rows.some((r) => r.state === "unknown" && r.bucket === "central"),
    g.stdout
  );
  assert.ok(!g.rows.some((r) => r.bucket === "central" && r.state === "usable"));
});

test("the gate refuses a pair whose role marker names the other role", () => {
  const { e } = passingPair();
  const g = run(
    ["gate", "--production-buckets", "west,central", "--backend", e.CODEGRAPH_BASES_BACKEND],
    e
  );
  assert.equal(g.code, 1);
  assert.match(g.stdout, /"reason":"role test"/);
});

test("an unchanged engine passes at once, and a label that is not the image's engine fails", () => {
  const e = env();
  const at = gate(e, ["--unchanged-from", ENGINE]);
  assert.equal(at.code, 0, at.stderr);
  assert.equal(at.summary.reason, "engine-unchanged");
  const other = gate(e, ["--unchanged-from", "0".repeat(64)]);
  assert.equal(other.code, 1, "an empty pair has no base of a changed engine");
  const label = gate(e, ["--unchanged-from", ENGINE, "--label", "1".repeat(64)]);
  assert.equal(label.code, 1);
  assert.ok(label.summary.failures.includes("label-mismatch"));
});

test("the gate records that an engine source reads no setting, and refuses one that reads an unclassified name", () => {
  const e = env();
  const plain = gate(e, ["--unchanged-from", ENGINE]);
  assert.equal(plain.rows[0].note, "the engine source reads no CODEGRAPH_ setting");
  const root = engineWith("const x = process.env.CODEGRAPH_NEW_EXTRACTION_KNOB;\n");
  const g = gate({ ...e, CODEGRAPH_BASE_ENGINE_ROOT: root }, ["--unchanged-from", ENGINE]);
  assert.equal(g.code, 1);
  assert.deepEqual(g.rows[0].unclassified, ["CODEGRAPH_NEW_EXTRACTION_KNOB"]);
  assert.ok(g.summary.failures.includes("settings-unreviewed"));
  // A name read through an alias or a constant counts as read.
  const alias = engineWith("const env = process.env; const K = 'CODEGRAPH_OTHER_KNOB'; env[K];\n");
  assert.deepEqual(gate({ ...e, CODEGRAPH_BASE_ENGINE_ROOT: alias }, []).rows[0].unclassified, [
    "CODEGRAPH_OTHER_KNOB",
  ]);
});
