// End-to-end rows with the fake engine and the file:// backend: build publishes, prepare installs and syncs, intercept
// routes the launcher's full builds, and count-full-builds reads what happened.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { engineHash, readEngine } from "../lib/engine.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import {
  checkoutAt,
  env,
  FAKE_CLI,
  FAKE_ENGINE,
  git,
  repo,
  run,
  tmpdir,
  write,
} from "./helpers.mjs";
import { unknownMembers } from "./s2names.mjs";

const REPO = "github.com/cybermonklabs/legion";
const ID = 1146927990;
const ENGINE = readEngine(FAKE_ENGINE, {}).hash;
const HISTORY = [
  { "a.ts": "a1\n", "b.ts": "b1\n", "c.py": "c1\n", "e.ts": "e1\n" },
  { "a.ts": "a2\n", "d.go": "d1\n" },
  { "b.ts": "b3\n", "c.py": null },
  { "e.ts": "e4\n" },
];

function bucketsOf(e) {
  return e.CODEGRAPH_BASES_BACKEND.slice("file://".length);
}

// Publishes a base of source's commit to the row's test buckets, as the builder Job does.
function publish(e, source, commit, extra = []) {
  git(source, "update-ref", "refs/heads/main", commit);
  const result = run(
    [
      "build",
      "--repo",
      REPO,
      "--repository-id",
      String(ID),
      "--branch",
      "main",
      "--test-buckets",
      "west,central",
      "--backend",
      e.CODEGRAPH_BASES_BACKEND,
      "--source-url",
      `file://${source}`,
      "--job",
      "cgb-test",
      ...extra,
    ],
    e
  );
  return result;
}

async function index(e, bucket = "west") {
  const backend = createFileBackend(bucketsOf(e));
  const got = await backend.read(
    bucket,
    objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index
  );
  return got ? { ...JSON.parse(got.data), objectGeneration: got.generation } : null;
}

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

test("prepare installs the newest ancestor base, syncs only the differences and passes the content check", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  write(checkout, { "new.ts": "untracked\n" });
  const since = new Date().toISOString();
  const log = path.join(tmpdir(), "cli.log");
  const result = run(["prepare", checkout], { ...e, FAKE_CODEGRAPH_LOG: log });
  assert.equal(result.code, 0, result.stderr);
  const r = result.json;
  assert.equal(r.state, "ready");
  assert.equal(r.baseCommit, commits[1]);
  assert.equal(r.head, commits[3]);
  assert.equal(r.differences, 4, "b.ts, c.py, e.ts and new.ts");
  assert.equal(r.parsed, 3, "b.ts and e.ts modified, new.ts added; c.py removed");
  assert.equal(r.removed, 1);
  assert.equal(r.engineHash, ENGINE);
  assert.equal(r.repositoryId, ID);
  assert.match(r.object, /codegraph\.db\.zst$/);
  assert.ok(r.objectGeneration > 0);
  assert.match(r.compressedSha256, /^[0-9a-f]{64}$/);
  assert.match(r.rawSha256, /^[0-9a-f]{64}$/);
  for (const step of [
    "classify",
    "lists",
    "select",
    "download",
    "differences",
    "install",
    "sync",
    "total",
  ])
    assert.equal(typeof r.timesMs[step], "number", step);
  assert.deepEqual(
    fs.readFileSync(log, "utf8").trim().split("\n"),
    [`sync ${checkout}`],
    "no init or index ran"
  );
  const receipt = JSON.parse(
    fs.readFileSync(path.join(checkout, ".codegraph", "base-receipt.json"), "utf8")
  );
  assert.equal(receipt.generation, r.generation);
  assert.equal(fs.statSync(path.join(checkout, ".codegraph", "codegraph.db")).mode & 0o777, 0o644);
  assert.equal(
    fs
      .readFileSync(path.join(checkout, ".codegraph", ".gitignore"), "utf8")
      .includes("*\n!.gitignore\n"),
    true
  );
  assert.equal(
    fs.existsSync(path.join(checkout, ".codegraph", "rebuild.pid")),
    false,
    "the write holder is let go"
  );
  const stored = path.join(
    e.CODEGRAPH_BASES_STORE,
    ENGINE,
    "github.com",
    "cybermonklabs",
    "legion",
    String(ID),
    "bases",
    r.generation,
    "codegraph.db"
  );
  assert.equal(fs.statSync(stored).mode & 0o777, 0o400);
  assert.notEqual(
    fs.statSync(stored).ino,
    fs.statSync(path.join(checkout, ".codegraph", "codegraph.db")).ino,
    "a copy, never a hard link"
  );
  assert.equal(run(["check", checkout], e).code, 0);
  const count = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(count.code, 0);
  assert.equal(count.json.total, 0);
  assert.ok(!count.stdout.includes("a.ts"), "the instrument prints no repository path");
});

test("prepare output holds no path of the repository's files", async () => {
  const e = env();
  const { dir, commits } = repo([{ "secret-name.ts": "s\n" }]);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[0]);
  const result = run(["prepare", checkout], e);
  assert.equal(result.code, 0, result.stderr);
  assert.ok(!result.stdout.includes("secret-name") && !result.stderr.includes("secret-name"));
});

test("count-full-builds counts a fresh local full build as 1 and says UNKNOWN for nothing enumerated or an unreadable index", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[0]);
  const since = new Date(Date.now() - 1000).toISOString();
  execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  const counted = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(counted.json.total, 1);
  const nothing = run(["count-full-builds", "--since", since], e);
  assert.equal(nothing.json.total, "UNKNOWN");
  const empty = tmpdir();
  const none = run(["count-full-builds", "--since", since, empty], e);
  assert.equal(none.json.total, "UNKNOWN", "a checkout with no index is not a zero");
  const broken = checkoutAt(dir, commits[0]);
  fs.mkdirSync(path.join(broken, ".codegraph"));
  fs.writeFileSync(path.join(broken, ".codegraph", "codegraph.db"), "not sqlite");
  const unreadable = run(["count-full-builds", "--since", since, checkout, broken], e);
  assert.equal(unreadable.json.total, "UNKNOWN");
  assert.equal(unreadable.json.checkouts[0].fullBuilds, 1);
  assert.equal(unreadable.json.checkouts[1].fullBuilds, "UNKNOWN");
});

test("prepare says base-missing (3) with no base, unlisted (10) for another repository, disk-low (4) without room", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[1]);
  const missing = run(["prepare", checkout], e);
  assert.equal(missing.code, 3, missing.stderr);
  assert.equal(missing.json.state, "base-missing");
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph")), false);
  const other = repo(HISTORY, { origin: "https://github.com/someone/else.git" });
  assert.equal(run(["prepare", other.dir], e).code, 10);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const low = run(["prepare", checkout], { ...e, CODEGRAPH_BASES_RESERVE_BYTES: String(2 ** 62) });
  assert.equal(low.code, 4, low.stderr);
  assert.equal(low.json.state, "disk-low");
});

test("prepare refuses a base whose compressed object has one flipped byte, and leaves no staging behind", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  for (const bucket of ["west", "central"]) {
    const entry = (await index(e, bucket)).entries[0];
    flipByte(e, bucket, entry.database.object, entry.database.objectGeneration);
  }
  const checkout = checkoutAt(dir, commits[2]);
  const result = run(["prepare", checkout], e);
  assert.equal(result.code, 5, result.stderr);
  assert.equal(result.json.state, "check-failed");
  assert.ok(
    result.json.refused.some((r) => r.reason === "compressed-digest"),
    JSON.stringify(result.json.refused)
  );
  const bases = path.join(
    e.CODEGRAPH_BASES_STORE,
    ENGINE,
    "github.com",
    "cybermonklabs",
    "legion",
    String(ID),
    "bases"
  );
  assert.deepEqual(fs.existsSync(bases) ? fs.readdirSync(bases) : [], []);
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
});

test("prepare refuses a base whose manifest claims another commit than its index entry", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  // The manifest now says commits[0]; the entry names the new manifest's digest, so only the identity differs.
  for (const bucket of ["west", "central"]) await claimCommit(e, bucket, commits[0]);
  const checkout = checkoutAt(dir, commits[2]);
  const result = run(["prepare", checkout], e);
  assert.equal(result.code, 5, result.stderr);
  assert.ok(
    result.json.refused.some((r) => r.reason === "manifest-identity"),
    JSON.stringify(result.json.refused)
  );
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
});

test("prepare refuses a base whose decompressed database differs from the raw digest of its index entry", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  // The compressed object and the manifest still match the entry; only the raw SHA-256 the entry names differs.
  for (const bucket of ["west", "central"]) {
    const backend = createFileBackend(bucketsOf(e));
    const name = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
    const current = await backend.read(bucket, name);
    const idx = JSON.parse(current.data);
    idx.entries.at(-1).raw.sha256 = "0".repeat(64);
    await backend.upload(
      bucket,
      name,
      { data: Buffer.from(JSON.stringify(idx)) },
      { ifGenerationMatch: current.generation }
    );
  }
  const checkout = checkoutAt(dir, commits[2]);
  const result = run(["prepare", checkout], e);
  assert.equal(result.code, 5, result.stderr);
  assert.ok(
    result.json.refused.some((r) => r.reason === "raw-digest"),
    JSON.stringify(result.json.refused)
  );
  assert.equal(fs.existsSync(path.join(checkout, ".codegraph", "codegraph.db")), false);
});

test("prepare falls back to the next candidate when the newest fails its checks", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  for (const bucket of ["west", "central"]) {
    const newest = (await index(e, bucket)).entries[1];
    flipByte(e, bucket, newest.database.object, newest.database.objectGeneration);
  }
  const checkout = checkoutAt(dir, commits[2]);
  const result = run(["prepare", checkout], e);
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.baseCommit, commits[0]);
  assert.equal(result.json.refused.length, 1);
});

test("prepare skips a newer base that is not an ancestor of HEAD", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  assert.equal(publish(e, dir, commits[3]).code, 0);
  const checkout = checkoutAt(dir, commits[1]);
  const result = run(["prepare", checkout], e);
  assert.equal(result.code, 0, result.stderr);
  assert.equal(result.json.baseCommit, commits[0]);
});

test("a second checkout takes the base from the pod store, and the store keeps the newest 2 bases", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const first = run(["prepare", checkoutAt(dir, commits[1])], e);
  assert.equal(first.json.source, "bucket");
  const second = run(["prepare", checkoutAt(dir, commits[1])], e);
  assert.equal(second.code, 0, second.stderr);
  assert.equal(second.json.source, "store");
  assert.equal(publish(e, dir, commits[1]).code, 0);
  assert.equal(run(["prepare", checkoutAt(dir, commits[2])], e).code, 0);
  assert.equal(publish(e, dir, commits[2]).code, 0);
  assert.equal(run(["prepare", checkoutAt(dir, commits[3])], e).code, 0);
  const bases = path.join(
    e.CODEGRAPH_BASES_STORE,
    ENGINE,
    "github.com",
    "cybermonklabs",
    "legion",
    String(ID),
    "bases"
  );
  const kept = fs.readdirSync(bases).filter((name) => !name.startsWith("."));
  assert.equal(kept.length, 2);
  const gens = (await index(e)).entries.map((x) => x.generation);
  assert.deepEqual(kept.sort(), gens.slice(-2).sort());
});

test("prepare reads a newer list from the bucket, and the baked one when the bucket cannot be read", async () => {
  const e = env();
  const other = repo(HISTORY, { origin: "https://github.com/theorem-labs/newer.git" });
  assert.equal(run(["prepare", other.dir], e).code, 10, "CONTROL: not in the baked list");
  const backend = createFileBackend(bucketsOf(e));
  const sources = {
    revision: 7,
    sources: [{ repositoryId: 42, repo: "github.com/theorem-labs/newer", defaultBranch: "main" }],
  };
  await backend.upload(
    "west",
    "v1/sources.json",
    { data: Buffer.from(JSON.stringify(sources)) },
    { ifGenerationMatch: 0 }
  );
  const result = run(["prepare", other.dir], e);
  assert.equal(result.code, 3, result.stderr);
  assert.equal(result.json.repositoryId, 42);
  const unreadable = run(["prepare", other.dir], {
    ...e,
    CODEGRAPH_BASES_BACKEND: "file:///nonexistent/buckets",
  });
  assert.equal(unreadable.code, 3, "the list read earlier is held in the pod store");
});

test("intercept routes each full build of a listed checkout, and never runs init or index there", async () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const log = path.join(tmpdir(), "cli.log");
  const le = { ...e, FAKE_CODEGRAPH_LOG: log };
  const said = () => (fs.existsSync(log) ? fs.readFileSync(log, "utf8").trim().split("\n") : []);

  const fresh = checkoutAt(dir, commits[1]);
  const init = run(["intercept", "init", "--yes", fresh], le);
  assert.equal(init.code, 0, init.stderr);
  assert.match(
    init.stderr,
    new RegExp(
      `CodeGraph base: ready for ${REPO} \\(engine ${ENGINE.slice(0, 12)}\\); no local full build runs \\(INFRA-6812\\)`
    )
  );
  assert.deepEqual(said(), [`sync ${fresh}`]);

  fs.rmSync(log);
  const again = run(["intercept", "init", fresh], le);
  assert.equal(again.code, 0, again.stderr);
  assert.deepEqual(
    said(),
    [`init ${fresh}`],
    "init with an index passes to CodeGraph, which only warns"
  );

  fs.rmSync(log);
  const reindex = run(["intercept", "index", fresh], le);
  assert.equal(reindex.code, 0, reindex.stderr);
  assert.deepEqual(said(), [`sync ${fresh}`], "index with a current index is a sync");
  assert.match(reindex.stderr, /CodeGraph base: synced for/);

  fs.rmSync(log);
  const stale = run(["intercept", "index", fresh], { ...le, FAKE_EXTRACTION_VERSION: "30" });
  assert.notEqual(
    stale.code,
    0,
    "an index of another extraction version needs a base of this engine, and there is none"
  );
  assert.match(stale.stderr, /CodeGraph base: base-missing for/);
  assert.ok(!said().some((line) => /^(init|index) /.test(line)), said().join("\n"));

  fs.rmSync(log, { force: true });
  const installed = checkoutAt(dir, commits[1]);
  const install = run(["intercept", "install", "-yi", "--target", "none"], le, { cwd: installed });
  assert.equal(install.code, 0, install.stderr);
  assert.deepEqual(said(), [`sync ${installed}`, `install ${installed}`]);

  fs.rmSync(log);
  const unbased = repo(HISTORY);
  const none = run(["intercept", "init", unbased.dir], {
    ...le,
    CODEGRAPH_BASES_BACKEND: `file://${tmpdir()}`,
    CODEGRAPH_BASES_STORE: tmpdir(),
  });
  assert.equal(none.code, 3);
  assert.match(none.stderr, /CodeGraph base: base-missing for/);
  assert.deepEqual(said(), [], "no full build when no base is usable");
});

// Rewrites the newest entry's manifest to claim commit, and points the entry at the new manifest's digest.
async function claimCommit(e, bucket, commit) {
  const backend = createFileBackend(bucketsOf(e));
  const name = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
  const current = await backend.read(bucket, name);
  const idx = JSON.parse(current.data);
  const entry = idx.entries.at(-1);
  const manifest = JSON.parse(
    (
      await backend.read(bucket, entry.manifest.object, {
        generation: entry.manifest.objectGeneration,
      })
    ).data
  );
  manifest.commit = commit;
  const bytes = Buffer.from(JSON.stringify(manifest));
  const put = await backend.upload(
    bucket,
    entry.manifest.object,
    { data: bytes },
    { ifGenerationMatch: entry.manifest.objectGeneration }
  );
  entry.manifest = {
    ...entry.manifest,
    objectGeneration: put.generation,
    size: bytes.length,
    sha256: crypto.createHash("sha256").update(bytes).digest("hex"),
  };
  await backend.upload(
    bucket,
    name,
    { data: Buffer.from(JSON.stringify(idx)) },
    { ifGenerationMatch: current.generation }
  );
}

function flipByte(e, bucket, object, generation) {
  const file = path.join(bucketsOf(e), bucket, "objects", object, String(generation));
  const bytes = fs.readFileSync(file);
  bytes[Math.floor(bytes.length / 2)] ^= 0x01;
  fs.chmodSync(file, 0o644);
  fs.writeFileSync(file, bytes);
}

test("the engine hash the builder publishes is the one the pod computes", () => {
  assert.equal(ENGINE, engineHash(readEngine(FAKE_ENGINE, {}).engine));
});
