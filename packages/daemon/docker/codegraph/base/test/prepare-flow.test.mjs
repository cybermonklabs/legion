// End-to-end rows of prepare and count-full-builds with the fake engine and the file:// backend.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import {
  bucketsOf,
  claimCommit,
  ENGINE,
  flipByte,
  HISTORY,
  ID,
  index,
  publish,
  REPO,
} from "./flow-helpers.mjs";
import { checkoutAt, env, FAKE_CLI, repo, run, tmpdir, write } from "./helpers.mjs";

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
  assert.equal(r.engineHash, "1e18a5c26f834bedba3666d32bf3a02ee83bd0939a7f8e1734db8dd73cfd3187");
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
  assert.deepEqual(
    result.json.refused.map((r) => r.bucket).sort(),
    ["central", "west"],
    "the newest generation is refused in each bucket"
  );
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

test("a second checkout takes the base from the pod store, and the store keeps the newest base within its limit", async () => {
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
  // R5 deletes the base that is not the newest, and R19's limit (twice the largest raw base, with the download's raw and
  // compressed bytes reserved) evicts the one the new download leaves unused.
  const kept = fs.readdirSync(bases).filter((name) => !name.startsWith("."));
  const gens = (await index(e)).entries.map((x) => x.generation);
  assert.deepEqual(kept, gens.slice(-1));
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
