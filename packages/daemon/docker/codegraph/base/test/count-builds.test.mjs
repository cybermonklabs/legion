// Rows for the f1/f2 instruments: count-full-builds on a checkout with an index directory that lost its database, and
// the process sampler on every spelling of a full build, install's init flag among them.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { HISTORY } from "./flow-helpers.mjs";
import { checkoutAt, env, FAKE_CLI, repo, run, tmpdir } from "./helpers.mjs";

test("count-full-builds says UNKNOWN for a checkout with a discovered index directory that has no database", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[0]);
  execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  // After the build: the index counts 0 full builds since then.
  const since = new Date(Date.now() + 1000).toISOString();
  const control = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(control.json.total, 0, "CONTROL: one readable index built before --since");
  fs.writeFileSync(path.join(checkout, ".codegraph-notes"), "a file, not an index directory");
  assert.equal(
    run(["count-full-builds", "--since", since, checkout], e).json.total,
    0,
    "a file named like an index directory is not one"
  );
  fs.mkdirSync(path.join(checkout, ".codegraph-worktree-0123456789abcdef01234567"));
  const counted = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(counted.code, 0);
  assert.equal(counted.json.checkouts[0].fullBuilds, "UNKNOWN");
  assert.equal(counted.json.total, "UNKNOWN");
  assert.deepEqual(
    counted.json.checkouts[0].indexes.map((i) => [i.index, i.fullBuilds]),
    [
      [".codegraph", 0],
      [".codegraph-worktree-0123456789abcdef01234567", "UNKNOWN"],
    ]
  );
});

// Each argv after CodeGraph's bin/codegraph.js, and whether it builds an index in full (as commander 1.6.4 parses it).
const SPELLINGS = [
  [["init", "."], true],
  [["index"], true],
  [["--color", "index", "."], true],
  [["--no-color", "--", "init"], true],
  [["install", "-i"], true],
  [["install", "--init"], true],
  [["install", "-yi"], true],
  [["install", "-iy"], true],
  [["install", "-it", "claude"], true],
  [["install", "--target", "none", "-y", "-i"], true],
  [["install", "--target=none", "--init"], true],
  [["install", "-l", "local", "-i"], true],
  [["--color", "install", "-i"], true],
  [["install", "--no-permissions", "-i"], true],
  // commander takes --color for the program, so -t's value is "--" and -i is the init flag.
  [["install", "-t", "--color", "--", "-i", "--target", "none", "-y"], true],
  [["sync", "."], false],
  [["status"], false],
  [["install"], false],
  [["install", "-y"], false],
  [["install", "-t", "i"], false],
  [["install", "-ti"], false],
  [["install", "-yti"], false],
  [["install", "-li"], false],
  [["install", "--target", "-i"], false],
  [["install", "--print-config", "-i"], false],
  [["install", "--print-config", "claude", "-i"], false],
  [["install", "--refresh", "-i"], false],
  [["install", "--", "-i"], false],
];

test("the sampler records every process that builds an index in full, install with its init flag in every spelling, and no other", async () => {
  const bin = path.join(tmpdir(), "lib", "dist", "bin");
  fs.mkdirSync(bin, { recursive: true });
  const script = path.join(bin, "codegraph.js");
  fs.writeFileSync(script, "");
  // A shell that stays alive with the CLI's argv: /proc/<pid>/cmdline reads sh -c <script> <codegraph.js> <args...>.
  // Each in a process group of its own, so the row ends its sleep too.
  const children = SPELLINGS.map(([args]) =>
    spawn("/bin/sh", ["-c", "sleep 30; :", script, ...args], { stdio: "ignore", detached: true })
  );
  try {
    await new Promise((resolve) => setTimeout(resolve, 300));
    const sampled = await new Promise((resolve) => {
      const child = spawn(
        process.execPath,
        [
          "--disable-warning=ExperimentalWarning",
          path.join(import.meta.dirname, "..", "codegraph-base.mjs"),
          "sample-full-builds",
          "--interval",
          "0.2",
          "--duration",
          "1",
        ],
        { env: env(), stdio: ["ignore", "pipe", "inherit"] }
      );
      let out = "";
      child.stdout.on("data", (chunk) => (out += chunk));
      child.on("close", () => resolve(out));
    });
    const recorded = new Set(
      sampled
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter((line) => line.pid)
        .map((line) => line.pid)
    );
    const wrong = SPELLINGS.map(([args, builds], i) => [
      args.join(" "),
      builds,
      recorded.has(children[i].pid),
    ])
      .filter(([, builds, seen]) => builds !== seen)
      .map(([argv, builds]) => `${builds ? "missed" : "recorded"}: ${argv}`);
    assert.ok(recorded.has(children[0].pid), "CONTROL: the sampler saw the plain init process");
    assert.deepEqual(wrong, []);
  } finally {
    for (const child of children) process.kill(-child.pid, "SIGKILL");
  }
});
