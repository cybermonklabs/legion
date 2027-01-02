// Shared steps of c-r12's gate rows: two listed repositories built to the file:// test pair with the fake engine, the
// gate run as a consumer image's publish step runs it, index edits, and the settings arms (gate hash against pod step).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { createFileBackend } from "../lib/file-backend.mjs";
import { indexName } from "../lib/model.mjs";
import { BUILDER, bucketsOf, ENGINE } from "./flow-helpers.mjs";
import { checkoutAt, env, FAKE_ENGINE, git, repo, run, tmpdir } from "./helpers.mjs";

export const LEGION = { repo: "github.com/cybermonklabs/legion", id: 1146927990 };

export const INFRA = { repo: "github.com/theorem-labs/agent-infra", id: 1418087578 };

export const HISTORY = [{ "a.ts": "a1\n", "b.py": "b1\n" }, { "a.ts": "a2\n" }];

export const PAIR = ["--test-buckets", "west,central"];

export function build(e, source, commit, { repo: name, id }) {
  git(source, "update-ref", "refs/heads/main", commit);
  const args = ["build", "--repo", name, "--repository-id", String(id), "--branch", "main"];
  const result = run(
    [
      ...args,
      ...PAIR,
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${source}`,
      "--job",
      "cgb-test",
    ],
    { CODEGRAPH_BASES_TEST_IDENTITY: BUILDER, ...e }
  );
  assert.equal(result.code, 0, result.stderr);
  return result.json;
}

// A pair where the gate passes: both listed repositories built at their newest commit in both buckets.
export function passingPair() {
  const e = env();
  const legion = repo(HISTORY);
  const infra = repo(HISTORY, { origin: "https://github.com/theorem-labs/agent-infra.git" });
  build(e, legion.dir, legion.commits[1], LEGION);
  build(e, infra.dir, infra.commits[1], INFRA);
  return { e, legion, infra, backend: createFileBackend(bucketsOf(e)) };
}

export function gate(e, extra = []) {
  const result = run(["gate", ...PAIR, "--backend", e.CODEGRAPH_BASES_BACKEND, ...extra], e);
  const rows = result.stdout
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  return { ...result, rows, summary: rows.at(-1) };
}

export async function readIndex(backend, bucket, { repo: name, id }) {
  const got = await backend.read(bucket, indexName(name, id, ENGINE));
  return { value: JSON.parse(got.data), generation: got.generation };
}

export async function writeIndex(backend, bucket, target, mutate) {
  const { value, generation } = await readIndex(backend, bucket, target);
  await backend.upload(
    bucket,
    indexName(target.repo, target.id, ENGINE),
    { data: Buffer.from(JSON.stringify(mutate(value))) },
    { ifGenerationMatch: generation }
  );
}

// A copy of the fake engine whose source holds the given text in one more module.
export function engineWith(body) {
  const root = tmpdir("cgb-engine.");
  fs.cpSync(FAKE_ENGINE, root, { recursive: true });
  fs.writeFileSync(path.join(root, "lib", "dist", "extraction", "extra.js"), body);
  return root;
}

// The pod step's engine hash for a listed checkout under env: the receipt names it also when no base exists.
export function podStepHash(e) {
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[1]);
  const r = run(["prepare", checkout], e);
  assert.ok(r.json?.engineHash, r.stdout + r.stderr);
  return r.json.engineHash;
}

export function settingsArms(engineRootDir, settings) {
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

export const REAL = "/opt/codegraph";
