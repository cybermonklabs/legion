// Rows for the f1/f2 instruments: count-full-builds on a checkout with an index directory that lost its database or an
// index link whose target is gone, and the process sampler on every spelling of a full build, install's init flag among
// them, with the action and the process ID in its output and no argument of the command line.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fullBuildOf } from "../lib/count.mjs";
import { HISTORY } from "./flow-helpers.mjs";
import { checkoutAt, env, FAKE_CLI, repo, run, tmpdir } from "./helpers.mjs";

test("count-full-builds names each checkout by its place among the arguments, never by its path", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const first = checkoutAt(dir, commits[0]);
  const second = checkoutAt(dir, commits[0]);
  for (const checkout of [first, second])
    execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  const since = new Date(Date.now() + 1000).toISOString();
  const counted = run(["count-full-builds", "--since", since, first, second], e);
  assert.equal(counted.code, 0, counted.stdout);
  assert.deepEqual(
    counted.json.checkouts.map((c) => [c.argument, c.fullBuilds]),
    [
      [1, 0],
      [2, 0],
    ]
  );
  for (const checkout of [first, second])
    assert.ok(!counted.stdout.includes(checkout), `the census names no path: ${counted.stdout}`);
});

test("count-full-builds reads no staging directory as an index, also one a killed prepare left (PRCReview at 23523518)", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[0]);
  execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  for (const name of [
    ".codegraph-staging-0123456789abcdef",
    ".codegraph-staging-0123456789abcdef.init",
  ]) {
    fs.mkdirSync(path.join(checkout, name));
    fs.writeFileSync(path.join(checkout, name, ".gitignore"), "*\n");
  }
  const since = new Date(Date.now() + 1000).toISOString();
  const counted = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(counted.code, 0, counted.stdout);
  assert.deepEqual(
    counted.json.checkouts.map((c) => c.fullBuilds),
    [0],
    counted.stdout
  );
});

test("count-full-builds says UNKNOWN for a checkout with a discovered index directory that has no database", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[0]);
  execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  // After the build: the index counts 0 full builds since then.
  const since = new Date(Date.now() + 1000).toISOString();
  const control = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(control.json.total, 0, "CONTROL: one readable index built before --since");
  assert.equal(control.code, 0, "CONTROL: a counted total exits 0");
  fs.writeFileSync(path.join(checkout, ".codegraph-notes"), "a file, not an index directory");
  assert.equal(
    run(["count-full-builds", "--since", since, checkout], e).json.total,
    0,
    "a file named like an index directory is not one"
  );
  fs.mkdirSync(path.join(checkout, ".codegraph-worktree-0123456789abcdef01234567"));
  const counted = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(counted.code, 1, "the exit status does not say the total is UNKNOWN");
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

test("count-full-builds says UNKNOWN, and exits 1, for a discovered index link whose target it cannot read", () => {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  const checkout = checkoutAt(dir, commits[0]);
  execFileSync(FAKE_CLI, ["init", checkout], { stdio: "ignore" });
  const since = new Date(Date.now() + 1000).toISOString();
  const control = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(control.json.total, 0, "CONTROL: one readable index built before --since");
  assert.equal(control.code, 0, "CONTROL: a counted total exits 0");
  // A worktree's index link whose target went away: the instrument cannot tell what that index held.
  const link = ".codegraph-worktree-89abcdef0123456789abcdef";
  fs.symlinkSync(path.join(tmpdir(), "gone", "index"), path.join(checkout, link));
  const counted = run(["count-full-builds", "--since", since, checkout], e);
  assert.equal(counted.json.total, "UNKNOWN", "a dangling index link counted as no full build");
  assert.deepEqual(counted.json.checkouts[0].indexes.map((i) => [i.index, i.fullBuilds]).sort(), [
    [".codegraph", 0],
    [link, "UNKNOWN"],
  ]);
  assert.equal(counted.code, 1, "the exit status does not say the total is UNKNOWN");
});

test("fullBuildOf drops every color flag before it reads the command, and reads --print-config as install does", () => {
  // bin/codegraph.js:119 filters --color and --no-color out of its whole command line before commander parses it, and
  // install's action returns for a --print-config value only when the value is not "" (`if (opts.printConfig)`).
  const cases = [
    [["--", "--color", "install", "-i"], "install --init"],
    [["--", "--no-color", "init"], "init"],
    [["--color", "--", "--no-color", "index", "."], "index"],
    [["--", "--color", "sync"], null],
    [["install", "-i", "--print-config", ""], "install --init"],
    [["install", "--print-config=", "-i"], "install --init"],
    [["install", "--print-config", "claude", "--print-config", "", "-i"], "install --init"],
    [["install", "-i", "--print-config=claude"], null],
  ];
  for (const [args, want] of cases) assert.equal(fullBuildOf(args), want, args.join(" "));
});

// A checkout path that the sampler must never print: it emits the action and the process ID, not the command line.
const PRIVATE = "/work/src/private-checkout-name";

// Each argv after CodeGraph's bin/codegraph.js, and whether it builds an index in full (as commander 1.6.4 parses it).
const SPELLINGS = [
  [["init", "."], true],
  [["init", PRIVATE], true],
  [["index"], true],
  [["--color", "index", "."], true],
  [["--no-color", "--", "init"], true],
  [["--", "--color", "install", "-i"], true],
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
    assert.ok(
      !sampled.includes("private-checkout-name"),
      `the sampler printed a path from a command line:\n${sampled}`
    );
    const lines = sampled
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
      .filter((line) => line.pid);
    const recorded = new Map(lines.map((line) => [line.pid, line]));
    const wrong = SPELLINGS.map(([args, builds], i) => [
      args.join(" "),
      builds,
      recorded.has(children[i].pid),
    ])
      .filter(([, builds, seen]) => builds !== seen)
      .map(([argv, builds]) => `${builds ? "missed" : "recorded"}: ${argv}`);
    assert.ok(recorded.has(children[0].pid), "CONTROL: the sampler saw the plain init process");
    assert.deepEqual(wrong, []);
    // Each line names the process and the full build it runs, and holds nothing else of its command line.
    const pidOf = (argv) => children[SPELLINGS.findIndex(([args]) => args.join(" ") === argv)].pid;
    assert.deepEqual(
      ["init .", `init ${PRIVATE}`, "install -i"].map((argv) => {
        const { action, pid, ...other } = recorded.get(pidOf(argv)) ?? {};
        return [argv, action, pid, Object.keys(other)];
      }),
      [
        ["init .", "init", pidOf("init ."), ["at"]],
        [`init ${PRIVATE}`, "init", pidOf(`init ${PRIVATE}`), ["at"]],
        ["install -i", "install --init", pidOf("install -i"), ["at"]],
      ]
    );
  } finally {
    for (const child of children) process.kill(-child.pid, "SIGKILL");
  }
});
