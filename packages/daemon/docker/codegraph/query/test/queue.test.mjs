// The build queue while the default branch moves faster than a build: at most one queued build of a repository's
// default branch (its current head; a superseded head that no other ref asked for leaves the queue, a running build
// never does), and a default-branch head whose request was told preparing starts before queued pull request, branch
// and commit builds.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { jobName } from "../src/kube.mjs";
import { createService } from "../src/server.mjs";
import {
  call,
  fakeGitHub,
  fakeKube,
  GIT_ENV,
  STOCK_CLI,
  STOCK_ROOT,
  tmpdir,
  upstream,
} from "./helpers.mjs";

const LEGION = "github.com/cybermonklabs/legion";
const ID = 1146927990;
const TOKEN = "ghs_queue_token";
let up;
let gh;
let kube;
let service;
let base;
const logs = [];
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

before(async () => {
  const root = tmpdir("cgq-gh.");
  up = upstream(root);
  gh = await fakeGitHub(root, { [TOKEN]: "*" });
  kube = await fakeKube(); // its Jobs never run: each build holds its slot until the test ends it
  const tokenFile = path.join(tmpdir("cgq-sa."), "token");
  fs.writeFileSync(tokenFile, "kube-token");
  const settings = {
    ...loadSettings({}),
    host: "127.0.0.1",
    port: 0,
    dataRoot: tmpdir("cgq-data."),
    gitBase: gh.base,
    engineRoot: STOCK_ROOT,
    cli: STOCK_CLI,
    buckets: [],
    jobImage: "registry.example/worker@sha256:test",
    selfUrl: null,
    k8sApi: kube.base,
    k8sAuth: "serviceaccount",
    k8sTokenFile: tokenFile,
    jobPollMs: 100,
    maxBuilds: 1,
  };
  service = createService(settings, { log: (line) => logs.push(line), freeRatio: () => 1 });
  base = `http://127.0.0.1:${await service.start()}`;
});

after(async () => {
  await service.stop();
  await kube.close();
  await gh.close();
});

async function ask(ref) {
  const res = await call(`${base}/v1/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${TOKEN}` },
    body: JSON.stringify({ repo: LEGION, ref, argv: ["files"] }),
  });
  return { status: res.status, body: JSON.parse(res.body.toString("utf8")) };
}

// n commits on top of parent in the upstream's bare repository, made by one git fast-import (the test moves main to
// each in turn); returns their IDs in order.
function makeHeads(parent, n) {
  const marks = path.join(tmpdir("cgq-marks."), "marks");
  let stream = "";
  for (let i = 0; i < n; i++) {
    const body = `export const h${i} = () => ${i};\n`;
    stream += `commit refs/queue-test/heads\nmark :${i + 1}\ncommitter t <t@example.invalid> ${1798761600 + i} +0000\ndata ${`h${i}`.length}\nh${i}\n`;
    if (i === 0) stream += `from ${parent}\n`;
    stream += `M 100644 inline src/h${i}.ts\ndata ${Buffer.byteLength(body)}\n${body}\n`;
  }
  execFileSync("git", ["-C", up.bare, "fast-import", "--quiet", `--export-marks=${marks}`], {
    input: stream,
    env: GIT_ENV,
  });
  const ids = new Map(
    fs
      .readFileSync(marks, "utf8")
      .trim()
      .split("\n")
      .map((l) => l.split(" "))
  );
  return Array.from({ length: n }, (_, i) => ids.get(`:${i + 1}`));
}

// Waits until the commit's preparation has reached the queue (or a build).
async function queued(commit) {
  for (let i = 0; i < 200; i++) {
    const p = service.status().preparing.find((x) => x.commit === commit);
    if (p && (p.state === "queued" || p.state === "job")) return p.state;
    await sleep(50);
  }
  throw new Error(
    `${commit} never reached the queue: ${JSON.stringify(service.status().preparing)}`
  );
}

test("4 successive default-branch heads leave one queued build per repository; the running build survives; the newest head, told preparing, goes before a pull request", async () => {
  const { c3, pr } = up.commits;
  assert.equal((await ask(undefined)).body.requestedCommit, c3);
  assert.equal(await queued(c3), "job", "the default branch's head c3 holds the only build slot");
  const heads = makeHeads(c3, 4);
  const queuedDefault = () =>
    service
      .status()
      .preparing.filter((p) => p.state === "queued" && p.repositoryId === ID)
      .map((p) => p.commit);
  for (const [i, head] of heads.entries()) {
    execFileSync("git", ["-C", up.bare, "update-ref", "refs/heads/main", head], { env: GIT_ENV });
    assert.equal((await ask(undefined)).body.requestedCommit, head);
    // The first heads wait until they are queued: the next head must then take the queued one's place.
    if (i < 3) {
      assert.equal(await queued(head), "queued");
      assert.deepEqual(
        queuedDefault(),
        [head],
        `after head ${i + 1}: an already queued older head leaves the queue`
      );
    }
    const waiting = queuedDefault();
    assert.ok(
      waiting.length <= 1,
      `after head ${i + 1}: ${waiting.length} queued default-branch builds`
    );
  }
  // Every preparation has settled: the newest head is the one queued default-branch build.
  for (
    let i = 0;
    i < 400 &&
    service.status().preparing.some((p) => p.state === "fetching" || p.state === "checkout");
    i++
  )
    await sleep(50);
  assert.deepEqual(
    queuedDefault(),
    [heads.at(-1)],
    "one queued default-branch build, the newest head"
  );
  assert.ok(kube.jobs.has(jobName(ID, c3)), "the running build of c3 was not cancelled");
  assert.equal(service.status().builds.running, 1);
  // A dropped head's checkout is removed: staging keeps only the running build's and the queued head's.
  const staged = () =>
    fs
      .readdirSync(service.store.dirs.staging)
      .map((n) => n.split(".")[0])
      .sort();
  const kept = [`${ID}-${c3}`, `${ID}-${heads.at(-1)}`].sort();
  for (let i = 0; i < 200 && staged().length > kept.length; i++) await sleep(50);
  assert.deepEqual(staged(), kept, "the checkouts of superseded heads are removed");
  const built = new Set([...kube.jobs.keys()]);
  for (const old of heads.slice(0, -1))
    assert.ok(!built.has(jobName(ID, old)), `no build of superseded head ${old}`);

  assert.equal((await ask("pr:1")).body.requestedCommit, pr);
  assert.equal(await queued(pr), "queued");
  const { builds } = service.status();
  assert.deepEqual(
    builds.queues.explicit.map((q) => q.commit),
    [pr]
  );
  assert.deepEqual(
    builds.queues.default.map((q) => q.commit),
    [heads.at(-1)]
  );
  assert.equal(builds.queued, 2);

  // The running build ends: the default branch's newest head, whose request was told preparing, starts at the free slot
  // before the pull request head.
  kube.setStatus(jobName(ID, c3), { conditions: [{ type: "Failed", status: "True" }] });
  for (let i = 0; i < 200 && !kube.jobs.has(jobName(ID, heads.at(-1))); i++) await sleep(50);
  assert.ok(kube.jobs.has(jobName(ID, heads.at(-1))), "the default branch's head's build started");
  assert.ok(!kube.jobs.has(jobName(ID, pr)), "the pull request head waits for the next slot");
  for (const old of heads.slice(0, -1))
    assert.ok(!kube.jobs.has(jobName(ID, old)), `no build of superseded head ${old}`);
});
