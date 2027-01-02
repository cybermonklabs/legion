// R14 in cow mode (review 3-1): cow mode never copies the store's base, so before it attaches a checkout to it, prepare
// reads the base once for SHA-256. A base whose bytes changed at the same size is refused (raw-digest) and deleted, and
// prepare downloads the bucket's entry of the same generation, as copy mode does.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { cowEnv, repositoryStore, sha256 } from "./cow.mjs";
import { ENGINE, HISTORY, ID, index, publish } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";

function rowHash(file, row) {
  const handle = new DatabaseSync(file, { readOnly: true });
  try {
    return handle.prepare("SELECT content_hash FROM files WHERE path = ?").get(row)?.content_hash;
  } finally {
    handle.close();
  }
}

test("a stored base whose database changed at the same size is not attached: cow mode refuses it and downloads the entry", async () => {
  const e = cowEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[1]).code, 0);
  const first = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(first.code, 0, first.stderr);
  assert.equal(first.json.mode, "cow", "CONTROL: the first prepare installs shared pages");
  const entry = (await index(e, "west")).entries.at(-1);
  const db = path.join(repositoryStore(e, ENGINE, ID), "bases", entry.generation, "codegraph.db");
  const good = rowHash(db, "a.ts");
  const bytes = fs.readFileSync(db);
  const at = bytes.indexOf(Buffer.from(good));
  assert.ok(at >= 0, "CONTROL: the row's hash is in the file");
  bytes[at] = good.startsWith("0") ? 0x31 : 0x30;
  fs.chmodSync(db, 0o600);
  fs.writeFileSync(db, bytes);
  fs.chmodSync(db, 0o400);
  assert.equal(bytes.length, entry.raw.size, "CONTROL: the stored database kept the raw size");
  assert.notEqual(sha256(db), entry.raw.sha256, "CONTROL: its digest changed");
  const result = run(["prepare", checkoutAt(dir, commits[2])], e);
  assert.equal(result.code, 0, result.stdout);
  assert.equal(result.json.state, "ready");
  assert.equal(result.json.mode, "cow");
  assert.deepEqual(
    result.json.refused,
    [{ generation: entry.generation, source: "store", bucket: "west", reason: "raw-digest" }],
    `the changed stored base was attached: ${result.stdout}`
  );
  assert.equal(result.json.source, "bucket");
  assert.equal(sha256(db), entry.raw.sha256, "the store holds the bucket's verified bytes again");
});
