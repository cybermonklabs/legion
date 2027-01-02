// The runner reads the tree's database from start to end while the CLI runs, so the CLI's many small reads come from
// the page cache. In the production pod a cold 4.7 GB legion database on its pd-balanced volume made
// `explore expect --max-files 3` take 93.9 s (72k small reads, past the 60 s limit); with the read-through it took 29.2 s.
// The database here is a FIFO: it answers only a reader that opens it, and gives its bytes only in order.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { runCodegraph } from "../src/run.mjs";
import { tmpdir } from "./helpers.mjs";

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// A tree whose database is a FIFO, and a fake CLI that answers once .cli-go exists in its cwd (the tree).
function fifoTree() {
  const tree = tmpdir("cgq-warm-tree.");
  const db = path.join(tree, ".codegraph", "codegraph.db");
  fs.mkdirSync(path.dirname(db));
  execFileSync("mkfifo", [db]);
  const cli = path.join(tmpdir("cgq-warm-cli."), "codegraph");
  fs.writeFileSync(cli, "#!/bin/sh\nwhile [ ! -e .cli-go ]; do sleep 0.05; done\necho answered\n", {
    mode: 0o755,
  });
  return { tree, db, cli, go: () => fs.writeFileSync(path.join(tree, ".cli-go"), "") };
}

// Whether a process has the FIFO open to read (a writer's non-blocking open fails with ENXIO when none has).
function hasReader(db) {
  let fd;
  try {
    fd = fs.openSync(db, fs.constants.O_WRONLY | fs.constants.O_NONBLOCK);
  } catch (error) {
    if (error.code === "ENXIO") return false;
    throw error;
  }
  fs.closeSync(fd);
  return true;
}

test("while the CLI runs, the runner reads the tree's database from start to end", {
  timeout: 30_000,
}, async () => {
  const { tree, db, cli, go } = fifoTree();
  let settled = false;
  const run = runCodegraph({
    cli,
    argv: ["files"],
    tree,
    tmpRoot: tmpdir("cgq-tmp."),
    timeoutMs: 20_000,
  });
  void run.then(() => {
    settled = true;
  });
  // A writer's open of a FIFO waits for a reader.
  const opening = fs.promises.open(db, "w");
  let timer;
  const writer = await Promise.race([
    opening,
    new Promise((resolve) => {
      timer = setTimeout(() => resolve(null), 5000);
    }),
  ]);
  clearTimeout(timer);
  if (!writer) {
    // Nobody read: satisfy the waiting open with a reader of our own, so the test ends.
    const reader = fs.openSync(db, fs.constants.O_RDONLY | fs.constants.O_NONBLOCK);
    await (await opening).close();
    fs.closeSync(reader);
    go();
    await run;
  }
  assert.ok(writer, "nobody opened the tree's database to read it while the CLI ran");
  // 16 MiB through a 64 KiB pipe: each write returns only once the reader has taken the bytes before it.
  const chunk = Buffer.alloc(1 << 20, 0x5a);
  for (let i = 0; i < 16; i++) await writer.write(chunk);
  await writer.close();
  assert.equal(settled, false, "the database was read while the CLI still ran");
  go();
  const got = await run;
  assert.equal(got.exitCode, 0);
  assert.equal(got.stdout.toString("utf8"), "answered\n");
  assert.equal(got.stderr.toString("utf8"), "");
});

test("the runner's read of the database ends when the CLI exits, read or not", {
  timeout: 30_000,
}, async () => {
  const { tree, db, cli, go } = fifoTree();
  go();
  const got = await runCodegraph({ cli, argv: ["files"], tree, tmpRoot: tmpdir("cgq-tmp.") });
  assert.equal(got.exitCode, 0);
  assert.equal(got.stdout.toString("utf8"), "answered\n");
  // The reader may open the database only after the run returned, so look for one for 1.5 s. A reader found is held
  // with the write end open (it sees no end of file and cannot leave on its own), and gets a second to be killed.
  let held = null;
  const until = Date.now() + 1500;
  while (held === null && Date.now() < until) {
    try {
      held = fs.openSync(db, fs.constants.O_WRONLY | fs.constants.O_NONBLOCK);
    } catch (error) {
      if (error.code !== "ENXIO") throw error;
      await sleep(50);
    }
  }
  if (held === null) return;
  await sleep(1000);
  const still = hasReader(db);
  fs.closeSync(held);
  assert.equal(still, false, "a reader of the database outlived the CLI");
});

test("a tree without a database still answers: the read is only for speed", async () => {
  const tree = tmpdir("cgq-warm-tree.");
  const cli = path.join(tmpdir("cgq-warm-cli."), "codegraph");
  fs.writeFileSync(cli, "#!/bin/sh\necho answered\n", { mode: 0o755 });
  const got = await runCodegraph({ cli, argv: ["files"], tree, tmpRoot: tmpdir("cgq-tmp.") });
  assert.equal(got.exitCode, 0);
  assert.equal(got.stdout.toString("utf8"), "answered\n");
  assert.equal(got.stderr.toString("utf8"), "");
});
