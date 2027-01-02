// End-to-end rows of build with the fake engine and the file:// backend.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { engineHash, readEngine } from "../lib/engine.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, index, publish, REPO } from "./flow-helpers.mjs";
import { env, FAKE_ENGINE, git, repo, run, tmpdir } from "./helpers.mjs";
import { unknownMembers } from "./s2names.mjs";

test("build publishes a sealed base to both buckets in s2's record shapes", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const result = publish(e, dir, commits[2]);
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.buckets["us-west1"].result, "published");
  assert.equal(result.json.buckets["us-central1"].result, "published");
  const backend = createFileBackend(bucketsOf(e));
  for (const bucket of ["west", "central"]) {
    const idx = await index(e, bucket);
    assert.deepEqual(
      unknownMembers(
        "index",
        idx.objectGeneration ? { ...idx, objectGeneration: undefined } : idx
      ).filter((p) => p !== "/objectGeneration"),
      []
    );
    assert.equal(idx.engine.hash, ENGINE);
    assert.equal(idx.entries.length, 1);
    const entry = idx.entries[0];
    assert.equal(entry.commit, commits[2]);
    assert.equal(entry.tree, git(dir, "rev-parse", `${commits[2]}^{tree}`));
    assert.equal(entry.kind, "full");
    assert.equal(entry.parent, null);
    assert.equal(entry.repositoryId, ID);
    // Each digest in the entry is the digest of the object at the generation it names.
    const manifest = await backend.read(bucket, entry.manifest.object, {
      generation: entry.manifest.objectGeneration,
    });
    assert.equal(
      crypto.createHash("sha256").update(manifest.data).digest("hex"),
      entry.manifest.sha256
    );
    assert.equal(manifest.data.length, entry.manifest.size);
    const m = JSON.parse(manifest.data);
    assert.deepEqual(unknownMembers("manifest", m), []);
    assert.equal(m.commit, commits[2]);
    assert.equal(m.generation, entry.generation);
    assert.equal(
      crypto.createHash("sha256").update(JSON.stringify(m.engine)).digest("hex"),
      ENGINE
    );
    assert.equal(m.files.length, 4);
    const work = tmpdir();
    const db = await backend.download(
      bucket,
      entry.database.object,
      entry.database.objectGeneration,
      path.join(work, "db.zst")
    );
    assert.equal(db.sha256, entry.database.sha256);
    execFileSync("zstd", [
      "-q",
      "-d",
      path.join(work, "db.zst"),
      "-o",
      path.join(work, "codegraph.db"),
    ]);
    const raw = fs.readFileSync(path.join(work, "codegraph.db"));
    assert.equal(raw.length, entry.raw.size);
    assert.equal(crypto.createHash("sha256").update(raw).digest("hex"), entry.raw.sha256);
    const handle = new DatabaseSync(path.join(work, "codegraph.db"), { readOnly: true });
    assert.equal(handle.prepare("PRAGMA journal_mode").get().journal_mode, "delete");
    handle.close();
    const role = await backend.read(bucket, "v1/bucket-role.json");
    assert.deepEqual(JSON.parse(role.data), { role: "test" });
    const sources = JSON.parse((await backend.read(bucket, "v1/sources.json")).data);
    assert.deepEqual(unknownMembers("sources", sources), []);
    assert.equal(sources.revision, 1);
  }
});

test("build skips a bucket whose newest usable entry already names the commit, and refuses a bucket of the other role", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const again = publish(e, dir, commits[1]);
  assert.equal(again.code, 0, again.stderr);
  assert.equal(again.json.buckets["us-west1"].result, "skipped");
  assert.equal((await index(e)).entries.length, 1);
  const wrongRole = run(
    [
      "build",
      "--repo",
      REPO,
      "--repository-id",
      String(ID),
      "--branch",
      "main",
      "--production-buckets",
      "west,central",
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${dir}`,
      "--job",
      "cgb-test",
    ],
    e
  );
  assert.notEqual(wrongRole.code, 0);
  assert.equal(wrongRole.code, 2);
  assert.match(wrongRole.stderr, /is a test bucket, and this build writes production buckets/);
});

test("an older commit that finishes after a newer one is recorded as superseded and publishes nothing", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[2]).code, 0);
  const late = publish(e, dir, commits[1]);
  assert.equal(late.code, 0, late.stderr);
  assert.equal(late.json.buckets["us-west1"].result, "superseded");
  assert.equal(late.json.buckets["us-central1"].result, "superseded");
  const idx = await index(e);
  assert.deepEqual(
    idx.entries.map((x) => x.commit),
    [commits[2]]
  );
  assert.equal(
    idx.entries[0].runSequence,
    Number(git(dir, "show", "-s", "--format=%ct", commits[2]))
  );
  const generations = path.join(
    bucketsOf(e),
    "west",
    "objects",
    `v1/${REPO}/repositories/${ID}/engines/${ENGINE}/generations`
  );
  assert.equal(fs.readdirSync(generations).length, 1, "no objects of the superseded generation");
});

test("a failure in one bucket does not hold the other", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  fs.mkdirSync(bucketsOf(e), { recursive: true });
  fs.writeFileSync(path.join(bucketsOf(e), "central"), "not a bucket directory");
  const result = publish(e, dir, commits[1]);
  assert.notEqual(result.code, 0);
  assert.equal(result.json.buckets["us-west1"].result, "published");
  assert.equal(result.json.buckets["us-central1"].result, "failed");
  assert.equal((await index(e, "west")).entries.length, 1);
});

test("build writes its receipt under runs/ with counts and times only", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const result = publish(e, dir, commits[1], ["--pod-uid", "11111111-2222-4333-8444-555555555555"]);
  assert.equal(result.code, 0, result.stderr);
  const backend = createFileBackend(bucketsOf(e));
  const receipt = await backend.read(
    "west",
    `runs/v1/${REPO}/repositories/${ID}/${ENGINE}/cgb-test/11111111-2222-4333-8444-555555555555.json`
  );
  assert.ok(receipt, "the receipt exists");
  const text = receipt.data.toString();
  assert.ok(
    !text.includes("a.ts") && !text.includes(dir),
    "no path of the repository or the pod in the receipt"
  );
  const parsed = JSON.parse(text);
  assert.equal(parsed.repositoryId, ID);
  assert.ok(parsed.phases.some((p) => p.step === "full-build"));
});

test("the engine hash the builder publishes is the one the pod computes", () => {
  assert.equal(ENGINE, engineHash(readEngine(FAKE_ENGINE, {}).engine));
});
