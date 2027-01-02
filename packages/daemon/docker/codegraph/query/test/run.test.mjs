// Sealing a fresh stock index and running CodeGraph's read commands on a tree: the runner's stdout is the CLI's own,
// byte for byte, and it runs with a private empty HOME, a time limit and a cap on stdout.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { before, test } from "node:test";
import { runCodegraph } from "../src/run.mjs";
import { seal } from "../src/seal.mjs";
import { GIT_ENV, git, oracleEnv, SOURCES, STOCK_CLI, tmpdir, write } from "./helpers.mjs";

const ARGVS = [
  ["query", "alpha"],
  ["query", "beta", "--limit", "5", "--kind", "function"],
  ["callers", "beta"],
  ["callees", "alpha", "--limit", "3"],
  ["node", "alpha"],
  ["node", "--file", "src/b.ts", "--offset", "2", "--limit", "3"],
  ["explore", "alpha", "--max-files", "2"],
  ["impact", "beta", "--depth", "2"],
  ["files", "--format", "flat"],
  ["query", "NoSuchSymbolAnywhere"],
];

let tree;

const cleanEnv = oracleEnv;

before(() => {
  tree = path.join(tmpdir("cgq-run."), "legion");
  fs.mkdirSync(tree);
  git(tree, "init", "--quiet", "--initial-branch=main");
  write(tree, SOURCES.c1);
  git(tree, "add", "-A");
  git(tree, "commit", "--quiet", "-m", "c1");
  execFileSync(STOCK_CLI, ["init", "--yes", "--local-only", "."], {
    cwd: tree,
    env: cleanEnv(tmpdir("cgq-home.")),
    stdio: "ignore",
  });
});

test("seal leaves one database file in rollback-journal mode that passes quick_check", () => {
  const copy = path.join(tmpdir("cgq-seal."), "codegraph.db");
  fs.copyFileSync(path.join(tree, ".codegraph", "codegraph.db"), copy);
  fs.writeFileSync(`${copy}-wal`, "");
  const digest = seal(copy);
  assert.equal(digest.size, fs.statSync(copy).size);
  assert.match(digest.sha256, /^[0-9a-f]{64}$/);
  assert.ok(!fs.existsSync(`${copy}-wal`) && !fs.existsSync(`${copy}-shm`));
  const db = new DatabaseSync(copy, { readOnly: true });
  assert.equal(db.prepare("PRAGMA journal_mode").get().journal_mode, "delete");
  db.close();
});

test("seal refuses a database that fails quick_check", () => {
  const bad = path.join(tmpdir("cgq-seal."), "codegraph.db");
  fs.copyFileSync(path.join(tree, ".codegraph", "codegraph.db"), bad);
  const fd = fs.openSync(bad, "r+");
  fs.writeSync(fd, Buffer.alloc(4096, 0xff), 0, 4096, 8192);
  fs.closeSync(fd);
  assert.throws(() => seal(bad));
});

test("the runner's stdout and exit code equal the CLI's own on the same tree, for every read command", async () => {
  const tmpRoot = tmpdir("cgq-tmp.");
  for (const argv of ARGVS) {
    const direct = execFileSync(STOCK_CLI, [...argv, "--path", tree], {
      cwd: tree,
      env: cleanEnv(tmpdir("cgq-home.")),
    });
    const got = await runCodegraph({ cli: STOCK_CLI, argv, tree, tmpRoot });
    assert.equal(got.exitCode, 0, argv.join(" "));
    assert.ok(
      Buffer.compare(got.stdout, direct) === 0,
      `${argv.join(" ")}: runner stdout differs from the CLI's`
    );
  }
  assert.deepEqual(fs.readdirSync(tmpRoot), [], "each query's private HOME is removed");
});

test("the CLI runs with an empty private HOME, cwd at the tree, and --path appended", async () => {
  const dir = tmpdir("cgq-fake.");
  const fake = path.join(dir, "codegraph");
  fs.writeFileSync(
    fake,
    '#!/bin/sh\nprintf "%s\\n" "$@"; echo "cwd=$(pwd)"; echo "home=$HOME"; ls -A "$HOME" | wc -l\n',
    { mode: 0o755 }
  );
  const tmpRoot = tmpdir("cgq-tmp.");
  const got = await runCodegraph({ cli: fake, argv: ["query", "alpha"], tree, tmpRoot });
  const lines = got.stdout.toString().trim().split("\n");
  assert.deepEqual(lines.slice(0, 4), ["query", "alpha", "--path", tree]);
  assert.equal(lines[4], `cwd=${tree}`);
  assert.ok(lines[5].startsWith(`home=${tmpRoot}/`));
  assert.equal(lines[6].trim(), "0");
});

test("the CLI's environment is the reference runs' and nothing of the service's own", async () => {
  const dir = tmpdir("cgq-fake.");
  const fake = path.join(dir, "codegraph");
  fs.writeFileSync(fake, "#!/bin/sh\nenv\n", { mode: 0o755 });
  const got = await runCodegraph({
    cli: fake,
    argv: ["files"],
    tree,
    tmpRoot: tmpdir("cgq-tmp."),
    env: { ...process.env, SERVICE_SECRET: "x", CODEGRAPH_EXPLORE_DEDUP: "1" },
  });
  const env = Object.fromEntries(
    got.stdout
      .toString()
      .trim()
      .split("\n")
      .map((l) => [l.slice(0, l.indexOf("=")), l.slice(l.indexOf("=") + 1)])
      .filter(([k]) => !["PWD", "SHLVL", "_", "OLDPWD"].includes(k))
  );
  const want = { ...oracleEnv(env.HOME), TMPDIR: env.HOME };
  assert.deepEqual(env, want);
});

test("a CLI that runs past the time limit is killed with its children", async () => {
  const dir = tmpdir("cgq-fake.");
  const fake = path.join(dir, "codegraph");
  const marker = path.join(dir, "child-alive");
  fs.writeFileSync(fake, `#!/bin/sh\n(sleep 2; touch '${marker}') &\nsleep 30\n`, { mode: 0o755 });
  const started = Date.now();
  const got = await runCodegraph({
    cli: fake,
    argv: ["files"],
    tree,
    tmpRoot: tmpdir("cgq-tmp."),
    timeoutMs: 300,
  });
  assert.equal(got.timedOut, true);
  assert.ok(Date.now() - started < 5000);
  await new Promise((resolve) => setTimeout(resolve, 2500));
  assert.ok(!fs.existsSync(marker), "the CLI's child was killed too");
});

test("stdout over the cap is reported, never truncated into an answer", async () => {
  const dir = tmpdir("cgq-fake.");
  const fake = path.join(dir, "codegraph");
  fs.writeFileSync(fake, "#!/bin/sh\nhead -c 3000000 /dev/zero\n", { mode: 0o755 });
  const got = await runCodegraph({
    cli: fake,
    argv: ["files"],
    tree,
    tmpRoot: tmpdir("cgq-tmp."),
    stdoutCap: 1 << 20,
  });
  assert.equal(got.overCap, true);
  assert.equal(got.stdout, null);
});

test("stderr over its cap is reported too, never truncated into an answer", async () => {
  const dir = tmpdir("cgq-fake.");
  const fake = path.join(dir, "codegraph");
  fs.writeFileSync(fake, "#!/bin/sh\necho out\nhead -c 1500000 /dev/zero >&2\n", { mode: 0o755 });
  const got = await runCodegraph({ cli: fake, argv: ["files"], tree, tmpRoot: tmpdir("cgq-tmp.") });
  assert.equal(got.overCap, true);
  assert.equal(got.stderr, null);
});

test("stdout, stderr and a nonzero exit status pass through unchanged", async () => {
  const dir = tmpdir("cgq-fake.");
  const fake = path.join(dir, "codegraph");
  fs.writeFileSync(
    fake,
    "#!/bin/sh\nprintf 'out \\342\\234\\223\\n'\nprintf 'err line\\n' >&2\nexit 3\n",
    { mode: 0o755 }
  );
  const got = await runCodegraph({ cli: fake, argv: ["files"], tree, tmpRoot: tmpdir("cgq-tmp.") });
  assert.equal(got.exitCode, 3);
  assert.equal(got.stdout.toString("utf8"), "out \u2713\n");
  assert.equal(got.stderr.toString("utf8"), "err line\n");
});

test("the CLI changes nothing in the tree", async () => {
  const before = execFileSync(
    "git",
    ["-C", tree, "status", "--porcelain", "--ignored", "--untracked-files=all"],
    { env: GIT_ENV, encoding: "utf8" }
  );
  const listBefore = fs.readdirSync(path.join(tree, ".codegraph")).sort();
  await runCodegraph({
    cli: STOCK_CLI,
    argv: ["callers", "beta"],
    tree,
    tmpRoot: tmpdir("cgq-tmp."),
  });
  assert.equal(
    execFileSync(
      "git",
      ["-C", tree, "status", "--porcelain", "--ignored", "--untracked-files=all"],
      { env: GIT_ENV, encoding: "utf8" }
    ),
    before
  );
  assert.deepEqual(fs.readdirSync(path.join(tree, ".codegraph")).sort(), listBefore);
});
