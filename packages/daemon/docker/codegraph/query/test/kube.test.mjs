// Build Jobs through the Kubernetes API: the name is a function of the repository ID and commit (so a restart creates no
// duplicate), the Job carries no credential but its per-build token, and the client authenticates with the pod's service
// account token when that works, else with the metadata server's Google access token.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { createKube, jobManifest, jobName, jobSelector } from "../src/kube.mjs";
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

test("two service instances in one namespace never share a Job: its name and a label hold the instance", () => {
  const a = jobName(ID, COMMIT, "codegraph-query");
  const b = jobName(ID, COMMIT, "codegraph-query-check");
  assert.notEqual(a, b);
  assert.equal(jobName(ID, COMMIT), a, "the default instance is codegraph-query");
  for (const name of [a, b, jobName(99999999999, COMMIT, "x".repeat(63))]) {
    assert.match(name, /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/);
    assert.ok(name.length <= 63, name);
  }
  assert.throws(() => jobName(ID, COMMIT, "Not_A_Label"));
  const job = jobManifest({
    name: b,
    namespace: "engineering",
    image: "i",
    repositoryId: ID,
    commit: COMMIT,
    buildUrl: "u",
    buildToken: "t",
    instance: "codegraph-query-check",
  });
  assert.equal(job.metadata.labels["codegraph-query/instance"], "codegraph-query-check");
  assert.equal(
    job.spec.template.metadata.labels["codegraph-query/instance"],
    "codegraph-query-check"
  );
  assert.equal(
    jobSelector("codegraph-query-check"),
    "app.kubernetes.io/name=codegraph-query-build,codegraph-query/instance=codegraph-query-check"
  );
});

test("the Job runs build-job with the build URL and token only, with no Kubernetes or Google credential", () => {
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
  assert.equal(pod.serviceAccountName, "default");
  assert.equal(pod.automountServiceAccountToken, false);
  assert.equal(
    job.spec.template.metadata.labels["theorem.dev/metadata"],
    "denied",
    "no metadata server, so no Google credential"
  );
  assert.equal(pod.securityContext.fsGroup, 1000);
  const [c] = pod.containers;
  assert.equal(c.image, "ghcr.io/example/worker@sha256:abc");
  assert.deepEqual(c.command, ["/opt/codegraph/bin/codegraph-query", "build-job"]);
  assert.deepEqual(c.resources.requests, { cpu: "8", memory: "24Gi", "ephemeral-storage": "4Gi" });
  const env = Object.fromEntries(c.env.map((e) => [e.name, e.value]));
  assert.equal(env.CODEGRAPH_QUERY_BUILD_URL, "http://svc:8080/internal/v1/builds/x");
  assert.equal(env.CODEGRAPH_QUERY_BUILD_TOKEN, "build-secret");
  assert.deepEqual(
    Object.keys(env).filter((k) => /GITHUB|GOOGLE|TOKEN/.test(k)),
    ["CODEGRAPH_QUERY_BUILD_TOKEN"]
  );
  assert.equal(job.metadata.labels["codegraph-query/commit"], COMMIT);
});

test("the build workspace is an 80Gi generic ephemeral volume: the cluster refuses more than 10Gi of ephemeral-storage", () => {
  const job = jobManifest({
    name: "n",
    namespace: "engineering",
    image: "i",
    repositoryId: ID,
    commit: COMMIT,
    buildUrl: "u",
    buildToken: "t",
    storageClass: "standard-rwo",
  });
  const pod = job.spec.template.spec;
  const work = pod.volumes.find((v) => v.name === "work");
  assert.equal(work.ephemeral.volumeClaimTemplate.spec.storageClassName, "standard-rwo");
  assert.equal(work.ephemeral.volumeClaimTemplate.spec.resources.requests.storage, "80Gi");
  assert.equal(pod.containers[0].volumeMounts.find((m) => m.name === "work").mountPath, "/work");
  const env = Object.fromEntries(pod.containers[0].env.map((e) => [e.name, e.value]));
  assert.equal(env.CODEGRAPH_QUERY_WORKDIR, "/work");
  for (const r of [pod.containers[0].resources.requests, pod.containers[0].resources.limits])
    assert.ok(Number.parseInt(r["ephemeral-storage"], 10) <= 10);
});

test("with the code ConfigMap, the Job checks and unpacks the server's archive and runs its entry with the bundle's node", () => {
  const job = jobManifest({
    name: "n",
    namespace: "engineering",
    image: "i",
    repositoryId: ID,
    commit: COMMIT,
    buildUrl: "u",
    buildToken: "t",
    codeConfigMap: "codegraph-query-code",
    entry: "/opt/codegraph-query/src/main.mjs",
    codeSha256: "a".repeat(64),
    podSpec: { nodeSelector: { pool: "big" } },
  });
  const pod = job.spec.template.spec;
  const [c] = pod.containers;
  assert.deepEqual(c.command.slice(0, 2), ["sh", "-ec"]);
  assert.match(c.command[2], /sha256sum -c/);
  assert.match(c.command[2], /tar -xzf/);
  assert.match(c.command[2], /exec \/opt\/codegraph\/node "\$CODEGRAPH_QUERY_ENTRY" build-job/);
  const env = Object.fromEntries(c.env.map((e) => [e.name, e.value]));
  assert.equal(env.CODEGRAPH_QUERY_ENTRY, "/opt/codegraph-query/src/main.mjs");
  assert.equal(env.CODEGRAPH_QUERY_CODE_SHA256, "a".repeat(64));
  assert.deepEqual(pod.volumes.find((v) => v.name === "code-archive").configMap, {
    name: "codegraph-query-code",
  });
  assert.equal(c.volumeMounts.find((m) => m.name === "code-archive").mountPath, "/code-archive");
  assert.equal(c.volumeMounts.find((m) => m.name === "code").mountPath, "/opt/codegraph-query");
  assert.deepEqual(pod.nodeSelector, { pool: "big" });
});

test("auto: a service account token that the API refuses gives way to the metadata server's token, for good", async () => {
  const kube = await fakeKube({ tokens: ["metadata-token"] });
  const meta = await fakeMetadata("metadata-token");
  const dir = tmpdir("cgq-sa.");
  fs.writeFileSync(path.join(dir, "token"), "sa-token");
  try {
    const client = createKube({
      api: kube.base,
      auth: "auto",
      tokenFile: path.join(dir, "token"),
      metadataHost: meta.host,
    });
    const manifest = jobManifest({
      name: "cgq-a",
      namespace: "engineering",
      image: "i",
      repositoryId: ID,
      commit: COMMIT,
      buildUrl: "u",
      buildToken: "t",
    });
    assert.equal(await client.createJob(manifest), "created");
    assert.equal(await client.createJob(manifest), "exists");
    assert.equal((await client.getJob("cgq-a")).metadata.name, "cgq-a");
    assert.equal(await client.getJob("cgq-missing"), null);
    await client.deleteJob("cgq-a");
    assert.equal(await client.getJob("cgq-a"), null);
    const auths = kube.requests.map((r) => r.auth);
    assert.equal(auths[0], "Bearer sa-token");
    assert.ok(
      auths.slice(1).every((a) => a === "Bearer metadata-token"),
      JSON.stringify(auths)
    );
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

test("the pod IPs of a Job are those of its Running pods, read through the API", async () => {
  const kube = await fakeKube({ tokens: ["sa"], podIP: "10.1.2.3" });
  const dir = tmpdir("cgq-sa.");
  fs.writeFileSync(path.join(dir, "token"), "sa");
  try {
    const client = createKube({
      api: kube.base,
      auth: "serviceaccount",
      tokenFile: path.join(dir, "token"),
    });
    const manifest = (name) =>
      jobManifest({
        name,
        namespace: "engineering",
        image: "i",
        repositoryId: ID,
        commit: COMMIT,
        buildUrl: "u",
        buildToken: "t",
      });
    assert.deepEqual(await client.jobPodIPs("cgq-a"), [], "no Job, no pod");
    await client.createJob(manifest("cgq-a"));
    await client.createJob(manifest("cgq-b"));
    kube.setPodIP("cgq-b", "10.9.9.9");
    assert.deepEqual(await client.jobPodIPs("cgq-a"), ["10.1.2.3"]);
    assert.deepEqual(await client.jobPodIPs("cgq-b"), ["10.9.9.9"]);
    kube.setPodPhase("cgq-a", "Succeeded");
    assert.deepEqual(
      await client.jobPodIPs("cgq-a"),
      [],
      "a pod that ended has no IP of the build's"
    );
    assert.ok(kube.requests.some((r) => r.path === "/api/v1/namespaces/engineering/pods"));
  } finally {
    await kube.close();
  }
});
