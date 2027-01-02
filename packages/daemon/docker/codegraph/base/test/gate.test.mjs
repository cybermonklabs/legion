// c-r12's tool arms: the engine gate (codegraph-base gate) against the file:// backend with two listed repositories.
// Each case starts from a pair where the gate passes and adds one fault: an object of the only base of one region
// deleted, its index entry removed, or the base withdrawn.
import assert from "node:assert/strict";
import { test } from "node:test";
import { ENGINE } from "./flow-helpers.mjs";
import { gate, INFRA, LEGION, PAIR, passingPair, readIndex, writeIndex } from "./gate-helpers.mjs";
import { run } from "./helpers.mjs";

test("the gate passes a pair where each listed repository has a usable base in each bucket", () => {
  const { e } = passingPair();
  const g = gate(e);
  assert.equal(g.code, 0, g.stderr);
  assert.equal(g.summary.state, "pass");
  const bases = g.rows.filter((r) => r.kind === "base");
  assert.equal(bases.length, 4, "two repositories in two buckets");
  assert.ok(bases.every((r) => r.state === "usable" && r.engineHash === ENGINE));
});

test("a deleted object of the only base in one region fails the gate, although the index still lists it", async () => {
  const { e, backend } = passingPair();
  const { value } = await readIndex(backend, "central", LEGION);
  const entry = value.entries.at(-1);
  await backend.remove("central", entry.database.object, {
    generation: entry.database.objectGeneration,
  });
  const g = gate(e);
  assert.equal(g.code, 1);
  assert.equal(g.summary.state, "fail");
  const row = g.rows.find(
    (r) => r.kind === "base" && r.repo === LEGION.repo && r.bucket === "central"
  );
  assert.equal(row.state, "missing");
  assert.match(row.reason, /database-missing/);
  assert.equal(
    g.rows.find((r) => r.kind === "base" && r.repo === LEGION.repo && r.bucket === "west").state,
    "usable"
  );
  // The failure prints the two-phase steps that let an engine through.
  assert.match(g.stderr, /add \{"hash":"[0-9a-f]{64}","image":/);
  assert.match(g.stderr, /Re-run this job/);
});

test("an index entry removed from one region fails the gate", async () => {
  const { e, backend } = passingPair();
  await writeIndex(backend, "west", INFRA, (index) => ({ ...index, entries: [] }));
  const g = gate(e);
  assert.equal(g.code, 1);
  const row = g.rows.find((r) => r.kind === "base" && r.repo === INFRA.repo && r.bucket === "west");
  assert.deepEqual([row.state, row.reason], ["missing", "no-base"]);
});

test("a base withdrawn in one bucket's index fails the gate in both buckets", async () => {
  const { e, backend } = passingPair();
  const { value } = await readIndex(backend, "west", LEGION);
  const generation = value.entries.at(-1).generation;
  const w = run(
    [
      "withdraw",
      "--repo",
      LEGION.repo,
      "--repository-id",
      String(LEGION.id),
      "--engine",
      ENGINE,
      "--generation",
      generation,
      "--reason",
      "c-r12 test",
      ...PAIR,
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
    ],
    {
      ...e,
      CODEGRAPH_BASES_TEST_IDENTITY:
        "codegraph-bases-acceptance@theorem-agent-infra.iam.gserviceaccount.com",
    }
  );
  assert.equal(w.code, 0, w.stdout + w.stderr);
  // Take the mark back out of central's index: the union of both indexes still withdraws it there.
  await writeIndex(backend, "central", LEGION, (index) => ({
    ...index,
    withdrawn: [],
    entries: index.entries.map((x) => ({ ...x, withdrawn: false })),
  }));
  const g = gate(e);
  assert.equal(g.code, 1);
  for (const bucket of ["west", "central"]) {
    const row = g.rows.find(
      (r) => r.kind === "base" && r.repo === LEGION.repo && r.bucket === bucket
    );
    assert.deepEqual([row.state, row.reason], ["missing", "withdrawn"], bucket);
  }
});
