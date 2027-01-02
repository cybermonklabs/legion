// build-job, the program of a build Job: it gets the checkout from the service with the per-build token only, runs
// CodeGraph's own full build in it, seals the database and uploads it zstd-compressed with its raw SHA-256 and size.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import {
  ENTRY,
  GIT_ENV,
  git,
  NODE,
  oracleEnv,
  STOCK_CLI,
  STOCK_ROOT,
  tmpdir,
  upstream,
} from "./helpers.mjs";

const ID = 1146927990;
const TOKEN = "build-token-6f0c2a";
const sha256 = (b) => crypto.createHash("sha256").update(b).digest("hex");

let up;
let tree;
let server;
let url;
const state = { commit: null, putStatus: 200, puts: [] };

function clone(commit) {
  const dir = path.join(tmpdir("cgq-bj-tree."), "legion");
  execFileSync("git", ["clone", "--quiet", up.bare, dir], { env: GIT_ENV });
  git(dir, "checkout", "--quiet", "--detach", commit);
  return dir;
}

function runBuildJob(workdir) {
  return new Promise((resolve) => {
    const child = spawn(NODE, [ENTRY, "build-job"], {
      env: {
        PATH: process.env.PATH,
        CODEGRAPH_QUERY_BUILD_URL: url,
        CODEGRAPH_QUERY_BUILD_TOKEN: TOKEN,
        CODEGRAPH_QUERY_WORKDIR: workdir,
        CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT,
      },
      stdio: ["ignore", "pipe", "pipe"],
    });
    const out = [];
    const err = [];
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => err.push(c));
    child.on("close", (code) =>
      resolve({
        code,
        stdout: Buffer.concat(out).toString("utf8"),
        stderr: Buffer.concat(err).toString("utf8"),
      })
    );
  });
}

before(async () => {
  up = upstream(tmpdir("cgq-bj-gh."));
  tree = clone(up.commits.c2);
  server = http.createServer((req, res) => {
    if (req.headers.authorization !== `Bearer ${TOKEN}`) {
      res.writeHead(403).end();
      return req.resume();
    }
    if (req.method === "GET" && req.url === "/b") {
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(JSON.stringify({ repositoryId: ID, commit: state.commit, name: "legion" }));
    }
    if (req.method === "GET" && req.url === "/b/checkout.tar") {
      res.writeHead(200, { "Content-Type": "application/x-tar" });
      const tar = spawn("tar", ["-c", "-C", tree, "."], { stdio: ["ignore", "pipe", "ignore"] });
      return tar.stdout.pipe(res);
    }
    if (req.method === "PUT" && req.url === "/b/database") {
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => {
        state.puts.push({ headers: req.headers, body: Buffer.concat(chunks) });
        res.writeHead(state.putStatus, { "Content-Type": "application/json" }).end("{}");
      });
      return;
    }
    res.writeHead(404).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  url = `http://127.0.0.1:${server.address().port}/b`;
});

after(() => new Promise((resolve) => server.close(resolve)));

test("uploads the sealed full index of the commit, and the CLI answers from it as from a fresh index", async () => {
  state.commit = up.commits.c2;
  state.puts.length = 0;
  state.putStatus = 200;
  const work = tmpdir("cgq-bj-work.");
  const r = await runBuildJob(work);
  assert.equal(r.code, 0, r.stdout + r.stderr);
  assert.equal(state.puts.length, 1);
  const { headers, body } = state.puts[0];
  assert.equal(Number(headers["content-length"]), body.length);
  const raw = zlib.zstdDecompressSync(body);
  assert.equal(headers["x-raw-sha256"], sha256(raw));
  assert.equal(Number(headers["x-raw-size"]), raw.length);

  const served = clone(up.commits.c2);
  fs.mkdirSync(path.join(served, ".codegraph"));
  fs.writeFileSync(path.join(served, ".codegraph", ".gitignore"), "*\n");
  fs.writeFileSync(path.join(served, ".codegraph", "codegraph.db"), raw, { mode: 0o444 });
  const db = new DatabaseSync(path.join(served, ".codegraph", "codegraph.db"), { readOnly: true });
  assert.equal(db.prepare("PRAGMA journal_mode").get().journal_mode, "delete");
  db.close();
  const fresh = clone(up.commits.c2);
  execFileSync(STOCK_CLI, ["init", "--yes", "--local-only", "."], {
    cwd: fresh,
    env: oracleEnv(tmpdir("cgq-home.")),
    stdio: "ignore",
  });
  for (const argv of [["callers", "beta"], ["node", "delta"], ["files"]]) {
    const a = execFileSync(STOCK_CLI, [...argv, "--path", served], {
      cwd: served,
      env: oracleEnv(tmpdir("cgq-home.")),
    });
    const b = execFileSync(STOCK_CLI, [...argv, "--path", fresh], {
      cwd: fresh,
      env: oracleEnv(tmpdir("cgq-home.")),
    });
    assert.equal(a.toString("utf8"), b.toString("utf8"), argv.join(" "));
  }

  const lines = r.stdout.trim().split("\n");
  assert.equal(lines.length, 1, "one line");
  const row = JSON.parse(lines[0]);
  assert.equal(row.state, "uploaded");
  assert.equal(row.commit, up.commits.c2);
  assert.equal(row.bytes, raw.length);
  for (const secret of [TOKEN, work, "beta", "delta", "src/", tree])
    assert.ok(!(r.stdout + r.stderr).includes(secret), `output holds ${secret}`);
  assert.deepEqual(fs.readdirSync(work), [], "the work directory is removed");
});

test("a checkout whose HEAD is not the build's commit uploads nothing and exits 1", async () => {
  state.commit = up.commits.c3;
  state.puts.length = 0;
  const work = tmpdir("cgq-bj-work.");
  const r = await runBuildJob(work);
  assert.equal(r.code, 1);
  assert.equal(state.puts.length, 0);
  assert.equal(JSON.parse(r.stdout.trim()).reason, "wrong-commit");
  assert.deepEqual(fs.readdirSync(work), []);
});

test("an upload that the service refuses exits 1", async () => {
  state.commit = up.commits.c2;
  state.puts.length = 0;
  state.putStatus = 422;
  try {
    const r = await runBuildJob(tmpdir("cgq-bj-work."));
    assert.equal(r.code, 1);
    assert.equal(state.puts.length, 1);
    assert.equal(JSON.parse(r.stdout.trim()).status, 422);
  } finally {
    state.putStatus = 200;
  }
});
