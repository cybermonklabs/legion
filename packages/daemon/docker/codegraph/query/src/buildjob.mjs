// codegraph-query build-job: the program of a build Job. Its only credential is the per-build token
// (CODEGRAPH_QUERY_BUILD_TOKEN) for the service's build endpoints at CODEGRAPH_QUERY_BUILD_URL:
//   GET  <url>               -> { repositoryId, commit, name }
//   GET  <url>/checkout.tar  -> the service's detached checkout of the commit, .git included
//   PUT  <url>/database      <- the sealed database, zstd-compressed, with X-Raw-Sha256 and X-Raw-Size
// It runs CodeGraph's own full build (`codegraph init --yes --local-only .`) in the checkout, into a new empty .codegraph
// directory in place of anything the commit tracks there, in the environment of every CodeGraph process of the service
// (run.mjs codegraphEnv). It prints one JSON line of counts and times, never the CLI's output, a path or the token, and
// exits 0 once the service has taken the database.
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { pipeline } from "node:stream/promises";
import zlib from "node:zlib";
import { codegraphCli } from "./config.mjs";
import { json, request } from "./http.mjs";
import { freshIndexDir } from "./index-dir.mjs";
import { createLogger } from "./log.mjs";
import { codegraphEnv } from "./run.mjs";
import { seal } from "./seal.mjs";

const RETRIES = 3;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

class Stop extends Error {
  constructor(reason, status) {
    super(reason);
    this.reason = reason;
    this.status = status;
  }
}

// A request retried on a network error or a 5xx answer; any other answer is returned.
async function call(url, options, retryDelayMs) {
  for (let attempt = 1; ; attempt++) {
    try {
      const body = typeof options.body === "function" ? options.body() : options.body;
      const res = await request(url, { ...options, body });
      if (res.status < 500 || attempt >= RETRIES) return res;
    } catch {
      if (attempt >= RETRIES) throw new Stop("unreachable");
    }
    await sleep(retryDelayMs * attempt);
  }
}

function run(command, args, options) {
  return new Promise((resolve) => {
    const child = spawn(command, args, { ...options, stdio: ["ignore", "pipe", "pipe"] });
    let bytes = 0;
    child.stdout.on("data", (c) => (bytes += c.length));
    child.stderr.on("data", (c) => (bytes += c.length));
    child.on("error", () => resolve({ code: -1, bytes }));
    child.on("close", (code) => resolve({ code, bytes }));
  });
}

function onPath(command, env) {
  return (env.PATH || "").split(":").some((dir) => dir && fs.existsSync(path.join(dir, command)));
}

async function compress(input, output, env) {
  if (onPath("zstd", env)) {
    const r = await run("zstd", ["-q", "-T0", "-9", "-f", "-o", output, input], {
      env: { PATH: env.PATH },
    });
    if (r.code === 0) return;
  }
  await pipeline(
    fs.createReadStream(input),
    zlib.createZstdCompress({ params: { [zlib.constants.ZSTD_c_compressionLevel]: 9 } }),
    fs.createWriteStream(output)
  );
}

export async function buildJob(
  env = process.env,
  { write = (line) => process.stdout.write(line), retryDelayMs = 2000 } = {}
) {
  const log = createLogger(write);
  const started = Date.now();
  const url = (env.CODEGRAPH_QUERY_BUILD_URL || "").replace(/\/+$/, "");
  const token = env.CODEGRAPH_QUERY_BUILD_TOKEN || "";
  const line = { event: "build-job" };
  if (!url || !token) {
    log({ ...line, state: "failed", reason: "no-build-url" });
    return 2;
  }
  const headers = { Authorization: `Bearer ${token}` };
  const root = env.CODEGRAPH_QUERY_WORKDIR || os.tmpdir();
  const cli = codegraphCli(env.CODEGRAPH_QUERY_ENGINE_ROOT || "/opt/codegraph");
  let work = null;
  try {
    const meta = await call(url, { headers, timeoutMs: 60_000 }, retryDelayMs);
    if (meta.status !== 200) throw new Stop("build-refused", meta.status);
    const build = json(meta);
    if (
      !build ||
      !Number.isSafeInteger(build.repositoryId) ||
      !/^[0-9a-f]{40}$/.test(build.commit ?? "") ||
      !/^[A-Za-z0-9_][A-Za-z0-9_.-]*$/.test(build.name ?? "")
    )
      throw new Stop("bad-build");
    Object.assign(line, { repositoryId: build.repositoryId, commit: build.commit });

    fs.mkdirSync(root, { recursive: true });
    work = fs.mkdtempSync(path.join(root, "build-"));
    const home = path.join(work, "home");
    const tree = path.join(work, build.name);
    fs.mkdirSync(home);
    fs.mkdirSync(tree);
    const tarFile = path.join(work, "checkout.tar");
    const tar = await call(
      `${url}/checkout.tar`,
      { headers, sink: tarFile, timeoutMs: 30 * 60_000 },
      retryDelayMs
    );
    if (tar.status !== 200) throw new Stop("checkout-refused", tar.status);
    const untar = await run("tar", ["-x", "-f", tarFile, "-C", tree, "--no-same-owner"], {
      env: { PATH: env.PATH },
    });
    fs.rmSync(tarFile, { force: true });
    if (untar.code !== 0) throw new Stop("bad-checkout");

    const head = spawnSync("git", ["-C", tree, "rev-parse", "HEAD"], {
      encoding: "utf8",
      env: { PATH: env.PATH, HOME: home, GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null" },
    });
    if (head.status !== 0 || head.stdout.trim() !== build.commit) throw new Stop("wrong-commit");

    // The build's own empty index directory: stock init does not rebuild a database the commit tracks there, and
    // follows a symlink the commit tracks there out of the checkout.
    let index;
    try {
      index = freshIndexDir(tree);
    } catch {
      throw new Stop("bad-checkout");
    }
    const initStarted = Date.now();
    const init = await run(cli, ["init", "--yes", "--local-only", "."], {
      cwd: tree,
      env: codegraphEnv(home, env),
    });
    const initMs = Date.now() - initStarted;
    const db = path.join(index, "codegraph.db");
    if (init.code !== 0 || !fs.existsSync(db)) throw new Stop("init-failed");
    const raw = seal(db);
    const packed = path.join(work, "codegraph.db.zst");
    await compress(db, packed, env);
    const size = fs.statSync(packed).size;
    const put = await call(
      `${url}/database`,
      {
        method: "PUT",
        headers: {
          ...headers,
          "Content-Type": "application/zstd",
          "Content-Length": String(size),
          "X-Raw-Sha256": raw.sha256,
          "X-Raw-Size": String(raw.size),
        },
        body: () => fs.createReadStream(packed),
        timeoutMs: 30 * 60_000,
      },
      retryDelayMs
    );
    if (put.status !== 200) throw new Stop("upload-refused", put.status);
    log({
      ...line,
      state: "uploaded",
      status: put.status,
      bytes: raw.size,
      compressedBytes: size,
      ms: Date.now() - started,
      initMs,
    });
    return 0;
  } catch (error) {
    const reason = error instanceof Stop ? error.reason : "failed";
    log({
      ...line,
      state: "failed",
      reason,
      status: error instanceof Stop ? error.status : undefined,
      ms: Date.now() - started,
    });
    return 1;
  } finally {
    if (work) {
      spawnSync("chmod", ["-R", "u+w", work], { stdio: "ignore" });
      fs.rmSync(work, { recursive: true, force: true });
    }
  }
}
