// c-r12's tool arms: the engine gate (codegraph-base gate) against the file:// backend with two listed repositories.
// Each case starts from a pair where the gate passes and adds one fault: the only base of one region removed, the base
// withdrawn, a newly listed repository with no base. Restoring both regions, one at an old commit, passes again. The
// settings arms change each engine-affecting setting alone and compare the gate's hash with the pod step's.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { ENGINE_SETTINGS } from "../lib/engine.mjs";
import { OTHER_SETTINGS } from "../lib/engine-settings.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { indexName, SOURCES_NAME } from "../lib/model.mjs";
import { bucketsOf, ENGINE } from "./flow-helpers.mjs";
import { checkoutAt, env, FAKE_ENGINE, git, LISTED, repo, run, tmpdir } from "./helpers.mjs";

const LEGION = { repo: "github.com/cybermonklabs/legion", id: 1146927990 };
const INFRA = { repo: "github.com/theorem-labs/agent-infra", id: 1418087578 };
const HISTORY = [{ "a.ts": "a1\n", "b.py": "b1\n" }, { "a.ts": "a2\n" }];
const PAIR = ["--test-buckets", "west,central"];

function build(e, source, commit, { repo: name, id }) {
  git(source, "update-ref", "refs/heads/main", commit);
  const args = ["build", "--repo", name, "--repository-id", String(id), "--branch", "main"];
  const result = run(
    [...args, ...PAIR, "--backend", e.CODEGRAPH_BASES_BACKEND, "--source-url", `file://${source}`, "--job", "cgb-test"],
    e
  );
  assert.equal(result.code, 0, result.stderr);
  return result.json;
}

// A pair where the gate passes: both listed repositories built at their newest commit in both buckets.
function passingPair() {
  const e = env();
  const legion = repo(HISTORY);
  const infra = repo(HISTORY, { origin: "https://github.com/theorem-labs/agent-infra.git" });
  build(e, legion.dir, legion.commits[1], LEGION);
  build(e, infra.dir, infra.commits[1], INFRA);
  return { e, legion, infra, backend: createFileBackend(bucketsOf(e)) };
}

function gate(e, extra = []) {
  const result = run(["gate", ...PAIR, "--backend", e.CODEGRAPH_BASES_BACKEND, ...extra], e);
  const rows = result.stdout
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  return { ...result, rows, summary: rows.at(-1) };
}

async function readIndex(backend, bucket, { repo: name, id }) {
  const got = await backend.read(bucket, indexName(name, id, ENGINE));
  return { value: JSON.parse(got.data), generation: got.generation };
}

async function writeIndex(backend, bucket, target, mutate) {
  const { value, generation } = await readIndex(backend, bucket, target);
  await backend.upload(
    bucket,
    indexName(target.repo, target.id, ENGINE),
    { data: Buffer.from(JSON.stringify(mutate(value))) },
    { ifGenerationMatch: generation }
  );
}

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
  const row = g.rows.find((r) => r.kind === "base" && r.repo === LEGION.repo && r.bucket === "central");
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
    ["withdraw", "--repo", LEGION.repo, "--repository-id", String(LEGION.id), "--engine", ENGINE,
      "--generation", generation, "--reason", "c-r12 test", ...PAIR, "--backend", e.CODEGRAPH_BASES_BACKEND],
    { ...e, CODEGRAPH_BASES_TEST_ACCOUNT: "codegraph-bases-acceptance@theorem-agent-infra.iam.gserviceaccount.com" }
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
    const row = g.rows.find((r) => r.kind === "base" && r.repo === LEGION.repo && r.bucket === bucket);
    assert.deepEqual([row.state, row.reason], ["missing", "withdrawn"], bucket);
  }
});

test("a newly listed repository with no base fails the gate", async () => {
  const { e, backend } = passingPair();
  const sources = {
    revision: LISTED.revision + 1,
    sources: [
      ...LISTED.sources,
      { repositoryId: 424242, repo: "github.com/theorem-labs/new-test-repo", defaultBranch: "main" },
    ],
  };
  await backend.upload("central", SOURCES_NAME, { data: Buffer.from(JSON.stringify(sources)) });
  const g = gate(e);
  assert.equal(g.code, 1);
  const rows = g.rows.filter((r) => r.kind === "base" && r.repositoryId === 424242);
  assert.equal(rows.length, 2, "both buckets are checked for the repository that one bucket's list adds");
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
  await writeIndex(backend, "central", LEGION, (index) => ({ ...index, entries: index.entries.slice(0, 1) }));
  const g = gate(e);
  assert.equal(g.code, 0, g.stdout + g.stderr);
  const central = g.rows.find((r) => r.kind === "base" && r.repo === LEGION.repo && r.bucket === "central");
  assert.equal(central.commit, legion.commits[0]);
});

test("an unreadable bucket makes the gate fail with unknown, never pass", (t) => {
  const { e } = passingPair();
  const objects = path.join(bucketsOf(e), "central", "objects");
  fs.chmodSync(objects, 0o000);
  t.after(() => fs.chmodSync(objects, 0o755));
  const g = gate(e);
  assert.equal(g.code, 1);
  assert.ok(g.rows.some((r) => r.state === "unknown" && r.bucket === "central"), g.stdout);
  assert.ok(!g.rows.some((r) => r.bucket === "central" && r.state === "usable"));
});

test("the gate refuses a pair whose role marker names the other role", () => {
  const { e } = passingPair();
  const g = run(["gate", "--production-buckets", "west,central", "--backend", e.CODEGRAPH_BASES_BACKEND], e);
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

// A copy of the fake engine whose source holds the given text in one more module.
function engineWith(body) {
  const root = tmpdir("cgb-engine.");
  fs.cpSync(FAKE_ENGINE, root, { recursive: true });
  fs.writeFileSync(path.join(root, "lib", "dist", "extraction", "extra.js"), body);
  return root;
}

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
  assert.deepEqual(
    gate({ ...e, CODEGRAPH_BASE_ENGINE_ROOT: alias }, []).rows[0].unclassified,
    ["CODEGRAPH_OTHER_KNOB"]
  );
});

// The pod step's engine hash for a listed checkout under env: the receipt names it also when no base exists.
function podStepHash(e) {
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[1]);
  const r = run(["prepare", checkout], e);
  assert.ok(r.json?.engineHash, r.stdout + r.stderr);
  return r.json.engineHash;
}

function settingsArms(engineRootDir, settings) {
  const e = { ...env(), CODEGRAPH_BASE_ENGINE_ROOT: engineRootDir };
  const before = gate(e, ["--unchanged-from", "0".repeat(64)]).rows[0].engineHash;
  assert.equal(podStepHash(e), before);
  for (const name of settings) {
    const file = path.join(tmpdir(), "consumer.env");
    fs.writeFileSync(file, `# the deployment's pod env\n${name}=7\nHOME=/ignored\n`);
    const viaFile = gate(e, ["--env-file", file]).rows[0].engineHash;
    const viaImageEnv = gate({ ...e, [name]: "7" }).rows[0].engineHash;
    const pod = podStepHash({ ...e, [name]: "7" });
    assert.notEqual(viaFile, before, `${name} changes the engine hash`);
    assert.equal(viaFile, pod, `${name}: the gate computes the pod step's hash`);
    assert.equal(viaImageEnv, pod, `${name}: the image's own environment counts the same`);
  }
}

test("each engine-affecting setting, changed alone, changes the hash the same way in the gate and the pod step", () => {
  settingsArms(FAKE_ENGINE, ENGINE_SETTINGS);
});

const REAL = "/opt/codegraph";
test(
  "against the installed engine: every setting its source reads is classified, and each engine-affecting one it reads changes both hashes",
  { skip: !fs.existsSync(path.join(REAL, "lib", "dist", "extraction", "extraction-version.js")) },
  () => {
    // The list comes from the engine source here, not from the hash code: every process.env read of a CODEGRAPH_
    // name in the modules that write an index (extraction, resolution, db, the indexer).
    const found = new Set();
    const walk = (dir) => {
      for (const d of fs.readdirSync(dir, { withFileTypes: true })) {
        const file = path.join(dir, d.name);
        if (d.isDirectory()) walk(file);
        else if (d.name.endsWith(".js"))
          for (const m of fs.readFileSync(file, "utf8").matchAll(/process\.env\.(CODEGRAPH_[A-Z0-9_]+)/g))
            found.add(m[1]);
      }
    };
    const dist = path.join(REAL, "lib", "dist");
    for (const sub of ["extraction", "resolution", "db"]) walk(path.join(dist, sub));
    for (const m of fs.readFileSync(path.join(dist, "index.js"), "utf8").matchAll(/process\.env\.(CODEGRAPH_[A-Z0-9_]+)/g))
      found.add(m[1]);
    assert.ok(found.size > 0, "the scan read the engine source (an empty scan proves nothing)");
    for (const name of found)
      assert.ok(ENGINE_SETTINGS.includes(name) || name in OTHER_SETTINGS, `${name} is classified`);
    const affecting = [...found].filter((name) => ENGINE_SETTINGS.includes(name));
    assert.ok(affecting.length > 0);
    const e = env();
    const g = gate({ ...e, CODEGRAPH_BASE_ENGINE_ROOT: REAL }, ["--unchanged-from", "0".repeat(64)]);
    assert.deepEqual(g.rows[0].unclassified, [], "the gate's own scan of the whole engine finds no unclassified name");
    settingsArms(REAL, affecting);
  }
);
