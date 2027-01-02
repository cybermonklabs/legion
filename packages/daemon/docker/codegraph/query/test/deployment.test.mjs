// The service as the production Deployment runs it (namespace codegraph-query, its own service URL and build
// ServiceAccount, no code ConfigMap): the build Jobs run the image's own codegraph-query build-job with no code volume,
// in the configured namespace, as the configured ServiceAccount with no token mounted, and call the configured URL.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { createService } from "../src/server.mjs";
import { call, fakeKube, STOCK_ROOT, tmpdir } from "./helpers.mjs";
import { ID, LEGION, sharedGitHub, TOKEN, waitFor } from "./quick-service.mjs";

const NAMESPACE = "codegraph-query";
const URL = "http://codegraph-query.codegraph-query.svc.cluster.local:8080";
const ENV = {
  CODEGRAPH_QUERY_NAMESPACE: NAMESPACE,
  CODEGRAPH_QUERY_SERVICE_URL: URL,
  CODEGRAPH_QUERY_BUILD_SERVICE_ACCOUNT: "codegraph-query-build",
  CODEGRAPH_QUERY_IMAGE: `registry.example/worker@sha256:${"d".repeat(64)}`,
  CODEGRAPH_QUERY_KUBE_AUTH: "serviceaccount",
  // A pod spec that asks for a mounted token does not get one.
  CODEGRAPH_QUERY_JOB_POD_SPEC: JSON.stringify({
    automountServiceAccountToken: true,
    nodeSelector: { pool: "builds" },
  }),
};

test("the build ServiceAccount setting defaults to default and takes only a Kubernetes name", () => {
  assert.equal(loadSettings({}).buildServiceAccount, "default");
  assert.equal(loadSettings({}).codeConfigMap, "", "no code ConfigMap unless one is named");
  assert.equal(loadSettings(ENV).buildServiceAccount, "codegraph-query-build");
  assert.throws(
    () => loadSettings({ CODEGRAPH_QUERY_BUILD_SERVICE_ACCOUNT: "Not A Name" }),
    /CODEGRAPH_QUERY_BUILD_SERVICE_ACCOUNT/
  );
});

test("with no code ConfigMap, a build Job in the configured namespace runs the image's entry as the configured ServiceAccount", async (t) => {
  const shared = await sharedGitHub();
  t.after(() => shared.close());
  const kube = await fakeKube({ namespace: NAMESPACE });
  t.after(() => kube.close());
  const tokenFile = path.join(tmpdir("cgq-sa."), "token");
  fs.writeFileSync(tokenFile, "kube-token");
  const settings = {
    ...loadSettings(ENV),
    host: "127.0.0.1",
    port: 0,
    dataRoot: tmpdir("cgq-data."),
    gitBase: shared.gh.base,
    engineRoot: STOCK_ROOT,
    buckets: [],
    k8sApi: kube.base,
    k8sTokenFile: tokenFile,
    jobPollMs: 0,
  };
  assert.equal(settings.codeConfigMap, "");
  const service = createService(settings, { log: () => {} });
  const base = `http://127.0.0.1:${await service.start()}`;
  t.after(() => service.stop());
  const { c2 } = shared.up.commits;
  const r = await call(`${base}/v1/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${TOKEN}` },
    body: JSON.stringify({ repo: LEGION, ref: c2, argv: ["files"] }),
  });
  assert.equal(r.status, 202, r.body.toString("utf8"));
  const job = await waitFor("the build Job", () => [...kube.jobs.values()][0]);
  assert.equal(job.metadata.namespace, NAMESPACE);
  assert.equal(job.metadata.labels["codegraph-query/repository-id"], String(ID));
  const pod = job.spec.template.spec;
  assert.equal(pod.serviceAccountName, "codegraph-query-build");
  assert.equal(pod.automountServiceAccountToken, false, "the build pod got a Kubernetes token");
  assert.deepEqual(pod.nodeSelector, { pool: "builds" }, "the pod spec setting applies");
  const [c] = pod.containers;
  assert.deepEqual(c.command, ["/opt/codegraph/bin/codegraph-query", "build-job"]);
  assert.deepEqual(
    pod.volumes.map((v) => v.name),
    ["work"],
    "a volume other than the workspace (a code volume)"
  );
  assert.deepEqual(
    c.volumeMounts.map((m) => m.mountPath),
    ["/work"]
  );
  const names = c.env.map((e) => e.name);
  assert.ok(
    !names.includes("CODEGRAPH_QUERY_ENTRY") && !names.includes("CODEGRAPH_QUERY_CODE_SHA256")
  );
  const env = await kube.podEnv(job);
  assert.equal(env.CODEGRAPH_QUERY_BUILD_URL, `${URL}/internal/v1/builds/${job.metadata.name}`);
  const secret = c.env.find((e) => e.name === "CODEGRAPH_QUERY_BUILD_TOKEN").valueFrom.secretKeyRef;
  assert.equal(kube.secrets.get(secret.name).metadata.namespace, NAMESPACE);
});
