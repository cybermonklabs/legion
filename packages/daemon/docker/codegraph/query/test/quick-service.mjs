// A service with fakes for tests of which tree answers: the fake GitHub of helpers.upstream, a fake Kubernetes API
// whose Jobs run nothing until the test uploads their database, and a fake CodeGraph CLI that prints the tree's
// database file, so each answer shows which database answered. The service's clock is Date.now() + clock.offset.
// With gcs, the service reads bases from a fake GCS (bucket-a, then bucket-b) with a fake metadata server's token.
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import { readEngine } from "../src/buckets.mjs";
import { loadSettings } from "../src/config.mjs";
import { jobName } from "../src/kube.mjs";
import { createService } from "../src/server.mjs";
import {
  call,
  fakeGcs,
  fakeGitHub,
  fakeKube,
  fakeMetadata,
  git,
  publishBase,
  STOCK_ROOT,
  tmpdir,
  upstream,
} from "./helpers.mjs";

export const LEGION = "github.com/cybermonklabs/legion";
export const ID = 1146927990;
export const TOKEN = "ghs_quick_token_4b1d";
export const BUCKETS = ["bucket-a", "bucket-b"];
export const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Polls fn every 50 ms until it returns a truthy value, which it returns; throws after timeoutMs.
export async function waitFor(what, fn, timeoutMs = 10_000) {
  const started = Date.now();
  for (;;) {
    const value = fn();
    if (value) return value;
    if (Date.now() - started > timeoutMs) throw new Error(`timed out waiting for ${what}`);
    await sleep(50);
  }
}

// One upstream (helpers.upstream) and its fake GitHub, which every service of a test file can share: git starts slowly
// in pods, and the upstream alone costs seconds. Each test moves main itself (setMain) before it asks.
export async function sharedGitHub() {
  const root = tmpdir("cgq-gh.");
  const up = upstream(root);
  const gh = await fakeGitHub(root, { [TOKEN]: "*" });
  return { up, gh, close: () => gh.close() };
}

// gateGit: the service's git runs through a wrapper that, while gitGate.armed exists, makes each rev-list (the ancestor
// search) write gitGate.waiting and wait for gitGate.go, so a test can act during a request's preparation.
export async function quickService({
  settings: extra = {},
  gcs: withGcs = false,
  shared,
  gateGit = false,
} = {}) {
  const own = shared ? null : await sharedGitHub();
  const { up, gh } = shared ?? own;
  const kube = await fakeKube();
  const tokenFile = path.join(tmpdir("cgq-sa."), "token");
  fs.writeFileSync(tokenFile, "kube-token");
  // The fake CLI: while gate.armed exists it writes gate.waiting and waits for gate.go, so a test can act during a run.
  const gateDir = tmpdir("cgq-gate.");
  const gate = {
    armed: path.join(gateDir, "armed"),
    waiting: path.join(gateDir, "waiting"),
    go: path.join(gateDir, "go"),
  };
  const cli = path.join(gateDir, "codegraph");
  fs.writeFileSync(
    cli,
    `#!/bin/sh\nif [ -e '${gate.armed}' ]; then : > '${gate.waiting}'; while [ ! -e '${gate.go}' ]; do sleep 0.05; done; fi\ncat .codegraph/codegraph.db\n`,
    { mode: 0o755 }
  );
  const gitGate = {
    armed: path.join(gateDir, "git-armed"),
    waiting: path.join(gateDir, "git-waiting"),
    go: path.join(gateDir, "git-go"),
  };
  const gitWrapper = path.join(gateDir, "git");
  if (gateGit)
    fs.writeFileSync(
      gitWrapper,
      `#!/bin/sh\nif [ -e '${gitGate.armed}' ]; then case " $* " in *" rev-list "*) : > '${gitGate.waiting}'; while [ ! -e '${gitGate.go}' ]; do sleep 0.05; done ;; esac; fi\nexec git "$@"\n`,
      { mode: 0o755 }
    );
  const gcs = withGcs ? await fakeGcs({ token: "gcs-token" }) : null;
  const metadata = withGcs ? await fakeMetadata("gcs-token") : null;
  const clock = { offset: 0 };
  const free = { ratio: 1 }; // the store's free share of the volume as the service reads it (eviction below 0.2)
  const logs = [];
  const settings = {
    ...loadSettings({}),
    host: "127.0.0.1",
    port: 0,
    dataRoot: tmpdir("cgq-data."),
    gitBase: gh.base,
    ...(gateGit ? { gitBinary: gitWrapper } : {}),
    engineRoot: STOCK_ROOT,
    cli,
    buckets: withGcs ? BUCKETS : [],
    gcsEndpoint: gcs?.endpoint,
    metadataHost: metadata?.host,
    prefetchMs: 0,
    marksMs: 0,
    jobImage: "registry.example/worker@sha256:test",
    selfUrl: null,
    k8sApi: kube.base,
    k8sAuth: "serviceaccount",
    k8sTokenFile: tokenFile,
    jobPollMs: 100,
    headPollMs: 0, // no anonymous reads of the default ref (head-poll.test.mjs turns them on)
    ...extra,
  };
  const service = createService(settings, {
    log: (line) => logs.push(line),
    freeRatio: () => free.ratio,
    now: () => Date.now() + clock.offset,
  });
  const base = `http://127.0.0.1:${await service.start()}`;
  const engine = readEngine(STOCK_ROOT);

  async function ask(ref, { argv = ["files"] } = {}) {
    const res = await call(`${base}/v1/query`, {
      method: "POST",
      headers: { "Content-Type": "application/json", Authorization: `Bearer ${TOKEN}` },
      body: JSON.stringify({ repo: LEGION, ref, argv }),
    });
    return { status: res.status, body: JSON.parse(res.body.toString("utf8")) };
  }

  async function until(ref, done = (r) => r.status === 200, timeoutMs = 30_000) {
    const started = Date.now();
    for (;;) {
      const r = await ask(ref);
      if (done(r)) return r;
      if (Date.now() - started > timeoutMs)
        throw new Error(`no answer in time: ${JSON.stringify(r)}`);
      await sleep(100);
    }
  }

  // The Job of commit's build, once the service created it.
  async function job(commit, timeoutMs = 20_000) {
    const name = jobName(ID, commit, settings.instance);
    const started = Date.now();
    while (!kube.jobs.has(name)) {
      if (Date.now() - started > timeoutMs) throw new Error(`no Job for ${commit}`);
      await sleep(50);
    }
    return kube.jobs.get(name);
  }

  // What the build pod does at its end: uploads content as commit's sealed database, zstd-compressed, with its token.
  async function upload(commit, content) {
    const env = await kube.podEnv(await job(commit)); // the env as the build's started pod sees it
    const raw = Buffer.from(content);
    const body = zlib.zstdCompressSync(raw);
    const res = await call(`${env.CODEGRAPH_QUERY_BUILD_URL}/database`, {
      method: "PUT",
      headers: {
        Authorization: `Bearer ${env.CODEGRAPH_QUERY_BUILD_TOKEN}`,
        "X-Raw-Sha256": crypto.createHash("sha256").update(raw).digest("hex"),
        "X-Raw-Size": String(raw.length),
        "Content-Length": String(body.length),
      },
      body,
    });
    if (res.status !== 200) throw new Error(`upload of ${commit}: ${res.status} ${res.body}`);
  }

  // A ready tree of commit with content as its database, made as an install does, with no preparation and no build.
  function install(commit, content) {
    const staging = service.store.newStaging(ID, commit);
    fs.mkdirSync(path.join(staging, "legion"));
    const dbFile = path.join(staging, "content.db");
    fs.writeFileSync(dbFile, content);
    service.store.install({
      repositoryId: ID,
      commit,
      name: "legion",
      staging,
      dbFile,
      source: "build",
    });
  }

  const setMain = (commit) => git(up.bare, "update-ref", "refs/heads/main", commit);
  const lines = () => logs.map((l) => JSON.parse(l));
  const repoStatus = () => service.status().repositories.find((r) => r.repositoryId === ID);

  // A base of commit in bucket, whose database file is content; returns its index entry.
  const base_ = (bucket, commit, content, extra = {}) =>
    publishBase(gcs, engine, {
      bucket,
      repo: LEGION,
      repositoryId: ID,
      commit,
      tree: git(up.bare, "rev-parse", `${commit}^{tree}`),
      raw: Buffer.from(content),
      ...extra,
    });
  // Writes bucket's index of the chain: entries and the top-level withdrawn list.
  function writeIndex(bucket, entries, withdrawn = []) {
    const name = `v1/${LEGION}/repositories/${ID}/engines/${engine.hash}/index.json`;
    gcs.put(
      bucket,
      name,
      JSON.stringify({
        engine: { hash: engine.hash, release: engine.engine.cli, settings: {} },
        entries,
        withdrawn,
        retired: [],
      })
    );
  }

  async function stop() {
    await service.stop();
    await kube.close();
    await own?.close();
    await gcs?.close();
    await metadata?.close();
  }

  return {
    up,
    gh,
    kube,
    gcs,
    service,
    settings,
    base,
    clock,
    free,
    logs,
    lines,
    gate,
    gitGate,
    ask,
    until,
    job,
    upload,
    install,
    setMain,
    repoStatus,
    publish: base_,
    writeIndex,
    stop,
  };
}
