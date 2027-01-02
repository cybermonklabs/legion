// The leftovers of an earlier process are removed while the service runs, and that removal must not hold back the
// service's own work (F12, LiveDeploy5 at 12:55Z on 2027-01-02): 108 leftovers, about 800k files, were removed with
// fs.rm, whose operations filled libuv's thread pool for 195 s; DNS lookups took 4.6-7.4 s in that time, two build Jobs
// failed to be created, and /v1/status with a token listed no repository. The fakes here are reached as "localhost",
// and each answer closes its connection, so every call resolves the name on that thread pool as a cluster call does.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import dns from "node:dns";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { createKube } from "../src/kube.mjs";
import { createService } from "../src/server.mjs";
import { call, ENTRY, NODE, STOCK_ROOT, tmpdir } from "./helpers.mjs";
import { LEGION, waitFor } from "./quick-service.mjs";

const BOUND_MS = 200;

// Leftovers as a process that ended leaves them: checkouts in staging/ (entries × dirs × files empty files) and one
// entry of trash/ whose removal the process did not finish. Returns the number of entries.
function plantLeftovers(dataRoot, { entries = 24, dirs = 10, files = 400 } = {}) {
  const at = (...parts) => path.join(dataRoot, ...parts);
  for (let e = 0; e < entries; e++) {
    const top =
      e === 0 ? at("trash", "1146927990-old.0a1b") : at("staging", `1146927990-c${e}.x${e}`);
    for (let d = 0; d < dirs; d++) {
      const dir = path.join(top, "legion", `d${d}`);
      fs.mkdirSync(dir, { recursive: true });
      for (let f = 0; f < files; f++) fs.closeSync(fs.openSync(path.join(dir, `f${f}`), "w"));
    }
  }
  return entries;
}

// The Kubernetes API's Job list and GitHub's ls-refs (any token may clone), each answer on a connection it closes.
async function fakeApis() {
  const pkt = (line) => `${(Buffer.byteLength(line) + 4).toString(16).padStart(4, "0")}${line}`;
  const server = http.createServer((req, res) => {
    req.resume();
    req.on("end", () => {
      res.setHeader("Connection", "close");
      if (
        req.method === "GET" &&
        req.url.startsWith("/apis/batch/v1/namespaces/engineering/jobs?")
      ) {
        res.setHeader("Content-Type", "application/json");
        return res.end('{"items":[]}');
      }
      if (req.method === "POST" && req.url.endsWith(".git/git-upload-pack")) {
        res.setHeader("Content-Type", "application/x-git-upload-pack-result");
        return res.end(`${pkt(`${"a".repeat(40)} HEAD symref-target:refs/heads/main\n`)}0000`);
      }
      res.statusCode = 404;
      res.end();
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const base = `http://localhost:${server.address().port}`;
  // The first fetch in a process costs about 200 ms of its own; it is spent here, before any measure.
  await (await fetch(`${base}/x/y.git/git-upload-pack`, { method: "POST" })).arrayBuffer();
  return { base, close: () => new Promise((resolve) => server.close(resolve)) };
}

function serviceSettings(dataRoot, extra = {}) {
  return {
    ...loadSettings({}),
    host: "127.0.0.1",
    port: 0,
    dataRoot,
    engineRoot: STOCK_ROOT,
    buckets: [],
    k8sAuth: "none",
    jobPollMs: 0,
    headPollMs: 0,
    ...extra,
  };
}

async function timed(fn) {
  const started = performance.now();
  await fn();
  return performance.now() - started;
}

// Starts each probe every 50 ms while busy() holds, none waiting for an earlier one, so a slow answer hides no later
// sample; resolves { name: [{ ms, ok }] } once every probe answered. A probe is ok unless it throws or returns false.
async function sampleWhile(busy, probes) {
  const samples = Object.fromEntries(Object.keys(probes).map((name) => [name, []]));
  const pending = [];
  for (let i = 0; busy(); i++) {
    for (const [name, probe] of Object.entries(probes)) {
      const started = performance.now();
      pending.push(
        Promise.resolve()
          .then(() => probe(i))
          .then(
            (result) => result !== false,
            () => false
          )
          .then((ok) => samples[name].push({ ms: performance.now() - started, ok }))
      );
    }
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  await Promise.all(pending);
  return samples;
}

function summary(samples) {
  const sorted = samples.map((s) => s.ms).sort((a, b) => a - b);
  return `n=${sorted.length} p50=${sorted[sorted.length >> 1]?.toFixed(1)} max=${sorted.at(-1)?.toFixed(1)} ms`;
}

const trashOf = (dataRoot) => fs.readdirSync(path.join(dataRoot, "trash"));
const cleanedLine = (logs) => logs.find((l) => l.event === "startup" && l.state === "cleaned");

test("while the leftovers are removed, each DNS lookup answers within 200 ms, and Kubernetes calls and /v1/status with a token (listing the repositories) within 200 ms at the median", async (t) => {
  const dataRoot = tmpdir("cgq-data.");
  const entries = plantLeftovers(dataRoot);
  const apis = await fakeApis();
  t.after(apis.close);
  const logs = [];
  const service = createService(
    serviceSettings(dataRoot, { k8sApi: apis.base, gitBase: apis.base }),
    { log: (line) => logs.push(JSON.parse(line)) }
  );
  t.after(service.stop);
  // start() lists the earlier process's build Jobs at the Kubernetes API before it listens.
  let port;
  const startMs = await timed(async () => {
    port = await service.start();
  });
  const kube = createKube({ api: apis.base, auth: "none" });
  const until = Date.now() + 30_000;
  const samples = await sampleWhile(() => trashOf(dataRoot).length > 0 && Date.now() < until, {
    lookup: () => dns.promises.lookup("localhost"),
    kube: () => kube.listJobs(),
    // A new token each time: the access check's decision for a token is kept for 300 s; only a check reads GitHub.
    status: async (i) => {
      const res = await call(`http://127.0.0.1:${port}/v1/status`, {
        headers: { Authorization: `Bearer ghs_trash_status_${i}` },
      });
      const repos = JSON.parse(res.body.toString("utf8")).repositories ?? [];
      return res.status === 200 && repos.some((r) => r.repo === LEGION);
    },
  });
  const report = `start ${startMs.toFixed(1)} ms; lookups ${summary(samples.lookup)}; Kubernetes calls ${summary(samples.kube)}; status ${summary(samples.status)}`;
  t.diagnostic(report);
  // Each lookup is one operation on the thread pool: its bound holds for every sample. A Kubernetes call or a status
  // read is HTTP round trips in this loaded process (the full suite ran one to 509 ms with the pool idle), so their
  // bound holds for the median; on the parent the status median was 1.0-1.4 s. Every call must succeed.
  const median = (list) => list.map((s) => s.ms).sort((a, b) => a - b)[list.length >> 1];
  assert.deepEqual(
    {
      failed: [samples.lookup, samples.kube, samples.status].map(
        (l) => l.filter((s) => !s.ok).length
      ),
      slowLookups: samples.lookup.filter((s) => s.ms >= BOUND_MS).length,
      slowKubeMedian: median(samples.kube) >= BOUND_MS,
      slowStatusMedian: median(samples.status) >= BOUND_MS,
    },
    { failed: [0, 0, 0], slowLookups: 0, slowKubeMedian: false, slowStatusMedian: false },
    report
  );
  // Measures taken only after the removal ended would show nothing of it.
  assert.ok(samples.lookup.length >= 5, `measured during the removal: ${report}`);
  assert.deepEqual(trashOf(dataRoot), [], "the removal ended");
  const line = await waitFor("the cleaned line", () => cleanedLine(logs), 30_000);
  assert.equal(line.entries, entries, JSON.stringify(line));
  assert.deepEqual(fs.readdirSync(path.join(dataRoot, "staging")), []);
});

test("the trash a crash leaves mid-removal is removed at the next start", async (t) => {
  const dataRoot = tmpdir("cgq-data.");
  plantLeftovers(dataRoot, { entries: 12, files: 200 });
  // The first process: the real entry point, killed with every process of its group (as a container ends) as soon as
  // it listens, while its removal runs.
  const child = spawn(NODE, [ENTRY, "serve"], {
    detached: true,
    env: {
      PATH: process.env.PATH,
      HOME: tmpdir("cgq-home."),
      CODEGRAPH_QUERY_LISTEN: "127.0.0.1:0",
      CODEGRAPH_QUERY_DATA: dataRoot,
      CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT,
      CODEGRAPH_QUERY_BUCKETS: "off",
      CODEGRAPH_QUERY_KUBE_AUTH: "none",
      CODEGRAPH_QUERY_KUBE_API: "http://127.0.0.1:9",
      CODEGRAPH_QUERY_GIT_BASE: "http://127.0.0.1:9",
      CODEGRAPH_QUERY_JOB_POLL_MS: "0",
      CODEGRAPH_QUERY_HEAD_POLL_MS: "0",
    },
    stdio: ["ignore", "pipe", "inherit"],
  });
  const exited = new Promise((resolve) => child.on("close", (_code, signal) => resolve(signal)));
  let out = "";
  child.stdout.on("data", (c) => {
    out += c;
  });
  try {
    await waitFor("the first process listens", () => out.includes('"listening"'), 20_000);
  } finally {
    process.kill(-child.pid, "SIGKILL");
  }
  assert.equal(await exited, "SIGKILL");
  const firstLines = out
    .split("\n")
    .filter(Boolean)
    .map((l) => JSON.parse(l));
  assert.equal(cleanedLine(firstLines), undefined, "the first process did not end its removal");
  const left = trashOf(dataRoot);
  assert.ok(left.length > 0, "the crash left entries in trash");
  assert.deepEqual(fs.readdirSync(path.join(dataRoot, "staging")), []);

  const logs = [];
  const service = createService(serviceSettings(dataRoot), {
    log: (line) => logs.push(JSON.parse(line)),
    kube: { listJobs: async () => [] },
  });
  t.after(service.stop);
  const line = await waitFor("the cleaned line", () => cleanedLine(logs), 30_000);
  assert.equal(line.entries, left.length, JSON.stringify(line));
  assert.deepEqual(trashOf(dataRoot), [], "the next start removed the trash");
});
