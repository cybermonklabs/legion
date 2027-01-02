// The service end to end, the build endpoints: only the build's own pod with the build's token reads the checkout and
// uploads, and an upload whose digest is not the one named is refused. Then a branch other than the default branch
// answers only at its head, though its parent is ready (spec v45 R35).
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import { jobName } from "../src/kube.mjs";
import { call } from "./helpers.mjs";
import { assertCleanLogs, ID, LEGION, sleep, startService } from "./service-setup.mjs";

let s;
before(async () => {
  s = await startService();
});
after(() => s.stop());

test("the build endpoints answer only the build's pod with its token; a wrong digest is refused and leaves the commit unready", async () => {
  s.runJobs = false;
  try {
    const { c2 } = s.up.commits;
    const first = await s.query({ repo: LEGION, ref: c2, argv: ["files"] });
    assert.equal(first.status, 202);
    const name = jobName(ID, c2);
    for (let i = 0; i < 100 && !s.kube.jobs.has(name); i++) await sleep(100);
    const job = s.kube.jobs.get(name);
    assert.ok(job, "the service created the Job");
    const env = Object.fromEntries(
      job.spec.template.spec.containers[0].env.map((e) => [e.name, e.value])
    );
    const url = env.CODEGRAPH_QUERY_BUILD_URL;
    const raw = Buffer.from("not the database that the header names");
    const auth = (token) => ({ Authorization: `Bearer ${token}` });
    const put = (token, sha) =>
      call(`${url}/database`, {
        method: "PUT",
        headers: { ...auth(token), "X-Raw-Sha256": sha, "X-Raw-Size": String(raw.length) },
        body: zlib.zstdCompressSync(raw),
      });

    // Another pod, with the right token: the Job's pod has another IP.
    s.kube.setPodIP(name, "10.0.0.9");
    assert.equal((await call(url, { headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN) })).status, 403);
    const tar = await call(`${url}/checkout.tar`, {
      headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN),
    });
    assert.equal(tar.status, 403);
    assert.equal(tar.body.length < 200, true, "no source to another pod");
    assert.equal((await put(env.CODEGRAPH_QUERY_BUILD_TOKEN, "0".repeat(64))).status, 403);
    s.kube.setPodPhase(name, "Succeeded");
    s.kube.setPodIP(name, "127.0.0.1");
    assert.equal(
      (await call(url, { headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN) })).status,
      403,
      "a pod that ended is not the build's"
    );
    s.kube.setPodPhase(name, "Running");

    // The build's pod, without its token.
    assert.equal((await call(url, { headers: auth("not-the-build-token") })).status, 403);
    assert.equal((await put("not-the-build-token", "0".repeat(64))).status, 403);

    // The build's pod with its token, and a digest that is not the upload's.
    assert.equal((await call(url, { headers: auth(env.CODEGRAPH_QUERY_BUILD_TOKEN) })).status, 200);
    const mismatch = await put(env.CODEGRAPH_QUERY_BUILD_TOKEN, "0".repeat(64));
    assert.equal(mismatch.status, 422);
    assert.equal(JSON.parse(mismatch.body.toString("utf8")).state, "refused");
    assert.equal((await s.query({ repo: LEGION, ref: c2, argv: ["files"] })).status, 202);
    assert.equal(await s.runJob(job), 0, "the real build then installs");
    const r = await s.until({ repo: LEGION, ref: c2, argv: ["files"] });
    assert.equal(r.body.commit, c2);
  } finally {
    s.runJobs = true;
  }
});

test("a branch ref prepares while only its parent is ready, then answers at its head (spec v45 R35)", async () => {
  const { c2, feature } = s.up.commits;
  assert.ok(s.service.store.readReady(ID, c2), "c2, the branch head's parent, is ready");
  const r = await s.query({ repo: LEGION, ref: "feature", argv: ["files"] });
  assert.equal(r.status, 202, JSON.stringify(r.body));
  assert.deepEqual(
    [r.body.state, r.body.ref, r.body.requestedCommit],
    ["preparing", "feature", feature]
  );
  assert.ok(!("commit" in r.body), "no answer from c2");
  const exact = await s.until({ repo: LEGION, ref: "feature", argv: ["files"] });
  assert.deepEqual(
    [exact.body.ref, exact.body.commit, exact.body.requestedCommit],
    ["feature", feature, feature]
  );
});

test("no token, query text, symbol, path or source appears in the service's logs or the Jobs' output", () => {
  assert.ok(
    s.logs.some((l) => l.includes('"reason":"wrong-source"')),
    "the refused pod is logged"
  );
  assertCleanLogs(s, ["not-the-build-token"]);
});
