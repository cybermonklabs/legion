// A commit can track .codegraph. Stock `codegraph init` prints "Already initialized" and exits 0 on a database that is
// already there, and it follows a symlink there. The build Job must therefore build its index in a fresh directory of
// its own: a tracked database must not become the commit's index (review finding H04), and a tracked symlink must not
// take the build's writes out of the checkout (review finding H03).
import assert from "node:assert/strict";
import { execFile, execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { after, before, describe, test } from "node:test";
import { promisify } from "node:util";
import zlib from "node:zlib";
import {
  ENTRY,
  GIT_ENV,
  git,
  NODE,
  oracleEnv,
  SOURCES,
  STOCK_CLI,
  STOCK_ROOT,
  tmpdir,
  write,
} from "./helpers.mjs";

const ID = 1146927990;
const TOKEN = "build-token-3d91e7";

let work;
let outside;
let commits;
let server;
let port;
// Each build has its own endpoints, /<build>, so the two builds can run at once.
const builds = new Map();

function clone(commit) {
  const dir = path.join(tmpdir("cgq-bjf-tree."), "legion");
  execFileSync("git", ["clone", "--quiet", "--no-checkout", work, dir], { env: GIT_ENV });
  git(dir, "checkout", "--quiet", "--detach", commit);
  return dir;
}

// Asynchronous, so that the two builds and these runs go on at once.
const execFileAsync = promisify(execFile);

async function cli(dir, argv) {
  const { stdout } = await execFileAsync(STOCK_CLI, [...argv, "--path", dir], {
    cwd: dir,
    env: oracleEnv(tmpdir("cgq-home.")),
  });
  return stdout;
}

// The reference: stock CodeGraph's full build of the commit in an index directory it makes itself.
async function freshIndex(commit) {
  const dir = clone(commit);
  fs.rmSync(path.join(dir, ".codegraph"), { recursive: true, force: true });
  await execFileAsync(STOCK_CLI, ["init", "--yes", "--local-only", "."], {
    cwd: dir,
    env: oracleEnv(tmpdir("cgq-home.")),
  });
  return dir;
}

// The uploaded database in a checkout of the commit, as the service installs it.
function served(commit, raw) {
  const dir = clone(commit);
  const index = path.join(dir, ".codegraph");
  fs.rmSync(index, { recursive: true, force: true });
  fs.mkdirSync(index);
  fs.writeFileSync(path.join(index, ".gitignore"), "*\n");
  fs.writeFileSync(path.join(index, "codegraph.db"), raw, { mode: 0o444 });
  return dir;
}

function runBuildJob(name, commit) {
  const build = { commit, tree: clone(commit), puts: [] };
  builds.set(name, build);
  const workdir = tmpdir("cgq-bjf-work.");
  return new Promise((resolve) => {
    const child = spawn(NODE, [ENTRY, "build-job"], {
      env: {
        PATH: process.env.PATH,
        CODEGRAPH_QUERY_BUILD_URL: `http://127.0.0.1:${port}/${name}`,
        CODEGRAPH_QUERY_BUILD_TOKEN: TOKEN,
        CODEGRAPH_QUERY_WORKDIR: workdir,
        CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT,
      },
      stdio: ["ignore", "pipe", "pipe"],
    });
    const out = [];
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => out.push(c));
    child.on("close", (code) =>
      resolve({ code, output: Buffer.concat(out).toString("utf8"), workdir, puts: build.puts })
    );
  });
}

before(async () => {
  // c1: the sources, indexed by stock CodeGraph in the working tree. c2: beta renamed to omega, and c1's database
  // committed with it. c3: .codegraph tracked as a symlink to a directory outside the checkout, with a sentinel file.
  work = tmpdir("cgq-bjf-repo.");
  outside = tmpdir("cgq-bjf-outside.");
  fs.writeFileSync(path.join(outside, ".gitignore"), "sentinel\n");
  git(work, "init", "--quiet", "--initial-branch=main", "--template=");
  const commit = (message) => {
    git(work, "add", "-A");
    git(work, "commit", "--quiet", "-m", message);
    return git(work, "rev-parse", "HEAD");
  };
  write(work, SOURCES.c1);
  const c1 = commit("c1");
  execFileSync(STOCK_CLI, ["init", "--yes", "--local-only", "."], {
    cwd: work,
    env: oracleEnv(tmpdir("cgq-home.")),
    stdio: "ignore",
  });
  write(work, { "src/a.ts": SOURCES.c1["src/a.ts"].replaceAll("beta", "omega") });
  git(work, "add", "--force", ".codegraph/codegraph.db");
  const c2 = commit("c2: rename beta, track the database of c1");
  assert.match(git(work, "ls-files", ".codegraph"), /codegraph\.db/);
  git(work, "rm", "-r", "--quiet", "--cached", ".codegraph");
  fs.rmSync(path.join(work, ".codegraph"), { recursive: true, force: true });
  fs.symlinkSync(outside, path.join(work, ".codegraph"));
  const c3 = commit("c3: track .codegraph as a symlink");
  assert.equal(git(work, "ls-files", "-s", ".codegraph").split(" ")[0], "120000");
  commits = { c1, c2, c3 };

  server = http.createServer((req, res) => {
    const [, name, rest] = req.url.match(/^\/([a-z0-9]+)(\/.*)?$/) ?? [];
    const build = builds.get(name);
    if (req.headers.authorization !== `Bearer ${TOKEN}` || !build) {
      res.writeHead(403).end();
      return req.resume();
    }
    if (req.method === "GET" && !rest) {
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(JSON.stringify({ repositoryId: ID, commit: build.commit, name: "legion" }));
    }
    if (req.method === "GET" && rest === "/checkout.tar") {
      res.writeHead(200, { "Content-Type": "application/x-tar" });
      const tar = spawn("tar", ["-c", "-C", build.tree, "."], {
        stdio: ["ignore", "pipe", "ignore"],
      });
      return tar.stdout.pipe(res);
    }
    if (req.method === "PUT" && rest === "/database") {
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => {
        build.puts.push(Buffer.concat(chunks));
        res.writeHead(200, { "Content-Type": "application/json" }).end("{}");
      });
      return;
    }
    res.writeHead(404).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  port = server.address().port;
});

after(() => new Promise((resolve) => server.close(resolve)));

describe("a commit that tracks .codegraph", { concurrency: true }, () => {
  test("a tracked database of an earlier commit: the build uploads a fresh index, which answers as stock CodeGraph's own", async () => {
    const [r, fresh] = await Promise.all([
      runBuildJob("tracked", commits.c2),
      freshIndex(commits.c2),
    ]);
    assert.equal(r.code, 0, r.output);
    assert.equal(r.puts.length, 1);
    const uploaded = served(commits.c2, zlib.zstdDecompressSync(r.puts[0]));
    const argvs = [["node", "omega"], ["node", "beta"], ["callers", "omega"], ["files"]];
    const answers = async (dir) => {
      const out = [];
      for (const argv of argvs) out.push(await cli(dir, argv));
      return out;
    };
    const [got, want] = await Promise.all([answers(uploaded), answers(fresh)]);
    assert.doesNotMatch(got[0], /not found/, "the uploaded index lacks c2's omega");
    assert.match(got[1], /not found/, "the uploaded index holds c1's beta");
    for (const [i, argv] of argvs.entries()) assert.equal(got[i], want[i], argv.join(" "));
    assert.deepEqual(fs.readdirSync(r.workdir), [], "the work directory is removed");
  });

  test("a tracked symlink out of the checkout: the build writes nothing where it points", async () => {
    const r = await runBuildJob("symlink", commits.c3);
    assert.equal(r.code, 0, r.output);
    assert.deepEqual(
      fs.readdirSync(outside),
      [".gitignore"],
      "the build wrote where the symlink pointed"
    );
    assert.equal(fs.readFileSync(path.join(outside, ".gitignore"), "utf8"), "sentinel\n");
    assert.equal(r.puts.length, 1);
    const uploaded = served(commits.c3, zlib.zstdDecompressSync(r.puts[0]));
    assert.doesNotMatch(
      await cli(uploaded, ["node", "omega"]),
      /not found/,
      "the uploaded index lacks c3's omega"
    );
    assert.deepEqual(fs.readdirSync(r.workdir), [], "the work directory is removed");
  });
});
