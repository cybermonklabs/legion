// c-r20's builder rows: a commit-level mark (withdraw --commit) stops the builder from building that commit again in
// each bucket, while a generation mark alone lets the same commit build again as a new generation (R4). A builder that
// was already running when the withdrawal landed publishes nothing over it.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { generationsPrefix } from "../lib/model.mjs";
import { BUILDER, bucketsOf, ENGINE, ID, index, publish, REPO } from "./flow-helpers.mjs";
import { env, git, repo, TOOL } from "./helpers.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import { fourBases, HISTORY, PAIR, withdraw } from "./withdraw-helpers.mjs";

test("the builder refuses a commit that a commit-level mark withdrew, in each bucket", async () => {
  const { e, source } = await fourBases();
  const tip = source.commits[3];
  assert.equal(withdraw(e, tip).code, 0);
  const before = (await index(e, "west")).entries.length;
  const r = publish(e, source.dir, tip);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  for (const region of ["us-west1", "us-central1"])
    assert.deepEqual(r.json.buckets[region], { result: "commit-withdrawn" }, region);
  assert.equal((await index(e, "west")).entries.length, before, "no new entry");
});

test("a generation mark alone lets the same commit build again as a new generation", async () => {
  const { e, source, gens } = await fourBases();
  const tip = source.commits[3];
  assert.equal(withdraw(e, gens[3]).code, 0);
  const r = publish(e, source.dir, tip);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  const west = await index(e, "west");
  const rebuilt = west.entries.at(-1);
  assert.equal(rebuilt.commit, tip);
  assert.notEqual(rebuilt.generation, gens[3]);
  assert.equal(r.json.buckets["us-west1"].result, "published");
});

// The builder of source's main as the Job runs it, started and left running: resolves to run()'s shape.
function startBuild(e, source, extra = {}) {
  git(source, "update-ref", "refs/heads/main", git(source, "rev-parse", "HEAD").trim());
  const args = [
    "build",
    "--repo",
    REPO,
    "--repository-id",
    String(ID),
    "--branch",
    "main",
    ...PAIR,
    "--backend",
    e.CODEGRAPH_BASES_BACKEND,
    "--source-url",
    `file://${source}`,
    "--job",
    "cgb-test",
  ];
  const child = spawn(process.execPath, ["--disable-warning=ExperimentalWarning", TOOL, ...args], {
    env: { CODEGRAPH_BASES_TEST_IDENTITY: BUILDER, ...e, ...extra },
  });
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (d) => {
    stdout += d;
  });
  child.stderr.on("data", (d) => {
    stderr += d;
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

// Every usable entry of commit in each bucket: none once a withdrawal holds.
async function usableOf(e, commit) {
  const out = {};
  for (const bucket of ["west", "central"]) {
    const idx = await index(e, bucket);
    out[bucket] = (idx?.entries ?? [])
      .filter(
        (x) => x.commit === commit && !x.withdrawn && !(idx.withdrawn ?? []).includes(x.generation)
      )
      .map((x) => x.generation);
  }
  return out;
}

test("a builder that runs while its commit is withdrawn publishes nothing of it, even where no index exists yet", async () => {
  const e = env();
  const source = repo(HISTORY);
  const tip = source.commits.at(-1);
  const pause = pauseAt("after-first-object-write");
  const building = startBuild(e, source.dir, pause.env);
  await reached(pause.dir, "after-first-object-write");
  const marked = withdraw(e, tip);
  assert.equal(marked.code, 0, marked.stdout + marked.stderr);
  assert.deepEqual(
    marked.json.buckets.map((b) => b.state),
    ["no-index", "no-index"]
  );
  release(pause.dir, "after-first-object-write");
  const built = await building;
  assert.equal(built.code, 0, built.stdout + built.stderr);
  assert.deepEqual(await usableOf(e, tip), { west: [], central: [] });
  for (const bucket of ["west", "central"])
    assert.equal(
      built.json.buckets[bucket === "west" ? "us-west1" : "us-central1"].result,
      "commit-withdrawn"
    );
  // The objects it uploaded went with the entry it did not write.
  const backend = createFileBackend(bucketsOf(e));
  for (const bucket of ["west", "central"])
    assert.deepEqual(await backend.list(bucket, generationsPrefix(REPO, ID, ENGINE)), []);
});

test("a generation withdrawn in one bucket while the builder still publishes it gets no entry in the other", async () => {
  const e = env();
  const source = repo(HISTORY);
  const pause = pauseAt("after-first-object-write");
  const building = startBuild(e, source.dir, pause.env);
  await reached(pause.dir, "after-first-object-write");
  const backend = createFileBackend(bucketsOf(e));
  const uploaded = await backend.list("west", generationsPrefix(REPO, ID, ENGINE));
  const generation = uploaded[0].name
    .slice(generationsPrefix(REPO, ID, ENGINE).length)
    .split("/")[0];
  const marked = withdraw(e, generation);
  assert.equal(marked.code, 0, marked.stdout + marked.stderr);
  assert.deepEqual(
    marked.json.buckets.map((b) => b.state),
    ["no-index", "no-index"]
  );
  release(pause.dir, "after-first-object-write");
  const built = await building;
  assert.equal(built.code, 0, built.stdout + built.stderr);
  for (const bucket of ["west", "central"]) {
    const idx = await index(e, bucket);
    const live = (idx?.entries ?? []).filter((x) => x.generation === generation && !x.withdrawn);
    assert.deepEqual(live, [], `${bucket} lists the withdrawn generation as usable`);
  }
});
