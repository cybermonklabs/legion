// The review's reproductions of a stock full build in a listed checkout, as rows: no init or index reaches CodeGraph's
// CLI, install reaches it without its init flag, count-full-builds reads 0, and intercept reports the checkout's state.
// CodeGraph 1.6.4 rebuilds a database without its schema (directory.js hasSchemalessDb), and its init works on the path
// it is given or the working directory, never the checkout's top level (bin/codegraph.js runInit).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import * as checks from "../lib/check.mjs";
import { HISTORY, publish, REPO } from "./flow-helpers.mjs";
import { checkoutAt, env, repo, tmpdir } from "./helpers.mjs";
import { cloneAt, fullBuilds, initOrIndex, intercept, withStub } from "./stub-argv/rows.mjs";

const NO_INDEX_READY =
  typeof checks.indexReady === "function"
    ? ""
    : " (pending: check.mjs has no indexReady yet, FixPrepare's)";

// A row's buckets hold a base of HISTORY's first commit; the checkouts are at its second.
function based() {
  const e = env();
  const { dir, commits } = repo(HISTORY);
  assert.equal(publish(e, dir, commits[0]).code, 0);
  return { ...withStub(e), dir, commits, since: new Date().toISOString() };
}

function tables(db) {
  const handle = new DatabaseSync(db, { readOnly: true });
  try {
    return handle
      .prepare("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
      .all()
      .map((r) => r.name);
  } finally {
    handle.close();
  }
}

test("init --yes --local-only -- -listed prepares the checkout named after --", () => {
  const s = based();
  const parent = tmpdir();
  const listed = cloneAt(s.dir, s.commits[1], path.join(parent, "-listed"));
  const result = intercept(["init", "--yes", "--local-only", "--", "-listed"], s.env, {
    cwd: parent,
  });
  assert.deepEqual(initOrIndex(s.calls()), [], "a stock init ran");
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stderr, new RegExp(`CodeGraph base: ready for ${REPO} `));
  assert.deepEqual(
    s.calls().map((c) => c.args),
    [["sync", listed]]
  );
  assert.equal(fs.readFileSync(path.join(listed, ".codegraph", ".gitignore"), "utf8"), "*\n");
  assert.ok(!fs.existsSync(path.join(parent, ".codegraph")), "an index in the working directory");
  assert.equal(fullBuilds(s.env, s.since, listed), 0);
});

test("init replaces a nonempty SQLite database without CodeGraph's schema with the base", () => {
  const s = based();
  const fresh = checkoutAt(s.dir, s.commits[1]);
  const db = path.join(fresh, ".codegraph", "codegraph.db");
  fs.mkdirSync(path.dirname(db));
  const handle = new DatabaseSync(db);
  handle.exec(
    "CREATE TABLE left_behind (x TEXT); INSERT INTO left_behind VALUES ('an interrupted init')"
  );
  handle.close();
  assert.ok(fs.statSync(db).size > 0, "CONTROL: the database is not empty");
  const result = intercept(["init", "--yes", fresh], s.env);
  assert.deepEqual(
    initOrIndex(s.calls()),
    [],
    "intercept passed init to CodeGraph, which rebuilds a database without its schema in full"
  );
  assert.match(
    result.stderr,
    new RegExp(`CodeGraph base: ready for ${REPO} `),
    `want the base in place of the schemaless database${NO_INDEX_READY}`
  );
  assert.equal(result.code, 0, result.stderr);
  assert.ok(tables(db).includes("files"), tables(db).join(","));
  assert.ok(!tables(db).includes("left_behind"), tables(db).join(","));
  assert.equal(fullBuilds(s.env, s.since, fresh), 0);
});

test("init from a subdirectory of a checkout whose top level has an index builds nothing", () => {
  const s = based();
  const fresh = checkoutAt(s.dir, s.commits[1]);
  assert.equal(intercept(["init", "--yes", fresh], s.env).code, 0, "CONTROL: the base is in place");
  s.clear();
  const sub = path.join(fresh, "sub");
  fs.mkdirSync(sub);
  const result = intercept(["init"], s.env, { cwd: sub });
  assert.deepEqual(s.calls(), [], "intercept ran CodeGraph's init in the subdirectory");
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stderr, new RegExp(`CodeGraph base: present for ${REPO} `));
  assert.ok(!fs.existsSync(path.join(sub, ".codegraph")), "an index in the subdirectory");
  assert.equal(fullBuilds(s.env, s.since, fresh, sub), "UNKNOWN", "CONTROL: sub has no index");
  assert.equal(fullBuilds(s.env, s.since, fresh), 0);
});

test("install -t --color -- -i --target none -y runs install without init, and says base-missing", () => {
  const e = env();
  const s = withStub(e);
  // No base in any bucket.
  const { dir } = repo(HISTORY);
  const result = intercept(
    ["install", "-t", "--color", "--", "-i", "--target", "none", "-y"],
    s.env,
    { cwd: dir }
  );
  assert.deepEqual(
    s.calls().map((c) => c.args),
    [["install", "--color", "-t", "--", "--target", "none", "-y"]],
    "commander reads -- as -t's value (CodeGraph drops --color first), so -i is install's init flag"
  );
  assert.equal(result.code, 3, result.stderr);
  assert.match(result.stderr, new RegExp(`CodeGraph base: base-missing for ${REPO} `));
  assert.ok(!fs.existsSync(path.join(dir, ".codegraph", "codegraph.db")), "install built an index");
});

// A CodeGraph CLI that appends its arguments as one JSON line to its log and exits with status.
function exitingCli(status) {
  const dir = tmpdir("cgb-cli.");
  const cli = path.join(dir, "codegraph");
  const log = path.join(dir, "args.log");
  fs.writeFileSync(
    cli,
    "#!/usr/bin/env node\n" +
      `require("node:fs").appendFileSync(${JSON.stringify(log)}, JSON.stringify(process.argv.slice(2)) + "\\n");\n` +
      `process.exit(${status});\n`
  );
  fs.chmodSync(cli, 0o755);
  return {
    cli,
    calls: () =>
      fs.existsSync(log)
        ? fs.readFileSync(log, "utf8").split("\n").filter(Boolean).map(JSON.parse)
        : [],
    clear: () => fs.rmSync(log, { force: true }),
  };
}

test("install --init --refresh and install --init --print-config claude run CodeGraph's install as given, with its exit status", () => {
  // stock's install action returns for --print-config and --refresh before it reads its init flag
  // (/opt/codegraph/lib/dist/bin/codegraph.js, install's action), so neither prepares the checkout.
  const stock = exitingCli(7);
  const e = { ...env(), CODEGRAPH_BASE_CLI: stock.cli };
  // A listed checkout, and no base in any bucket.
  const { dir } = repo(HISTORY);
  const control = intercept(["install", "--init"], e, { cwd: dir });
  assert.match(
    control.stderr,
    new RegExp(`CodeGraph base: base-missing for ${REPO} `),
    "CONTROL: install --init prepares the listed checkout, which has no base"
  );
  for (const args of [
    ["install", "--init", "--refresh"],
    ["install", "--init", "--print-config", "claude"],
  ]) {
    stock.clear();
    const result = intercept(args, e, { cwd: dir });
    assert.doesNotMatch(
      result.stderr,
      /CodeGraph base: /,
      `${args.join(" ")} prepared the checkout`
    );
    assert.deepEqual(stock.calls(), [args], `${args.join(" ")} did not reach CodeGraph as given`);
    assert.equal(result.code, 7, `${args.join(" ")}: ${result.stderr}`);
    assert.ok(
      !fs.existsSync(path.join(dir, ".codegraph")),
      `${args.join(" ")} made an index directory`
    );
  }
});

test("install -yi from a subdirectory of a checkout whose top level has an index runs install without init", () => {
  const s = based();
  const fresh = checkoutAt(s.dir, s.commits[1]);
  assert.equal(intercept(["init", "--yes", fresh], s.env).code, 0, "CONTROL: the base is in place");
  s.clear();
  const sub = path.join(fresh, "sub");
  fs.mkdirSync(sub);
  const result = intercept(["install", "-yi", "--target", "none"], s.env, { cwd: sub });
  assert.deepEqual(
    s.calls().map((c) => c.args),
    [["install", "-y", "--target", "none"]]
  );
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stderr, new RegExp(`CodeGraph base: present for ${REPO} `));
  assert.ok(!fs.existsSync(path.join(sub, ".codegraph")), "an index in the subdirectory");
  assert.equal(fullBuilds(s.env, s.since, fresh), 0);
});
