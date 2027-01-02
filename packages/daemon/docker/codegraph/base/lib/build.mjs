// build: the builder Job's work. Fetch the tip of the default branch, full-build it with stock CodeGraph, seal and
// compress the database, and publish it to each bucket of the pair independently, in s2's record shapes.
import { spawn, spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { pipeline } from "node:stream/promises";
import zlib from "node:zlib";
import { loadConfig } from "./config.mjs";
import { digestFile } from "./digest.mjs";
import { codegraphCli, engineRoot, readEngine } from "./engine.mjs";
import { Diagnostic } from "./errors.mjs";
import {
  BROKER_PROFILE,
  brokerTarget,
  builderRefusal,
  GITHUB_API,
  githubRepositoryId,
  githubUrl,
  sourceEntry,
} from "./identity.mjs";
import {
  applyRetention,
  emptyIndex,
  generationsPrefix,
  indexName,
  ORPHAN_GRACE_MS,
  objectNames,
  ROLE_NAME,
  retiredExpired,
  runReceiptName,
  SOURCES_NAME,
  usableEntries,
  validGeneration,
  validJobName,
  validRepo,
} from "./model.mjs";
import { indexDirName } from "./origin.mjs";
import { removeTree } from "./podstore.mjs";
import { errorReason } from "./reason.mjs";
import { openBackend, PreconditionFailed, readJson, updateJson } from "./store.mjs";
import { pausePoint } from "./testhooks.mjs";
import { commitWithdrawn, generationRecorded } from "./withdraw.mjs";

class Refusal extends Error {}

// The number of lines in a child's stderr: what the builder reports of it. The text itself can name a private
// repository's files, so it is never printed.
function lineCount(text) {
  if (!text) return 0;
  return text.split("\n").filter(Boolean).length;
}

// What the build prints of an error: the text of a Diagnostic (errors.mjs), which the tool composed of fixed words and
// the values the log rule allows, such as "git fetch exited 128 (3 lines on stderr, not shown)", a failed precondition,
// or a Cloud Storage status error's "GCS GET: HTTP 403"; and of any other error, whose message can name a path (a system
// error names its file, the file backend an object name an index entry gave), errorReason: its code or name.
export function buildReason(error) {
  return error instanceof Diagnostic ? error.diagnostic : errorReason(error);
}

function fileBackend(opts) {
  return String(opts.backend ?? "").startsWith("file://");
}

export function parseBuildArgs(args) {
  const opts = {};
  const need = (flag, i) => {
    if (i + 1 >= args.length) throw new Refusal(`${flag} needs a value`);
    return args[i + 1];
  };
  for (let i = 0; i < args.length; i++) {
    const flag = args[i];
    switch (flag) {
      case "--repo":
        opts.repo = need(flag, i);
        i++;
        break;
      case "--repository-id":
        opts.repositoryId = Number(need(flag, i));
        i++;
        break;
      case "--branch":
        opts.branch = need(flag, i);
        i++;
        break;
      case "--production-buckets":
        opts.role = "production";
        opts.pair = need(flag, i);
        i++;
        break;
      case "--test-buckets":
        opts.role = "test";
        opts.pair = need(flag, i);
        i++;
        break;
      case "--backend":
        opts.backend = need(flag, i);
        i++;
        break;
      case "--source-url":
        opts.sourceUrl = need(flag, i);
        i++;
        break;
      case "--source-broker":
        opts.sourceBroker = need(flag, i);
        i++;
        break;
      case "--workdir":
        opts.workdir = need(flag, i);
        i++;
        break;
      case "--job":
        opts.job = need(flag, i);
        i++;
        break;
      case "--pod-uid":
        opts.podUID = need(flag, i);
        i++;
        break;
      default:
        throw new Refusal(
          `unknown build argument ${/^--[a-z][a-z0-9-]*$/.test(flag) ? flag : "(not a flag name)"}`
        );
    }
  }
  if (!validRepo(opts.repo))
    throw new Refusal("--repo must be host/owner/name, such as github.com/cybermonklabs/legion");
  if (!Number.isSafeInteger(opts.repositoryId) || opts.repositoryId <= 0)
    throw new Refusal("--repository-id must be the repository's numeric ID");
  if (!opts.branch) throw new Refusal("--branch names the default branch");
  if (!opts.pair)
    throw new Refusal("--production-buckets or --test-buckets names the us-west1,us-central1 pair");
  const [west, central, extra] = opts.pair.split(",");
  if (!west || !central || extra !== undefined)
    throw new Refusal("the bucket pair is <us-west1 bucket>,<us-central1 bucket>");
  opts.buckets = { "us-west1": west, "us-central1": central };
  // A test names its source; a build fetches only https://github.com/<owner>/<name>.git of its list entry.
  if (opts.sourceUrl && !fileBackend(opts))
    throw new Refusal(
      "--source-url is for tests with a file:// backend; a build fetches its list entry from github.com"
    );
  return opts;
}

// Runs a command and samples the resident memory of its process tree four times a second: { status, wallMs,
// peakRssBytes, stderrLines }. The command's stderr is counted, not printed.
async function measured(command, args, options) {
  const start = Date.now();
  const child = spawn(command, args, { ...options, stdio: ["ignore", "ignore", "pipe"] });
  let stderrLines = 0;
  child.stderr.on("data", (chunk) => {
    for (const byte of chunk) if (byte === 10) stderrLines++;
  });
  let peak = 0;
  const sample = () => {
    const tree = descendants(child.pid);
    let total = 0;
    for (const pid of tree) {
      try {
        const status = fs.readFileSync(`/proc/${pid}/status`, "utf8");
        const rss = status.match(/^VmRSS:\s+(\d+) kB/m);
        const hwm = status.match(/^VmHWM:\s+(\d+) kB/m);
        if (rss) total += Number(rss[1]) * 1024;
        if (hwm) peak = Math.max(peak, Number(hwm[1]) * 1024);
      } catch {}
    }
    peak = Math.max(peak, total);
  };
  const timer = setInterval(sample, 250);
  let status;
  try {
    status = await new Promise((resolve, reject) => {
      // A command that cannot start (a missing file, no execute bit) emits error and no exit status.
      child.on("error", reject);
      child.on("close", (code, signal) =>
        resolve(code ?? 128 + (os.constants.signals[signal] || 0))
      );
    });
  } finally {
    clearInterval(timer);
  }
  return { status, wallMs: Date.now() - start, peakRssBytes: peak, stderrLines };
}

function descendants(root) {
  const children = new Map();
  try {
    for (const name of fs.readdirSync("/proc")) {
      if (!/^\d+$/.test(name)) continue;
      try {
        const stat = fs.readFileSync(`/proc/${name}/stat`, "utf8");
        const ppid = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]);
        if (!children.has(ppid)) children.set(ppid, []);
        children.get(ppid).push(Number(name));
      } catch {}
    }
  } catch {}
  const all = [root];
  for (let i = 0; i < all.length; i++) all.push(...(children.get(all[i]) ?? []));
  return all;
}

// The environment of each Git step of the source fetch: the caller's, less every GIT_* variable it carries, then no
// prompt, no system or global configuration, and the one protocol of the source's URL. Git configuration in the
// environment (GIT_CONFIG_PARAMETERS, GIT_CONFIG_COUNT with GIT_CONFIG_KEY_<n> and GIT_CONFIG_VALUE_<n>, such as a
// url.<base>.insteadOf) and repository overrides (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE, GIT_OBJECT_DIRECTORY ...)
// would otherwise send the fetch to another URL or repository than the one GitHub's ID lookup checked (review finding
// 8). The broker's client reads settings none of which is GIT_* (AGENT_SECRETS_*, HOME, XDG_*), which stay, and gives
// the git it runs GIT_CONFIG_* pairs of its own (agent-secrets --help).
function sourceGitEnv(env, protocol) {
  const kept = Object.fromEntries(Object.entries(env).filter(([name]) => !name.startsWith("GIT_")));
  return {
    ...kept,
    GIT_TERMINAL_PROMPT: "0",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_ALLOW_PROTOCOL: protocol,
  };
}

// The variables that point Git at another repository, work tree, index or object store than the one it runs in: git
// rev-parse --local-env-vars, less its configuration ones (GIT_CONFIG, GIT_CONFIG_PARAMETERS, GIT_CONFIG_COUNT), and
// GIT_NAMESPACE.
const REPOSITORY_OVERRIDES = new Set([
  "GIT_DIR",
  "GIT_WORK_TREE",
  "GIT_IMPLICIT_WORK_TREE",
  "GIT_INDEX_FILE",
  "GIT_OBJECT_DIRECTORY",
  "GIT_ALTERNATE_OBJECT_DIRECTORIES",
  "GIT_COMMON_DIR",
  "GIT_GRAFT_FILE",
  "GIT_NO_REPLACE_OBJECTS",
  "GIT_REPLACE_REF_BASE",
  "GIT_SHALLOW_FILE",
  "GIT_PREFIX",
  "GIT_NAMESPACE",
]);

// The environment of the steps that read the fetched checkout: stock CodeGraph's full build, whose file list comes
// from git ls-files, and the manifest's blobs. The caller's, less each repository override, so that an inherited
// GIT_DIR or GIT_INDEX_FILE cannot make the base describe another repository. Git's configuration stays, so the builder
// ignores the files that pods of the same image ignore.
function checkoutEnv(env) {
  return Object.fromEntries(
    Object.entries(env).filter(([name]) => !REPOSITORY_OVERRIDES.has(name))
  );
}

// Runs one step of the source fetch with its stdout and stderr captured: stdout, trimmed. A failed step throws with the
// step's name, exit status and the number of lines it wrote on stderr; the lines themselves are never printed, since
// Git names paths and URLs of the repository in them.
function sourceStep(label, command, args, env) {
  const result = spawnSync(command, args, {
    env,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
    maxBuffer: 1 << 30,
  });
  if (result.error) throw new Diagnostic(`${label} could not run (${errorReason(result.error)})`);
  if (result.status !== 0)
    throw new Diagnostic(
      `${label} exited ${result.status ?? result.signal} (${lineCount(result.stderr)} lines on stderr, not shown)`
    );
  return result.stdout.trim();
}

// Runs git with args as one step of the source fetch (sourceStep) in genv, under the broker when there is one:
// agent-secrets with the credential profile, targeted at the repository's owner/name.
function sourceGit(label, args, { broker, repo, genv }) {
  if (!broker) return sourceStep(label, "git", args, genv);
  return sourceStep(
    `agent-secrets ${label}`,
    "agent-secrets",
    [
      BROKER_PROFILE,
      "--target",
      brokerTarget(repo),
      "--reason",
      "Fetch the default branch for a CodeGraph base Job",
      "--wait",
      "0s",
      "--",
      "git",
      ...args,
    ],
    { ...genv, AGENT_SECRETS_URL: broker }
  );
}

// Fetches the tip of refs/heads/<branch> at depth 1 into dir: { commit, tree, observedAt }. observedAt is the time in
// milliseconds when the fetch began: the entry's runSequence, which orders builds by when they saw the branch, not by
// the commit's own time, which can repeat or go back. The start of a fetch does not order what the remote answered two
// fetches, so a build reads the branch again before it places its commit against an entry of another commit (place).
async function fetchTip({ dir, url, branch, broker, repo, env }) {
  const protocol = url.startsWith("file://") ? "file" : "https";
  const genv = sourceGitEnv(env, protocol);
  const git = (...args) => sourceStep(`git ${args[0]}`, "git", ["-C", dir, ...args], genv);
  fs.mkdirSync(dir, { recursive: true });
  git("init", "--quiet", "--template=", "--object-format=sha1");
  git("check-ref-format", `refs/heads/${branch}`);
  git("remote", "add", "origin", url);
  const fetch = [
    "fetch",
    "--quiet",
    "--no-tags",
    "--no-recurse-submodules",
    "--depth=1",
    "--",
    "origin",
    `refs/heads/${branch}`,
  ];
  const observedAt = Date.now();
  // A test stops a builder here, after it took its time and before its fetch (review finding 2).
  await pausePoint("before-tip-fetch", env);
  sourceGit("git fetch", ["-C", dir, ...fetch], { broker, repo, genv });
  const commit = git("rev-parse", "--verify", "FETCH_HEAD^{commit}");
  if (!/^[0-9a-f]{40}$/.test(commit))
    throw new Diagnostic("the default branch fetch returned no full commit");
  git("checkout", "--quiet", "--detach", commit);
  return {
    commit,
    tree: git("rev-parse", "--verify", `${commit}^{tree}`),
    observedAt,
  };
}

// A reader of the commit refs/heads/<branch> names at the source now: `git ls-remote` of the fetch's URL in the
// fetch's environment and under its broker, from dir, an empty repository of its own, so no repository around it lends
// its configuration. Each call reads again and returns { commit, readAt }, readAt being the time in milliseconds when
// the read began and commit null when the source names no such branch; or null when the read fails.
function tipReader({ dir, url, branch, broker, repo, env }) {
  const genv = sourceGitEnv(env, url.startsWith("file://") ? "file" : "https");
  const ref = `refs/heads/${branch}`;
  let made = false;
  return () => {
    try {
      if (!made) {
        fs.mkdirSync(dir, { recursive: true });
        sourceStep(
          "git init",
          "git",
          ["-C", dir, "init", "--quiet", "--template=", "--object-format=sha1"],
          genv
        );
        made = true;
      }
      const readAt = Date.now();
      const listed = sourceGit("git ls-remote", ["-C", dir, "ls-remote", "--", url, ref], {
        broker,
        repo,
        genv,
      });
      const named = listed
        .split("\n")
        .map((line) => line.split("\t"))
        .find(([, name]) => name === ref)?.[0];
      return { commit: /^[0-9a-f]{40}$/.test(named ?? "") ? named : null, readAt };
    } catch (error) {
      process.stderr.write(
        `codegraph-base build: the branch could not be read again: ${buildReason(error)}\n`
      );
      return null;
    }
  };
}

// Seals a database the CLI left: checkpoint, rollback journal, quick_check ok, no -wal or -shm, mode 0400.
function seal(db) {
  const handle = new DatabaseSync(db);
  try {
    handle.exec("PRAGMA wal_checkpoint(TRUNCATE)");
    const mode = handle.prepare("PRAGMA journal_mode=DELETE").get();
    if (Object.values(mode)[0] !== "delete")
      throw new Diagnostic("the database kept its WAL journal");
    const check = handle.prepare("PRAGMA quick_check").get();
    if (Object.values(check)[0] !== "ok")
      throw new Diagnostic("quick_check of the built database failed");
  } finally {
    handle.close();
  }
  for (const suffix of ["-wal", "-shm"])
    if (fs.existsSync(db + suffix))
      throw new Diagnostic(`the sealed database still has its ${suffix} file`);
  fs.chmodSync(db, 0o400);
}

function manifestFiles(db, src, env) {
  const blobs = new Map();
  const listed = sourceStep(
    "git ls-files",
    "git",
    ["-C", src, "ls-files", "-s", "-z"],
    checkoutEnv(env)
  );
  for (const line of listed.split("\0")) {
    const match = line.match(/^\d+ ([0-9a-f]{40}) \d+\t(.*)$/s);
    if (match) blobs.set(match[2], match[1]);
  }
  const handle = new DatabaseSync(db, { readOnly: true });
  try {
    return handle
      .prepare("SELECT path, size, content_hash AS contentHash, language FROM files ORDER BY path")
      .all()
      .map((row) => ({
        path: row.path,
        blob: blobs.get(row.path) ?? null,
        size: row.size,
        contentHash: row.contentHash,
        language: row.language,
      }));
  } finally {
    handle.close();
  }
}

async function compress(source, dest) {
  const zstd = spawnSync("zstd", ["-q", "-9", "-T4", "-f", source, "-o", dest], {
    stdio: "ignore",
  });
  if (zstd.status === 0) return;
  if (zstd.error?.code !== "ENOENT") throw new Diagnostic(`zstd exited ${zstd.status}`);
  await pipeline(
    fs.createReadStream(source),
    zlib.createZstdCompress({ params: { [zlib.constants.ZSTD_c_compressionLevel]: 9 } }),
    fs.createWriteStream(dest)
  );
}

async function googleAccount(env) {
  if (env.CODEGRAPH_BASES_METADATA === "off") return "";
  const { default: http } = await import("node:http");
  const host = env.GCE_METADATA_HOST || "metadata.google.internal";
  return new Promise((resolve) => {
    const req = http.get(
      {
        host: host.split(":")[0],
        port: Number(host.split(":")[1] || 80),
        path: "/computeMetadata/v1/instance/service-accounts/default/email",
        headers: { "Metadata-Flavor": "Google" },
        timeout: 1500,
      },
      (res) => {
        let body = "";
        res.on("data", (c) => (body += c));
        res.on("end", () => resolve(res.statusCode === 200 ? body.trim() : ""));
      }
    );
    req.on("timeout", () => req.destroy());
    req.on("error", () => resolve(""));
  });
}

// The account a build runs as. The metadata server of a new GKE pod can take a few seconds to answer, so an empty
// answer is asked again, five times in all, a second apart; with the metadata server off there is no account.
async function builderAccount(env) {
  for (let attempt = 0; ; attempt++) {
    const account = await googleAccount(env);
    if (account || attempt === 4 || env.CODEGRAPH_BASES_METADATA === "off") return account;
    await new Promise((resolve) => setTimeout(resolve, 1000));
  }
}

// Reads each bucket's role marker: refuses the pair when one names the other role, writes it where none exists.
async function checkRoles(backend, buckets, role) {
  const failed = {};
  for (const [region, bucket] of Object.entries(buckets)) {
    try {
      let marker = await readJson(backend, bucket, ROLE_NAME);
      if (!marker) {
        try {
          await backend.upload(
            bucket,
            ROLE_NAME,
            { data: Buffer.from(`${JSON.stringify({ role })}\n`) },
            { ifGenerationMatch: 0 }
          );
          marker = { value: { role } };
        } catch (error) {
          if (!(error instanceof PreconditionFailed)) throw error;
          marker = await readJson(backend, bucket, ROLE_NAME);
        }
      }
      if (marker?.value?.role !== role)
        throw new Refusal(
          `bucket ${bucket} is a ${marker?.value?.role} bucket, and this build writes ${role} buckets`
        );
    } catch (error) {
      if (error instanceof Refusal) throw error;
      failed[region] = String(error.message || error);
    }
  }
  return failed;
}

// The generation name of a pod's base: a new one for each pod, so a second pod of a Job (after a preemption) never
// writes over the objects the first one left (c-r4-publish).
export function podGeneration() {
  return crypto.randomUUID();
}

export async function build(args, env = process.env) {
  const phases = [];
  const phase = async (step, fn) => {
    const start = new Date();
    try {
      return await fn();
    } finally {
      phases.push({ step, start: start.toISOString(), end: new Date().toISOString() });
    }
  };
  let opts;
  try {
    opts = parseBuildArgs(args);
  } catch (error) {
    return { code: 2, result: { state: "error", reason: error.message } };
  }
  const refuse = (reason) => ({
    code: 2,
    result: { state: "error", repo: opts.repo, repositoryId: opts.repositoryId, reason },
  });
  // The receipt's Job name and pod UID, before any request, fetch or bucket write: a value that is not one refuses the
  // build, and the refusal names no part of it, which a caller gave and can be a path (review 3-7).
  const job = opts.job || env.POD_JOB_NAME || "cgb-manual";
  const podUID = opts.podUID || env.POD_UID || crypto.randomUUID();
  if (!validJobName(job))
    return refuse(
      "--job (else POD_JOB_NAME) must be a Kubernetes Job name: at most 63 lowercase letters, digits, '-' and '.', each part between dots led and ended by a letter or digit"
    );
  if (!validGeneration(podUID))
    return refuse("--pod-uid (else POD_UID) must be a pod UID: a lowercase UUID");
  const config = loadConfig(env);
  // Who runs this, before anything else (c-r10): the builder's Google account, or the test builder's on the test pair.
  // A test with a file:// backend names the account in CODEGRAPH_BASES_TEST_IDENTITY instead of the metadata server.
  let account;
  if (env.CODEGRAPH_BASES_TEST_IDENTITY !== undefined) {
    if (!fileBackend(opts))
      return refuse("CODEGRAPH_BASES_TEST_IDENTITY is for tests with a file:// backend");
    account = env.CODEGRAPH_BASES_TEST_IDENTITY;
  } else account = await builderAccount(env);
  const outside = builderRefusal(config, account, opts.buckets);
  if (outside) return refuse(outside);
  // Which repository this is, before any bucket, workdir or clone: the list entry of --repository-id must name --repo,
  // and GitHub must give that repository this ID. A test with a file:// backend may name its source
  // (--source-url) and GitHub (CODEGRAPH_BASES_GITHUB_API); with a source and no API of its own it skips the call.
  const { entry, refusal } = sourceEntry(config, opts.repo, opts.repositoryId);
  if (refusal) return refuse(refusal);
  if (env.CODEGRAPH_BASES_GITHUB_API && !fileBackend(opts))
    return refuse("CODEGRAPH_BASES_GITHUB_API is for tests with a file:// backend");
  if (!opts.sourceUrl || env.CODEGRAPH_BASES_GITHUB_API) {
    const github = await githubRepositoryId({
      repo: entry.repo,
      apiBase: env.CODEGRAPH_BASES_GITHUB_API || GITHUB_API,
      broker: opts.sourceBroker,
      env,
    });
    if (github.status !== 200)
      return refuse(
        `GitHub gave no ID for ${brokerTarget(entry.repo)}: ${github.reason ?? `HTTP ${github.status}`}`
      );
    if (github.id !== opts.repositoryId)
      return refuse(
        `GitHub names ID ${github.id} for ${brokerTarget(entry.repo)}, not --repository-id ${opts.repositoryId}`
      );
  }
  const backend = openBackend(opts.backend || "gcs", env);
  const { engine, hash } = readEngine(engineRoot(env), env);
  const result = {
    state: "error",
    repo: opts.repo,
    repositoryId: opts.repositoryId,
    engineHash: hash,
    buckets: {},
  };
  const top = opts.workdir || env.TMPDIR || os.tmpdir();
  fs.mkdirSync(top, { recursive: true });
  const work = fs.mkdtempSync(path.join(top, "codegraph-base-build."));
  let code = 0;
  try {
    let failedRoles;
    try {
      failedRoles = await phase("roles", () => checkRoles(backend, opts.buckets, opts.role));
    } catch (error) {
      if (error instanceof Refusal)
        return { code: 2, result: { ...result, reason: error.message } };
      throw error;
    }
    const regions = Object.keys(opts.buckets).filter((region) => {
      if (!failedRoles[region]) return true;
      result.buckets[region] = { result: "failed" };
      return false;
    });
    const src = path.join(work, "src");
    const source = {
      url: opts.sourceUrl || githubUrl(entry.repo),
      branch: opts.branch,
      broker: opts.sourceBroker,
      repo: opts.repo,
      env,
    };
    const tip = await phase("fetch", () => fetchTip({ dir: src, ...source }));
    // The branch read again, when an index names a later tip fetch of another commit (place).
    const retip = tipReader({ dir: path.join(work, "tip"), ...source });
    Object.assign(result, tip);
    const indexName = objectNames(
      opts.repo,
      opts.repositoryId,
      hash,
      "00000000-0000-4000-8000-000000000000"
    ).index;
    // The same decision publish makes again at the compare-and-swap (place): a bucket whose newest usable entry names
    // this commit is done; one whose newest usable entry names another commit gets nothing from this one unless the
    // branch read again still names this commit. A usable entry's manifest and database live at the generations it
    // names.
    const todo = [];
    for (const region of regions) {
      const bucket = opts.buckets[region];
      try {
        // A commit that a person withdrew at the commit level (withdraw --commit, R20) is never built again.
        if (await commitWithdrawn(backend, bucket, opts.repo, opts.repositoryId, tip.commit)) {
          result.buckets[region] = { result: "commit-withdrawn" };
          continue;
        }
        const current = await readJson(backend, bucket, indexName);
        const gone = await goneEntries(backend, bucket, current?.value, tip.commit);
        const { decided } = await place(current?.value, tip, gone, retip);
        if (decided) result.buckets[region] = decided;
        else todo.push(region);
      } catch (error) {
        result.buckets[region] = { result: "failed" };
        process.stderr.write(
          `codegraph-base build: cannot read the index in ${bucket}: ${buildReason(error)}\n`
        );
      }
    }
    if (todo.length > 0) {
      const built = await phase("full-build", () =>
        measured(codegraphCli(env), ["init", "--yes", "--local-only", src], {
          cwd: src,
          env: checkoutEnv(env),
        })
      );
      if (built.status !== 0)
        throw new Diagnostic(
          `stock codegraph init exited ${built.status} (${built.stderrLines} lines on stderr, not shown)`
        );
      result.fullBuildMs = built.wallMs;
      result.peakRssBytes = built.peakRssBytes;
      const db = path.join(work, "codegraph.db");
      await phase("seal", () => {
        const built = path.join(src, indexDirName(env), "codegraph.db");
        seal(built);
        fs.renameSync(built, db);
      });
      const generation = podGeneration();
      const files = manifestFiles(db, src, env);
      const manifest = {
        repo: opts.repo,
        repositoryId: opts.repositoryId,
        generation,
        parent: null,
        commit: tip.commit,
        tree: tip.tree,
        engine,
        resolutionInputs: [],
        files,
      };
      const manifestBytes = Buffer.from(`${JSON.stringify(manifest)}\n`);
      const manifestDigest = {
        size: manifestBytes.length,
        sha256: crypto.createHash("sha256").update(manifestBytes).digest("hex"),
      };
      const raw = await phase("raw-digest", () => digestFile(db));
      const compressed = path.join(work, "codegraph.db.zst");
      await phase("compress", () => compress(db, compressed));
      const packed = await phase("compressed-digest", () => digestFile(compressed));
      removeTree(src);
      Object.assign(result, {
        generation,
        fileCount: files.length,
        rawSize: raw.size,
        compressedSize: packed.size,
        rawSha256: raw.sha256,
        compressedSha256: packed.sha256,
      });
      const created = new Date().toISOString();
      const names = objectNames(opts.repo, opts.repositoryId, hash, generation);
      await phase("publish", () =>
        Promise.all(
          todo.map(async (region) => {
            const bucket = opts.buckets[region];
            try {
              result.buckets[region] = await publish({
                backend,
                bucket,
                names,
                manifestBytes,
                manifestDigest,
                compressed,
                packed,
                raw,
                tip,
                generation,
                created,
                job,
                opts,
                engine,
                hash,
                env,
                retip,
              });
            } catch (error) {
              result.buckets[region] = { result: "failed" };
              process.stderr.write(
                `codegraph-base build: publishing to ${bucket} failed: ${buildReason(error)}\n`
              );
            }
          })
        )
      );
    }
    // The list this builder carries, over a lower revision only (c-r10-list), in each bucket of the pair that took the
    // role check, whether its base was built, skipped or superseded (review finding 7): after the publish, so a list that
    // adds this repository lands after its base. A list write that loses every retry writes nothing; any other failure
    // fails that bucket.
    await phase("sources", () =>
      Promise.all(
        regions.map(async (region) => {
          const bucket = opts.buckets[region];
          try {
            await writeSources(backend, bucket, config.sources, { env });
          } catch (error) {
            if (error instanceof PreconditionFailed) return;
            result.buckets[region] = { result: "failed" };
            process.stderr.write(
              `codegraph-base build: writing the list to ${bucket} failed: ${buildReason(error)}\n`
            );
          }
        })
      )
    );
    const results = Object.values(result.buckets).map((b) => b.result);
    result.state = results.includes("failed")
      ? "failed"
      : results.includes("published")
        ? "published"
        : results.every((r) => r === "skipped")
          ? "skipped"
          : "superseded";
    code = results.includes("failed") ? 1 : 0;
  } catch (error) {
    result.state = "failed";
    result.reason = buildReason(error);
    for (const region of Object.keys(opts.buckets))
      if (result.buckets[region]?.result !== "published")
        result.buckets[region] = { result: "failed" };
    code = 1;
  } finally {
    result.phases = phases;
    removeTree(path.join(work, "src"));
    fs.rmSync(work, { recursive: true, force: true });
  }
  await writeReceipts({ backend, opts, hash, job, podUID, result, env, account });
  return { code, result };
}

// The place of a build of commit whose tip fetch began at runSequence, against the index: { result: "skipped", entry }
// when the newest usable entry already names the commit, { result: "superseded" } when it came from a tip fetch at or
// after this one, else null (append). An entry is usable when it is not withdrawn and its generation is not in gone, the
// entries whose objects are gone (goneEntries).
export function ordering(index, commit, runSequence, gone = new Set()) {
  const newest = index
    ? (usableEntries(index)
        .filter((entry) => !gone.has(entry.generation))
        .at(-1) ?? null)
    : null;
  if (!newest) return null;
  if (newest.commit === commit) return { result: "skipped", entry: newest.generation };
  if (newest.runSequence >= runSequence) return { result: "superseded" };
  return null;
}

// The place of a build of tip against index, as ordering gives it, and the runSequence of its entry: { decided,
// runSequence }. Where the newest usable entry names another commit, the branch is read again (retip) before the build
// is placed either side of it: the start of two fetches does not order what the remote answered them, either way round
// (review finding 2, review 3-2). A branch that still names this build's commit names it after each entry of index was
// observed, since each was listed before this read began: the build is the newest observation, and appends. Its entry
// takes the time its fetch began when that orders it last by runSequence already; else the time the read began, or one
// more than the highest runSequence of the usable entries when a clock put that later, so that it orders last by
// runSequence too. A branch that names another commit, or a read that fails, leaves the build superseded, whatever the
// runSequence says. With no retip (none given) the index decides alone.
async function place(index, tip, gone, retip) {
  const usable = usableEntries(index).filter((entry) => !gone.has(entry.generation));
  const decided = ordering(index, tip.commit, tip.observedAt, gone);
  if (!retip || usable.length === 0 || decided?.result === "skipped")
    return { decided, runSequence: tip.observedAt };
  const again = await retip();
  if (again?.commit !== tip.commit)
    return { decided: { result: "superseded" }, runSequence: tip.observedAt };
  if (!decided) return { decided, runSequence: tip.observedAt };
  const runSequence = Math.max(
    again.readAt,
    ...usable.map((entry) => (entry.runSequence ?? 0) + 1)
  );
  return { decided: ordering(index, tip.commit, runSequence, gone), runSequence };
}

// Whether the manifest and the database of entry both live in bucket at the generations the entry names.
async function objectsLive(backend, bucket, entry) {
  for (const part of [entry.manifest, entry.database]) {
    if (!part?.object || !part.objectGeneration) return false;
    if (!(await backend.stat(bucket, part.object, { generation: part.objectGeneration })))
      return false;
  }
  return true;
}

// The generations of the index's entries whose objects are gone: each not-withdrawn entry from the newest back to the
// newest one whose objects live, and each entry of commit (when given).
async function goneEntries(backend, bucket, index, commit) {
  const gone = new Set();
  if (!index) return gone;
  for (const entry of [...usableEntries(index)].reverse()) {
    if (await objectsLive(backend, bucket, entry)) break;
    gone.add(entry.generation);
  }
  for (const entry of index.entries ?? [])
    if (entry.commit === commit && !gone.has(entry.generation))
      if (!(await objectsLive(backend, bucket, entry))) gone.add(entry.generation);
  return gone;
}

// Publishes one built base to one bucket: both objects with ifGenerationMatch=0, then the index entry under a
// compare-and-swap that decides its place again (place) against the index it replaces, reading the branch again with
// retip when it needs to (none: no second read). A build that is skipped or superseded there gets no entry, and its
// uploaded objects go.
export async function publish({
  backend,
  bucket,
  names,
  manifestBytes,
  manifestDigest,
  compressed,
  packed,
  raw,
  tip,
  generation,
  created,
  job,
  opts,
  engine,
  hash,
  now = Date.now,
  env = process.env,
  retip = null,
}) {
  // When the object writes began: the index write refuses to list objects that retention may judge orphans (retain).
  const writesFrom = now();
  const manifestPut = await backend.upload(
    bucket,
    names.manifest,
    { data: manifestBytes },
    { ifGenerationMatch: 0 }
  );
  // A test stops a pod here, after its first object write and before its index write, to kill it (c-r4-publish).
  await pausePoint("after-first-object-write", env);
  const databasePut = await backend.upload(
    bucket,
    names.database,
    { file: compressed },
    { ifGenerationMatch: 0 }
  );
  if (manifestPut.size !== manifestDigest.size || databasePut.size !== packed.size)
    throw new Diagnostic("an uploaded object's size differs");
  const entry = {
    repositoryId: opts.repositoryId,
    generation,
    parent: null,
    commit: tip.commit,
    tree: tip.tree,
    created,
    publishedAt: null,
    run: job,
    runSequence: tip.observedAt,
    kind: "full",
    manifest: {
      object: names.manifest,
      objectGeneration: manifestPut.generation,
      size: manifestDigest.size,
      sha256: manifestDigest.sha256,
    },
    database: {
      object: names.database,
      objectGeneration: databasePut.generation,
      size: packed.size,
      sha256: packed.sha256,
    },
    raw: { size: raw.size, sha256: raw.sha256 },
    withdrawn: false,
  };
  let decided = null;
  await updateJson(backend, bucket, names.index, async (current) => {
    // A withdrawal that landed while this builder ran (R20) writes its mark before it touches the index, so each
    // attempt reads the marks again and publishes nothing over them.
    if (await commitWithdrawn(backend, bucket, opts.repo, opts.repositoryId, entry.commit)) {
      decided = { result: "commit-withdrawn" };
      return undefined;
    }
    if (await generationRecorded(backend, bucket, opts.repo, opts.repositoryId, hash, generation)) {
      decided = { result: "withdrawn" };
      return undefined;
    }
    const index = current ?? emptyIndex(null);
    const gone = await goneEntries(backend, bucket, index, entry.commit);
    let runSequence;
    ({ decided, runSequence } = await place(index, tip, gone, retip));
    if (decided) return undefined;
    // A test holds the builder here, after its mark checks and before its index write (c-r20's race rows).
    await pausePoint("before-index-write", env);
    const at = now();
    // The entries of this commit whose objects are gone leave for retired, so the index lists one usable entry of it.
    const dead = index.entries.filter((e) => e.commit === entry.commit && gone.has(e.generation));
    const next = {
      ...index,
      engine: { hash, release: engine.cli, settings: engine.settings },
      entries: [
        ...index.entries.filter((e) => !dead.includes(e)),
        { ...entry, runSequence, publishedAt: new Date(at).toISOString() },
      ],
    };
    next.withdrawn = next.withdrawn ?? [];
    next.retired = [
      ...(next.retired ?? []),
      ...dead.map((e) => ({
        generation: e.generation,
        runSequence: e.runSequence,
        leftAt: new Date(at).toISOString(),
      })),
    ];
    // Objects written more than ORPHAN_GRACE_MS / 2 ago go unlisted: a retention step that fenced the index before this
    // read may delete them as orphans (retain). Left unlisted, they go as orphans; the trigger builds the tip again.
    if (at - writesFrom > ORPHAN_GRACE_MS / 2)
      throw new Diagnostic(
        `its objects were written ${Math.round((at - writesFrom) / 60_000)} min before the index write, over half the orphan grace; the index does not list them`
      );
    return applyRetention(next, at).index;
  });
  if (decided) {
    // Publish nothing: the objects of an entry that no index lists go.
    await backend.remove(bucket, names.manifest, { generation: manifestPut.generation });
    await backend.remove(bucket, names.database, { generation: databasePut.generation });
    return decided;
  }
  // The retention step of this index (c-r7-retention). The base is published whatever the step meets.
  try {
    await retain({
      backend,
      bucket,
      repo: opts.repo,
      repositoryId: opts.repositoryId,
      hash,
      now,
      env,
    });
  } catch (error) {
    process.stderr.write(
      `codegraph-base build: the retention step in ${bucket} failed: ${buildReason(error)}\n`
    );
  }
  return { result: "published", entry: generation };
}

// The retention step of one chain's index in one bucket, run at each publish (c-r7-retention). It keeps the newest
// KEEP_ENTRIES entries and moves the others to retired with the time they left. It deletes the objects of each
// retirement once it left RETIRED_GRACE_MS ago, and then the retirement's record. It deletes each object version under
// the chain's generations/ that no entry names by object name and object generation and no retirement names by its
// generation, once it is more than ORPHAN_GRACE_MS old: the objects of a stopped pod, or a second version of a listed
// name. With no index it deletes nothing. The bucket's lifecycle deletes only runs/, so a repository with no push keeps
// its newest base. now is the clock (ms). Returns counts: { retired, deleted, dropped }.
//
// The step never deletes an object that the index lists when the delete runs (review finding 6). It lists the object
// versions first, and then decides what to delete against the index in a compare-and-swap that writes that index back
// (the fence) before it deletes anything. An index write that lands before the fence is in the index the step decides
// against, or the fence's compare-and-swap fails and the step reads the index and decides again. An index write after
// the fence comes from a compare-and-swap that read the index after the fence, so after this step read its clock (at),
// and publish there refuses to list objects it began to write more than ORPHAN_GRACE_MS / 2 before. An object this
// step deletes as an orphan was created more than ORPHAN_GRACE_MS before at, so no index write after the fence lists it
// while this step's clock runs less than ORPHAN_GRACE_MS / 2 ahead of the bucket's. A retirement's generation never
// returns to the entries: each pod publishes its own new generation, once.
export async function retain({
  backend,
  bucket,
  repo,
  repositoryId,
  hash,
  now = Date.now,
  env = process.env,
}) {
  const at = now();
  const name = indexName(repo, repositoryId, hash);
  let retired = 0;
  await updateJson(backend, bucket, name, (current) => {
    if (!current) return undefined;
    const kept = applyRetention(current, at);
    retired = kept.retired.length;
    return retired > 0 ? kept.index : undefined;
  });
  const prefix = generationsPrefix(repo, repositoryId, hash);
  const listed = await backend.list(bucket, prefix, { versions: true });
  // A test writes the index here, after the step read it and listed the objects (c-r7-retention).
  await pausePoint("after-retention-list", env);
  let doomed = [];
  let gone = [];
  await updateJson(backend, bucket, name, (index) => {
    const named = new Set(
      (index?.entries ?? []).flatMap((entry) =>
        [entry.manifest, entry.database]
          .filter((part) => part?.object)
          .map((part) => `${part.object}#${part.objectGeneration}`)
      )
    );
    // Each retirement's generation, and whether its objects go now.
    const retirements = new Map(
      (index?.retired ?? []).map((record) => [record.generation, retiredExpired(record, at)])
    );
    doomed = index
      ? listed.filter((object) => {
          if (named.has(`${object.name}#${object.generation}`)) return false;
          const generation = object.name.slice(prefix.length).split("/")[0];
          return retirements.has(generation)
            ? retirements.get(generation)
            : at - object.timeCreated > ORPHAN_GRACE_MS;
        })
      : [];
    // The records of the retirements whose objects go.
    gone = [...retirements].filter(([, expired]) => expired).map(([generation]) => generation);
    return doomed.length > 0 ? index : undefined;
  });
  // A test lets a stalled publisher write the index here, after the fence and before the deletes (c-r7-retention).
  await pausePoint("before-retention-delete", env);
  for (const object of doomed)
    await backend.remove(bucket, object.name, { generation: object.generation });
  if (gone.length > 0)
    await updateJson(backend, bucket, name, (current) => {
      const kept = (current?.retired ?? []).filter((record) => !gone.includes(record.generation));
      return current && kept.length < (current.retired ?? []).length
        ? { ...current, retired: kept }
        : undefined;
    });
  return { retired, deleted: doomed.length, dropped: gone.length };
}

// Writes sources, the repository list this builder carries, as v1/sources.json in bucket, only over a lower revision
// (c-r10-list): under the generation it read, and after a 412 it reads the list again and decides again, at most 5
// more times. A writer that read before a newer revision landed so never puts its older one over it. Returns
// { written, revision }, revision being the one the bucket holds after the write.
export async function writeSources(backend, bucket, sources, { env = process.env } = {}) {
  const { written, value } = await updateJson(backend, bucket, SOURCES_NAME, async (current) => {
    // A test delays a writer here, after its read (c-r10-list).
    await pausePoint("after-sources-read", env);
    if (current && !(current.revision < sources.revision)) return undefined;
    return sources;
  });
  return { written, revision: value?.revision ?? null };
}

// The pod's receipt (s2's RunResult), counts and times only, in each bucket that takes it.
async function writeReceipts({ backend, opts, hash, job, podUID, result, env, account }) {
  let name;
  try {
    name = runReceiptName(opts.repo, opts.repositoryId, hash, job, podUID);
  } catch (error) {
    process.stderr.write(`codegraph-base build: no receipt: ${buildReason(error)}\n`);
    return;
  }
  const receipt = {
    repositoryId: opts.repositoryId,
    job,
    attempt: Number(env.POD_ATTEMPT || 1),
    cluster: env.CLUSTER_NAME || "",
    kubernetesServiceAccount:
      env.POD_NAMESPACE && env.POD_SERVICE_ACCOUNT
        ? `${env.POD_NAMESPACE}/${env.POD_SERVICE_ACCOUNT}`
        : "",
    googleAccount: account,
    podUID,
    generation: result.generation ?? "",
    parent: null,
    buckets: result.buckets,
    outcome: result.state,
    phases: result.phases,
    bytes: result.compressedSize ?? 0,
    reason: result.reason ? "build failed" : "",
  };
  for (const bucket of Object.values(opts.buckets)) {
    try {
      await backend.upload(
        bucket,
        name,
        { data: Buffer.from(`${JSON.stringify(receipt)}\n`) },
        { ifGenerationMatch: 0 }
      );
    } catch {}
  }
}
