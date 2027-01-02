// Shared by the tests of which queued build a free slot goes to (pump-*.test.mjs): a quick service (quick-service.mjs)
// with main at c3, and reads of its builds and queue.
import assert from "node:assert/strict";
import { jobName } from "../src/kube.mjs";
import { ID, quickService, waitFor } from "./quick-service.mjs";

export async function pumpService(t, shared, maxBuilds) {
  const q = await quickService({ shared, settings: { maxBuilds } });
  t.after(() => q.stop());
  q.setMain(q.up.commits.c3);
  return q;
}

// Whether commit's build Job was created.
export const started = (q, commit, id = ID) =>
  q.kube.jobs.has(jobName(id, commit, q.settings.instance));

export const stateOf = (q, commit, id = ID) =>
  q.service.status().preparing.find((p) => p.commit === commit && p.repositoryId === id)?.state;

export const queuedExplicit = (q) => q.service.status().builds.queues.explicit.map((p) => p.commit);

// The build Job of commit ends (failed): its slot is free at the next Job poll.
export const end = (q, commit, id = ID) =>
  q.kube.setStatus(jobName(id, commit, q.settings.instance), {
    conditions: [{ type: "Failed", status: "True" }],
  });

export async function askQueued(q, ref, commit) {
  const r = await q.ask(ref);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  await waitFor(`${commit} to be queued`, () => stateOf(q, commit) === "queued");
}

export async function askStarted(q, ref, commit) {
  const r = await q.ask(ref);
  assert.equal(r.status, 202, JSON.stringify(r.body));
  await waitFor(`${commit}'s build`, () => started(q, commit));
}
