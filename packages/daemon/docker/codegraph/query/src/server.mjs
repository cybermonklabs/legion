// codegraph-query serve: answers the omp tool's CodeGraph read actions about pushed code of listed repositories
// (POST /v1/query), from a full stock index of exactly the commit each answer names, with that commit's tree on disk.
// Commits become ready from f1's bucket bases or from build Jobs, which fetch the checkout and upload the sealed
// database through the internal build endpoints with a per-build token.
import { spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { Transform } from "node:stream";
import { pipeline } from "node:stream/promises";
import zlib from "node:zlib";
import { createAccess, tokenHash } from "./access.mjs";
import { validateArgv } from "./argv.mjs";
import { BaseRefused, createBucketReader, readEngine } from "./buckets.mjs";
import { metadataTokenSource } from "./http.mjs";
import { createKube, jobManifest, jobName, jobSelector, jobState } from "./kube.mjs";
import { createLogger } from "./log.mjs";
import { runCodegraph } from "./run.mjs";
import { createStore, sha256File } from "./store.mjs";
import { createTrees } from "./trees.mjs";

const MAX_BODY = 64 << 10;
const BUILD_ATTEMPTS = 2; // a commit whose build failed this often is refused for an hour
const FAILED_HOLD_MS = 3_600_000;
const DEFAULT_BUILD_SECONDS = 900;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const REFUSED_BUILD = { state: "refused", reason: "only the build's pod, with its token, may use this endpoint" };

function readJson(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return null;
  }
}

// The address a request came from, as the pod IPs of the Kubernetes API write it.
function remoteIp(req) {
  return String(req.socket.remoteAddress || "").replace(/^::ffff:/i, "").toLowerCase();
}

// A bucket base as the ready record and /v1/status name it: its bucket, f1's generation, and the compressed database
// object's generation, SHA-256 and size.
function baseOf({ bucket, entry }) {
  return { bucket, generation: entry.generation, objectGeneration: entry.database.objectGeneration, sha256: entry.database.sha256, size: entry.database.size };
}

// What a prefetched base must still match in the index entry at use: every field the download checked.
function baseKey({ entry }) {
  return JSON.stringify([entry.generation, entry.database.objectGeneration, entry.database.size, entry.database.sha256, entry.raw?.size, entry.raw?.sha256]);
}

export function normalizeRepo(value) {
  if (typeof value !== "string") return null;
  let s = value.trim().toLowerCase().replace(/^https?:\/\//, "").replace(/\.git$/, "").replace(/\/+$/, "");
  if (s.split("/").length === 2) s = `github.com/${s}`;
  return s;
}

function send(res, status, body) {
  if (res.headersSent) return;
  const text = JSON.stringify(body);
  res.writeHead(status, { "Content-Type": "application/json; charset=utf-8", "Content-Length": Buffer.byteLength(text) });
  res.end(text);
}

function readBody(req, limit) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    req.on("data", (c) => {
      size += c.length;
      if (size > limit) {
        reject(new Error("too large"));
        req.destroy();
        return;
      }
      chunks.push(c);
    });
    req.on("end", () => resolve(Buffer.concat(chunks)));
    req.on("error", reject);
  });
}

function bearer(req) {
  const auth = req.headers.authorization || "";
  const m = auth.match(/^Bearer\s+(\S+)\s*$/i);
  return m ? m[1] : null;
}

export function createService(settings, deps = {}) {
  const log = createLogger(deps.log);
  const now = deps.now ?? Date.now;
  const store = createStore({ dataRoot: settings.dataRoot, now, freeRatio: deps.freeRatio, minFreeRatio: settings.minFreeRatio });
  // The leftovers of an earlier process are removed in the background, so the server listens at once.
  store.cleanWork().then(({ entries, ms }) => log({ event: "startup", state: "cleaned", entries, ms }));
  const trees = createTrees({ store, gitBase: settings.gitBase, gitBinary: settings.gitBinary });
  const access = createAccess({
    gitBase: settings.gitBase,
    now,
    accessTtlMs: settings.accessTtlMs,
  });
  const engine = readEngine(settings.engineRoot);
  const kube =
    deps.kube ??
    createKube({
      api: settings.k8sApi,
      namespace: settings.namespace,
      auth: settings.k8sAuth,
      tokenFile: settings.k8sTokenFile,
      caFile: settings.k8sCaFile,
      metadataHost: settings.metadataHost,
    });
  const buckets =
    deps.buckets ??
    (settings.buckets.length
      ? createBucketReader({ buckets: settings.buckets, endpoint: settings.gcsEndpoint, tokenSource: metadataTokenSource(settings.metadataHost), engine })
      : null);
  const repos = new Map(settings.repos.map((r) => [r.repo.toLowerCase(), { ...r, name: r.name ?? r.repo.split("/")[2] }]));
  const preps = new Map(); // "<id>/<commit>" -> preparation of a commit that is not ready yet
  const builds = new Map(); // Job name -> build waiting for its upload
  const queue = []; // preparations waiting for a build slot
  const inUse = new Map(); // "<id>/<commit>" -> queries reading the tree
  let running = 0;
  let selfUrl = settings.selfUrl;
  let server = null;
  const timers = [];

  // ---- preparation: token phase inside the request, the rest in the background ----

  // kind: the ref kind of the request ("default", "branch", "pr", "commit"). A preparation that only default-branch
  // requests asked for is a catch-up build: a newer head replaces it in the queue, and explicit requests go first.
  function prepare(info, commit, token, kind) {
    const key = `${info.repositoryId}/${commit}`;
    const previous = preps.get(key);
    if (previous && previous.state !== "failed") {
      if (kind !== "default") previous.explicit = true;
      return previous.fetched;
    }
    if (previous && previous.failures >= BUILD_ATTEMPTS && now() - previous.failedAt < FAILED_HOLD_MS)
      return Promise.resolve({ ok: false, status: 500, reason: "the index build of this commit failed" });
    const prep = { key, info, commit, since: now(), state: "fetching", failures: previous?.failures ?? 0, explicit: kind !== "default" };
    preps.set(key, prep);
    prep.fetched = trees.ensureCommit({ repo: info.repo, repositoryId: info.repositoryId, commit, token }).then(
      (result) => {
        if (!result.ok) {
          if (preps.get(key) === prep) preps.delete(key);
          return result;
        }
        prep.state = "checkout";
        runPreparation(prep);
        return { ok: true };
      },
      () => {
        if (preps.get(key) === prep) preps.delete(key);
        return { ok: false, status: 502, reason: "GitHub did not send the commit" };
      },
    );
    return prep.fetched;
  }

  async function runPreparation(prep) {
    const { info, commit } = prep;
    try {
      prep.staging = store.newStaging(info.repositoryId, commit);
      await trees.makeCheckout({ repositoryId: info.repositoryId, commit, staging: prep.staging, name: info.name });
      if (await fromBucket(prep)) return;
      enqueue(prep);
    } catch {
      fail(prep, "checkout-failed");
    }
  }

  // The queue holds at most one catch-up build per repository: the default branch's current head.
  function enqueue(prep) {
    if (!prep.explicit && lastDefault.get(prep.info.repositoryId) !== prep.commit) return drop(prep, "superseded");
    prep.state = "queued";
    queue.push(prep);
    pump();
  }

  // A queued catch-up build of a head that is no longer the default branch's leaves the queue. A running build stays.
  function dropSuperseded(id) {
    for (const prep of [...queue]) if (!prep.explicit && prep.info.repositoryId === id && lastDefault.get(id) !== prep.commit) drop(prep, "superseded");
  }

  function drop(prep, reason) {
    const at = queue.indexOf(prep);
    if (at >= 0) queue.splice(at, 1);
    if (preps.get(prep.key) === prep) preps.delete(prep.key);
    prep.state = "dropped";
    if (prep.staging) fs.rm(prep.staging, { recursive: true, force: true }, () => {});
    log({ event: "build", repositoryId: prep.info.repositoryId, commit: prep.commit, state: "dropped", reason });
  }

  function logRefusal(event, id, commit, error) {
    if (error instanceof BaseRefused) log({ event, repositoryId: id, commit, state: "refused", field: error.field });
    else log({ event, repositoryId: id, commit, state: "unreadable" });
  }

  // A base of exactly this commit from the buckets, used only when its object generations, sizes and digests all match
  // its index entry (a prefetched copy, too, must match the entry the index holds now). Each refusal logs the refused
  // field's name; the next candidate is tried; with none left the commit is built.
  async function fromBucket(prep) {
    if (!buckets) return false;
    const { info, commit } = prep;
    const id = info.repositoryId;
    prep.state = "bucket";
    const dbFile = path.join(prep.staging, "base.db");
    const cachedDir = path.join(store.dirs.bases, String(id), commit);
    const cached = readJson(path.join(cachedDir, "base.json"));
    let candidates = [];
    try {
      candidates = await buckets.findEntries({ repo: info.repo, repositoryId: id, commit });
    } catch {
      log({ event: "bucket", repositoryId: id, commit, state: "unreadable" });
    }
    try {
      for (const found of candidates) {
        try {
          let database;
          if (cached?.key === baseKey(found) && fs.existsSync(path.join(cachedDir, "codegraph.db"))) {
            fs.renameSync(path.join(cachedDir, "codegraph.db"), dbFile);
            database = sha256File(dbFile);
            if (database.size !== found.entry.raw?.size) throw new BaseRefused("raw.size");
            if (database.sha256 !== found.entry.raw?.sha256) throw new BaseRefused("raw.sha256");
          } else {
            database = await buckets.download({ ...found, repo: info.repo, dest: dbFile });
          }
          finished(prep, store.install({ repositoryId: id, commit, name: info.name, staging: prep.staging, dbFile, source: "bucket", database, info: { base: baseOf(found) } }));
          return true;
        } catch (error) {
          fs.rmSync(dbFile, { force: true });
          logRefusal("bucket", id, commit, error);
        }
      }
      return false;
    } finally {
      fs.rmSync(cachedDir, { recursive: true, force: true });
    }
  }

  const activeBuilds = () => [...builds.values()].length;

  // Explicit requests (a pull request, a branch, a commit) start before catch-up builds of the default branch.
  function pump() {
    while (queue.length && activeBuilds() < settings.maxBuilds) {
      const at = queue.findIndex((p) => p.explicit);
      const [prep] = queue.splice(at >= 0 ? at : 0, 1);
      startBuild(prep).catch(() => fail(prep, "job-create-failed"));
    }
  }

  async function startBuild(prep) {
    const { info, commit } = prep;
    const id = info.repositoryId;
    const name = jobName(id, commit, settings.instance);
    const token = crypto.randomBytes(32).toString("base64url");
    const build = { name, prep, tokenHash: tokenHash(token), state: "job", startedAt: now() };
    builds.set(name, build);
    prep.state = "job";
    prep.job = name;
    if (!settings.jobImage) throw new Error("CODEGRAPH_QUERY_JOB_IMAGE is not set");
    const manifest = jobManifest({
      name,
      namespace: settings.namespace,
      image: settings.jobImage,
      repositoryId: id,
      commit,
      buildUrl: `${selfUrl}/internal/v1/builds/${name}`,
      buildToken: token,
      codeConfigMap: settings.codeConfigMap || undefined,
      entry: settings.entry,
      codeSha256: settings.codeSha256 || undefined,
      storageClass: settings.storageClass,
      podSpec: settings.jobPodSpec,
      instance: settings.instance,
    });
    let created = await kube.createJob(manifest);
    if (created === "exists") {
      // A Job of an earlier attempt or process: its build token is not this one, so it is replaced.
      await kube.deleteJob(name);
      for (let i = 0; i < 120 && (await kube.getJob(name)); i++) await sleep(1000);
      created = await kube.createJob(manifest);
      if (created !== "created") throw new Error("an earlier Job of this commit is still there");
    }
    log({ event: "build", repositoryId: id, commit, job: name, state: "job-created" });
  }

  function fail(prep, reason) {
    if (prep.state === "failed" || prep.state === "ready") return;
    prep.state = "failed";
    prep.failures += 1;
    prep.failedAt = now();
    if (prep.job) builds.delete(prep.job);
    const at = queue.indexOf(prep);
    if (at >= 0) queue.splice(at, 1);
    if (prep.staging) fs.rm(prep.staging, { recursive: true, force: true }, () => {});
    log({ event: "build", repositoryId: prep.info.repositoryId, commit: prep.commit, state: "failed", reason, count: prep.failures });
    pump();
  }

  function finished(prep, ready) {
    prep.state = "ready";
    if (preps.get(prep.key) === prep) preps.delete(prep.key);
    if (prep.job) builds.delete(prep.job);
    const base = ready.base ? { objectGeneration: ready.base.objectGeneration, sha256: ready.base.sha256 } : {};
    log({ event: "ready", repositoryId: prep.info.repositoryId, commit: prep.commit, source: ready.source, bytes: ready.database.size, ms: now() - prep.since, ...base });
    pump();
    evictNow();
  }

  async function watchJobs() {
    for (const build of [...builds.values()]) {
      if (build.state !== "job") continue;
      let job;
      try {
        job = await kube.getJob(build.name);
      } catch {
        continue;
      }
      const state = job ? jobState(job) : "gone";
      if (state !== "running" && builds.get(build.name) === build && build.state === "job")
        fail(build.prep, state === "failed" ? "job-failed" : state === "gone" ? "job-gone" : "no-upload");
    }
  }

  function evictNow() {
    try {
      const evicted = store.evict({ inUse: new Set([...inUse].filter(([, n]) => n > 0).map(([k]) => k)) });
      for (const e of evicted) log({ event: "evicted", repositoryId: e.repositoryId, commit: e.commit });
    } catch {
      log({ event: "evict", state: "failed" });
    }
  }

  // Every prefetchMs: the newest usable base of each listed repository, database only, into bases/<id>/<commit>/ with
  // base.json naming the entry it matched (fromBucket uses it only while the index still holds that same entry).
  async function prefetch() {
    for (const info of repos.values()) {
      const id = info.repositoryId;
      const found = await buckets.newestEntry({ repo: info.repo, repositoryId: id }).catch(() => null);
      if (!found) continue;
      const { commit } = found.entry;
      const dir = path.join(store.dirs.bases, String(id), commit);
      if (store.readReady(id, commit) || readJson(path.join(dir, "base.json"))?.key === baseKey(found)) continue;
      const tmp = fs.mkdtempSync(path.join(store.dirs.tmp, "base-"));
      try {
        await buckets.download({ ...found, repo: info.repo, dest: path.join(tmp, "codegraph.db") });
        fs.writeFileSync(path.join(tmp, "base.json"), JSON.stringify({ key: baseKey(found), ...baseOf(found) }));
        fs.mkdirSync(path.dirname(dir), { recursive: true });
        fs.rmSync(dir, { recursive: true, force: true });
        fs.renameSync(tmp, dir);
        log({ event: "prefetch", repositoryId: id, commit, state: "downloaded", objectGeneration: found.entry.database.objectGeneration, sha256: found.entry.database.sha256 });
        const kept = fs
          .readdirSync(path.dirname(dir))
          .map((c) => ({ c, t: fs.statSync(path.join(path.dirname(dir), c)).mtimeMs }))
          .sort((a, b) => b.t - a.t);
        for (const old of kept.slice(2)) fs.rmSync(path.join(path.dirname(dir), old.c), { recursive: true, force: true });
      } catch (error) {
        fs.rmSync(tmp, { recursive: true, force: true });
        logRefusal("prefetch", id, commit, error);
      }
    }
  }

  function etaSeconds(prep) {
    const elapsed = (now() - prep.since) / 1000;
    const durations = store
      .listReady(prep.info.repositoryId)
      .map((r) => r.ready.buildMs)
      .filter(Number.isFinite)
      .sort((a, b) => a - b);
    const typical = durations.length ? durations[Math.floor(durations.length / 2)] / 1000 : DEFAULT_BUILD_SECONDS;
    return Math.max(10, Math.round(typical - elapsed));
  }

  // ---- POST /v1/query ----

  async function handleQuery(req, res) {
    const started = now();
    let body;
    try {
      body = JSON.parse((await readBody(req, MAX_BODY)).toString("utf8"));
    } catch {
      return send(res, 400, { state: "error", reason: "the body must be JSON of at most 64 KiB" });
    }
    const token = bearer(req);
    if (!token) return send(res, 401, { state: "refused", reason: "no credential" });
    const info = repos.get(normalizeRepo(body?.repo));
    if (!info) return send(res, 404, { state: "error", reason: "the repository is not served here" });
    const id = info.repositoryId;
    const argv = validateArgv(body.argv);
    if (!argv.ok) return send(res, 400, { state: "error", reason: argv.reason });
    const ref = body.ref ?? "";
    const checked = await access.check({ repo: info.repo, token, ref });
    const authMs = now() - started;
    if (!checked.ok) {
      log({ event: "query", repositoryId: id, action: argv.action, status: checked.status });
      return send(res, checked.status, { state: checked.status === 403 ? "refused" : "error", reason: checked.reason });
    }
    const requested = checked.commit;
    if (checked.refKind === "default") noteDefault(id, requested);
    const resolveStarted = now();
    let commit = store.readReady(id, requested) ? requested : null;
    if (!commit) {
      const prepared = await prepare(info, requested, token, checked.refKind);
      if (store.readReady(id, requested)) commit = requested;
      // Only a branch other than the default branch may answer from its newest ready ancestor while its head is
      // prepared (spec v41 R35); the default branch answers only at its head.
      else if (checked.refKind === "branch") {
        if (prepared.ok || prepared.status === 500) {
          commit = await trees.newestReadyAncestor(id, requested, store.listReady(id).map((r) => r.commit));
          // Eviction may have removed it during the search; from here to the in-use mark below nothing waits.
          if (commit && !store.readReady(id, commit)) commit = null;
        }
      }
      if (!commit && !prepared.ok) {
        log({ event: "query", repositoryId: id, requestedCommit: requested, action: argv.action, status: prepared.status, refKind: checked.refKind });
        return send(res, prepared.status, { state: "error", reason: prepared.reason });
      }
      if (!commit) {
        const prep = preps.get(`${id}/${requested}`);
        log({ event: "query", repositoryId: id, requestedCommit: requested, action: argv.action, status: 202, refKind: checked.refKind });
        return send(res, 202, {
          state: "preparing",
          repo: info.repo,
          ref,
          requestedCommit: requested,
          since: new Date(prep?.since ?? now()).toISOString(),
          etaSeconds: prep ? etaSeconds(prep) : DEFAULT_BUILD_SECONDS,
        });
      }
    }
    const resolveMs = now() - resolveStarted;
    if (running >= settings.maxQueries) {
      log({ event: "query", repositoryId: id, commit, action: argv.action, status: 503 });
      return send(res, 503, { state: "busy", retryAfterSeconds: 2 });
    }
    const key = `${id}/${commit}`;
    running++;
    inUse.set(key, (inUse.get(key) ?? 0) + 1);
    store.markUsed(id, commit);
    let result;
    try {
      result = await runCodegraph({ cli: settings.cli, argv: argv.argv, tree: store.checkoutPath(id, commit, info.name), tmpRoot: store.dirs.tmp });
    } finally {
      running--;
      inUse.set(key, inUse.get(key) - 1);
      if (inUse.get(key) <= 0) inUse.delete(key);
    }
    const line = { event: "query", repositoryId: id, commit, requestedCommit: requested, action: argv.action, refKind: checked.refKind, ms: result.ms };
    if (result.timedOut) {
      log({ ...line, status: 504 });
      return send(res, 504, { state: "error", reason: "the query ran longer than 60 s" });
    }
    if (result.overCap) {
      log({ ...line, status: 500, reason: "over-cap" });
      return send(res, 500, { state: "error", reason: "the answer's stdout is over 8 MiB or its stderr over 1 MiB" });
    }
    if (result.exitCode === null) {
      log({ ...line, status: 500, reason: "cli-failed" });
      return send(res, 500, { state: "error", reason: "CodeGraph did not run" });
    }
    const ready = store.readReady(id, commit);
    log({ ...line, status: 200, exitCode: result.exitCode, bytes: result.stdout.length, source: ready?.source });
    send(res, 200, {
      state: "answered",
      repo: info.repo,
      repositoryId: id,
      ref,
      commit,
      requestedCommit: requested,
      engine: engine.engine.cli,
      source: ready?.source ?? "build",
      exitCode: result.exitCode,
      stdout: result.stdout.toString("utf8"),
      stderr: result.stderr.toString("utf8"),
      timings: { authMs, resolveMs, runMs: result.ms, totalMs: now() - started },
    });
  }

  const lastDefault = new Map();
  function noteDefault(id, commit) {
    if (lastDefault.get(id) === commit) return;
    lastDefault.set(id, commit);
    store.noteDefaultHead(id, commit);
    dropSuperseded(id);
  }

  // ---- internal build endpoints (the Job's only contact) ----

  // A build endpoint answers only the build's pod: the per-build token AND a request from the IP of a Running pod of
  // that build's Job, read through the Kubernetes API. Anything else is 403 (the same reply for either failure).
  async function buildFor(req, res, name) {
    const build = builds.get(name);
    if (!build) {
      req.resume();
      send(res, 404, { state: "error", reason: "no such build" });
      return null;
    }
    const refuse = (reason) => {
      log({ event: "build", repositoryId: build.prep.info.repositoryId, commit: build.prep.commit, job: name, state: "refused", reason });
      req.resume();
      send(res, 403, REFUSED_BUILD);
      return null;
    };
    const token = bearer(req);
    const given = Buffer.from(token ? tokenHash(token) : "", "utf8");
    const want = Buffer.from(build.tokenHash, "utf8");
    if (given.length !== want.length || !crypto.timingSafeEqual(given, want)) return refuse("wrong-token");
    let ips;
    try {
      ips = await kube.jobPodIPs(name);
    } catch {
      log({ event: "build", repositoryId: build.prep.info.repositoryId, commit: build.prep.commit, job: name, state: "pods-unread" });
      req.resume();
      send(res, 503, { state: "busy", reason: "the build's pod cannot be checked now", retryAfterSeconds: 5 });
      return null;
    }
    if (!ips.map((ip) => ip.toLowerCase()).includes(remoteIp(req))) return refuse("wrong-source");
    return build;
  }

  function handleCheckout(res, build) {
    const dir = path.join(build.prep.staging, build.prep.info.name);
    const tar = spawn("tar", ["-c", "-C", dir, "."], { stdio: ["ignore", "pipe", "ignore"] });
    res.writeHead(200, { "Content-Type": "application/x-tar" });
    tar.stdout.pipe(res);
    tar.on("close", (code) => {
      if (code !== 0) res.destroy();
    });
    res.on("close", () => tar.kill());
  }

  async function handleUpload(req, res, build) {
    if (build.state !== "job") return send(res, 409, { state: "error", reason: "this build does not wait for a database" });
    const rawSha = String(req.headers["x-raw-sha256"] || "");
    const rawSize = Number(req.headers["x-raw-size"]);
    if (!/^[0-9a-f]{64}$/.test(rawSha) || !Number.isSafeInteger(rawSize) || rawSize < 0)
      return send(res, 400, { state: "error", reason: "X-Raw-Sha256 and X-Raw-Size are required" });
    const { prep } = build;
    const id = prep.info.repositoryId;
    build.state = "receiving";
    const part = path.join(prep.staging, `upload-${crypto.randomBytes(4).toString("hex")}.db`);
    const hash = crypto.createHash("sha256");
    let size = 0;
    const count = new Transform({
      transform(chunk, _enc, done) {
        hash.update(chunk);
        size += chunk.length;
        done(null, chunk);
      },
    });
    try {
      await pipeline(req, zlib.createZstdDecompress(), count, fs.createWriteStream(part, { mode: 0o600 }));
    } catch {
      fs.rmSync(part, { force: true });
      build.state = "job";
      return send(res, 400, { state: "refused", reason: "the upload is not a whole zstd stream" });
    }
    const sha256 = hash.digest("hex");
    if (sha256 !== rawSha || size !== rawSize) {
      fs.rmSync(part, { force: true });
      build.state = "job";
      log({ event: "build", repositoryId: id, commit: prep.commit, job: build.name, state: "upload-refused", reason: "digest-mismatch" });
      return send(res, 422, { state: "refused", reason: "the raw SHA-256 or size differs from the upload's headers" });
    }
    build.state = "installing";
    let ready;
    try {
      ready = store.install({
        repositoryId: id,
        commit: prep.commit,
        name: prep.info.name,
        staging: prep.staging,
        dbFile: part,
        source: "build",
        database: { sha256, size },
        info: { buildMs: now() - build.startedAt, job: build.name },
      });
    } catch {
      fail(prep, "install-failed");
      return send(res, 500, { state: "error", reason: "the database could not be installed" });
    }
    finished(prep, ready);
    send(res, 200, { state: "installed", commit: prep.commit });
  }

  function status() {
    return {
      state: "ok",
      engine: engine.engine.cli,
      engineHash: engine.hash,
      repositories: [...repos.values()].map((info) => {
        const ready = store.listReady(info.repositoryId);
        return {
          repo: info.repo,
          repositoryId: info.repositoryId,
          ready: ready.length,
          commits: ready.map((r) => r.commit),
          defaultBranchCommit: store.protectedCommit(info.repositoryId, ready.map((r) => r.commit)),
          trees: ready.map(({ commit, ready: r }) => ({
            commit,
            source: r.source,
            database: r.database,
            readyAt: r.readyAt,
            ...(r.base ? { base: r.base } : {}),
          })),
        };
      }),
      preparing: [...preps.values()]
        .filter((p) => p.state !== "failed")
        .map((p) => ({ repositoryId: p.info.repositoryId, commit: p.commit, state: p.state, since: new Date(p.since).toISOString() })),
      builds: {
        running: activeBuilds(),
        max: settings.maxBuilds,
        queued: queue.length,
        // Each queue in start order: explicit requests, then catch-up builds of the default branch's head.
        queues: Object.fromEntries(
          [["explicit", true], ["default", false]].map(([kind, explicit]) => [
            kind,
            queue.filter((p) => p.explicit === explicit).map((p) => ({ repositoryId: p.info.repositoryId, commit: p.commit, since: new Date(p.since).toISOString() })),
          ]),
        ),
      },
      queries: { running, max: settings.maxQueries },
    };
  }

  async function handle(req, res) {
    const url = new URL(req.url, "http://localhost");
    try {
      if (req.method === "GET" && url.pathname === "/healthz") return send(res, 200, { state: "ok" });
      if (req.method === "GET" && url.pathname === "/v1/status") return send(res, 200, status());
      if (req.method === "POST" && url.pathname === "/v1/query") return await handleQuery(req, res);
      const m = url.pathname.match(/^\/internal\/v1\/builds\/([a-z0-9-]{1,63})(\/checkout\.tar|\/database)?$/);
      if (m) {
        const build = await buildFor(req, res, m[1]);
        if (!build) return;
        if (req.method === "GET" && !m[2])
          return send(res, 200, { repositoryId: build.prep.info.repositoryId, commit: build.prep.commit, name: build.prep.info.name });
        if (req.method === "GET" && m[2] === "/checkout.tar") return handleCheckout(res, build);
        if (req.method === "PUT" && m[2] === "/database") return await handleUpload(req, res, build);
      }
      send(res, 404, { state: "error", reason: "not found" });
    } catch {
      log({ event: "error", reason: "handler" });
      send(res, 500, { state: "error", reason: "internal error" });
    }
  }

  function every(ms, fn) {
    if (!ms) return;
    let busy = false;
    const tick = async () => {
      if (busy) return;
      busy = true;
      try {
        await fn();
      } catch {}
      busy = false;
    };
    timers.push(setInterval(tick, ms));
    return tick;
  }

  async function start() {
    try {
      // Jobs of an earlier process of this instance: their build tokens are gone with it, so those still running are
      // deleted. Another instance's Jobs in the namespace are not this one's.
      for (const job of await kube.listJobs(jobSelector(settings.instance))) if (jobState(job) === "running") await kube.deleteJob(job.metadata.name);
    } catch {
      log({ event: "startup", state: "jobs-unlisted" });
    }
    server = http.createServer((req, res) => {
      handle(req, res);
    });
    await new Promise((resolve, reject) => {
      server.once("error", reject);
      server.listen(settings.port, settings.host, resolve);
    });
    const { port } = server.address();
    if (!selfUrl) selfUrl = `http://127.0.0.1:${port}`;
    every(settings.jobPollMs, watchJobs);
    every(settings.evictMs, evictNow);
    if (buckets) every(settings.prefetchMs, prefetch)?.();
    log({ event: "listening", port });
    return port;
  }

  async function stop() {
    for (const t of timers) clearInterval(t);
    if (!server) return;
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  }

  return { start, stop, settings, store, status };
}
