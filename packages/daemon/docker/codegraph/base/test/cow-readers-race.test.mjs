// gc and a pod step that publishes a path-mode container while gc reads its record (PRCReview, finding 1): prepare
// publishes the pointer, then ends its hold on the generation. gc reads the hold first, so a record whose hold it finds
// ended belongs to a container that a pointer already names; read the other way round, gc could find the container not
// yet in place and the hold already ended, and delete the record, and the next pass the base a checkout reads.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { collectRepository } from "../lib/podstore.mjs";
import { pathEnv, query, readerRecords, repositoryStore } from "./cow.mjs";
import { ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, repo, run } from "./helpers.mjs";
import { holdBase, seedDirect } from "./store-helpers.mjs";

test("gc keeps a path-mode reader whose pod step publishes and ends its hold while gc reads the record", async () => {
  const e = pathEnv();
  const store = e.CODEGRAPH_BASES_STORE;
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  const checkout = checkoutAt(dir, commits[3]);
  const first = run(["prepare", checkout], e);
  assert.equal(first.code, 0, first.stdout + first.stderr);
  assert.equal(first.json.baseRef, "path");
  const generation = first.json.generation;
  const [record] = readerRecords(e, ENGINE, ID);
  assert.equal(record.generation, generation);
  const newer = publish(e, dir, commits[1]);
  assert.equal(newer.code, 0, newer.stderr);
  await seedDirect(e, newer.json.generation, store);

  // The pod step before it publishes: it holds the generation, and its index is not in place.
  const lockPath = path.join(repositoryStore(e, ENGINE, ID), "holds", `${generation}.lock`);
  const hold = await holdBase(store, generation);
  const index = path.dirname(record.container);
  const staging = path.join(checkout, ".codegraph-race-staging");
  fs.renameSync(index, staging);

  // It publishes and ends its hold at gc's first look at the record's container or hold.
  const existsSync = fs.existsSync;
  let published = false;
  fs.existsSync = (file) => {
    const exists = existsSync(file);
    const probe = file === record.container || file === lockPath;
    if (!published && probe && new Error().stack.includes("at dropReaders (")) {
      assert.equal(existsSync(record.container), false, "CONTROL: the pod step has not published");
      fs.renameSync(staging, index);
      hold.child.kill("SIGTERM");
      const free = spawnSync("flock", ["-x", "-w", "5", lockPath, "true"]);
      assert.equal(free.status, 0, "CONTROL: the pod step ended its hold");
      published = true;
    }
    return exists;
  };
  try {
    await collectRepository(store, REPO, ID);
  } finally {
    fs.existsSync = existsSync;
    if (hold.child.exitCode === null && hold.child.signalCode === null) hold.child.kill("SIGTERM");
    await hold.ended;
  }
  assert.equal(published, true, "CONTROL: the pod step published inside gc's read of the record");
  const records = readerRecords(e, ENGINE, ID).length;
  assert.equal(query(checkout).code, 0, "CONTROL: the first pass kept the base");
  const next = await collectRepository(store, REPO, ID);
  const result = query(checkout);
  assert.equal(
    result.code,
    0,
    `records after the first pass: ${records}; deleted by the next: ${next.deleted.length}; ${result.out.trim()}`
  );
});
