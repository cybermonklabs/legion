// A build whose Job or token Secret is not created logs why on its failed row: the error's class, and the Kubernetes
// API's HTTP status or the connection's error code, and never the error's text, which names the API's address
// (HostedLead's F12b).
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { closedBase } from "./helpers.mjs";
import { ID, quickService, sharedGitHub, TOKEN, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

// The failed row of commit's build, without its time.
async function failedRow(q, commit) {
  const { t, ...row } = await waitFor(
    `the failed row of ${commit}`,
    () => q.lines().find((l) => l.event === "build" && l.state === "failed" && l.commit === commit),
    20_000
  );
  return row;
}

function assertNoText(q) {
  const text = q.logs.join("");
  for (const planted of [TOKEN, "Kubernetes", "HTTP ", "ECONNREFUSED 127", "127.0.0.1"])
    assert.ok(!text.includes(planted), `the logs hold ${planted}`);
}

test("a Job create the API answers with 500, and a Secret create it answers with 503, log the error's class and HTTP status", async (t) => {
  const q = await quickService({ shared, settings: { buildTokenSource: "secret" } });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.kube.refuseCreates(500);
  assert.equal((await q.ask(c2)).status, 202);
  assert.deepEqual(await failedRow(q, c2), {
    event: "build",
    repositoryId: ID,
    commit: c2,
    state: "failed",
    reason: "job-create-failed",
    count: 1,
    errorClass: "Error",
    httpStatus: 500,
  });
  q.kube.refuseCreates(0);
  q.kube.refuseSecrets(503);
  assert.equal((await q.ask(c3)).status, 202);
  assert.deepEqual(await failedRow(q, c3), {
    event: "build",
    repositoryId: ID,
    commit: c3,
    state: "failed",
    reason: "secret-create-failed",
    count: 1,
    errorClass: "Error",
    httpStatus: 503,
  });
  assertNoText(q);
});

test("a Job create that reaches no API logs the error's class and its code", async (t) => {
  const q = await quickService({ shared, settings: { k8sApi: await closedBase() } });
  t.after(q.stop);
  const { c2 } = q.up.commits;
  assert.equal((await q.ask(c2)).status, 202);
  assert.deepEqual(await failedRow(q, c2), {
    event: "build",
    repositoryId: ID,
    commit: c2,
    state: "failed",
    reason: "job-create-failed",
    count: 1,
    errorClass: "Error",
    errno: "ECONNREFUSED",
  });
  assertNoText(q);
});
