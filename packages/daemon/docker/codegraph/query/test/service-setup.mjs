// The end-to-end service the service*.test.mjs files share: a fake GitHub with legion (and agent-infra for a test file
// that asks for it), a fake Kubernetes API whose Jobs run `codegraph-query build-job` here as child processes, the stock
// CodeGraph, and the service itself. Each test file starts its own (startService) and builds only the commits its tests
// need, so that each file runs well within a small test's 60 s.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { loadSettings } from "../src/config.mjs";
import { createService } from "../src/server.mjs";
import {
  call,
  ENTRY,
  fakeGitHub,
  fakeKube,
  GIT_ENV,
  git,
  NODE,
  oracleEnv,
  STOCK_CLI,
  STOCK_ROOT,
  tmpdir,
  upstream,
} from "./helpers.mjs";

export const LEGION = "github.com/cybermonklabs/legion";
export const AGENT_INFRA = "github.com/theorem-labs/agent-infra";
export const ID = 1146927990;
export const TOKEN = "ghs_e2e_token_marker_5f1c";
export const NARROW = "ghs_e2e_narrow_token_77aa";
export const MARKER = "ZqMarkerSymbolText";
export const CODE_SHA256 = "c0de".repeat(16);
export const ARGVS = [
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

export const answerOf = (body) => ({
  stdout: body.stdout,
  stderr: body.stderr,
  exitCode: body.exitCode,
});
export const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Upstream repositories for a fake GitHub: legion (main c1 -> c2 -> c3, branch feature, pull request 1) and, with
// infra, agent-infra. { root, up }: the root that fakeGitHub serves, and legion's upstream().
export function githubFixture({ infra = false } = {}) {
  const root = tmpdir("cgq-gh.");
  const up = upstream(root);
  if (infra) upstream(root, { owner: "theorem-labs", name: "agent-infra" });
  return { root, up };
}

// Starts a service on its own data root. infra: also serve an agent-infra upstream; github: the upstreams of an
// earlier service (its .github), served again rather than made anew; settings: overrides of the test settings; deps:
// the service's own (log, freeRatio and now are the returned object's). The returned object's runJobs, freeRatio and
// clockOffset can be changed by a test: runJobs false leaves created Jobs unrun, freeRatio is the store's free share
// of the volume as the service reads it, clockOffset is added to the service's clock.
export async function startService({
  infra = false,
  github = null,
  settings: extra = {},
  deps = {},
} = {}) {
  const s = { logs: [], jobOutput: [], runJobs: true, freeRatio: 1, clockOffset: 0 };
  s.github = github ?? githubFixture({ infra });
  s.up = s.github.up;
  s.gh = await fakeGitHub(s.github.root, { [TOKEN]: "*", [NARROW]: ["theorem-labs/agent-infra"] });
  const tokenDir = tmpdir("cgq-sa.");
  fs.writeFileSync(path.join(tokenDir, "token"), "kube-token");
  s.kube = await fakeKube({ onCreate: (job) => s.runJobs && s.runJob(job) });
  s.dataRoot = tmpdir("cgq-data.");
  // The service's git: while gate.armed exists, a rev-list (the ancestor search) writes gate.waiting and waits for
  // gate.go, so a test can act between the service's pick of a ready ancestor and its run.
  const gateDir = tmpdir("cgq-gate.");
  s.gate = {
    armed: path.join(gateDir, "armed"),
    waiting: path.join(gateDir, "waiting"),
    go: path.join(gateDir, "go"),
  };
  const gitWrapper = path.join(gateDir, "git");
  fs.writeFileSync(
    gitWrapper,
    `#!/bin/sh\nif [ -e '${s.gate.armed}' ]; then case " $* " in *" rev-list "*) : > '${s.gate.waiting}'; while [ ! -e '${s.gate.go}' ]; do sleep 0.05; done ;; esac; fi\nexec git "$@"\n`,
    { mode: 0o755 }
  );

  // The fake cluster's Jobs: each created Job runs `codegraph-query build-job` here with the env its started pod sees.
  s.runJob = async (job) => {
    const env = await s.kube.podEnv(job);
    const child = spawn(NODE, [ENTRY, "build-job"], {
      env: {
        PATH: process.env.PATH,
        ...env,
        CODEGRAPH_QUERY_WORKDIR: tmpdir("cgq-job."),
        CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT,
      },
      stdio: ["ignore", "pipe", "pipe"],
    });
    child.stdout.on("data", (c) => s.jobOutput.push(c));
    child.stderr.on("data", (c) => s.jobOutput.push(c));
    return new Promise((resolve) => {
      child.on("close", (code) => {
        s.kube.setStatus(job.metadata.name, {
          conditions: [{ type: code === 0 ? "Complete" : "Failed", status: "True" }],
        });
        resolve(code);
      });
    });
  };

  const settings = {
    ...loadSettings({}),
    host: "127.0.0.1",
    port: 0,
    dataRoot: s.dataRoot,
    gitBase: s.gh.base,
    gitBinary: gitWrapper,
    engineRoot: STOCK_ROOT,
    cli: STOCK_CLI,
    buckets: [],
    jobImage: "registry.example/worker@sha256:test",
    codeConfigMap: "codegraph-query-code",
    codeSha256: CODE_SHA256,
    storageClass: "legion-dynamic",
    selfUrl: null,
    k8sApi: s.kube.base,
    k8sAuth: "serviceaccount",
    k8sTokenFile: path.join(tokenDir, "token"),
    jobPollMs: 200,
    headPollMs: 0, // no anonymous reads of the default ref: the fake GitHub refuses them
    ...extra,
  };
  s.service = createService(settings, {
    log: (line) => s.logs.push(line),
    freeRatio: () => s.freeRatio,
    now: () => Date.now() + s.clockOffset,
    ...deps,
  });
  const port = await s.service.start();
  s.base = `http://127.0.0.1:${port}`;

  s.query = async (body, token = TOKEN) => {
    const headers = { "Content-Type": "application/json" };
    if (token) headers.Authorization = `Bearer ${token}`;
    const r = await call(`${s.base}/v1/query`, {
      method: "POST",
      headers,
      body: typeof body === "string" ? body : JSON.stringify(body),
    });
    return { status: r.status, body: JSON.parse(r.body.toString("utf8")) };
  };

  s.until = async (body, done = (r) => r.status === 200, timeoutMs = 120_000, token = TOKEN) => {
    const started = Date.now();
    for (;;) {
      const r = await s.query(body, token);
      if (done(r)) return r;
      if (Date.now() - started > timeoutMs)
        throw new Error(`no answer in time: ${JSON.stringify(r)}`);
      await sleep(300);
    }
  };

  // Each argv of ARGVS, asked at once: each until its answer (a 503 over the query limit is asked again).
  s.untilAll = (body, done) => Promise.all(ARGVS.map((argv) => s.until({ ...body, argv }, done)));

  // /v1/status as the fixture's token sees it (it may clone every repository of the fake GitHub).
  s.status = async (token = TOKEN) =>
    JSON.parse(
      (
        await call(`${s.base}/v1/status`, {
          headers: token ? { Authorization: `Bearer ${token}` } : {},
        })
      ).body.toString("utf8")
    );

  const references = new Map();
  // A fresh clone of the commit, a fresh full stock index, and the CLI's stdout, stderr and exit status for each argv,
  // in the reference runs' environment: a Map from JSON.stringify(argv). The CLI runs in child processes, so the
  // service of this same process keeps answering meanwhile; the reads of one index run at once.
  s.reference = (commit) => {
    if (!references.has(commit)) {
      references.set(
        commit,
        (async () => {
          const tree = path.join(tmpdir("cgq-ref."), "legion");
          execFileSync("git", ["clone", "--quiet", s.up.bare, tree], { env: GIT_ENV });
          git(tree, "checkout", "--quiet", "--detach", commit);
          const init = await stockCli(["init", "--yes", "--local-only", "."], tree);
          assert.equal(init.exitCode, 0, `stock init at ${commit}: ${init.stderr}`);
          const runs = await Promise.all(
            ARGVS.map((argv) => stockCli([...argv, "--path", tree], tree))
          );
          return new Map(ARGVS.map((argv, i) => [JSON.stringify(argv), runs[i]]));
        })()
      );
    }
    return references.get(commit);
  };

  s.stop = async () => {
    await s.service.stop();
    await s.kube.close();
    await s.gh.close();
  };
  return s;
}

// The stock CLI in the tree, with a new empty HOME: its stdout, stderr and exit status.
export function stockCli(args, tree) {
  return new Promise((resolve, reject) => {
    const child = spawn(STOCK_CLI, args, {
      cwd: tree,
      env: oracleEnv(tmpdir("cgq-home.")),
      stdio: ["ignore", "pipe", "pipe"],
    });
    const out = [];
    const err = [];
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => err.push(c));
    child.on("error", reject);
    child.on("close", (code) =>
      resolve({
        stdout: Buffer.concat(out).toString("utf8"),
        stderr: Buffer.concat(err).toString("utf8"),
        exitCode: code,
      })
    );
  });
}

// No token, query text, symbol, path or source in the service's logs or the Jobs' output, and each log line is JSON.
// extra: more strings the file's tests sent or made.
export function assertCleanLogs(s, extra = []) {
  const text = s.logs.join("") + Buffer.concat(s.jobOutput).toString("utf8");
  assert.ok(s.logs.length > 0, "the service logged");
  const secrets = [
    TOKEN,
    NARROW,
    MARKER,
    "NoSuchSymbolZq",
    "zeta",
    "src/b.ts",
    "return beta",
    s.dataRoot,
    s.up.bare,
    path.dirname(s.dataRoot), // the root of every temporary directory of the test
    os.tmpdir(),
    ...extra,
  ];
  for (const secret of secrets) assert.ok(!text.includes(secret), `logs hold ${secret}`);
  for (const line of s.logs) JSON.parse(line);
}
