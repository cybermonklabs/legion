// The service end to end, the default branch's first build: the first request prepares, a Job of the server's code
// builds the head, and the answers then equal the stock CLI's on a fresh full index of that commit. Also the answer's
// pass-through of the CLI's output, and what /v1/status and /healthz show.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { jobName } from "../src/kube.mjs";
import { call, tmpdir } from "./helpers.mjs";
import {
  ARGVS,
  answerOf,
  assertCleanLogs,
  CODE_SHA256,
  ID,
  LEGION,
  startService,
} from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
});
after(() => s.stop());

test("the default branch prepares (202), builds in a Job of the server's code, then answers as a fresh index of its commit", async () => {
  const { c3 } = s.up.commits;
  const first = await s.query({ repo: LEGION, argv: ["query", "beta"] });
  assert.equal(first.status, 202, JSON.stringify(first.body));
  assert.equal(first.body.state, "preparing");
  assert.equal(first.body.requestedCommit, c3);
  assert.ok(first.body.etaSeconds > 0);
  assert.ok(!Number.isNaN(Date.parse(first.body.since)));
  const reference = s.reference(c3); // while the service builds
  await s.until({ repo: LEGION, argv: ["files"] });
  const [want, answers] = await Promise.all([reference, s.untilAll({ repo: LEGION })]);
  ARGVS.forEach((argv, i) => {
    const r = answers[i];
    assert.equal(r.body.state, "answered");
    assert.equal(r.body.ref, "", "an answer's ref is the request's: none is the empty string");
    assert.equal(r.body.commit, c3);
    assert.equal(r.body.requestedCommit, c3);
    assert.equal(r.body.repositoryId, ID);
    assert.equal(r.body.engine, "1.6.4");
    assert.equal(r.body.source, "build");
    assert.deepEqual(
      answerOf(r.body),
      want.get(JSON.stringify(argv)),
      `${argv.join(" ")}: the answer differs from a fresh index of ${c3}`
    );
    for (const key of ["authMs", "resolveMs", "runMs", "totalMs"])
      assert.ok(Number.isInteger(r.body.timings[key]), key);
  });
  assert.deepEqual([...s.kube.jobs.keys()], [jobName(ID, c3)]);
  const pod = s.kube.jobs.get(jobName(ID, c3)).spec.template.spec;
  const env = Object.fromEntries(pod.containers[0].env.map((e) => [e.name, e.value]));
  assert.equal(
    env.CODEGRAPH_QUERY_CODE_SHA256,
    CODE_SHA256,
    "the Job must run the server's own code"
  );
  assert.equal(env.CODEGRAPH_QUERY_ENTRY, "/opt/codegraph-query/src/main.mjs");
  assert.deepEqual(pod.volumes.find((v) => v.name === "code-archive").configMap, {
    name: "codegraph-query-code",
  });
  assert.equal(
    pod.volumes.find((v) => v.name === "work").ephemeral.volumeClaimTemplate.spec.storageClassName,
    "legion-dynamic"
  );
});

test("an answer carries CodeGraph's stdout, stderr and a nonzero exit status unchanged", async () => {
  const dir = tmpdir("cgq-fake-cli.");
  const fake = path.join(dir, "codegraph");
  fs.writeFileSync(
    fake,
    "#!/bin/sh\nprintf 'line one\\n\\342\\234\\223 two\\n'\nprintf 'a warning\\n' >&2\nexit 3\n",
    { mode: 0o755 }
  );
  const cli = s.service.settings.cli;
  s.service.settings.cli = fake;
  try {
    const r = await s.query({
      repo: LEGION,
      ref: s.up.commits.c3,
      argv: ["node", "NoSuchSymbolZq"],
    });
    assert.equal(r.status, 200, JSON.stringify(r.body));
    assert.equal(r.body.state, "answered");
    assert.deepEqual(answerOf(r.body), {
      stdout: "line one\n\u2713 two\n",
      stderr: "a warning\n",
      exitCode: 3,
    });
  } finally {
    s.service.settings.cli = cli;
  }
});

test("over the query limit the service answers 503 with retryAfterSeconds", async () => {
  const max = s.service.settings.maxQueries;
  s.service.settings.maxQueries = 0;
  try {
    const r = await s.query({ repo: LEGION, argv: ["files"] });
    assert.equal(r.status, 503);
    assert.equal(r.body.state, "busy");
    assert.ok(r.body.retryAfterSeconds > 0);
  } finally {
    s.service.settings.maxQueries = max;
  }
});

test("status and health name counts, commits and sources only", async () => {
  const health = await call(`${s.base}/healthz`);
  assert.equal(health.status, 200);
  const status = await s.status();
  const legion = status.repositories.find((r) => r.repo === LEGION);
  assert.equal(legion.ready, 1);
  assert.deepEqual(legion.commits, [s.up.commits.c3]);
  const tree = legion.trees.find((t) => t.commit === s.up.commits.c3);
  assert.equal(tree.source, "build");
  assert.match(tree.database.sha256, /^[0-9a-f]{64}$/);
  assert.doesNotMatch(
    JSON.stringify(status),
    new RegExp(s.dataRoot.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
  );
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assertCleanLogs(s);
});
