// A build holds its slot in a "creating" state from before its Job's create request until the API created the Job; the
// Job poll reads only builds whose Job exists. A poll while the create is pending (a slow API, or the delete and
// re-create after a conflict) must not fail the build: once the create answers, the build serves its Job (review
// finding M02).
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { createKube, jobManifest, jobName } from "../src/kube.mjs";
import { ID, quickService, sharedGitHub, sleep, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

const jobsPath = "/apis/batch/v1/namespaces/engineering/jobs";

// The GET requests for the Job from the index-th request the fake Kubernetes API received on.
const pollsAfter = (q, name, index) =>
  q.kube.requests.slice(index).filter((r) => r.method === "GET" && r.path === `${jobsPath}/${name}`)
    .length;

// Waits until the fake API holds a Job create request (the index-th request or later); returns its index.
async function createHeld(q, from = 0) {
  return waitFor("a held create request", () => {
    const at = q.kube.requests.findIndex(
      (r, i) => i >= from && r.method === "POST" && r.path === jobsPath
    );
    return at >= 0 ? at + 1 : 0;
  }).then((n) => n - 1);
}

function assertWaiting(q, commit, what) {
  const failed = q
    .lines()
    .filter((l) => l.event === "build" && l.state === "failed" && l.commit === commit);
  assert.deepEqual(failed, [], `${what}: a poll failed the build while its create was pending`);
  assert.equal(q.service.status().builds.running, 1, `${what}: the build keeps its slot`);
}

test("a poll while the Job's create is pending does not fail the build; once created, the build serves its Job", async (t) => {
  const q = await quickService({ shared, settings: { jobPollMs: 50 } });
  t.after(q.stop);
  const { c2 } = q.up.commits;
  const name = jobName(ID, c2, q.settings.instance);
  const release = q.kube.holdCreates();
  const r = await q.ask(c2);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  const at = await createHeld(q);
  await sleep(500); // ten poll periods with the create held
  assertWaiting(q, c2, "held create");
  assert.equal(pollsAfter(q, name, at), 0, "the poll read a Job that is not created yet");
  release();
  await waitFor("the created Job", () => q.kube.jobs.has(name));
  await q.upload(c2, "built-c2");
  const answer = await q.until(c2);
  assert.deepEqual([answer.body.commit, answer.body.stdout], [c2, "built-c2"]);
});

test("a poll during the delete and re-create after a conflict does not fail the build", async (t) => {
  const q = await quickService({ shared, settings: { jobPollMs: 50 } });
  t.after(q.stop);
  const { c3 } = q.up.commits;
  const name = jobName(ID, c3, q.settings.instance);
  // A Job of this commit from an earlier process: the service's create gets 409, deletes it and creates its own.
  const client = createKube({
    api: q.kube.base,
    auth: "serviceaccount",
    tokenFile: q.settings.k8sTokenFile,
  });
  const earlier = jobManifest({
    name,
    namespace: "engineering",
    image: "i",
    repositoryId: ID,
    commit: c3,
    buildUrl: "u",
    buildToken: "an-earlier-token",
    instance: q.settings.instance,
  });
  assert.equal((await client.createJob(earlier)).state, "created");
  let release = q.kube.holdCreates();
  const mark = q.kube.requests.length;
  const r = await q.ask(c3);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  const first = await createHeld(q, mark);
  release(); // the first create answers 409; the re-create after the delete is held
  release = q.kube.holdCreates();
  const second = await createHeld(q, first + 1);
  assert.ok(
    q.kube.requests
      .slice(first, second)
      .some((x) => x.method === "DELETE" && x.path === `${jobsPath}/${name}`),
    "the earlier Job was deleted before the re-create"
  );
  await sleep(500); // ten poll periods with the re-create held
  assertWaiting(q, c3, "held re-create");
  assert.equal(pollsAfter(q, name, second), 0, "the poll read a Job that is not created yet");
  release();
  await waitFor("the re-created Job", () => q.kube.jobs.has(name));
  await q.upload(c3, "built-c3");
  const answer = await q.until(c3);
  assert.deepEqual([answer.body.commit, answer.body.stdout], [c3, "built-c3"]);
});
