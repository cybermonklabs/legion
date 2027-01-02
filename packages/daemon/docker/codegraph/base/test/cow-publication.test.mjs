// Publishing a path-mode index (PRCReview): prepare moves the container into the index directory, then renames the
// pointer over codegraph.db. Killed between the two, it leaves a container that no pointer names, which reads no
// base, so gc deletes its record and no longer keeps the base; killed after the rename, the index reads its base across
// gc. After a later publish replaced it, the old container and its record go.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { collectRepository } from "../lib/podstore.mjs";
import { containers, pathEnv, query, readerRecords, storedGenerations } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, repo, run, tmpdir } from "./helpers.mjs";
import { seedDirect, start } from "./store-helpers.mjs";

for (const crash of ["container", "pointer"]) {
  test(`a prepare killed right after the ${crash} rename: gc keeps the old base only if a pointer names the container`, async () => {
    const e = pathEnv();
    const { dir, commits } = repo(HISTORY);
    const checkout = checkoutAt(dir, commits[3]);
    const index = path.join(checkout, ".codegraph");
    const marker = path.join(tmpdir(), "killed");
    const preload = `${marker}.cjs`;
    const kills =
      crash === "container"
        ? "/^codegraph\\.db\\.cgcow-[0-9a-f]{32}$/.test(path.basename(to))"
        : 'path.basename(to) === "codegraph.db"';
    fs.writeFileSync(
      preload,
      `const fs = require("node:fs");
const path = require("node:path");
const rename = fs.renameSync;
fs.renameSync = (from, to) => {
  rename(from, to);
  if (path.dirname(to) === ${JSON.stringify(index)} && ${kills}) {
    fs.writeFileSync(${JSON.stringify(marker)}, to);
    process.kill(process.pid, "SIGKILL");
  }
};
`
    );
    const first = publish(e, dir, commits[0]);
    assert.equal(first.code, 0, first.stderr);
    const generation = first.json.generation;
    const stopped = await start(["prepare", checkout], {
      ...e,
      NODE_OPTIONS: `--require="${preload}"`,
    }).done;
    assert.equal(stopped.signal, "SIGKILL", stopped.stdout + stopped.stderr);
    assert.ok(fs.existsSync(marker), "CONTROL: prepare reached the rename");
    assert.ok(
      fs.existsSync(fs.readFileSync(marker, "utf8")),
      "CONTROL: the renamed file is in place"
    );
    assert.equal(fs.existsSync(path.join(index, "codegraph.db")), crash === "pointer");
    assert.equal(readerRecords(e, ENGINE, ID).length, 1, "CONTROL: prepare recorded its container");

    const next = publish(e, dir, commits[1]);
    assert.equal(next.code, 0, next.stderr);
    await seedDirect(e, next.json.generation, e.CODEGRAPH_BASES_STORE);
    const pass = await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
    const oldKept = storedGenerations(e, ENGINE, ID).includes(generation);
    const records = readerRecords(e, ENGINE, ID).length;
    assert.equal(
      oldKept,
      crash === "pointer",
      JSON.stringify({ oldKept, deleted: pass.deleted.length, records })
    );
    assert.equal(records, crash === "pointer" ? 1 : 0);
    if (crash === "pointer") assert.equal(query(checkout).code, 0);
    const retry = run(["prepare", checkout], e);
    assert.equal(retry.code, 0, retry.stdout + retry.stderr);
    assert.equal(query(checkout).code, 0);
    assert.equal(containers(index).length, 1, "the retry's publish removed the replaced container");
    assert.equal(readerRecords(e, ENGINE, ID).length, 1, "and its record");
  });
}

test("a copy fallback that replaces a shared-page index removes its old container and record", async () => {
  const e = pathEnv();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const index = path.join(checkout, ".codegraph");
  const first = run(["prepare", checkout], e);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.mode, "cow");
  assert.equal(containers(index).length, 1);
  assert.equal(readerRecords(e, ENGINE, ID).length, 1);
  const copy = run(["prepare", checkout], { ...e, FAKE_SYNC_CORRUPT: "cow" });
  assert.equal(copy.code, 0, copy.stdout + copy.stderr);
  assert.equal(copy.json.mode, "copy");
  assert.equal(copy.json.contentCheck.ok, true);
  assert.equal(query(checkout, { bare: true }).code, 0);
  assert.deepEqual(containers(index), [], "the plain index replaced the old container");
  assert.equal(
    readerRecords(e, ENGINE, ID).length,
    0,
    "prepare deleted the replaced container's record"
  );
  assert.ok(
    !fs.existsSync(path.join(index, "base-reader")),
    "a plain index has no base-reader file"
  );
  await collectRepository(e.CODEGRAPH_BASES_STORE, REPO, ID);
});
