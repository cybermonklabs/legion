// The build endpoints trust a pod only when the build's own Job controls it (metadata.ownerReferences names the Job by
// the UID its create returned), not a pod that merely carries the Job's name label; and the build token is not in the
// Job's spec, which more principals may read than its Secret: it is key "token" of a Secret that the Job owns (review
// finding H02).
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { call } from "./helpers.mjs";
import { quickService, sharedGitHub, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

const tokenEntry = (job) =>
  job.spec.template.spec.containers[0].env.find((e) => e.name === "CODEGRAPH_QUERY_BUILD_TOKEN");

test("a Running pod with the Job's name label that the Job does not control is refused, with the right token, from its own IP", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  const { c2 } = q.up.commits;
  assert.equal((await q.ask(c2)).status, 202);
  const job = await q.job(c2);
  const name = job.metadata.name;
  const env = await q.kube.podEnv(job);
  const url = env.CODEGRAPH_QUERY_BUILD_URL;
  const headers = { Authorization: `Bearer ${env.CODEGRAPH_QUERY_BUILD_TOKEN}` };
  const own = q.kube.pods.get(name);
  q.kube.setPodIP(name, "10.0.0.9"); // the build's own pod is elsewhere; the test's requests come from 127.0.0.1
  const foreign = [
    ["another Job of the same name (an earlier UID)", { uid: "uid-earlier" }],
    ["no controller (it names the Job, not as its controller)", { controller: false }],
    ["another kind", { kind: "ReplicaSet" }],
  ];
  for (const [i, [what, change]] of foreign.entries()) {
    q.kube.addPod({
      metadata: {
        name: `${name}-foreign${i}`,
        labels: { ...own.metadata.labels }, // every label of the build's pod, the Job's UID label too
        ownerReferences: [{ ...own.metadata.ownerReferences[0], ...change }],
      },
      status: { phase: "Running", podIP: "127.0.0.1", podIPs: [{ ip: "127.0.0.1" }] },
    });
    assert.equal(
      (await call(url, { headers })).status,
      403,
      `a pod whose owner is ${what} read the build's metadata`
    );
    assert.equal((await call(`${url}/checkout.tar`, { headers })).status, 403, what);
  }
  q.kube.addPod({
    metadata: { name: `${name}-unowned`, labels: { ...own.metadata.labels } },
    status: { phase: "Running", podIP: "127.0.0.1", podIPs: [{ ip: "127.0.0.1" }] },
  });
  assert.equal((await call(url, { headers })).status, 403, "a pod with no owner");
  // Control: the build's own pod at the test's address is answered.
  q.kube.setPodIP(name, "127.0.0.1");
  assert.equal((await call(url, { headers })).status, 200, "the build's own pod");
  assert.ok(
    q.lines().filter((l) => l.event === "build" && l.reason === "wrong-source").length >= 7,
    "each refusal is logged"
  );
});

test("the Job's spec holds no build token: a Secret that the Job owns holds it, and the pod reads it from there", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  assert.equal((await q.ask(c3)).status, 202);
  const job = await q.job(c3);
  const entry = tokenEntry(job);
  assert.ok(!("value" in entry), "the Job's env holds the token itself");
  const ref = entry.valueFrom?.secretKeyRef;
  assert.equal(ref?.key, "token");
  const token = (await q.kube.podEnv(job)).CODEGRAPH_QUERY_BUILD_TOKEN;
  assert.match(token, /^[A-Za-z0-9_-]{43}$/, "the pod reads a 32-byte token");
  assert.ok(!JSON.stringify(job).includes(token), "the token is somewhere in the Job");
  const secret = q.kube.secrets.get(ref.name);
  assert.equal(Buffer.from(secret.data.token, "base64").toString("utf8"), token);
  assert.deepEqual(
    secret.metadata.ownerReferences,
    [{ apiVersion: "batch/v1", kind: "Job", name: job.metadata.name, uid: job.metadata.uid }],
    "the garbage collector deletes the Secret with its Job"
  );
  assert.equal(secret.metadata.labels["codegraph-query/instance"], q.settings.instance);
  assert.equal(secret.metadata.labels["codegraph-query/commit"], c3);
  assert.ok(!q.logs.join("").includes(token), "the token is in the log");
  await q.upload(c3, "built-c3");
  const r = await q.until(c3);
  assert.deepEqual([r.body.commit, r.body.stdout], [c3, "built-c3"]);
});

test("a Secret create that the API refuses deletes the Job and fails the build", async (t) => {
  const q = await quickService({ shared });
  t.after(q.stop);
  q.kube.refuseSecrets(403);
  const { c1 } = q.up.commits;
  assert.equal((await q.ask(c1)).status, 202);
  const failed = await waitFor("the failed build", () =>
    q.lines().find((l) => l.event === "build" && l.state === "failed" && l.commit === c1)
  );
  assert.equal(failed.reason, "secret-create-failed");
  assert.equal(q.kube.jobs.size, 0, "the Job whose pod could never start was deleted");
  assert.equal(q.service.status().builds.running, 0, "the build slot is free");
});

test("with CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE=env the token is the Job's env value and no Secret is made", async (t) => {
  assert.equal(loadSettings({}).buildTokenSource, "secret");
  assert.throws(
    () => loadSettings({ CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE: "file" }),
    /secret or env/
  );
  const settings = {
    buildTokenSource: loadSettings({ CODEGRAPH_QUERY_BUILD_TOKEN_SOURCE: "env" }).buildTokenSource,
  };
  const q = await quickService({ shared, settings });
  t.after(q.stop);
  const { feature } = q.up.commits;
  assert.equal((await q.ask(feature)).status, 202);
  const job = await q.job(feature);
  assert.match(tokenEntry(job).value, /^[A-Za-z0-9_-]{43}$/);
  assert.equal(q.kube.secrets.size, 0);
  await q.upload(feature, "built-feature");
  const r = await q.until(feature);
  assert.deepEqual([r.body.commit, r.body.stdout], [feature, "built-feature"]);
});
