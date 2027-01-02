// serve's settings come from the environment that the deploy's server Job sets (deploy/server-job.yaml), so every
// CODEGRAPH_QUERY_* name that file sets or exports must change a setting, and the defaults are the cluster's.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { QUERY_DIR } from "./helpers.mjs";

const JOB = fs.readFileSync(path.join(QUERY_DIR, "deploy", "server-job.yaml"), "utf8");
const SAMPLES = {
  CODEGRAPH_QUERY_LISTEN: "127.0.0.1:9123",
  CODEGRAPH_QUERY_KUBE_AUTH: "serviceaccount",
  CODEGRAPH_QUERY_INSTANCE: "codegraph-query-check",
};

test("every CODEGRAPH_QUERY_* name of the server Job changes a setting", () => {
  const names = [...new Set(JOB.match(/\bCODEGRAPH_QUERY_[A-Z0-9_]+\b/g))].sort();
  assert.ok(names.length >= 12, `server-job.yaml names ${names.length} variables`);
  const base = loadSettings({});
  for (const name of names) {
    const changed = loadSettings({ [name]: SAMPLES[name] ?? `/sample/${name.toLowerCase()}` });
    assert.notDeepEqual(changed, base, `${name} changes no setting`);
  }
});

test("the names map to the settings the service reads", () => {
  const s = loadSettings({
    CODEGRAPH_QUERY_LISTEN: "127.0.0.1:9123",
    CODEGRAPH_QUERY_DATA: "/d",
    CODEGRAPH_QUERY_NAMESPACE: "ns",
    CODEGRAPH_QUERY_POD_NAME: "codegraph-query-abcde",
    CODEGRAPH_QUERY_SERVICE_URL: "http://svc:8080",
    CODEGRAPH_QUERY_IMAGE: "registry.example/worker@sha256:1",
    CODEGRAPH_QUERY_CODE_CONFIGMAP: "codegraph-query-code",
    CODEGRAPH_QUERY_ENTRY: "/opt/codegraph-query/src/main.mjs",
    CODEGRAPH_QUERY_CODE_SHA256: "a".repeat(64),
    CODEGRAPH_QUERY_CODE_COMMIT: "b".repeat(40),
    CODEGRAPH_QUERY_BUILD_STORAGE_CLASS: "legion-dynamic",
    CODEGRAPH_QUERY_KUBE_API: "https://kubernetes.default.svc",
    CODEGRAPH_QUERY_KUBE_CA: "/ca.crt",
    CODEGRAPH_QUERY_INSTANCE: "codegraph-query-check",
  });
  assert.equal(s.host, "127.0.0.1");
  assert.equal(s.port, 9123);
  assert.equal(s.dataRoot, "/d");
  assert.equal(s.namespace, "ns");
  assert.equal(s.podName, "codegraph-query-abcde");
  assert.equal(s.selfUrl, "http://svc:8080");
  assert.equal(s.jobImage, "registry.example/worker@sha256:1");
  assert.equal(s.codeConfigMap, "codegraph-query-code");
  assert.equal(s.entry, "/opt/codegraph-query/src/main.mjs");
  assert.equal(s.codeSha256, "a".repeat(64));
  assert.equal(s.codeCommit, "b".repeat(40));
  assert.equal(s.storageClass, "legion-dynamic");
  assert.equal(s.k8sApi, "https://kubernetes.default.svc");
  assert.equal(s.k8sCaFile, "/ca.crt");
  assert.equal(s.instance, "codegraph-query-check");
  assert.throws(
    () => loadSettings({ CODEGRAPH_QUERY_INSTANCE: "Not_A_Label" }),
    /CODEGRAPH_QUERY_INSTANCE/
  );
});

test("defaults: listen on 0.0.0.0:8080, store at /data, Kubernetes auth by the metadata server, the deploy's entry", () => {
  const s = loadSettings({});
  assert.equal(s.host, "0.0.0.0");
  assert.equal(s.port, 8080);
  assert.equal(s.dataRoot, "/data");
  assert.equal(s.namespace, "engineering");
  assert.equal(s.k8sAuth, "metadata");
  assert.equal(s.entry, "/opt/codegraph-query/src/main.mjs");
  assert.equal(s.storageClass, "standard-rwo");
  assert.equal(s.instance, "codegraph-query", "the server Job's name");
  assert.equal(s.accessTtlMs, 300_000);
  assert.equal(s.maxBuilds, 2);
  assert.equal(s.maxQueries, 8);
  assert.deepEqual(
    s.repos.map((r) => [r.repo, r.repositoryId]),
    [
      ["github.com/cybermonklabs/legion", 1146927990],
      ["github.com/theorem-labs/agent-infra", 1418087578],
    ]
  );
});

test("an IPv6 listen address and a bad one", () => {
  const s = loadSettings({ CODEGRAPH_QUERY_LISTEN: "[::]:8081" });
  assert.equal(s.host, "::");
  assert.equal(s.port, 8081);
  assert.throws(() => loadSettings({ CODEGRAPH_QUERY_LISTEN: "8080" }), /host:port/);
});

test("a queued explicit build leaves the queue when no request asked for it in CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S (3600; 0: never)", () => {
  assert.equal(loadSettings({}).explicitAskTtlMs, 3_600_000);
  assert.equal(
    loadSettings({ CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S: "120" }).explicitAskTtlMs,
    120_000
  );
  assert.equal(loadSettings({ CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S: "0" }).explicitAskTtlMs, 0);
  assert.throws(() => loadSettings({ CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S: "1h" }), /whole number/);
});

test("a default ask is answered within CODEGRAPH_QUERY_DEFAULT_ANSWER_S (5400)", () => {
  assert.equal(loadSettings({}).defaultAnswerMs, 5_400_000);
  assert.equal(
    loadSettings({ CODEGRAPH_QUERY_DEFAULT_ANSWER_S: "3600" }).defaultAnswerMs,
    3_600_000
  );
  assert.throws(() => loadSettings({ CODEGRAPH_QUERY_DEFAULT_ANSWER_S: "90m" }), /whole number/);
});

test("the code's tree and the code ConfigMap's mount: CODEGRAPH_QUERY_CODE_TREE and CODEGRAPH_QUERY_CODE_ARCHIVE", () => {
  const base = loadSettings({});
  assert.equal(base.codeTree, "");
  assert.equal(
    base.codeArchiveDir,
    "/code-archive",
    "where the server Job mounts the code ConfigMap"
  );
  const s = loadSettings({
    CODEGRAPH_QUERY_CODE_TREE: "e".repeat(40),
    CODEGRAPH_QUERY_CODE_ARCHIVE: "/mnt/code",
  });
  assert.equal(s.codeTree, "e".repeat(40));
  assert.equal(s.codeArchiveDir, "/mnt/code");
});

test("the public repositories whose default ref is read with no credential, and how often: CODEGRAPH_QUERY_PUBLIC_REPOS and CODEGRAPH_QUERY_HEAD_POLL_MS", () => {
  const base = loadSettings({});
  assert.deepEqual(base.publicRepos, ["github.com/cybermonklabs/legion"]);
  assert.equal(base.headPollMs, 60_000);
  assert.deepEqual(loadSettings({ CODEGRAPH_QUERY_PUBLIC_REPOS: "off" }).publicRepos, []);
  assert.deepEqual(
    loadSettings({
      CODEGRAPH_QUERY_PUBLIC_REPOS:
        " github.com/cybermonklabs/legion, github.com/Theorem-Labs/agent-infra ",
    }).publicRepos,
    ["github.com/cybermonklabs/legion", "github.com/theorem-labs/agent-infra"]
  );
  assert.throws(
    () => loadSettings({ CODEGRAPH_QUERY_PUBLIC_REPOS: "cybermonklabs/legion" }),
    /CODEGRAPH_QUERY_PUBLIC_REPOS/
  );
  assert.equal(loadSettings({ CODEGRAPH_QUERY_HEAD_POLL_MS: "0" }).headPollMs, 0);
  assert.equal(loadSettings({ CODEGRAPH_QUERY_HEAD_POLL_MS: "5000" }).headPollMs, 5_000);
});
