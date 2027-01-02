// prepare's removal of the containers that a published index replaced (lib/pointer.mjs reapContainers), as the layer
// removes an obsolete generation: a container that a handle still reads (the layer holds a shared flock(2) on it) stays,
// marked retired for the layer's last close; the others go with their files.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { tmpdir } from "./helpers.mjs";
import { mutant, REAL } from "./mutant.mjs";

const name = (c) => `codegraph.db.cgcow-${c.repeat(32)}`;
const CURRENT = name("a");
const OLD = name("b");
const READ = name("c");

function indexDir() {
  const dir = path.join(tmpdir("cgb-reap."), ".codegraph");
  fs.mkdirSync(dir);
  const pointer = Buffer.alloc(4096);
  pointer.write(`CGCOW-POINTER-1\n${CURRENT}\n${"a".repeat(32)}\n`, "latin1");
  fs.writeFileSync(path.join(dir, "codegraph.db"), pointer);
  for (const c of [CURRENT, OLD, READ])
    for (const suffix of ["", "-wal", "-shm", ".base"])
      fs.writeFileSync(path.join(dir, `${c}${suffix}`), "x");
  return dir;
}

// A reader of container, as the layer's open handle is one: a shared flock(2) on it until the returned stop().
async function reader(container) {
  // A group of its own: flock(1)'s command inherits the locked descriptor, so the lock ends only with both.
  const child = spawn("flock", ["-s", container, "sleep", "60"], {
    stdio: "ignore",
    detached: true,
  });
  const ended = new Promise((resolve) => child.once("exit", resolve));
  const deadline = Date.now() + 10_000;
  while (spawnSync("flock", ["-n", "-x", container, "true"]).status === 0) {
    assert.ok(Date.now() < deadline, "CONTROL: the reader holds its lock");
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
  return async () => {
    process.kill(-child.pid, "SIGTERM");
    await ended;
    while (spawnSync("flock", ["-n", "-x", container, "true"]).status !== 0)
      await new Promise((resolve) => setTimeout(resolve, 20));
  };
}

// Reaps an index directory while a reader holds READ. readKept: whether READ was in place while the reader held it
// (read before the reader stops, whose lock probe would create a missing file).
async function reapWhileRead(tool) {
  const { reapContainers } = await tool.import("lib/pointer.mjs");
  const dir = indexDir();
  const stop = await reader(path.join(dir, READ));
  let retired;
  let readKept;
  try {
    retired = reapContainers(dir);
    readKept = fs.existsSync(path.join(dir, READ));
  } finally {
    await stop();
  }
  return { dir, retired, readKept, reapContainers };
}

test("the reap removes the replaced containers and keeps one that a handle reads, retired", async () => {
  const { dir, retired, readKept, reapContainers } = await reapWhileRead(REAL);
  assert.equal(readKept, true);
  assert.deepEqual(retired.map((c) => path.basename(c)).sort(), [OLD, READ].sort());
  const kept = ["codegraph.db", ...["", "-wal", "-shm", ".base"].map((s) => `${CURRENT}${s}`)];
  const read = ["", "-wal", "-shm", ".base", ".retired"].map((s) => `${READ}${s}`);
  assert.deepEqual(fs.readdirSync(dir).sort(), [...kept, ...read].sort());
  // Once the handle is gone (the layer's last close would remove it), the next publish's reap does.
  reapContainers(dir);
  assert.deepEqual(fs.readdirSync(dir).sort(), kept.sort());
  // A plain codegraph.db (a copy) names no container.
  fs.writeFileSync(path.join(dir, "codegraph.db"), "SQLite format 3\0");
  reapContainers(dir);
  assert.deepEqual(fs.readdirSync(dir), ["codegraph.db"]);
});

test("CONTROL: a reap that takes no lock removes the container a handle reads", async () => {
  const tool = mutant({
    file: "lib/pointer.mjs",
    from: 'spawnSync("flock", ["-n", "-x", container, "rm", "-f", "--", ...files], { stdio: "ignore" });',
    to: 'spawnSync("rm", ["-f", "--", ...files], { stdio: "ignore" });',
  });
  const { readKept } = await reapWhileRead(tool);
  assert.equal(readKept, false, "the test above would catch a reap without the lock");
});
