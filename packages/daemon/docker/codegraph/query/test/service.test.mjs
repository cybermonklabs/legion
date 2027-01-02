// The service end to end: POST /v1/query against a fake GitHub, build Jobs through a fake Kubernetes API that runs
// `codegraph-query build-job` here as a child process, and the stock CodeGraph on small trees. The core property: an
// answer's stdout, stderr and exit status equal, byte for byte, the CLI's own on a fresh full index of the commit the
// answer names, and differ from those on the index of that commit's parent.
import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import { loadSettings } from "../src/config.mjs";
import { jobName } from "../src/kube.mjs";
import { createService } from "../src/server.mjs";
import { EVICT_GRACE_MS } from "../src/store.mjs";
import { ENTRY, GIT_ENV, NODE, STOCK_CLI, STOCK_ROOT, call, fakeGitHub, fakeKube, git, oracleEnv, pushCommit, tmpdir, upstream, write } from "./helpers.mjs";

const LEGION = "github.com/cybermonklabs/legion";
const AGENT_INFRA = "github.com/theorem-labs/agent-infra";
const ID = 1146927990;
const TOKEN = "ghs_e2e_token_marker_5f1c";
const NARROW = "ghs_e2e_narrow_token_77aa";
const MARKER = "ZqMarkerSymbolText";
const CODE_SHA256 = "c0de".repeat(16);
const ARGVS = [
  ["query", "beta"],
  ["query", MARKER],
  ["callers", "beta", "--limit", "20"],
  ["callees", "alpha"],
  ["node", "alpha"],
  ["node", "NoSuchSymbolZq"],
  ["node", "--file", "src/b.ts"],
  ["explore", "alpha"],
  ["impact", "beta", "--depth", "2"],
  ["files"],
];

let up;
let gh;
let kube;
let service;
let base;
let dataRoot;
const logs = [];
const jobOutput = [];
let runJobs = true;
let freeRatio = 1; // the store's free share of the volume, as the service reads it
let clockOffset = 0; // added to the service's clock
let gate; // files of the git wrapper that can hold the service's ancestor search (rev-list)

// The fake cluster's Jobs: each created Job runs `codegraph-query build-job` here with the Job's own environment.
function runJob(job) {
  const env = Object.fromEntries(job.spec.template.spec.containers[0].env.map((e) => [e.name, e.value]));
  const child = spawn(NODE, [ENTRY, "build-job"], {
    env: { PATH: process.env.PATH, ...env, CODEGRAPH_QUERY_WORKDIR: tmpdir("cgq-job."), CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT },
    stdio: ["ignore", "pipe", "pipe"],
  });
  child.stdout.on("data", (c) => jobOutput.push(c));
  child.stderr.on("data", (c) => jobOutput.push(c));
  return new Promise((resolve) => {
    child.on("close", (code) => {
      kube.setStatus(job.metadata.name, { conditions: [{ type: code === 0 ? "Complete" : "Failed", status: "True" }] });
      resolve(code);
    });
  });
}

const references = new Map();
// A fresh clone of the commit, a fresh full stock index, and the CLI's stdout, stderr and exit status for each argv,
// in the reference runs' environment.
function reference(commit) {
  if (references.has(commit)) return references.get(commit);
  const tree = path.join(tmpdir("cgq-ref."), "legion");
  execFileSync("git", ["clone", "--quiet", up.bare, tree], { env: GIT_ENV });
  git(tree, "checkout", "--quiet", "--detach", commit);
  execFileSync(STOCK_CLI, ["init", "--yes", "--local-only", "."], { cwd: tree, env: oracleEnv(tmpdir("cgq-home.")), stdio: "ignore" });
  const out = new Map();
  for (const argv of ARGVS) {
    const r = spawnSync(STOCK_CLI, [...argv, "--path", tree], { cwd: tree, env: oracleEnv(tmpdir("cgq-home.")) });
    out.set(JSON.stringify(argv), { stdout: r.stdout.toString("utf8"), stderr: r.stderr.toString("utf8"), exitCode: r.status });
  }
  references.set(commit, out);
  return out;
}

const answerOf = (body) => ({ stdout: body.stdout, stderr: body.stderr, exitCode: body.exitCode });

async function query(body, token = TOKEN) {
  const headers = { "Content-Type": "application/json" };
  if (token) headers.Authorization = `Bearer ${token}`;
  const r = await call(`${base}/v1/query`, { method: "POST", headers, body: typeof body === "string" ? body : JSON.stringify(body) });
  return { status: r.status, body: JSON.parse(r.body.toString("utf8")) };
}

async function until(body, done = (r) => r.status === 200, timeoutMs = 120_000, token = TOKEN) {
  const started = Date.now();
  for (;;) {
    const r = await query(body, token);
    if (done(r)) return r;
    if (Date.now() - started > timeoutMs) throw new Error(`no answer in time: ${JSON.stringify(r)}`);
    await new Promise((resolve) => setTimeout(resolve, 300));
  }
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

before(async () => {
  const root = tmpdir("cgq-gh.");
  up = upstream(root);
  upstream(root, { owner: "theorem-labs", name: "agent-infra" });
  gh = await fakeGitHub(root, { [TOKEN]: "*", [NARROW]: ["theorem-labs/agent-infra"] });
  const tokenDir = tmpdir("cgq-sa.");
  fs.writeFileSync(path.join(tokenDir, "token"), "kube-token");
  kube = await fakeKube({ onCreate: (job) => runJobs && runJob(job) });
  dataRoot = tmpdir("cgq-data.");
  // The service's git: while gate.armed exists, a rev-list (the ancestor search) writes gate.waiting and waits for
  // gate.go, so a test can act between the service's pick of a ready ancestor and its run.
  const gateDir = tmpdir("cgq-gate.");
  gate = { armed: path.join(gateDir, "armed"), waiting: path.join(gateDir, "waiting"), go: path.join(gateDir, "go") };
  const gitWrapper = path.join(gateDir, "git");
  fs.writeFileSync(
    gitWrapper,
    `#!/bin/sh\nif [ -e '${gate.armed}' ]; then case " $* " in *" rev-list "*) : > '${gate.waiting}'; while [ ! -e '${gate.go}' ]; do sleep 0.05; done ;; esac; fi\nexec git "$@"\n`,
    { mode: 0o755 },
  );
  const settings = {
    ...loadSettings({}),
    host: "127.0.0.1",
    port: 0,
    dataRoot,
    gitBase: gh.base,
    gitBinary: gitWrapper,
    engineRoot: STOCK_ROOT,
    cli: STOCK_CLI,
    buckets: [],
    jobImage: "registry.example/worker@sha256:test",
    codeConfigMap: "codegraph-query-code",
    codeSha256: CODE_SHA256,
    storageClass: "legion-dynamic",
    selfUrl: null,
    k8sApi: kube.base,
    k8sAuth: "serviceaccount",
    k8sTokenFile: path.join(tokenDir, "token"),
    jobPollMs: 200,
  };
  service = createService(settings, { log: (line) => logs.push(line), freeRatio: () => freeRatio, now: () => Date.now() + clockOffset });
  const port = await service.start();
  base = `http://127.0.0.1:${port}`;
});

after(async () => {
  await service.stop();
  await kube.close();
  await gh.close();
});

test("a request without a credential is refused with 401", async () => {
  const r = await query({ repo: LEGION, argv: ["query", "beta"] }, null);
  assert.equal(r.status, 401);
  assert.deepEqual(r.body, { state: "refused", reason: "no credential" });
});

test("a caller whose credential cannot clone the repository is refused with 403", async () => {
  const r = await query({ repo: LEGION, argv: ["query", "beta"] }, NARROW);
  assert.equal(r.status, 403);
  assert.deepEqual(r.body, { state: "refused", reason: "the caller's GitHub credential cannot clone github.com/cybermonklabs/legion" });
  const bad = await query({ repo: LEGION, argv: ["query", "beta"] }, "ghs_not_a_token");
  assert.equal(bad.status, 403);
});

test("the error replies the omp tool reads: an unlisted repository, an unknown ref, an unknown commit, bad argv", async () => {
  assert.equal((await query({ repo: LEGION, argv: ["query", "beta", "--path", "/"] })).status, 400);
  assert.equal((await query({ repo: LEGION, argv: ["status"] })).status, 400);
  const unlisted = await query({ repo: "github.com/someone/else", argv: ["query", "beta"] });
  assert.equal(unlisted.status, 404);
  assert.deepEqual(unlisted.body, { state: "error", reason: "the repository is not served here" });
  for (const ref of ["no-such-branch", "pr:999"]) {
    const unknown = await query({ repo: LEGION, ref, argv: ["query", "beta"] });
    assert.equal(unknown.status, 404, ref);
    assert.deepEqual(unknown.body, { state: "error", reason: "the ref does not exist in the repository" }, ref);
  }
  const commit = await query({ repo: LEGION, ref: "0123456789abcdef0123456789abcdef01234567", argv: ["query", "beta"] });
  assert.equal(commit.status, 404);
  assert.deepEqual(commit.body, { state: "error", reason: "the commit does not exist in the repository" });
  assert.equal((await query("{not json")).status, 400);
});

test("the default branch prepares (202), builds in a Job of the server's code, then answers as a fresh index of its commit", async () => {
  const { c3 } = up.commits;
  const first = await query({ repo: LEGION, argv: ["query", "beta"] });
  assert.equal(first.status, 202, JSON.stringify(first.body));
  assert.equal(first.body.state, "preparing");
  assert.equal(first.body.requestedCommit, c3);
  assert.ok(first.body.etaSeconds > 0);
  assert.ok(!Number.isNaN(Date.parse(first.body.since)));
  const want = reference(c3);
  for (const argv of ARGVS) {
    const r = await until({ repo: LEGION, argv });
    assert.equal(r.body.state, "answered");
    assert.equal(r.body.ref, "", "an answer's ref is the request's: none is the empty string");
    assert.equal(r.body.commit, c3);
    assert.equal(r.body.requestedCommit, c3);
    assert.equal(r.body.repositoryId, ID);
    assert.equal(r.body.engine, "1.6.4");
    assert.equal(r.body.source, "build");
    assert.deepEqual(answerOf(r.body), want.get(JSON.stringify(argv)), `${argv[0]}: the answer differs from a fresh index of ${c3}`);
    for (const key of ["authMs", "resolveMs", "runMs", "totalMs"]) assert.ok(Number.isInteger(r.body.timings[key]), key);
  }
  assert.deepEqual([...kube.jobs.keys()], [jobName(ID, c3)]);
  const pod = kube.jobs.get(jobName(ID, c3)).spec.template.spec;
  const env = Object.fromEntries(pod.containers[0].env.map((e) => [e.name, e.value]));
  assert.equal(env.CODEGRAPH_QUERY_CODE_SHA256, CODE_SHA256, "the Job must run the server's own code");
  assert.equal(env.CODEGRAPH_QUERY_ENTRY, "/opt/codegraph-query/src/main.mjs");
  assert.deepEqual(pod.volumes.find((v) => v.name === "code-archive").configMap, { name: "codegraph-query-code" });
  assert.equal(pod.volumes.find((v) => v.name === "work").ephemeral.volumeClaimTemplate.spec.storageClassName, "legion-dynamic");
});

test("the default branch, by no ref and by its name, answers only at its head: preparing while the head builds (spec v41 R35)", async () => {
  const { c3 } = up.commits;
  const c4 = pushCommit(up, { "src/d.ts": 'import { alpha } from "./a";\nexport const eta = () => alpha(2) + alpha(1);\n' }, "c4");
  for (const ref of [undefined, "main"]) {
    const r = await query({ repo: LEGION, ref, argv: ["callers", "beta", "--limit", "20"] });
    assert.equal(r.status, 202, `${ref}: ${JSON.stringify(r.body)}`);
    assert.equal(r.body.state, "preparing");
    assert.equal(r.body.requestedCommit, c4);
    assert.equal(r.body.ref, ref ?? "");
    assert.ok(!("commit" in r.body), "no answer from c3, the head's ready parent");
  }
  assert.ok(service.store.readReady(ID, c3), "c3 is ready and is an ancestor of the head, and is still not answered from");
  const exact = await until({ repo: LEGION, argv: ["callers", "alpha"] }, (x) => x.status === 200 && x.body.commit === c4);
  assert.equal(exact.body.requestedCommit, c4);
  assert.equal((await query({ repo: LEGION, ref: "main", argv: ["callers", "alpha"] })).body.commit, c4);
  assert.ok(kube.jobs.has(jobName(ID, c4)));
});

test("a commit ref answers exactly; a pull request head never answers from an ancestor (202 until its own index)", async () => {
  const { c1, pr } = up.commits;
  const byCommit = await until({ repo: LEGION, ref: c1, argv: ["files"] });
  assert.equal(byCommit.body.commit, c1);
  assert.equal(byCommit.body.requestedCommit, c1);
  assert.equal(byCommit.body.ref, c1);
  const first = await query({ repo: LEGION, ref: "pr:1", argv: ["files"] });
  assert.equal(first.status, 202, "c1, the pull request head's parent, is ready, yet a pull request ref answers only from its head");
  assert.equal(first.body.requestedCommit, pr);
  const exact = await until({ repo: LEGION, ref: "pr:1", argv: ["query", "zeta"] });
  assert.equal(exact.body.commit, pr);
  assert.equal(exact.body.ref, "pr:1");
  assert.match(exact.body.stdout, /zeta/);
});

test("a branch ref answers from a ready ancestor with requestedCommit set", async () => {
  const { c1, feature } = up.commits;
  const r = await query({ repo: LEGION, ref: "feature", argv: ["files"] });
  assert.equal(r.status, 200);
  assert.equal(r.body.ref, "feature");
  assert.equal(r.body.requestedCommit, feature);
  assert.notEqual(r.body.commit, feature);
  assert.ok([c1, up.commits.c2].includes(r.body.commit));
});

test("the build endpoints answer only the build's pod with its token; a wrong digest is refused and leaves the commit unready", async () => {
  runJobs = false;
  try {
    const { c2 } = up.commits;
    const first = await query({ repo: LEGION, ref: c2, argv: ["files"] });
    assert.equal(first.status, 202);
    const name = jobName(ID, c2);
    for (let i = 0; i < 100 && !kube.jobs.has(name); i++) await sleep(100);
    const job = kube.jobs.get(name);
    assert.ok(job, "the service created the Job");
    const env = Object.fromEntries(job.spec.template.spec.containers[0].env.map((e) => [e.name, e.value]));
    const url = env.CODEGRAPH_QUERY_BUILD_URL;
    const raw = Buffer.from("not the database that the header names");
    const auth = (token) => ({ Authorization: `Bearer ${token}` });
    const put = (token, sha) =>
      call(`${url}/database`, { method: "PUT", headers: { ...auth(token), "X-Raw-Sha256": sha, "X-Raw-Size": String(raw.length) }, body: zlib.zstdCompressSync(raw) });

    // Another pod, with the right token: the Job's pod has another IP.
    kube.setPodIP(name, "10.0.0.9");
    assert.equal((await call(url, { headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN) })).status, 403);
    const tar = await call(`${url}/checkout.tar`, { headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN) });
    assert.equal(tar.status, 403);
    assert.equal(tar.body.length < 200, true, "no source to another pod");
    assert.equal((await put(env.CODEGRAPH_QUERY_BUILD_TOKEN, "0".repeat(64))).status, 403);
    kube.setPodPhase(name, "Succeeded");
    kube.setPodIP(name, "127.0.0.1");
    assert.equal((await call(url, { headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN) })).status, 403, "a pod that ended is not the build's");
    kube.setPodPhase(name, "Running");

    // The build's pod, without its token.
    assert.equal((await call(url, { headers: auth("not-the-build-token") })).status, 403);
    assert.equal((await put("not-the-build-token", "0".repeat(64))).status, 403);

    // The build's pod with its token, and a digest that is not the upload's.
    assert.equal((await call(url, { headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN) })).status, 200);
    const mismatch = await put(env.CODEGRAPH_QUERY_BUILD_TOKEN, "0".repeat(64));
    assert.equal(mismatch.status, 422);
    assert.equal(JSON.parse(mismatch.body.toString("utf8")).state, "refused");
    assert.equal((await query({ repo: LEGION, ref: c2, argv: ["files"] })).status, 202);
    assert.equal(await runJob(job), 0, "the real build then installs");
    const r = await until({ repo: LEGION, ref: c2, argv: ["files"] });
    assert.equal(r.body.commit, c2);
  } finally {
    runJobs = true;
  }
});

test("a right to one repository never answers for another: a token for agent-infra is refused for legion after an agent-infra request", async () => {
  const allowed = await query({ repo: AGENT_INFRA, argv: ["files"] }, NARROW);
  assert.ok([200, 202].includes(allowed.status), JSON.stringify(allowed.body));
  const refused = await query({ repo: LEGION, ref: up.commits.c3, argv: ["files"] }, NARROW);
  assert.equal(refused.status, 403);
  assert.deepEqual(refused.body, { state: "refused", reason: "the caller's GitHub credential cannot clone github.com/cybermonklabs/legion" });
});

test("an answer carries CodeGraph's stdout, stderr and a nonzero exit status unchanged", async () => {
  const dir = tmpdir("cgq-fake-cli.");
  const fake = path.join(dir, "codegraph");
  fs.writeFileSync(fake, "#!/bin/sh\nprintf 'line one\\n\\342\\234\\223 two\\n'\nprintf 'a warning\\n' >&2\nexit 3\n", { mode: 0o755 });
  const cli = service.settings.cli;
  service.settings.cli = fake;
  try {
    const r = await query({ repo: LEGION, ref: up.commits.c3, argv: ["node", "NoSuchSymbolZq"] });
    assert.equal(r.status, 200, JSON.stringify(r.body));
    assert.equal(r.body.state, "answered");
    assert.deepEqual(answerOf(r.body), { stdout: "line one\n\u2713 two\n", stderr: "a warning\n", exitCode: 3 });
  } finally {
    service.settings.cli = cli;
  }
});

test("core property: each answer at a ready commit equals the CLI on a fresh index of that commit, not of its parent", async () => {
  const { c2, c3 } = up.commits;
  const [atC2, atC3] = [reference(c2), reference(c3)];
  const differing = ARGVS.filter((a) => JSON.stringify(atC2.get(JSON.stringify(a))) !== JSON.stringify(atC3.get(JSON.stringify(a))));
  assert.ok(differing.length >= 3, "the comparison tells c3's index from its parent c2's");
  for (const commit of [c2, c3]) {
    const want = reference(commit);
    for (const argv of ARGVS) {
      const r = await until({ repo: LEGION, ref: commit, argv });
      assert.equal(r.body.commit, commit);
      assert.deepEqual(answerOf(r.body), want.get(JSON.stringify(argv)), `${argv.join(" ")} at ${commit}`);
    }
  }
});

test("over the query limit the service answers 503 with retryAfterSeconds", async () => {
  const max = service.settings.maxQueries;
  service.settings.maxQueries = 0;
  try {
    const r = await query({ repo: LEGION, argv: ["files"] });
    assert.equal(r.status, 503);
    assert.equal(r.body.state, "busy");
    assert.ok(r.body.retryAfterSeconds > 0);
  } finally {
    service.settings.maxQueries = max;
  }
});

test("status and health name counts, commits and sources only", async () => {
  const health = await call(`${base}/healthz`);
  assert.equal(health.status, 200);
  const status = JSON.parse((await call(`${base}/v1/status`)).body.toString("utf8"));
  const legion = status.repositories.find((r) => r.repo === LEGION);
  assert.ok(legion.ready >= 4);
  assert.ok(legion.commits.includes(up.commits.c3));
  const tree = legion.trees.find((t) => t.commit === up.commits.c3);
  assert.equal(tree.source, "build");
  assert.match(tree.database.sha256, /^[0-9a-f]{64}$/);
  assert.doesNotMatch(JSON.stringify(status), new RegExp(dataRoot.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
});

test("an ancestor evicted while the service picks it is not answered from: 202, never a run on a removed tree", async () => {
  const { c2 } = up.commits;
  git(up.work, "checkout", "--quiet", "-b", "race", c2);
  write(up.work, { "src/r.ts": 'import { beta } from "./a";\n\nexport const rho = () => beta(8);\n' });
  git(up.work, "add", "-A");
  git(up.work, "commit", "--quiet", "-m", "race");
  const head = git(up.work, "rev-parse", "HEAD");
  git(up.work, "push", "--quiet", up.bare, "race:race");
  git(up.work, "checkout", "--quiet", "main");
  runJobs = false;
  clockOffset = 2 * EVICT_GRACE_MS; // every tree is past the grace time
  fs.writeFileSync(gate.armed, "");
  try {
    const pending = query({ repo: LEGION, ref: "race", argv: ["files"] });
    for (let i = 0; i < 1200 && !fs.existsSync(gate.waiting); i++) await sleep(50);
    assert.ok(fs.existsSync(gate.waiting), "the service searches the branch's ancestry");
    freeRatio = 0;
    assert.ok(service.store.evict({}).some((e) => e.commit === c2), "c2, the branch's ready ancestor, goes while the service picks it");
    fs.writeFileSync(gate.go, "");
    const r = await pending;
    assert.equal(r.status, 202, JSON.stringify(r.body));
    assert.equal(r.body.requestedCommit, head);
  } finally {
    for (const file of Object.values(gate)) fs.rmSync(file, { force: true });
    runJobs = true;
  }
});

test("on a volume that stays full, a commit built for a caller answers it, not a rebuild of it forever", async () => {
  const { c2 } = up.commits;
  assert.equal(freeRatio, 0);
  assert.equal(service.store.readReady(ID, c2), null, "the test above evicted c2");
  try {
    const r = await until({ repo: LEGION, ref: c2, argv: ["files"] }, undefined, 90_000);
    assert.equal(r.body.commit, c2);
    assert.deepEqual(answerOf(r.body), reference(c2).get(JSON.stringify(["files"])));
  } finally {
    freeRatio = 1;
    clockOffset = 0;
  }
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  const text = logs.join("") + Buffer.concat(jobOutput).toString("utf8");
  assert.ok(logs.length > 10, "the service logged");
  assert.ok(logs.some((l) => l.includes('"reason":"wrong-source"')), "the refused pod is logged");
  for (const secret of [TOKEN, NARROW, "ghs_not_a_token", "not-the-build-token", MARKER, "NoSuchSymbolZq", "zeta", "src/b.ts", "return beta", dataRoot, "/tmp/", up.bare]) {
    assert.ok(!text.includes(secret), `logs hold ${secret}`);
  }
  for (const line of logs) JSON.parse(line);
});
