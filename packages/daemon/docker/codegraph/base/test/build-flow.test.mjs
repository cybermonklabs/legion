// End-to-end rows of build with the fake engine and the file:// backend.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { indexName, objectNames } from "../lib/model.mjs";
import { BUILDER, bucketsOf, ENGINE, HISTORY, ID, index, publish, REPO } from "./flow-helpers.mjs";
import { env, git, HERE, LISTED, repo, run, tmpdir, writeConfig } from "./helpers.mjs";
import { unknownMembers } from "./s2names.mjs";

// The golden engine hash, not computed by the tool (review 10): the SHA-256 of the fake engine's compact JSON,
// printf '%s' '{"cli":"1.6.4","extraction":29,"kind":"stock","schema":16,"settings":{}}' | sha256sum, which is
// s2-golden/fake-engine-manifest.json's engineHash.
const GOLDEN_ENGINE = "1e18a5c26f834bedba3666d32bf3a02ee83bd0939a7f8e1734db8dd73cfd3187";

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
    assert.equal(idx.engine.hash, GOLDEN_ENGINE);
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
      GOLDEN_ENGINE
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
    { ...e, CODEGRAPH_BASES_TEST_IDENTITY: BUILDER }
  );
  assert.notEqual(wrongRole.code, 0);
  assert.equal(wrongRole.code, 2);
  assert.match(wrongRole.stderr, /is a test bucket, and this build writes production buckets/);
});

test("a build whose tip is already published writes the list it carries over a lower revision in each bucket, and lists no new entry (review finding 7)", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const backend = createFileBackend(bucketsOf(e));
  const held = async (bucket) =>
    JSON.parse((await backend.read(bucket, "v1/sources.json")).data).revision;
  for (const bucket of ["west", "central"])
    assert.equal(await held(bucket), 1, `CONTROL: ${bucket} holds list revision 1`);
  // The image's list moves to revision 5; the branch stays at the published commit.
  const carried = {
    ...e,
    CODEGRAPH_BASE_CONFIG: writeConfig(tmpdir("cgb-config."), { ...LISTED, revision: 5 }),
  };
  const again = publish(carried, dir, commits[1]);
  assert.equal(again.code, 0, again.stderr);
  assert.deepEqual(
    [again.json.buckets["us-west1"].result, again.json.buckets["us-central1"].result],
    ["skipped", "skipped"],
    "CONTROL: the base needs no build"
  );
  for (const bucket of ["west", "central"]) {
    const revision = await held(bucket);
    assert.equal(
      revision,
      5,
      `${bucket} holds list revision 5 after the skipped build; it holds revision ${revision}`
    );
    assert.equal((await index(e, bucket)).entries.length, 1, `${bucket}: no new entry`);
  }
});

// A commit whose parent is parent and whose tree is treeOf's, with parent's committer time: a different commit in the
// same committer second.
function sameSecondCommit(source, parent, treeOf) {
  const date = `@${git(source, "show", "-s", "--format=%ct", parent)} +0000`;
  return execFileSync(
    "git",
    ["-C", source, "commit-tree", `${treeOf}^{tree}`, "-p", parent, "-m", "same second"],
    {
      encoding: "utf8",
      env: {
        ...process.env,
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_AUTHOR_NAME: "t",
        GIT_AUTHOR_EMAIL: "t@example.invalid",
        GIT_COMMITTER_NAME: "t",
        GIT_COMMITTER_EMAIL: "t@example.invalid",
        GIT_AUTHOR_DATE: date,
        GIT_COMMITTER_DATE: date,
      },
    }
  ).trim();
}

// Sets the run sequence of the newest entry of the bucket's index, as a builder that saw the tip then would have.
async function setNewestRunSequence(e, bucket, runSequence) {
  const backend = createFileBackend(bucketsOf(e));
  const name = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
  const current = await backend.read(bucket, name);
  const idx = JSON.parse(current.data);
  idx.entries.at(-1).runSequence = runSequence;
  await backend.upload(
    bucket,
    name,
    { data: Buffer.from(JSON.stringify(idx)) },
    { ifGenerationMatch: current.generation }
  );
}

function generationCount(e, bucket) {
  return fs.readdirSync(
    path.join(
      bucketsOf(e),
      bucket,
      "objects",
      `v1/${REPO}/repositories/${ID}/engines/${ENGINE}/generations`
    )
  ).length;
}

test("a different commit in the same committer second as the published one publishes: the builder orders by when it fetched the tip", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const first = publish(e, dir, commits[2]);
  assert.equal(first.code, 0, first.stderr);
  const same = sameSecondCommit(dir, commits[2], commits[3]);
  assert.notEqual(same, commits[2]);
  assert.equal(
    git(dir, "show", "-s", "--format=%ct", same),
    git(dir, "show", "-s", "--format=%ct", commits[2]),
    "CONTROL: the two commits share a committer second"
  );
  const before = Date.now();
  const next = publish(e, dir, same);
  const after = Date.now();
  assert.equal(next.code, 0, next.stderr);
  assert.equal(next.json.buckets["us-west1"].result, "published");
  assert.equal(next.json.buckets["us-central1"].result, "published");
  for (const bucket of ["west", "central"]) {
    const idx = await index(e, bucket);
    assert.deepEqual(
      idx.entries.map((x) => x.commit),
      [commits[2], same]
    );
    const [older, newer] = idx.entries.map((x) => x.runSequence);
    assert.ok(older < newer, "the later observation has the higher run sequence");
    assert.ok(
      newer >= before && newer <= after,
      "the run sequence is the time in milliseconds the builder fetched the tip"
    );
  }
});

test("a branch moved back to an older commit publishes that commit: the later observation is the newer entry", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[2]).code, 0);
  const back = publish(e, dir, commits[1]);
  assert.equal(back.code, 0, back.stderr);
  assert.equal(back.json.buckets["us-west1"].result, "published");
  assert.equal(back.json.buckets["us-central1"].result, "published");
  assert.deepEqual(
    (await index(e)).entries.map((x) => x.commit),
    [commits[2], commits[1]]
  );
});

test("a build whose tip fetch is older than the newest entry's is recorded as superseded and publishes nothing", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[2]).code, 0);
  // Another builder fetched the tip an hour from now and published it: this build's fetch is the older one.
  const later = Date.now() + 3600_000;
  for (const bucket of ["west", "central"]) await setNewestRunSequence(e, bucket, later);
  const late = publish(e, dir, commits[1]);
  assert.equal(late.code, 0, late.stderr);
  assert.equal(late.json.state, "superseded");
  assert.equal(late.json.buckets["us-west1"].result, "superseded");
  assert.equal(late.json.buckets["us-central1"].result, "superseded");
  for (const bucket of ["west", "central"]) {
    const idx = await index(e, bucket);
    assert.deepEqual(
      idx.entries.map((x) => [x.commit, x.runSequence]),
      [[commits[2], later]]
    );
    assert.equal(generationCount(e, bucket), 1, "no objects of the superseded generation");
  }
});

test("a later Job for the same tip publishes when an object of the newest entry was deleted with no push", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const backend = createFileBackend(bucketsOf(e));
  // The database goes in one bucket and the manifest in the other, as a lifecycle rule or a lost write leaves them.
  for (const [bucket, part] of [
    ["west", "database"],
    ["central", "manifest"],
  ]) {
    const dead = (await index(e, bucket)).entries.at(-1);
    await backend.remove(bucket, dead[part].object, { generation: dead[part].objectGeneration });
  }
  const again = publish(e, dir, commits[1]);
  assert.equal(again.code, 0, again.stderr);
  assert.equal(again.json.buckets["us-west1"].result, "published");
  assert.equal(again.json.buckets["us-central1"].result, "published");
  for (const bucket of ["west", "central"]) {
    const idx = await index(e, bucket);
    assert.equal(idx.entries.length, 1, `${bucket}: one entry of the commit`);
    const [entry] = idx.entries;
    assert.equal(entry.generation, again.json.generation);
    for (const part of ["manifest", "database"])
      assert.ok(
        await backend.stat(bucket, entry[part].object, {
          generation: entry[part].objectGeneration,
        }),
        `${bucket}: the new entry's ${part} lives`
      );
    assert.equal(idx.retired.length, 1, `${bucket}: the dead entry is retired`);
  }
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

test("a published manifest names the fixed engine of the fake engine's package files, and its chain is that engine's hash", async () => {
  // Fixed values, not computed by the tool: the engine object of CodeGraph 1.6.4 (extraction 29, schema 16, no setting)
  // and the SHA-256 of its compact JSON (s2's ManifestEngineHash).
  const fixture = JSON.parse(
    fs.readFileSync(path.join(HERE, "s2-golden", "fake-engine-manifest.json"), "utf8")
  );
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const result = publish(e, dir, commits[1]);
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.engineHash, fixture.engineHash);
  const backend = createFileBackend(bucketsOf(e));
  for (const bucket of ["west", "central"]) {
    const got = await backend.read(bucket, indexName(REPO, ID, fixture.engineHash));
    assert.ok(got, `the index of ${bucket} is under the fixture's engine hash`);
    const idx = JSON.parse(got.data);
    assert.equal(idx.engine.hash, fixture.engineHash);
    const entry = idx.entries.at(-1);
    assert.ok(
      entry.manifest.object.startsWith(
        `v1/${REPO}/repositories/${ID}/engines/${fixture.engineHash}/generations/`
      )
    );
    const manifest = JSON.parse(
      (
        await backend.read(bucket, entry.manifest.object, {
          generation: entry.manifest.objectGeneration,
        })
      ).data
    );
    for (const [member, value] of Object.entries(fixture.manifest))
      assert.deepEqual(manifest[member], value, member);
    // s2 hashes the engine's JSON in its own member order, so the order is part of the fixture.
    assert.equal(JSON.stringify(manifest.engine), JSON.stringify(fixture.manifest.engine));
    assert.equal(
      crypto.createHash("sha256").update(JSON.stringify(manifest.engine)).digest("hex"),
      fixture.engineHash
    );
  }
});
