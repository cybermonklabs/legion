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
import { ACCESS_UNCHECKED, createAccess, tokenHash } from "./access.mjs";
import { validateArgv } from "./argv.mjs";
import { BaseRefused, chainKey, createBucketReader, readEngine } from "./buckets.mjs";
import { metadataTokenSource } from "./http.mjs";
import {
  createKube,
  jobManifest,
  jobName,
  jobSelector,
  jobState,
  secretManifest,
} from "./kube.mjs";
import { createLogger, errorFields } from "./log.mjs";
import { createMarks } from "./marks.mjs";
import { runCodegraph } from "./run.mjs";
import { createStore, sha256File } from "./store.mjs";
import { createTrees } from "./trees.mjs";

const MAX_BODY = 64 << 10;
const BUILD_ATTEMPTS = 2; // a commit whose build failed this often is refused for an hour
const FAILED_HOLD_MS = 3_600_000;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const REFUSED_BUILD = {
  state: "refused",
  reason: "only the build's pod, with its token, may use this endpoint",
};
// The log's reason word for each refusal of the access check and of the commit's fetch, by HTTP status.
const ACCESS_REFUSALS = {
  400: "bad-ref",
  403: "no-access",
  404: "no-ref",
  502: "access-unchecked",
};
const PREPARE_REFUSALS = {
  403: "no-fetch-access",
  404: "no-commit",
  500: "build-failed",
  502: "fetch-failed",
};

function readJson(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return null;
  }
}

// The address a request came from, as the pod IPs of the Kubernetes API write it.
function remoteIp(req) {
  return String(req.socket.remoteAddress || "")
    .replace(/^::ffff:/i, "")
    .toLowerCase();
}

// A bucket base as the ready record and /v1/status name it: its bucket, f1's generation, and the compressed database
// object's generation, SHA-256 and size.
function baseOf({ bucket, entry }) {
  return {
    bucket,
    generation: entry.generation,
    objectGeneration: entry.database.objectGeneration,
    sha256: entry.database.sha256,
    size: entry.database.size,
  };
}

// The receipt of an index entry, which a prefetched copy keeps in its base.json: the bucket and chain it was read
// from, and every field of the entry that names what the base is or that the download checked (the repository ID,
// generation, commit and tree; both objects' names, object generations, sizes and SHA-256; the raw database's size
// and SHA-256). Its fields are written in one fixed order, so two receipts of the same entry are the same string. A
// copy is used only while the entry the index holds now has the copy's receipt; any other entry is downloaded and
// checked in full.
function receiptOf(chain, { bucket, entry }) {
  const object = (o) => ({
    object: o?.object ?? null,
    objectGeneration: o?.objectGeneration ?? null,
    size: o?.size ?? null,
    sha256: o?.sha256 ?? null,
  });
  return JSON.stringify({
    bucket,
    chain,
    repositoryId: entry.repositoryId ?? null,
    generation: entry.generation ?? null,
    commit: entry.commit ?? null,
    tree: entry.tree ?? null,
    manifest: object(entry.manifest),
    database: object(entry.database),
    raw: { size: entry.raw?.size ?? null, sha256: entry.raw?.sha256 ?? null },
  });
}

export function normalizeRepo(value) {
  if (typeof value !== "string") return null;
  let s = value
    .trim()
    .toLowerCase()
    .replace(/^https?:\/\//, "")
    .replace(/\.git$/, "")
    .replace(/\/+$/, "");
  if (s.split("/").length === 2) s = `github.com/${s}`;
  return s;
}

// headers: more response headers (Connection: close ends the connection once the reply is sent).
function send(res, status, body, headers = {}) {
  if (res.headersSent) return;
  const text = JSON.stringify(body);
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Content-Length": Buffer.byteLength(text),
    ...headers,
  });
  res.end(text);
}

// The request's body, or null as soon as it is known to be over limit bytes (by its Content-Length or by the bytes
// read). The bytes after that are dropped as they arrive, and the socket is not destroyed, so the caller's reply (with
// Connection: close) reaches the client before the connection ends rather than a reset.
function readBody(req, limit) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    let over = Number(req.headers["content-length"]) > limit;
    if (over) resolve(null);
    req.on("data", (c) => {
      if (over) return;
      size += c.length;
      if (size <= limit) return void chunks.push(c);
      over = true;
      chunks.length = 0;
      resolve(null);
    });
    req.on("end", () => resolve(over ? null : Buffer.concat(chunks)));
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
  const store = createStore({
    dataRoot: settings.dataRoot,
    now,
    freeRatio: deps.freeRatio,
    minFreeRatio: settings.minFreeRatio,
  });
  const trees = createTrees({ store, gitBase: settings.gitBase, gitBinary: settings.gitBinary });
  const access = createAccess({
    gitBase: settings.gitBase,
    now,
    accessTtlMs: settings.accessTtlMs,
  });
  const engine = readEngine(settings.engineRoot);
  // Withdrawal marks of both buckets' indexes (c-r20), kept on the data root so a restart keeps every mark it read.
  const marks = createMarks({ file: path.join(settings.dataRoot, "marks.json"), now });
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
      ? createBucketReader({
          buckets: settings.buckets,
          endpoint: settings.gcsEndpoint,
          tokenSource: metadataTokenSource(settings.metadataHost),
          engine,
          onIndex,
        })
      : null);
  const repos = new Map(
    settings.repos.map((r) => [
      r.repo.toLowerCase(),
      { ...r, name: r.name ?? r.repo.split("/")[2] },
    ])
  );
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
  // requests asked for is a catch-up build: a newer head replaces it in the queue. preparingDefault: a default-ref
  // request asked for the commit, whether it was told preparing or answered from an ancestor inside the bound, so while
  // the commit is the default branch's head its build can go first (plan; with one build slot only once a request was
  // told preparing, toldPreparing, which that reply sets). askedAt: the last time any request asked for the commit,
  // which orders the explicit queue and drops an entry nobody asks for any more (pump).
  function prepare(info, commit, token, kind) {
    const key = `${info.repositoryId}/${commit}`;
    const previous = preps.get(key);
    if (previous && previous.state !== "failed") {
      if (kind !== "default") previous.explicit = true;
      previous.askedAt = now();
      if (kind === "default" && !previous.preparingDefault) {
        previous.preparingDefault = true;
        if (previous.state === "queued") pump();
      }
      return previous.fetched;
    }
    if (
      previous &&
      previous.failures >= BUILD_ATTEMPTS &&
      now() - previous.failedAt < FAILED_HOLD_MS
    )
      return Promise.resolve({
        ok: false,
        status: 500,
        reason: "the index build of this commit failed",
      });
    const prep = {
      key,
      info,
      commit,
      since: now(),
      askedAt: now(),
      state: "fetching",
      failures: previous?.failures ?? 0,
      explicit: kind !== "default",
      preparingDefault: kind === "default",
    };
    preps.set(key, prep);
    prep.fetched = trees
      .ensureCommit({ repo: info.repo, repositoryId: info.repositoryId, commit, token })
      .then(
        (result) => {
          if (!result.ok) {
            if (preps.get(key) === prep) preps.delete(key);
            return result;
          }
          void runPreparation(prep);
          return { ok: true };
        },
        () => {
          if (preps.get(key) === prep) preps.delete(key);
          return { ok: false, status: 502, reason: "GitHub did not send the commit" };
        }
      );
    return prep.fetched;
  }

  // After the fetch: a bucket base of the commit, when one passes its checks (fromBucket), else the queue. A queued build
  // has no checkout: startBuild makes it when the build takes a slot.
  async function runPreparation(prep) {
    try {
      if (await fromBucket(prep)) return;
      enqueue(prep);
    } catch {
      fail(prep, "checkout-failed");
    }
  }

  // The commit's checkout in a new directory of staging/ (prep.staging), made with no token from the object store that
  // the request fetched the commit into.
  async function checkout(prep) {
    const { info, commit } = prep;
    prep.staging = store.newStaging(info.repositoryId, commit);
    await trees.makeCheckout({
      repositoryId: info.repositoryId,
      commit,
      staging: prep.staging,
      name: info.name,
    });
  }

  // The queue holds at most one catch-up build per repository: the default branch's current head.
  function enqueue(prep) {
    if (!prep.explicit && currentDefault(prep.info.repositoryId) !== prep.commit)
      return drop(prep, "superseded");
    prep.state = "queued";
    prep.queuedAt = now();
    queue.push(prep);
    pump();
  }

  // A queued catch-up build of a head that is no longer the default branch's leaves the queue. A running build stays.
  function dropSuperseded(id) {
    for (const prep of [...queue])
      if (!prep.explicit && prep.info.repositoryId === id && currentDefault(id) !== prep.commit)
        drop(prep, "superseded");
  }

  // The default branch's head at the last ref read that saw it.
  const currentDefault = (id) => store.defaultHeads(id).at(-1)?.commit;

  function drop(prep, reason) {
    const at = queue.indexOf(prep);
    if (at >= 0) queue.splice(at, 1);
    if (preps.get(prep.key) === prep) preps.delete(prep.key);
    prep.state = "dropped";
    if (prep.staging) void store.discard(prep.staging);
    log({
      event: "build",
      repositoryId: prep.info.repositoryId,
      commit: prep.commit,
      state: "dropped",
      reason,
    });
  }

  function logRefusal(event, id, commit, error) {
    if (error instanceof BaseRefused)
      log({ event, repositoryId: id, commit, state: "refused", field: error.field });
    else log({ event, repositoryId: id, commit, state: "unreadable" });
  }

  // A base of exactly this commit from the buckets, used only when its object generations, sizes and digests all match
  // its index entry, and the entry names this repository, this commit and the commit's own tree in the service's Git
  // object store (the download checks that the manifest names the same ones as the entry; a prefetched copy's receipt
  // binds that same manifest). A prefetched copy is used only when its receipt equals the receipt of the entry the index
  // holds now; any other entry is downloaded and checked in full. Each refusal logs the refused field's name; the next
  // candidate is tried; with none left the commit is built. A generation that either index withdraws is never chosen,
  // and a commit that a withdrawn generation named is built by the service itself (c-r20).
  async function fromBucket(prep) {
    if (!buckets) return false;
    const { info, commit } = prep;
    const id = info.repositoryId;
    const key = chainOf(info);
    prep.state = "bucket";
    const cachedDir = path.join(store.dirs.bases, String(id), commit);
    const cached = readJson(path.join(cachedDir, "base.json"));
    let candidates = [];
    try {
      candidates = await buckets.findEntries({ repo: info.repo, repositoryId: id, commit });
    } catch {
      log({ event: "bucket", repositoryId: id, commit, state: "unreadable" });
    }
    // The commit's tree as Git has it: the preparation fetched the commit into the object store before this.
    const tree = candidates.length ? await trees.treeOf(id, commit) : null;
    const identity = ({ entry }) => {
      if (entry.repositoryId !== id) throw new BaseRefused("repositoryId");
      if (entry.commit !== commit) throw new BaseRefused("commit");
      if (!tree || entry.tree !== tree) throw new BaseRefused("tree");
    };
    const refusedByMarks = ({ entry }) => {
      if (marks.isWithdrawn(key, entry.generation))
        log({
          event: "bucket",
          repositoryId: id,
          commit,
          state: "withdrawn",
          generation: entry.generation,
        });
      else if (marks.commits(key).has(commit))
        log({
          event: "bucket",
          repositoryId: id,
          commit,
          state: "build-only",
          generation: entry.generation,
        });
      else return false;
      return true;
    };
    try {
      if (!candidates.length) return false;
      // A base is installed beside the commit's checkout. A checkout that no base used goes before the commit is queued:
      // a queued build holds none (startBuild makes the build's own).
      await checkout(prep);
      const dbFile = path.join(prep.staging, "base.db");
      for (const found of candidates) {
        if (refusedByMarks(found)) continue;
        try {
          identity(found);
          let database;
          if (
            cached?.receipt === receiptOf(key, found) &&
            fs.existsSync(path.join(cachedDir, "codegraph.db"))
          ) {
            fs.renameSync(path.join(cachedDir, "codegraph.db"), dbFile);
            database = sha256File(dbFile);
            if (database.size !== found.entry.raw?.size) throw new BaseRefused("raw.size");
            if (database.sha256 !== found.entry.raw?.sha256) throw new BaseRefused("raw.sha256");
          } else {
            database = await buckets.download({ ...found, repo: info.repo, dest: dbFile });
          }
          // A marks read during the download may have withdrawn it.
          if (refusedByMarks(found)) {
            fs.rmSync(dbFile, { force: true });
            continue;
          }
          finished(
            prep,
            store.install({
              repositoryId: id,
              commit,
              name: info.name,
              staging: prep.staging,
              dbFile,
              source: "bucket",
              database,
              info: { base: baseOf(found) },
            })
          );
          return true;
        } catch (error) {
          fs.rmSync(dbFile, { force: true });
          logRefusal("bucket", id, commit, error);
        }
      }
      void store.discard(prep.staging);
      prep.staging = undefined;
      return false;
    } finally {
      fs.rmSync(cachedDir, { recursive: true, force: true });
    }
  }

  const activeBuilds = () => [...builds.values()].length;

  // A repository's default build: one started for the default branch's head (build.default). At most one runs per
  // repository: a newer head waits while one that started less than holdMs ago runs (holding). holdMs is the
  // repository's full build time B (the longest recorded, else the initial estimate), but at most D − 2B (none if 2B ≥
  // D), where D is the time within which the service answers a default ask (defaultAnswerMs). An older build that has
  // stalled, or is the slowest yet, so leaves a newer head one B for a slot to free and one B for its build, within D of
  // any default ask made after the older build started, well before the Job's own deadline ends a stalled build.
  const holdMs = (id) => {
    const full = fullBuildTime(id).ms;
    return Math.min(full, Math.max(0, settings.defaultAnswerMs - 2 * full));
  };
  // Whether b is a default build inside its hold at time t: it holds its repository (a newer head waits).
  const holding = (b, t) => b.default && b.startedAt > t - holdMs(b.prep.info.repositoryId);
  const defaultRunning = (id, t) =>
    [...builds.values()].some((b) => b.prep.info.repositoryId === id && holding(b, t));
  const canStartDefault = (prep, t) =>
    currentDefault(prep.info.repositoryId) === prep.commit &&
    !defaultRunning(prep.info.repositoryId, t);
  // Whether b's slot counts as lost at time t: a default build past its hold whose commit a newer head of its
  // repository superseded (stalled, or the slowest yet). It holds neither its repository nor a share of the default
  // builds' slots (plan) until it ends. A default build of the current head keeps its share past its hold, with a hold
  // of 0 from its start too, so a build that plan starts never changes the slots plan counts.
  const lost = (b, t) =>
    b.default && !holding(b, t) && currentDefault(b.prep.info.repositoryId) !== b.prep.commit;
  // The build slots at time t less the lost ones. The rules of plan follow this number: with two slots and one lost,
  // the slot left serves both queues as with maxBuilds 1, so the newer head its default ask was told preparing for
  // takes the next free slot, not an explicit build.
  const usableSlots = (t) =>
    settings.maxBuilds - [...builds.values()].filter((b) => lost(b, t)).length;
  // Whether a default-ref request asked for prep's commit (preparingDefault: told preparing or answered from an ancestor
  // inside the bound) while it is the default branch's head. With one usable build slot only a request told preparing
  // counts (toldPreparing): an ancestor still answers the others.
  const defaultAsked = (prep, slots) =>
    currentDefault(prep.info.repositoryId) === prep.commit &&
    Boolean(slots >= 2 ? prep.preparingDefault : prep.toldPreparing);

  // The queued explicit builds (a pull request, a branch, a commit) in start order: the one asked for most recently
  // first (the earlier queued first among equal times).
  const explicitQueue = () =>
    queue
      .filter((p) => p.explicit)
      .map((p, i) => ({ p, i }))
      .sort((a, b) => b.p.askedAt - a.p.askedAt || a.i - b.i)
      .map(({ p }) => p);

  // The queued builds in the order free slots take them, decided at one clock reading t, so pump and /v1/status agree
  // and each queued build is in exactly one class:
  // - first: the default branch's head of a repository that a default-ref request asked for (defaultAsked), where a
  //   default build of it can start (canStartDefault), while the default builds not lost (lost), running (however they
  //   started) and first before it, hold fewer than usableSlots − 1 slots; with one usable slot, any number. So from
  //   two usable slots up, at least one slot always goes to the explicit queue while an explicit build waits.
  // - explicit: the other explicit builds, a head asked for by its commit too among them, the one asked for most
  //   recently first.
  // - default: the other catch-up builds (at most one per repository: a newer head drops the older, queue). One starts
  //   only while no explicit build waits, where its repository runs no default build inside its hold; it may take the
  //   last free slot. Those that can start at t come first, in queue order, then those held back, in queue order.
  // A build that any of these starts is explicit or of its repository's current head, so it is never lost: starting one
  // changes neither usableSlots nor another entry's class or place. The lists joined are the order in which successive
  // free slots at t take the builds, ending with the held-back catch-ups, which no slot takes before their hold ends.
  function plan(t) {
    const slots = usableSlots(t);
    let room =
      slots >= 2
        ? slots - 1 - [...builds.values()].filter((b) => b.default && !lost(b, t)).length
        : Number.POSITIVE_INFINITY;
    const first = [];
    for (const prep of queue)
      if (room > 0 && defaultAsked(prep, slots) && canStartDefault(prep, t)) {
        first.push(prep);
        room--;
      }
    const later = (p) => !first.includes(p);
    const catchUps = queue.filter((p) => !p.explicit && later(p));
    return {
      first,
      explicit: explicitQueue().filter(later),
      default: [
        ...catchUps.filter((p) => canStartDefault(p, t)),
        ...catchUps.filter((p) => !canStartDefault(p, t)),
      ],
    };
  }

  // The next build a free slot goes to at time t, with whether it is a default build: the first that plan lists, if it
  // can start.
  function nextBuild(t) {
    const next = plan(t);
    if (next.first.length) return { prep: next.first[0], asDefault: true };
    if (next.explicit.length) return { prep: next.explicit[0], asDefault: false };
    const catchUp = next.default[0];
    return catchUp && canStartDefault(catchUp, t) ? { prep: catchUp, asDefault: true } : null;
  }

  // Before every pump: a queued explicit build that no request asked for in the last explicitAskTtlMs (0: never),
  // counted from its last ask or, if later, the time it reached the queue, leaves the queue; a new ask prepares and
  // queues it again. The default branch's catch-up builds stay. So a free slot (a build that ended, failed or was never
  // created) never starts an expired build, and a preparation that outlasted the TTL (a slow fetch, or a bucket base
  // refused after its download) still gets its turn.
  // The default branch's current head stays while a default-ref request asked for it, also when it was asked for by its
  // commit too: its default demand keeps it, as it keeps a catch-up build.
  function dropUnasked(t) {
    if (!settings.explicitAskTtlMs) return;
    const oldest = t - settings.explicitAskTtlMs;
    const defaultHead = (p) =>
      p.preparingDefault && currentDefault(p.info.repositoryId) === p.commit;
    for (const prep of [...queue])
      if (prep.explicit && !defaultHead(prep) && Math.max(prep.askedAt, prep.queuedAt) < oldest)
        drop(prep, "unasked");
  }

  function pump() {
    dropUnasked(now());
    while (queue.length && activeBuilds() < settings.maxBuilds) {
      const next = nextBuild(now());
      if (!next) return;
      queue.splice(queue.indexOf(next.prep), 1);
      startBuild(next.prep, next.asDefault).catch((error) =>
        fail(next.prep, error?.reason ?? "job-create-failed", error)
      );
    }
  }

  // A build holds its slot from here in state "creating"; it becomes "job" (polled by watchJobs, and answered on the
  // build endpoints) only once the API created its Job, so a poll while the create is pending fails nothing. First the
  // build makes its checkout (its preparation's state is "checkout" meanwhile): a queued build holds none, so the queue
  // costs the data volume nothing (a legion checkout is 64,773 files). A failed checkout fails this build alone, and
  // fail gives its slot to the next queued build. The checkout exists before the Job, whose pod fetches it, and before
  // the build's record, which names it. The build is bound to the UID of the Job that the create returned: only pods
  // that this Job controls may use its endpoints. With buildTokenSource "secret" the token is in a Secret created after
  // the Job and owned by it. Once the Job (and its Secret) exist, the build's record goes into running-builds.json, so a
  // restart takes the Job back.
  async function startBuild(prep, asDefault = false) {
    const { info, commit } = prep;
    const id = info.repositoryId;
    const name = jobName(id, commit, settings.instance);
    const token = crypto.randomBytes(32).toString("base64url");
    const build = {
      name,
      prep,
      tokenHash: tokenHash(token),
      state: "creating",
      startedAt: now(),
      default: asDefault,
    };
    builds.set(name, build);
    prep.state = "checkout";
    prep.job = name;
    if (!settings.jobImage) throw new Error("CODEGRAPH_QUERY_IMAGE is not set");
    try {
      await checkout(prep);
    } catch (error) {
      throw Object.assign(error instanceof Error ? error : new Error("checkout"), {
        reason: "checkout-failed",
      });
    }
    prep.state = "creating";
    // A new name for each attempt, so a Secret of an earlier Job that the garbage collector has not deleted yet is
    // never in the way.
    const secret =
      settings.buildTokenSource === "env"
        ? undefined
        : `${name}-${crypto.randomBytes(4).toString("hex")}`;
    const manifest = jobManifest({
      name,
      namespace: settings.namespace,
      image: settings.jobImage,
      repositoryId: id,
      commit,
      buildUrl: `${selfUrl}/internal/v1/builds/${name}`,
      buildToken: secret ? undefined : token,
      tokenSecret: secret,
      codeConfigMap: settings.codeConfigMap || undefined,
      entry: settings.entry,
      codeSha256: settings.codeSha256 || undefined,
      storageClass: settings.storageClass,
      podSpec: settings.jobPodSpec,
      instance: settings.instance,
      serviceAccount: settings.buildServiceAccount || "default",
    });
    // The full build's time runs from the Job's create request (handleUpload); the checkout before it is not part of
    // it, or a slow checkout would widen the default branch's ancestor bound (twice the longest build).
    build.jobAt = now();
    let created = await kube.createJob(manifest);
    if (created.state === "exists") {
      // A Job of an earlier attempt or process: its build token is not this one, so it is replaced.
      await kube.deleteJob(name);
      for (let i = 0; i < 120 && (await kube.getJob(name)); i++) await sleep(1000);
      build.jobAt = now();
      created = await kube.createJob(manifest);
      if (created.state !== "created")
        throw new Error("an earlier Job of this commit is still there");
    }
    if (builds.get(name) !== build) return; // failed meanwhile: its Job is polled no more
    build.uid = created.uid;
    build.state = "job";
    prep.state = "job";
    log({ event: "build", repositoryId: id, commit, job: name, state: "job-created" });
    if (secret) await createTokenSecret({ secret, name, uid: created.uid, token, id, commit });
    if (builds.get(name) !== build) return; // failed while its Secret was created
    build.recorded = true;
    saveRunning();
  }

  async function createTokenSecret({ secret, name, uid, token, id, commit }) {
    try {
      await kube.createSecret(
        secretManifest({
          name: secret,
          namespace: settings.namespace,
          job: name,
          jobUid: uid,
          token,
          repositoryId: id,
          commit,
          instance: settings.instance,
        })
      );
    } catch (error) {
      // Without its Secret the Job's pod never starts: the Job goes, and the build fails.
      await kube.deleteJob(name).catch(() => {});
      throw Object.assign(error instanceof Error ? error : new Error("create Secret"), {
        reason: "secret-create-failed",
      });
    }
  }

  // error: what a build start threw, whose class and HTTP status or error code the row carries (errorFields).
  function fail(prep, reason, error) {
    if (prep.state === "failed" || prep.state === "ready") return;
    prep.state = "failed";
    prep.failures += 1;
    prep.failedAt = now();
    endBuild(prep);
    const at = queue.indexOf(prep);
    if (at >= 0) queue.splice(at, 1);
    if (prep.staging) void store.discard(prep.staging);
    log({
      event: "build",
      repositoryId: prep.info.repositoryId,
      commit: prep.commit,
      state: "failed",
      reason,
      count: prep.failures,
      ...errorFields(error),
    });
    pump();
  }

  function finished(prep, ready) {
    prep.state = "ready";
    if (preps.get(prep.key) === prep) preps.delete(prep.key);
    endBuild(prep);
    const base = ready.base
      ? { objectGeneration: ready.base.objectGeneration, sha256: ready.base.sha256 }
      : {};
    log({
      event: "ready",
      repositoryId: prep.info.repositoryId,
      commit: prep.commit,
      source: ready.source,
      bytes: ready.database.size,
      ms: now() - prep.since,
      ...base,
    });
    pump();
    void evictNow();
  }

  // prep's build leaves the running builds, and its record running-builds.json.
  function endBuild(prep) {
    if (!prep.job) return;
    const build = builds.get(prep.job);
    builds.delete(prep.job);
    if (build?.recorded) saveRunning();
  }

  // The running builds' records, for the next process (adoptJobs): each Job's name and UID, its commit, the engine, the
  // token's SHA-256 and the staged checkout's name, and what the build's state needs back.
  function saveRunning() {
    const records = [...builds.values()]
      .filter((b) => b.recorded)
      .map((b) => ({
        name: b.name,
        uid: b.uid,
        repositoryId: b.prep.info.repositoryId,
        commit: b.prep.commit,
        engineHash: engine.hash,
        tokenHash: b.tokenHash,
        staging: path.basename(b.prep.staging),
        startedAt: b.startedAt,
        jobAt: b.jobAt,
        since: b.prep.since,
        explicit: b.prep.explicit,
        default: b.default,
        failures: b.prep.failures,
      }));
    try {
      store.writeRunning(records);
    } catch {
      log({ event: "build", state: "records-unwritten", count: records.length });
    }
  }

  // Every jobPollMs: each build's Job, then pump (which first drops the explicit builds nobody asks for any more). A Job
  // of the build's name with another UID is not the build's (a build taken back with no list of the Jobs is bound to its
  // record's UID), so the build's own Job is gone.
  async function watchJobs() {
    for (const build of [...builds.values()]) {
      if (build.state !== "job") continue;
      let job;
      try {
        job = await kube.getJob(build.name);
      } catch {
        continue;
      }
      const other = job?.metadata?.uid && build.uid && job.metadata.uid !== build.uid;
      const state = job && !other ? jobState(job) : "gone";
      if (state !== "running" && builds.get(build.name) === build && build.state === "job")
        fail(
          build.prep,
          state === "failed" ? "job-failed" : state === "gone" ? "job-gone" : "no-upload"
        );
    }
    pump();
  }

  // Each tree evicted is logged as it goes. inUse is read live: a query that starts while a removal runs keeps its tree.
  async function evictNow() {
    try {
      await store.evict({
        inUse: { has: (key) => (inUse.get(key) ?? 0) > 0 },
        onEvict: (e) =>
          log({
            event: "evicted",
            repositoryId: e.repositoryId,
            commit: e.commit,
            ...(e.removed === false ? { state: "rm-failed" } : {}),
          }),
        onTrashKept: (count) => log({ event: "evict", state: "trash-kept", count }),
      });
    } catch {
      log({ event: "evict", state: "failed" });
    }
  }

  // Every prefetchMs: the newest usable base of each listed repository, database only, into bases/<id>/<commit>/ with
  // base.json holding the receipt of the entry it matched (fromBucket uses it only while the index still holds an entry
  // of that same receipt). A generation withdrawn by either index, or of a commit the service builds itself, is not
  // fetched; nor is an entry whose commit is no 40-hex commit ID, which could not name a directory of bases/.
  async function prefetch() {
    for (const info of repos.values()) {
      const id = info.repositoryId;
      const key = chainOf(info);
      const skip = (entry) =>
        !/^[0-9a-f]{40}$/.test(entry.commit ?? "") ||
        marks.isWithdrawn(key, entry.generation) ||
        marks.commits(key).has(entry.commit);
      const found = await buckets
        .newestEntry({ repo: info.repo, repositoryId: id, skip })
        .catch(() => null);
      if (!found) continue;
      const { commit } = found.entry;
      const dir = path.join(store.dirs.bases, String(id), commit);
      if (
        store.readReady(id, commit) ||
        readJson(path.join(dir, "base.json"))?.receipt === receiptOf(key, found)
      )
        continue;
      const tmp = fs.mkdtempSync(path.join(store.dirs.tmp, "base-"));
      try {
        await buckets.download({ ...found, repo: info.repo, dest: path.join(tmp, "codegraph.db") });
        if (skip(found.entry)) {
          fs.rmSync(tmp, { recursive: true, force: true });
          continue;
        }
        fs.writeFileSync(
          path.join(tmp, "base.json"),
          JSON.stringify({ receipt: receiptOf(key, found), commit, ...baseOf(found) })
        );
        fs.mkdirSync(path.dirname(dir), { recursive: true });
        fs.rmSync(dir, { recursive: true, force: true });
        fs.renameSync(tmp, dir);
        log({
          event: "prefetch",
          repositoryId: id,
          commit,
          state: "downloaded",
          objectGeneration: found.entry.database.objectGeneration,
          sha256: found.entry.database.sha256,
        });
        const kept = fs
          .readdirSync(path.dirname(dir))
          .map((c) => ({ c, t: fs.statSync(path.join(path.dirname(dir), c)).mtimeMs }))
          .sort((a, b) => b.t - a.t);
        for (const old of kept.slice(2))
          fs.rmSync(path.join(path.dirname(dir), old.c), { recursive: true, force: true });
      } catch (error) {
        fs.rmSync(tmp, { recursive: true, force: true });
        logRefusal("prefetch", id, commit, error);
      }
    }
  }

  // ---- withdrawal marks (c-r20) ----

  const chainOf = (info) => chainKey(info.repo, info.repositoryId, engine.hash);

  // The leftovers of an earlier process are removed in the background, so the server listens at once. A tree an earlier
  // version installed from a bucket base first leaves the link between its generation and its commit in the marks
  // (review finding F04): that version kept the link nowhere else, and a withdrawal of the generation, read now or after
  // the index drops its entry, must still make the commit one the service builds itself. The staged checkouts of the
  // builds recorded by a process of this engine stay for the start (adoptJobs), which may take their Jobs back.
  const servedById = new Map([...repos.values()].map((info) => [info.repositoryId, info]));
  const priorBuilds = store.readRunning().filter(wellFormed);
  const keptStaging = new Set(
    priorBuilds.filter((r) => r.engineHash === engine.hash).map((r) => r.staging)
  );
  void store
    .cleanWork({
      onLegacy: ({ id, commit, ready }) => {
        const info = servedById.get(id);
        if (info) marks.noteSeen(chainOf(info), ready.base.generation, commit);
      },
      keep: keptStaging,
    })
    .then(({ entries, ms }) => log({ event: "startup", state: "cleaned", entries, ms }));

  // A record of running-builds.json with every field of its shape: its Job's name is the one this instance gives its
  // commit, and its staged checkout is a name in staging/ made for that commit.
  function wellFormed(r) {
    try {
      return (
        r.name === jobName(r.repositoryId, r.commit, settings.instance) &&
        typeof r.uid === "string" &&
        r.uid !== "" &&
        typeof r.engineHash === "string" &&
        /^[0-9a-f]{64}$/.test(r.tokenHash) &&
        typeof r.staging === "string" &&
        r.staging.startsWith(`${r.repositoryId}-${r.commit}.`) &&
        !r.staging.includes("/") &&
        [r.startedAt, r.since, r.failures].every(Number.isFinite)
      );
    } catch {
      return false;
    }
  }

  // Every index read of the bucket reader lands here: its marks are merged, each withdrawal this bucket had not shown
  // is logged by generation and field (never the index's content), and trees and copies of withdrawn generations go.
  function onIndex({ repo, repositoryId, bucket, index }) {
    const info = repos.get(repo.toLowerCase());
    if (!info || info.repositoryId !== repositoryId) return;
    const news = marks.record(chainOf(info), bucket, index);
    for (const { generation, field } of news)
      log({ event: "withdrawn", state: "seen", repositoryId, generation, field, bucket });
    if (news.length) applyMarks(info);
  }

  // A tree installed from a withdrawn generation stops answering at once, and a prefetched copy of one is removed. The
  // copy's commit (its directory's name) is recorded first as one the service builds itself: after a restart the index
  // may no longer hold the withdrawn generation's entry, and the copy is then the only record of its commit.
  function applyMarks(info) {
    const key = chainOf(info);
    const id = info.repositoryId;
    const gone = marks.withdrawn(key);
    if (!gone.size) return;
    for (const { commit, ready } of store.listReady(id))
      if (gone.has(ready.base?.generation)) withdrawTree(info, commit, ready);
    const dir = path.join(store.dirs.bases, String(id));
    let copies = [];
    try {
      copies = fs.readdirSync(dir);
    } catch {}
    for (const commit of copies) {
      const generation = readJson(path.join(dir, commit, "base.json"))?.generation;
      if (!gone.has(generation)) continue;
      marks.noteCommit(key, generation, commit);
      fs.rmSync(path.join(dir, commit), { recursive: true, force: true });
      log({ event: "withdrawn", state: "copy-removed", repositoryId: id, commit, generation });
    }
  }

  // Withdraws the tree of the ready record selected (a bucket tree whose generation is withdrawn): its commit becomes
  // one the service builds itself, and the tree is removed only while its ready record is still the selected one, so a
  // tree installed at the same commit since (a service rebuild, say) is kept.
  function withdrawTree(info, commit, ready) {
    const generation = ready.base?.generation;
    const id = info.repositoryId;
    marks.noteCommit(chainOf(info), generation, commit);
    try {
      if (store.withdraw(id, commit, ready.installId))
        log({ event: "withdrawn", state: "tree-removed", repositoryId: id, commit, generation });
      else if (store.readReady(id, commit))
        log({ event: "withdrawn", state: "tree-kept", repositoryId: id, commit, generation });
    } catch {
      log({ event: "withdrawn", state: "remove-failed", repositoryId: id, commit, generation });
    }
  }

  // One read of both buckets' indexes of the repository's chain.
  async function readMarks(info) {
    for (const { bucket, ok } of await buckets.readMarks({
      repo: info.repo,
      repositoryId: info.repositoryId,
    }))
      log({
        event: "marks",
        state: ok ? "read" : "unreadable",
        repositoryId: info.repositoryId,
        bucket,
      });
    applyMarks(info);
  }

  async function readAllMarks() {
    for (const info of repos.values()) await readMarks(info);
  }

  // Whether the tree's base generation is withdrawn, after a read of both indexes when the chain's last read is over an
  // hour old (a failed read is retried after a minute; meanwhile the marks held decide). A built tree has no base.
  async function baseWithdrawn(info, ready) {
    const generation = ready?.base?.generation;
    if (!generation || !buckets) return false;
    const key = chainOf(info);
    if (marks.stale(key, settings.buckets)) await readMarks(info).catch(() => {});
    return marks.isWithdrawn(key, generation);
  }

  // ---- the default branch's bound (spec v45 R35) ----

  // The longest full build of the repository that the service ever recorded (kept apart from the last 100 builds, and
  // across restarts), else the configured initial build time.
  function fullBuildTime(id) {
    const longest = store.longestBuild(id);
    return longest
      ? { ms: longest.ms, source: "recorded" }
      : { ms: settings.initialBuildSeconds * 1000, source: "initial" };
  }

  const boundMs = (id) => 2 * fullBuildTime(id).ms;

  // A request's cutoff for the default branch: the head sightings and the bound as they stand when the request arrives
  // (before its body is read and before its access check), and the request's start time. The request decides its
  // ancestor by this alone, so a build recorded or time passed while its body arrives, while it is authorized, fetches
  // the head and searches the ancestors changes nothing for it.
  function cutoffAt(id, startedAt) {
    return { heads: store.defaultHeads(id), boundMs: boundMs(id), at: startedAt };
  }

  // Whether commit was seen as the default branch's head no more than two full build times before the request started.
  function withinBound(cutoff, commit) {
    const seen = cutoff.heads.find((h) => h.commit === commit);
    return seen !== undefined && cutoff.at - seen.seenAt <= cutoff.boundMs;
  }

  function etaSeconds(prep) {
    const elapsed = (now() - prep.since) / 1000;
    const durations = store
      .listReady(prep.info.repositoryId)
      .map((r) => r.ready.buildMs)
      .filter(Number.isFinite)
      .sort((a, b) => a - b);
    const typical = durations.length
      ? durations[Math.floor(durations.length / 2)] / 1000
      : settings.initialBuildSeconds;
    return Math.max(10, Math.round(typical - elapsed));
  }

  // ---- POST /v1/query ----

  async function handleQuery(req, res) {
    const started = now();
    // Each served repository's default-branch cutoff, fixed at arrival for the whole request (R35): the body, which
    // names the repository, may take a while to arrive. Used only if the ref is the repository's default branch.
    const arrivals = new Map(
      [...repos.values()].map((i) => [i.repositoryId, cutoffAt(i.repositoryId, started)])
    );
    let id; // the repository's ID, once the body names a served repository
    let authMs = 0; // the access check's time, 0 until it has run
    // Every refusal (400, 401, 403, 404, and the access check's 502) is one log row of exactly its status, a reason word,
    // the repository's ID once known, the request's time and the access check's time: never the token, the argv, a
    // path, the ref or the reply's text (c-r18).
    const refuse = (status, reason, reply, headers) => {
      log({ event: "query", status, reason, repositoryId: id, ms: now() - started, authMs });
      return send(res, status, reply, headers);
    };
    const badBody = { state: "error", reason: "the body must be JSON of at most 64 KiB" };
    const raw = await readBody(req, MAX_BODY).catch(() => Buffer.alloc(0));
    // An oversized body: its reply is sent at once, and then the connection ends.
    if (raw === null) return refuse(400, "bad-body", badBody, { Connection: "close" });
    let body;
    try {
      body = JSON.parse(raw.toString("utf8"));
    } catch {
      return refuse(400, "bad-body", badBody);
    }
    const token = bearer(req);
    const info = repos.get(normalizeRepo(body?.repo));
    id = info?.repositoryId;
    if (!token) return refuse(401, "no-credential", { state: "refused", reason: "no credential" });
    if (!info)
      return refuse(404, "not-served", {
        state: "error",
        reason: "the repository is not served here",
      });
    const argv = validateArgv(body.argv);
    if (!argv.ok) return refuse(400, "bad-argv", { state: "error", reason: argv.reason });
    const ref = body.ref ?? "";
    const readStarted = startHeadRead(); // this ref read's place among the default branch's reads (noteDefault)
    const checked = await access.check({ repo: info.repo, token, ref });
    authMs = now() - started;
    if (!checked.ok) {
      const reply = { state: checked.status === 403 ? "refused" : "error", reason: checked.reason };
      return refuse(checked.status, ACCESS_REFUSALS[checked.status] ?? "access-failed", reply);
    }
    const requested = checked.commit;
    // A head that another read overlapping this one saw differently is read again with the caller's token first.
    if (checked.refKind === "default")
      await noteDefault(id, requested, readStarted, async () => {
        const again = await access.check({ repo: info.repo, token, ref: "" });
        return again.ok ? again.commit : null;
      });
    const cutoff = checked.refKind === "default" ? arrivals.get(id) : null;
    const resolveStarted = now();
    let reason; // why the request has no answer yet beyond the head's preparation, for the log
    // A tree whose base generation is withdrawn before or after its run answers nothing: it is removed and the request
    // is resolved again, so each pass removes one tree.
    for (let pass = 0; ; pass++) {
      if (pass >= 8) {
        log({
          event: "query",
          repositoryId: id,
          requestedCommit: requested,
          action: argv.action,
          status: 503,
          refKind: checked.refKind,
          reason,
        });
        return send(res, 503, { state: "busy", retryAfterSeconds: 2 });
      }
      let commit = store.readReady(id, requested) ? requested : null;
      if (!commit) {
        const prepared = await prepare(info, requested, token, checked.refKind);
        if (store.readReady(id, requested)) commit = requested;
        // While its head is prepared, the default branch answers from the newest ready ancestor of its head when that
        // ancestor was seen as its head no more than two full build times before the request (spec v45 R35), by the
        // cutoff taken when the request read the head. Another branch's head, a pull request head and a commit answer
        // only at the head.
        else if (checked.refKind === "default" && (prepared.ok || prepared.status === 500)) {
          commit = await trees.newestReadyAncestor(
            id,
            requested,
            store.listReady(id).map((r) => r.commit)
          );
          // Eviction may remove it during or after the search: the check after the marks read below sees that.
          if (commit && cutoff && !withinBound(cutoff, commit)) {
            commit = null;
            reason ??= "ancestor-outside-bound";
          }
        }
        if (!commit && !prepared.ok) {
          const reply = { state: "error", reason: prepared.reason };
          // The commit's fetch refused (403) or found no such commit (404): a refusal.
          if (prepared.status < 500)
            return refuse(prepared.status, PREPARE_REFUSALS[prepared.status] ?? "no-fetch", reply);
          log({
            event: "query",
            repositoryId: id,
            requestedCommit: requested,
            action: argv.action,
            status: prepared.status,
            refKind: checked.refKind,
            reason: reason ?? PREPARE_REFUSALS[prepared.status],
            ms: now() - started,
          });
          return send(res, prepared.status, reply);
        }
        if (!commit) {
          const prep = preps.get(`${id}/${requested}`);
          if (prep && checked.refKind === "default" && !prep.toldPreparing) {
            prep.toldPreparing = true;
            if (prep.state === "queued") pump();
          }
          log({
            event: "query",
            repositoryId: id,
            requestedCommit: requested,
            action: argv.action,
            status: 202,
            refKind: checked.refKind,
            reason,
          });
          return send(res, 202, {
            state: "preparing",
            repo: info.repo,
            ref,
            requestedCommit: requested,
            since: new Date(prep?.since ?? now()).toISOString(),
            etaSeconds: prep ? etaSeconds(prep) : settings.initialBuildSeconds,
          });
        }
      }
      const ready = store.readReady(id, commit);
      // The ready record selected: only that install of the commit answers, under its own provenance, and only it is
      // withdrawn (its install identity, installId, tells it from another install at the same commit).
      if (!ready) continue; // removed since it was chosen: resolve again
      if (await baseWithdrawn(info, ready)) {
        withdrawTree(info, commit, ready);
        reason = "base-withdrawn";
        continue;
      }
      // The marks read may have waited: eviction may have removed the tree meanwhile, and another preparation may have
      // installed another tree at the same commit. Either way the request resolves again. From here to the in-use mark
      // below nothing waits.
      const current = store.readReady(id, commit);
      if (!current || current.installId !== ready.installId) continue;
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
        result = await runCodegraph({
          cli: settings.cli,
          argv: argv.argv,
          tree: store.checkoutPath(id, commit, info.name),
          tmpRoot: store.dirs.tmp,
        });
      } finally {
        running--;
        inUse.set(key, inUse.get(key) - 1);
        if (inUse.get(key) <= 0) inUse.delete(key);
      }
      const line = {
        event: "query",
        repositoryId: id,
        commit,
        requestedCommit: requested,
        action: argv.action,
        refKind: checked.refKind,
        ms: result.ms,
      };
      if (result.timedOut) {
        log({ ...line, status: 504 });
        return send(res, 504, { state: "error", reason: "the query ran longer than 60 s" });
      }
      if (result.overCap) {
        log({ ...line, status: 500, reason: "over-cap" });
        return send(res, 500, {
          state: "error",
          reason: "the answer's stdout is over 8 MiB or its stderr over 1 MiB",
        });
      }
      if (result.exitCode === null) {
        log({ ...line, status: 500, reason: "cli-failed" });
        return send(res, 500, { state: "error", reason: "CodeGraph did not run" });
      }
      // Checked again before the answer leaves: its generation may have been withdrawn while it ran.
      if (await baseWithdrawn(info, ready)) {
        withdrawTree(info, commit, ready);
        reason = "base-withdrawn";
        continue;
      }
      log({
        ...line,
        status: 200,
        exitCode: result.exitCode,
        bytes: result.stdout.length,
        source: ready.source,
      });
      return send(res, 200, {
        state: "answered",
        repo: info.repo,
        repositoryId: id,
        ref,
        commit,
        requestedCommit: requested,
        engine: engine.engine.cli,
        source: ready.source ?? "build",
        exitCode: result.exitCode,
        stdout: result.stdout.toString("utf8"),
        stderr: result.stderr.toString("utf8"),
        timings: { authMs, resolveMs, runMs: result.ms, totalMs: now() - started },
      });
    }
  }

  // Each ref read of the default branch records its head with the time (R35's bound); a new head replaces the queued
  // catch-up build of the one before. Ref reads, by queries and polls alike, take a number as they start and another
  // as their reply arrives (headReadSeq). A read that started after the last read that saw the recorded head ended saw
  // a later state of the branch, so its head is recorded. A read that overlapped that one and saw another head cannot
  // tell which head is newer (either request may have reached GitHub first): it records nothing, and a new read
  // (reread, which resolves the head or null), started after both ended, decides; at most twice. So a slow read can
  // neither bring an older head back and drop the queued build of the head a later read saw, nor be ignored when it was
  // the read that saw the newer head.
  let headReadSeq = 0;
  const headSeenUntil = new Map(); // repository ID -> the number taken as the last read that saw the recorded head ended
  const startHeadRead = () => ++headReadSeq;
  async function noteDefault(id, commit, started, reread, tries = 2) {
    const ended = ++headReadSeq;
    const recorded = currentDefault(id);
    const seenUntil = headSeenUntil.get(id) ?? 0;
    if (recorded && commit !== recorded && started < seenUntil) {
      if (tries === 0) return;
      const again = startHeadRead();
      const confirmed = await reread().catch(() => null);
      if (confirmed) await noteDefault(id, confirmed, again, reread, tries - 1);
      return;
    }
    headSeenUntil.set(id, commit === recorded ? Math.max(seenUntil, ended) : ended);
    if (!store.noteDefaultHead(id, commit)) return;
    log({ event: "default-head", state: "seen", repositoryId: id, commit });
    dropSuperseded(id);
  }

  // D7 for public repositories: every headPollMs, the default ref of each served repository listed as public is read
  // with the access check's ls-refs request and no credential, and the head seen is recorded as a query's read records
  // it, so head sightings are exact to a poll period when no one asks. A poll's state (ok, refused, failed) is logged
  // when it changes, with no token and no ref text; a failed poll only waits for the next.
  const pollStates = new Map(); // repository ID -> the state of its last poll
  async function pollHeads() {
    for (const repo of settings.publicRepos ?? []) {
      const info = repos.get(repo.toLowerCase());
      if (!info) continue;
      const readStarted = startHeadRead();
      const { status: state, commit } = await access.defaultHead(info.repo);
      if (pollStates.get(info.repositoryId) !== state) {
        pollStates.set(info.repositoryId, state);
        log({ event: "head-poll", state, repositoryId: info.repositoryId });
      }
      if (state === "ok")
        await noteDefault(info.repositoryId, commit, readStarted, async () => {
          const again = await access.defaultHead(info.repo);
          return again.status === "ok" ? again.commit : null;
        });
    }
  }

  // ---- internal build endpoints (the Job's only contact) ----

  // A build endpoint answers only the build's pod: the per-build token AND a request from the IP of a Running pod whose
  // controller is the build's Job, by the UID its create returned, read through the Kubernetes API. Anything else is
  // 403 (the same reply for either failure).
  async function buildFor(req, res, name) {
    const build = builds.get(name);
    if (!build) {
      req.resume();
      send(res, 404, { state: "error", reason: "no such build" });
      return null;
    }
    const refuse = (reason) => {
      log({
        event: "build",
        repositoryId: build.prep.info.repositoryId,
        commit: build.prep.commit,
        job: name,
        state: "refused",
        reason,
      });
      req.resume();
      send(res, 403, REFUSED_BUILD);
      return null;
    };
    const busy = (state, reason) => {
      log({
        event: "build",
        repositoryId: build.prep.info.repositoryId,
        commit: build.prep.commit,
        job: name,
        state,
      });
      req.resume();
      send(res, 503, { state: "busy", reason, retryAfterSeconds: 5 });
      return null;
    };
    const token = bearer(req);
    const given = Buffer.from(token ? tokenHash(token) : "", "utf8");
    const want = Buffer.from(build.tokenHash, "utf8");
    if (given.length !== want.length || !crypto.timingSafeEqual(given, want))
      return refuse("wrong-token");
    // The create request has not answered yet: the build Job retries a 5xx answer.
    if (build.state === "creating") return busy("creating", "the build's Job is not created yet");
    let ips;
    try {
      ips = await kube.jobPodIPs(name, build.uid);
    } catch {
      return busy("pods-unread", "the build's pod cannot be checked now");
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
    if (build.state !== "job")
      return send(res, 409, { state: "error", reason: "this build does not wait for a database" });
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
      await pipeline(
        req,
        zlib.createZstdDecompress(),
        count,
        fs.createWriteStream(part, { mode: 0o600 })
      );
    } catch {
      fs.rmSync(part, { force: true });
      build.state = "job";
      return send(res, 400, { state: "refused", reason: "the upload is not a whole zstd stream" });
    }
    const sha256 = hash.digest("hex");
    if (sha256 !== rawSha || size !== rawSize) {
      fs.rmSync(part, { force: true });
      build.state = "job";
      log({
        event: "build",
        repositoryId: id,
        commit: prep.commit,
        job: build.name,
        state: "upload-refused",
        reason: "digest-mismatch",
      });
      return send(res, 422, {
        state: "refused",
        reason: "the raw SHA-256 or size differs from the upload's headers",
      });
    }
    build.state = "installing";
    // The full build: from the Job's creation to its verified upload. A build taken back from a record with no Job time
    // (jobAt) has none: an earlier revision timed the build from its slot, before the checkout, so it records no time.
    const buildMs = Number.isFinite(build.jobAt) ? now() - build.jobAt : null;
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
        info: { buildMs, job: build.name },
      });
    } catch {
      fail(prep, "install-failed");
      return send(res, 500, { state: "error", reason: "the database could not be installed" });
    }
    store.noteBuild(id, { commit: prep.commit, ms: buildMs });
    log({
      event: "build",
      repositoryId: id,
      commit: prep.commit,
      job: build.name,
      state: "built",
      ms: buildMs,
    });
    finished(prep, ready);
    send(res, 200, { state: "installed", commit: prep.commit });
  }

  const iso = (ms) => new Date(ms).toISOString();

  // The code the server runs, read once at start: CODEGRAPH_QUERY_CODE_COMMIT and CODEGRAPH_QUERY_CODE_TREE, else the
  // code ConfigMap's code.commit and code.tree where it is mounted (codeArchiveDir), else "" (a Deployment that runs the
  // worker image's code has no ConfigMap).
  const codeFile = (name) => {
    try {
      return fs.readFileSync(path.join(settings.codeArchiveDir, name), "utf8").trim();
    } catch {
      return "";
    }
  };
  const code = {
    commit: settings.codeCommit || codeFile("code.commit"),
    tree: settings.codeTree || codeFile("code.tree"),
  };

  // What decides the default branch's answer: when each commit was seen as its head, the full builds recorded, and the
  // bound in use (two full build times; the configured initial build time until a build is recorded).
  function defaultBranchStatus(id) {
    const longest = fullBuildTime(id);
    return {
      heads: store
        .defaultHeads(id)
        .map((h) => ({ commit: h.commit, firstSeenAt: iso(h.firstSeenAt), seenAt: iso(h.seenAt) })),
      fullBuilds: store.fullBuilds(id).map((b) => ({ commit: b.commit, ms: b.ms, at: iso(b.at) })),
      longestFullBuildMs: longest.ms,
      longestFullBuildSource: longest.source,
      boundMs: 2 * longest.ms,
    };
  }

  // The withdrawal marks held for the chain: the withdrawn generations, the commits the service builds itself, and the
  // last successful read of each bucket's index.
  function marksStatus(info) {
    const key = chainOf(info);
    return {
      withdrawn: [...marks.withdrawn(key)].sort(),
      buildOnly: [...marks.commits(key)].sort(),
      readAt: Object.fromEntries(
        Object.entries(marks.readAt(key)).map(([bucket, ms]) => [bucket, iso(ms)])
      ),
    };
  }

  // What /v1/status tells anyone: the service's state, its engine and the code it runs; nothing of any repository.
  function publicStatus() {
    return { state: "ok", engine: engine.engine.cli, engineHash: engine.hash, code: { ...code } };
  }

  // The repositories whose IDs are in ids: each one's ready trees and default branch, and the preparations and queued
  // builds of those repositories alone.
  function repositoriesStatus(ids) {
    const mine = (p) => ids.has(p.info.repositoryId);
    const queued = queue.filter(mine);
    const order = plan(now()); // one clock reading: each queued build in exactly one list
    const queueEntry = (p) => ({
      repositoryId: p.info.repositoryId,
      commit: p.commit,
      since: iso(p.since),
    });
    return {
      repositories: [...repos.values()]
        .filter((info) => ids.has(info.repositoryId))
        .map((info) => {
          const ready = store.listReady(info.repositoryId);
          return {
            repo: info.repo,
            repositoryId: info.repositoryId,
            ready: ready.length,
            commits: ready.map((r) => r.commit),
            defaultBranchCommit: store.protectedCommit(
              info.repositoryId,
              ready.map((r) => r.commit)
            ),
            trees: ready.map(({ commit, ready: r }) => ({
              commit,
              source: r.source,
              database: r.database,
              readyAt: r.readyAt,
              ...(r.base ? { base: r.base } : {}),
            })),
            defaultBranch: defaultBranchStatus(info.repositoryId),
            ...(buckets ? { marks: marksStatus(info) } : {}),
          };
        }),
      preparing: [...preps.values()]
        .filter((p) => p.state !== "failed" && mine(p))
        .map((p) => ({
          repositoryId: p.info.repositoryId,
          commit: p.commit,
          state: p.state,
          since: new Date(p.since).toISOString(),
        })),
      builds: {
        running: [...builds.values()].filter((b) => mine(b.prep)).length,
        max: settings.maxBuilds,
        queued: queued.length,
        // The queues joined are the order in which successive free slots take the queued builds now (plan):
        // defaultFirst (the default branch's head that a default request asked for, asked for explicitly too or not,
        // where a default build can start, while the default builds whose slot is not lost hold fewer than the usable
        // slots − 1), then explicit (the one asked for most recently, lastAskedAt, first), then default (the other catch-up
        // builds, each while no explicit build waits: those that can start now first, then those held back).
        queues: {
          defaultFirst: order.first.filter(mine).map(queueEntry),
          explicit: order.explicit
            .filter(mine)
            .map((p) => ({ ...queueEntry(p), lastAskedAt: iso(p.askedAt) })),
          default: order.default.filter(mine).map(queueEntry),
        },
      },
    };
  }

  // The whole status, for the service's own process (tests read it); GET /v1/status filters it (handleStatus).
  function status() {
    const all = new Set([...repos.values()].map((info) => info.repositoryId));
    return {
      ...publicStatus(),
      ...repositoriesStatus(all),
      queries: { running, max: settings.maxQueries },
    };
  }

  // GET /v1/status (R18): with no Bearer token, publicStatus alone. With one, also each listed repository that token may
  // clone, decided by the access check's ls-refs and its per-token decisions (300 s), and only those repositories'
  // preparations and queued builds; a token that may clone none of them gets an empty repository list. When GitHub did
  // not answer the check of a repository that the token holds no decision for, the reply is /v1/query's for that case
  // (502, reason word access-unchecked), with one log row: an empty or shorter list would say the token may not clone
  // it, and a row that names the repository would name it to a token that may not.
  async function handleStatus(req, res) {
    const started = now();
    const token = bearer(req);
    if (!token) return send(res, 200, publicStatus());
    const infos = [...repos.values()];
    const decided = await Promise.all(
      infos.map((info) => access.canClone({ repo: info.repo, token }))
    );
    if (decided.includes("unchecked")) {
      log({ event: "status", status: 502, reason: ACCESS_REFUSALS[502], ms: now() - started });
      return send(res, 502, { state: "error", reason: ACCESS_UNCHECKED });
    }
    const ids = new Set(
      infos.filter((_, i) => decided[i] === "allowed").map((info) => info.repositoryId)
    );
    if (!ids.size) return send(res, 200, { ...publicStatus(), repositories: [] });
    return send(res, 200, { ...publicStatus(), ...repositoriesStatus(ids) });
  }

  async function handle(req, res) {
    const url = new URL(req.url, "http://localhost");
    try {
      if (req.method === "GET" && url.pathname === "/healthz")
        return send(res, 200, { state: "ok" });
      if (req.method === "GET" && url.pathname === "/v1/status")
        return await handleStatus(req, res);
      if (req.method === "POST" && url.pathname === "/v1/query") return await handleQuery(req, res);
      const m = url.pathname.match(
        /^\/internal\/v1\/builds\/([a-z0-9-]{1,63})(\/checkout\.tar|\/database)?$/
      );
      if (m) {
        const build = await buildFor(req, res, m[1]);
        if (!build) return;
        if (req.method === "GET" && !m[2])
          return send(res, 200, {
            repositoryId: build.prep.info.repositoryId,
            commit: build.prep.commit,
            name: build.prep.info.name,
          });
        if (req.method === "GET" && m[2] === "/checkout.tar") return handleCheckout(res, build);
        if (req.method === "PUT" && m[2] === "/database")
          return await handleUpload(req, res, build);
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

  // Jobs of an earlier process of this instance (another instance's Jobs in the namespace are not this one's). A running
  // Job is taken back (takeBack) when running-builds.json holds its record, of this engine, with the Job's UID, for a
  // served repository whose commit is not ready, and the record's staged checkout is there; its pod keeps its token and
  // uploads as usual. Any other running Job is deleted, with a startup row naming it and why. Then the kept checkouts of
  // records not taken back go, and the file holds the builds taken back. All before the server listens, so the pod of a
  // build taken back never finds its build unknown. When the Jobs cannot be listed, no Job is deleted, and each record
  // that passes every check but the Job's UID is taken back unconfirmed, with its checkout and its record: the Job poll
  // (watchJobs) then confirms its Job, of the record's UID, or fails the build. A failed list thus erases no record, and
  // the next start with a working list still takes back the Jobs that run.
  async function adoptJobs() {
    const byName = new Map(priorBuilds.map((r) => [r.name, r]));
    let jobs = null;
    try {
      jobs = await kube.listJobs(jobSelector(settings.instance));
    } catch {
      log({ event: "startup", state: "jobs-unlisted" });
      for (const record of byName.values())
        if (!refusal(record, null)) takeBack(record, { listed: false });
    }
    for (const job of jobs ?? []) {
      if (jobState(job) !== "running") continue;
      const name = job.metadata?.name;
      const record = byName.get(name);
      const reason = refusal(record, job);
      if (!reason) {
        takeBack(record);
        continue;
      }
      const about = record ? { repositoryId: record.repositoryId, commit: record.commit } : {};
      try {
        await kube.deleteJob(name);
        log({ event: "startup", state: "job-deleted", job: name, reason, ...about });
      } catch {
        log({ event: "startup", state: "job-undeleted", job: name, reason, ...about });
      }
    }
    for (const r of priorBuilds)
      if (keptStaging.has(r.staging) && !builds.has(r.name))
        void store.discard(path.join(store.dirs.staging, r.staging));
    saveRunning();
  }

  // Why a running Job of an earlier process is not taken back, or null. job null: the Jobs could not be listed, and the
  // UID is left to the Job poll.
  function refusal(record, job) {
    if (!record) return "no-record";
    if (record.engineHash !== engine.hash) return "other-engine";
    if (job && record.uid !== job.metadata?.uid) return "other-uid";
    const info = servedById.get(record.repositoryId);
    if (!info) return "not-served";
    if (store.readReady(record.repositoryId, record.commit)) return "ready";
    if (!fs.existsSync(path.join(store.dirs.staging, record.staging, info.name)))
      return "no-checkout";
    return null;
  }

  // The build of a Job taken back, as startBuild left it: in state "job", bound to the Job's UID and the token's SHA-256,
  // timed from the Job's creation, with its staged checkout. An upload the restart cut left its part, which goes; the pod
  // sends the database again. listed false: taken back with no list of the Jobs, so its Job is not yet seen (the row
  // says listed: false).
  function takeBack(record, { listed = true } = {}) {
    const { repositoryId: id, commit, name } = record;
    const staging = path.join(store.dirs.staging, record.staging);
    for (const part of fs.readdirSync(staging))
      if (/^upload-[0-9a-f]+\.db$/.test(part)) fs.rmSync(path.join(staging, part), { force: true });
    const prep = {
      key: `${id}/${commit}`,
      info: servedById.get(id),
      commit,
      since: record.since,
      askedAt: now(),
      state: "job",
      failures: record.failures,
      explicit: record.explicit === true,
      staging,
      job: name,
      fetched: Promise.resolve({ ok: true }),
    };
    preps.set(prep.key, prep);
    builds.set(name, {
      name,
      prep,
      tokenHash: record.tokenHash,
      state: "job",
      startedAt: record.startedAt,
      jobAt: Number.isFinite(record.jobAt) ? record.jobAt : null,
      default: record.default === true,
      uid: record.uid,
      recorded: true,
    });
    log({
      event: "build",
      repositoryId: id,
      commit,
      job: name,
      state: "adopted",
      ...(listed ? {} : { listed: false }),
    });
  }

  async function start() {
    await adoptJobs();
    server = http.createServer((req, res) => {
      void handle(req, res);
    });
    await new Promise((resolve, reject) => {
      server.once("error", reject);
      server.listen(settings.port, settings.host, resolve);
    });
    const { port } = server.address();
    if (!selfUrl) selfUrl = `http://127.0.0.1:${port}`;
    every(settings.jobPollMs, watchJobs);
    every(settings.evictMs, evictNow);
    every(settings.headPollMs, pollHeads);
    if (buckets) {
      // Marks held from before a restart apply at once; both indexes are read now and every marksMs (c-r20).
      for (const info of repos.values()) applyMarks(info);
      void every(settings.marksMs, readAllMarks)?.();
      void every(settings.prefetchMs, prefetch)?.();
    }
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
