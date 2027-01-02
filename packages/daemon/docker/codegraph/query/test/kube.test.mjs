// Build Jobs through the Kubernetes API: the name is a function of the repository ID and commit (so a restart creates no
// duplicate), the Job carries no credential but its per-build token, and the client authenticates with the pod's service
// account token when that works, else with the metadata server's Google access token.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createKube, jobManifest, jobName } from "../kube.mjs";
import { fakeKube, fakeMetadata, tmpdir } from "./helpers.mjs";

const ID = 1418087578;
const COMMIT = "0123456789abcdef0123456789abcdef01234567";

test("the Job name is a DNS-1123 label of at most 63 characters, fixed by repository ID and commit", () => {
  const name = jobName(ID, COMMIT);
  assert.match(name, /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/);
  assert.ok(name.length <= 63, name);
  assert.equal(jobName(ID, COMMIT), name);
  assert.notEqual(jobName(ID, "f".repeat(40)), name);
  assert.notEqual(jobName(1146927990, COMMIT), name);
  assert.throws(() => jobName(ID, "not-a-commit"));
});

test("the Job runs build-job with the build URL and token only, the resources and limits of the design", () => {
  const job = jobManifest({
    name: jobName(ID, COMMIT),
    namespace: "engineering",
    image: "ghcr.io/example/worker@sha256:abc",
    repositoryId: ID,
    commit: COMMIT,
    buildUrl: "http://svc:8080/internal/v1/builds/x",
    buildToken: "build-secret",
  });
  assert.equal(job.metadata.name, jobName(ID, COMMIT));
  assert.equal(job.metadata.namespace, "engineering");
  assert.equal(job.spec.backoffLimit, 1);
  assert.equal(job.spec.activeDeadlineSeconds, 7200);
  assert.equal(job.spec.ttlSecondsAfterFinished, 86400);
  const pod = job.spec.template.spec;
  assert.equal(pod.restartPolicy, "Never");
  assert.equal(pod.automountServiceAccountToken, false);
  const [c] = pod.containers;
  assert.equal(c.image, "ghcr.io/example/worker@sha256:abc");
  assert.deepEqual(c.command, ["/opt/codegraph/bin/codegraph-query", "build-job"]);
  assert.deepEqual(c.resources.requests, { cpu: "8", memory: "24Gi", "ephemeral-storage": "60Gi" });
  const env = Object.fromEntries(c.env.map((e) => [e.name, e.value]));
  assert.equal(env.CODEGRAPH_QUERY_BUILD_URL, "http://svc:8080/internal/v1/builds/x");
  assert.equal(env.CODEGRAPH_QUERY_BUILD_TOKEN, "build-secret");
  assert.deepEqual(Object.keys(env).filter((k) => /GITHUB|GOOGLE|TOKEN/.test(k)), ["CODEGRAPH_QUERY_BUILD_TOKEN"]);
  assert.equal(job.metadata.labels["codegraph-query/commit"], COMMIT);
});

test("with a ConfigMap of the code, the Job mounts it and runs its entry file with the bundle's node", () => {
  const job = jobManifest({
    name: "n",
    namespace: "engineering",
    image: "i",
    repositoryId: ID,
    commit: COMMIT,
    buildUrl: "u",
    buildToken: "t",
    configMap: "codegraph-query-code",
    podSpec: { nodeSelector: { pool: "big" } },
  });
  const pod = job.spec.template.spec;
  assert.deepEqual(pod.containers[0].command, ["/opt/codegraph/node", "/opt/codegraph/libexec/codegraph-query/codegraph-query.mjs", "build-job"]);
  assert.deepEqual(pod.volumes.find((v) => v.name === "code").configMap, { name: "codegraph-query-code" });
  assert.equal(pod.containers[0].volumeMounts.find((m) => m.name === "code").mountPath, "/opt/codegraph/libexec/codegraph-query");
  assert.deepEqual(pod.nodeSelector, { pool: "big" });
});

test("auto: a service account token that the API refuses gives way to the metadata server's token, for good", async () => {
  const kube = await fakeKube({ tokens: ["metadata-token"] });
  const meta = await fakeMetadata("metadata-token");
  const dir = tmpdir("cgq-sa.");
  fs.writeFileSync(path.join(dir, "token"), "sa-token");
  try {
    const client = createKube({ api: kube.base, auth: "auto", tokenFile: path.join(dir, "token"), metadataHost: meta.host });
    const manifest = jobManifest({ name: "cgq-a", namespace: "engineering", image: "i", repositoryId: ID, commit: COMMIT, buildUrl: "u", buildToken: "t" });
    assert.equal(await client.createJob(manifest), "created");
    assert.equal(await client.createJob(manifest), "exists");
    assert.equal((await client.getJob("cgq-a")).metadata.name, "cgq-a");
    assert.equal(await client.getJob("cgq-missing"), null);
    await client.deleteJob("cgq-a");
    assert.equal(await client.getJob("cgq-a"), null);
    const auths = kube.requests.map((r) => r.auth);
    assert.equal(auths[0], "Bearer sa-token");
    assert.ok(auths.slice(1).every((a) => a === "Bearer metadata-token"), JSON.stringify(auths));
    assert.equal(meta.calls(), 1, "the metadata token is cached");
  } finally {
    await kube.close();
    await meta.close();
  }
});

test("serviceaccount: the token file is read on each call, and a refusal is an error", async () => {
  const kube = await fakeKube({ tokens: ["sa-token-2"] });
  const dir = tmpdir("cgq-sa.");
  const file = path.join(dir, "token");
  fs.writeFileSync(file, "sa-token-1");
  try {
    const client = createKube({ api: kube.base, auth: "serviceaccount", tokenFile: file });
    await assert.rejects(client.getJob("x"), /403/);
    fs.writeFileSync(file, "sa-token-2\n");
    assert.equal(await client.getJob("x"), null);
  } finally {
    await kube.close();
  }
});
