// A slot that a failed Job frees never starts a queued explicit build that no request asked for in
// CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S (3600 s): the queue drops such builds before each start, not after the Job poll
// that freed the slot. A new ask queues the build again, and it starts. The default branch's current head stays
// queued past the TTL, also when a request asked for it by its commit too.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { jobName } from "../src/kube.mjs";
import { askQueued, askStarted, pumpService, started, stateOf } from "./pump-setup.mjs";
import { ID, sharedGitHub, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

// The build Job of commit reads as failed from the next Job poll on, and that poll's read of it first moves the
// service's clock on by ms: no earlier poll sees the later time, so only the poll that frees the slot can drop what
// expired.
function failWithClock(q, commit, ms) {
  let moved = false;
  const conditions = [{ type: "Failed", status: "True" }];
  q.kube.setStatus(jobName(ID, commit, q.settings.instance), {
    conditions,
    toJSON() {
      if (!moved) {
        moved = true;
        q.clock.offset += ms;
      }
      return { conditions };
    },
  });
}

test("a Job found failed after the TTL frees its slot to no expired explicit build; a new ask queues and starts it", async (t) => {
  const q = await pumpService(t, shared, 1);
  const { c1, pr } = q.up.commits;
  await askStarted(q, "pr:1", pr);
  await askQueued(q, c1, c1);
  const mark = q.lines().length;
  const since = () => q.lines().slice(mark);
  const droppedUnasked = () =>
    since().some(
      (l) =>
        l.event === "build" && l.commit === c1 && l.state === "dropped" && l.reason === "unasked"
    );

  failWithClock(q, pr, 3_700_000);
  await waitFor("c1 to start or leave the queue", () => started(q, c1) || droppedUnasked());
  assert.ok(!started(q, c1), "the expired explicit build c1 started at the failed Job's slot");
  assert.ok(
    since().some((l) => l.event === "build" && l.commit === pr && l.reason === "job-failed"),
    "the poll found the pull request's Job failed"
  );
  assert.equal(q.service.status().builds.running, 0);

  await askStarted(q, c1, c1);
});

test("the default head asked for by its commit and by the default ref stays queued past the TTL and takes the slot", async (t) => {
  const q = await pumpService(t, shared, 1);
  const { c3, pr } = q.up.commits;
  await askStarted(q, "pr:1", pr);
  await askQueued(q, c3, c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.requestedCommit, c3);
  assert.equal(stateOf(q, c3), "queued");
  const mark = q.lines().length;
  const dropped = () =>
    q
      .lines()
      .slice(mark)
      .some((l) => l.event === "build" && l.commit === c3 && l.state === "dropped");

  failWithClock(q, pr, 62 * 60_000);
  await waitFor("c3 to start or leave the queue", () => started(q, c3) || dropped());
  assert.ok(!dropped(), "the default head c3 left the queue as unasked");
  assert.ok(started(q, c3), "the default head c3 took the failed Job's slot");
});
