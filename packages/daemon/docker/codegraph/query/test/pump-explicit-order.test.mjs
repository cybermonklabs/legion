// The queued explicit builds (a pull request, a branch, a commit) start in the order of their last ask, the newest
// first. One that no request asked for in CODEGRAPH_QUERY_EXPLICIT_ASK_TTL_S (3600 s) leaves the queue, and a new ask
// queues it again.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import {
  askQueued,
  askStarted,
  end,
  pumpService,
  queuedExplicit,
  started,
  stateOf,
} from "./pump-setup.mjs";
import { sharedGitHub, waitFor } from "./quick-service.mjs";

let shared;
before(async () => {
  shared = await sharedGitHub();
});
after(async () => {
  await shared?.close();
});

test("the queued explicit build asked for most recently starts first", async (t) => {
  const q = await pumpService(t, shared, 1);
  const { c1, c2, feature, pr } = q.up.commits;
  await askStarted(q, "pr:1", pr);
  // Each ask one second after the one before: c1, c2, feature, then c2 again.
  for (const commit of [c1, c2, feature]) {
    await askQueued(q, commit, commit);
    q.clock.offset += 1000;
  }
  assert.equal((await q.ask(c2)).status, 202);
  const order = queuedExplicit(q);

  end(q, pr);
  const next = () => [c1, c2, feature].filter((c) => started(q, c));
  await waitFor("a build at the free slot", () => next().length > 0);
  assert.deepEqual(next(), [c2], "c2, asked again last, starts first");
  end(q, c2);
  await waitFor("a build at the next free slot", () => next().length > 1);
  assert.deepEqual(next(), [c2, feature], "then feature, asked after c1");
  assert.deepEqual(order, [c2, feature, c1], "/v1/status lists the explicit queue in start order");
});

test("a queued explicit build that nobody asked for in the last hour leaves the queue, and a new ask queues it again", async (t) => {
  const q = await pumpService(t, shared, 1);
  const { c1, c2, pr } = q.up.commits;
  await askStarted(q, "pr:1", pr);
  await askQueued(q, c1, c1);
  q.clock.offset += 3000 * 1000;
  await askQueued(q, c2, c2);
  q.clock.offset += 700 * 1000; // c1 was last asked for 3700 s ago, c2 700 s ago

  const dropped = (commit) =>
    q
      .lines()
      .some(
        (l) =>
          l.event === "build" &&
          l.state === "dropped" &&
          l.reason === "unasked" &&
          l.commit === commit
      );
  await waitFor("c1 to leave the queue", () => dropped(c1));
  assert.equal(stateOf(q, c1), undefined, "c1 has no preparation");
  assert.deepEqual(queuedExplicit(q), [c2], "c2, asked within the hour, stays");
  assert.ok(!dropped(c2));

  await askQueued(q, c1, c1);
  assert.deepEqual(queuedExplicit(q), [c1, c2], "the new ask queued c1 again, first");
  end(q, pr);
  await waitFor("c1's build", () => started(q, c1) || started(q, c2));
  assert.ok(started(q, c1) && !started(q, c2));
});
