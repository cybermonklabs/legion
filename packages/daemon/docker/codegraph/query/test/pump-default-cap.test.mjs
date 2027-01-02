// A repository runs at most one default build: a newer head of its default branch waits until that build ends, and
// then takes its slot before the explicit builds. Another repository's default head still goes before explicit builds.
// Three slots: the default builds may hold two of them (CODEGRAPH_QUERY_MAX_BUILDS − 1) while explicit builds wait
// (pump-default-share.test.mjs has two slots).
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { call, fakeGitHub, tmpdir, upstream } from "./helpers.mjs";
import { askQueued, askStarted, end, pumpService, started, stateOf } from "./pump-setup.mjs";
import { TOKEN, waitFor } from "./quick-service.mjs";

const INFRA = "github.com/theorem-labs/agent-infra";
const INFRA_ID = 1418087578;

// One fake GitHub with both served repositories (the same commits in each).
let shared;
before(async () => {
  const root = tmpdir("cgq-gh.");
  const up = upstream(root);
  upstream(root, { owner: "theorem-labs", name: "agent-infra" });
  const gh = await fakeGitHub(root, { [TOKEN]: "*" });
  shared = { up, gh };
});
after(async () => {
  await shared?.gh.close();
});

test("a repository runs at most one default build; another repository's default head still goes before explicit builds", async (t) => {
  const q = await pumpService(t, shared, 3);
  const { c1, c2, c3, feature, pr } = q.up.commits;
  const askInfra = async (ref) => {
    const res = await call(`${q.base}/v1/query`, {
      method: "POST",
      headers: { "Content-Type": "application/json", Authorization: `Bearer ${TOKEN}` },
      body: JSON.stringify({ repo: INFRA, ref, argv: ["files"] }),
    });
    return { status: res.status, body: JSON.parse(res.body.toString("utf8")) };
  };

  // legion's head c2 builds; main moves to c3, whose default request is told preparing too.
  q.setMain(c2);
  await askStarted(q, "", c2);
  q.setMain(c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.requestedCommit, c3);
  const settled = (commit) => ["queued", "creating", "job"].includes(stateOf(q, commit));
  await waitFor("c3 to be queued", () => settled(c3));
  // A slot is free, but legion runs a default build already: c3 waits, and an explicit build takes the slot.
  assert.equal((await q.ask("pr:1")).status, 202);
  await waitFor("the pull request's build to be queued or started", () => settled(pr));
  assert.ok(!started(q, c3), "a second default build of legion started");
  await waitFor("the pull request's build", () => started(q, pr));

  // All three slots are busy. An explicit commit waits, and so does agent-infra's default head, told preparing.
  await askStarted(q, feature, feature);
  await askQueued(q, c1, c1);
  const infra = await askInfra("");
  assert.equal(infra.status, 202, JSON.stringify(infra.body));
  assert.equal(infra.body.state, "preparing");
  await waitFor("agent-infra's head to be queued", () => stateOf(q, c3, INFRA_ID) === "queued");

  end(q, pr);
  const any = () => started(q, c3, INFRA_ID) || started(q, c1) || started(q, c3);
  await waitFor("a build at the free slot", any);
  assert.ok(started(q, c3, INFRA_ID), "agent-infra's default head took the free slot");
  assert.ok(!started(q, c1), "the explicit commit waits");
  assert.ok(!started(q, c3), "legion's second default head waits for its first");

  // legion's default build ends: its newest head takes that slot before the explicit commit.
  end(q, c2);
  await waitFor("a build at the free slot", () => started(q, c3) || started(q, c1));
  assert.ok(started(q, c3), "legion's head c3 started once c2's build ended");
  assert.ok(!started(q, c1), "the explicit commit still waits");
});
