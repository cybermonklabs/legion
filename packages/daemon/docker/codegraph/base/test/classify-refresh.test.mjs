// Rows for classify --refresh, which the launcher asks before a read in a checkout without an index: a checkout that the
// local lists (the baked copy and the copy held in the pod store) do not name is listed when a bucket's list names it
// (R10). Plain classify reads no bucket.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { bucketsOf } from "./flow-helpers.mjs";
import { env, LISTED, repo, run, tmpdir, write } from "./helpers.mjs";
import { bakedWithoutLegion } from "./stub-argv/rows.mjs";

const NEWER = { revision: 2, sources: LISTED.sources };

async function bucketList(e, bucket, sources) {
  await createFileBackend(bucketsOf(e)).upload(bucket, "v1/sources.json", {
    data: Buffer.from(JSON.stringify(sources)),
  });
}

test("classify --refresh lists a checkout that only the regional bucket's list names", async () => {
  const e = bakedWithoutLegion(env());
  await bucketList(e, "west", NEWER);
  const { dir } = repo([{ "a.ts": "a\n" }]);
  assert.equal(run(["classify", dir], e).code, 10, "CONTROL: plain classify reads no bucket");
  const result = run(["classify", "--refresh", dir], e);
  assert.equal(result.code, 0, `classify --refresh said ${result.stdout.trim()}`);
  assert.equal(result.json.repo, "github.com/cybermonklabs/legion");
  assert.equal(result.json.repositoryId, 1146927990);
  assert.equal(result.json.root, dir);
});

test("classify --refresh keeps unlisted a checkout that no list names", async () => {
  const e = bakedWithoutLegion(env());
  await bucketList(e, "west", NEWER);
  const other = repo([{ "a.ts": "a\n" }], { origin: "https://github.com/someone/else.git" });
  assert.equal(run(["classify", "--refresh", other.dir], e).code, 10);
  const plain = tmpdir();
  write(plain, { "a.ts": "a\n" });
  assert.equal(run(["classify", "--refresh", plain], e).code, 10);
  assert.equal(run(["classify", "--refresh", "/nonexistent/codegraph-base-row"], e).code, 2);
});

test("classify --refresh reads the newest local list when no bucket can be read", () => {
  const e = bakedWithoutLegion(env());
  // Each bucket's v1/sources.json is a directory where its live generation should be: every read of it fails.
  for (const bucket of ["west", "central"])
    fs.mkdirSync(path.join(bucketsOf(e), bucket, "objects", "v1", "sources.json", "1"), {
      recursive: true,
    });
  const { dir } = repo([{ "a.ts": "a\n" }]);
  const unread = run(["classify", "--refresh", dir], e);
  assert.equal(unread.code, 10, `with the baked list alone: ${unread.stdout}${unread.stderr}`);
  fs.mkdirSync(e.CODEGRAPH_BASES_STORE, { recursive: true });
  fs.writeFileSync(path.join(e.CODEGRAPH_BASES_STORE, "sources.json"), JSON.stringify(NEWER));
  const held = run(["classify", "--refresh", dir], e);
  assert.equal(held.code, 0, `with the held list naming legion: ${held.stdout}${held.stderr}`);
});
