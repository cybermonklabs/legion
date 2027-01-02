// With two or more build slots, the default builds hold at most CODEGRAPH_QUERY_MAX_BUILDS − 1 of them once an explicit
// build waits, so the explicit queue always gets a slot: default heads that can answer from a ready ancestor do not
// starve a pull request. A default head may still take the last free slot while no explicit build waits. With one
// slot, a default head goes before explicit builds only after its default request was told `preparing`.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import zlib from "node:zlib";
import { jobName } from "../src/kube.mjs";
import { call, fakeGitHub, git, tmpdir, upstream } from "./helpers.mjs";
import { askQueued, askStarted, end, started, stateOf } from "./pump-setup.mjs";
import { ID, quickService, TOKEN, waitFor } from "./quick-service.mjs";

const INFRA = "github.com/theorem-labs/agent-infra";
const INFRA_ID = 1418087578;
const MIN = 60_000;

// One fake GitHub with both served repositories (the same commits in each).
let shared;
let infra;
before(async () => {
  const root = tmpdir("cgq-gh.");
  const up = upstream(root);
  infra = upstream(root, { owner: "theorem-labs", name: "agent-infra" });
  const gh = await fakeGitHub(root, { [TOKEN]: "*" });
  shared = { up, gh };
});
after(async () => {
  await shared?.gh.close();
});

async function askInfra(q, ref) {
  const res = await call(`${q.base}/v1/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${TOKEN}` },
    body: JSON.stringify({ repo: INFRA, ref, argv: ["files"] }),
  });
  return { status: res.status, body: JSON.parse(res.body.toString("utf8")) };
}

// A ready agent-infra tree of commit, made as an install does (quickService's install is legion's).
function installInfra(q, commit, content) {
  const staging = q.service.store.newStaging(INFRA_ID, commit);
  fs.mkdirSync(path.join(staging, "agent-infra"));
  const dbFile = path.join(staging, "content.db");
  fs.writeFileSync(dbFile, content);
  q.service.store.install({
    repositoryId: INFRA_ID,
    commit,
    name: "agent-infra",
    staging,
    dbFile,
    source: "build",
  });
}

// What agent-infra's build pod of commit does at its end (quickService's upload is legion's).
async function uploadInfra(q, commit, content) {
  const name = jobName(INFRA_ID, commit, q.settings.instance);
  await waitFor(`agent-infra's Job of ${commit}`, () => q.kube.jobs.has(name));
  const env = await q.kube.podEnv(q.kube.jobs.get(name));
  const raw = Buffer.from(content);
  const body = zlib.zstdCompressSync(raw);
  const res = await call(`${env.CODEGRAPH_QUERY_BUILD_URL}/database`, {
    method: "PUT",
    headers: {
      Authorization: `Bearer ${env.CODEGRAPH_QUERY_BUILD_TOKEN}`,
      "X-Raw-Sha256": crypto.createHash("sha256").update(raw).digest("hex"),
      "X-Raw-Size": String(raw.length),
      "Content-Length": String(body.length),
    },
    body,
  });
  assert.equal(res.status, 200, `upload of agent-infra ${commit}: ${res.body}`);
}

test("default heads answered from ancestors leave a slot to a waiting pull request", async (t) => {
  const q = await quickService({
    shared,
    settings: { maxBuilds: 2, initialBuildSeconds: 25 * 60 },
  });
  t.after(() => q.stop());
  const clock = () => Date.now() + q.clock.offset;
  const { c1, c2, c3, pr } = q.up.commits;
  const setMains = (commit) => {
    q.setMain(commit);
    git(infra.bare, "update-ref", "refs/heads/main", commit);
  };
  const answers = async (commit) => {
    for (const r of [await q.ask(""), await askInfra(q, "")]) {
      assert.equal(r.status, 200, JSON.stringify(r.body));
      assert.equal(r.body.commit, commit);
    }
  };
  q.install(c1, "db-c1");
  installInfra(q, c1, "db-infra-c1");
  setMains(c1);
  await answers(c1);

  // Both heads move to c2 and answer from c1. No explicit build waits: both default builds start, one in the last slot.
  setMains(c2);
  await answers(c1);
  await waitFor("both c2 builds", () => started(q, c2) && started(q, c2, INFRA_ID));

  // A pull request is asked for; both heads move on to c3 and still answer from c1 (seen as the head 0 min ago).
  const prAsked = clock();
  assert.equal((await q.ask("pr:1")).status, 202);
  await waitFor("the pull request to be queued", () => stateOf(q, pr) === "queued");
  setMains(c3);
  await answers(c1);
  await waitFor(
    "both c3 heads to be queued",
    () => stateOf(q, c3) === "queued" && stateOf(q, c3, INFRA_ID) === "queued"
  );

  // legion's c2 build uploads at minute 24. agent-infra's default build still holds one of the two slots: the free slot
  // goes to the pull request, not to legion's head c3.
  q.clock.offset += 24 * MIN;
  await q.upload(c2, "db-c2");
  await waitFor("a build at the free slot", () => started(q, pr) || started(q, c3));
  assert.ok(started(q, pr), "the pull request's build took the free slot");
  assert.ok(!started(q, c3), "legion's default head c3 took the slot the explicit queue waits for");
  assert.equal((await q.ask("")).body.commit, c2, "legion answers from its ancestor c2");

  // agent-infra's c2 build uploads: no default build runs, so a default head takes that slot.
  await uploadInfra(q, c2, "db-infra-c2");
  await waitFor(
    "a default head at the free slot",
    () => started(q, c3) || started(q, c3, INFRA_ID)
  );

  // The pull request's build uploads at minute 48: its head answers well within 90 min of the first ask. Its slot goes
  // to the other default head, since no explicit build waits.
  q.clock.offset += 24 * MIN;
  await q.upload(pr, "db-pr");
  const answered = await q.ask("pr:1");
  assert.equal(answered.status, 200, JSON.stringify(answered.body));
  assert.equal(answered.body.commit, pr);
  assert.ok(clock() - prAsked <= 90 * MIN);
  await waitFor("both c3 builds", () => started(q, c3) && started(q, c3, INFRA_ID));
});

test("with one build slot, an ancestor answer puts its head after the explicit builds", async (t) => {
  const q = await quickService({ shared, settings: { maxBuilds: 1 } });
  t.after(() => q.stop());
  const { c1, c2, c3, pr } = q.up.commits;
  q.install(c2, "db-c2");
  q.setMain(c2);
  assert.equal((await q.ask("")).status, 200, "c2, ready, is seen as the head");
  await askStarted(q, "pr:1", pr);
  await askQueued(q, c1, c1);
  q.setMain(c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 200, JSON.stringify(asked.body));
  assert.equal(asked.body.commit, c2, "answered from the ancestor c2");
  await waitFor("c3 to be queued", () => stateOf(q, c3) === "queued");

  end(q, pr);
  await waitFor("a build at the free slot", () => started(q, c1) || started(q, c3));
  assert.ok(started(q, c1), "the explicit commit took the slot");
  assert.ok(!started(q, c3), "the default head, never told preparing, went first");
  end(q, c1);
  await waitFor("the default head once no explicit build waits", () => started(q, c3));
});

test("under the cap, status lists the queued default heads in the order free slots take them", async (t) => {
  const q = await quickService({ shared, settings: { maxBuilds: 2 } });
  t.after(() => q.stop());
  const { c1, c2, c3, pr } = q.up.commits;
  installInfra(q, c1, "db-infra-c1");
  git(infra.bare, "update-ref", "refs/heads/main", c1);
  assert.equal((await askInfra(q, "")).status, 200, "agent-infra's c1, ready, is seen as the head");
  git(infra.bare, "update-ref", "refs/heads/main", c3);

  // legion's default build of c2 runs, inside its hold (the initial estimate, 15 min), and the pull request holds the
  // other slot: the default builds hold max − 1 slots already, so no head goes first.
  q.setMain(c2);
  await askStarted(q, "", c2);
  await askStarted(q, "pr:1", pr);
  q.setMain(c3);
  await askQueued(q, "", c3);
  const infraAsk = await askInfra(q, "");
  assert.equal(infraAsk.status, 200, JSON.stringify(infraAsk.body));
  assert.equal(infraAsk.body.commit, c1, "agent-infra answers from its ready ancestor c1");
  await waitFor("agent-infra's head c3 to be queued", () => stateOf(q, c3, INFRA_ID) === "queued");

  // legion's head c3 reached the queue first, but c2's build holds it back; agent-infra's head can start.
  const res = await call(`${q.base}/v1/status`, { headers: { Authorization: `Bearer ${TOKEN}` } });
  assert.equal(res.status, 200);
  const { queues } = JSON.parse(res.body.toString("utf8")).builds;
  const shown = [...queues.defaultFirst, ...queues.explicit, ...queues.default].map(
    (p) =>
      `${p.repositoryId === INFRA_ID ? "agent-infra" : "legion"} ${p.commit === c3 ? "c3" : p.commit}`
  );
  assert.deepEqual(shown, ["agent-infra c3", "legion c3"], "status order is not the start order");

  end(q, pr);
  await waitFor(
    "a default head at the free slot",
    () => started(q, c3) || started(q, c3, INFRA_ID)
  );
  assert.ok(started(q, c3, INFRA_ID), "agent-infra's head, listed first, took the free slot");
  assert.ok(!started(q, c3), "legion's head started inside c2's hold");
  assert.equal(stateOf(q, c3, ID), "queued");
});

test("with no hold (B = 50 min), a default build just started keeps its share, so status order stays the start order", async (t) => {
  const q = await quickService({ shared, settings: { maxBuilds: 2 } });
  t.after(() => q.stop());
  const { c1, c3, feature, pr } = q.up.commits;
  // Both repositories record a 50-min build: 2B > D, so no default build holds a newer head back.
  for (const id of [ID, INFRA_ID])
    q.service.store.noteBuild(id, { commit: "1".repeat(40), ms: 50 * MIN });
  q.setMain(c3);
  git(infra.bare, "update-ref", "refs/heads/main", c3);
  await askStarted(q, c1, c1);
  await askStarted(q, feature, feature);

  // Both default heads are told preparing; a pull request waits too.
  await askQueued(q, "", c3);
  const infraAsk = await askInfra(q, "");
  assert.equal(infraAsk.status, 202, JSON.stringify(infraAsk.body));
  await waitFor("agent-infra's head c3 to be queued", () => stateOf(q, c3, INFRA_ID) === "queued");
  await askQueued(q, "pr:1", pr);
  const order = async () => {
    const res = await call(`${q.base}/v1/status`, {
      headers: { Authorization: `Bearer ${TOKEN}` },
    });
    assert.equal(res.status, 200);
    const { queues } = JSON.parse(res.body.toString("utf8")).builds;
    return [...queues.defaultFirst, ...queues.explicit, ...queues.default].map(
      (p) =>
        `${p.repositoryId === INFRA_ID ? "agent-infra" : "legion"} ${p.commit === c3 ? "c3" : "pr"}`
    );
  };
  assert.deepEqual(await order(), ["legion c3", "legion pr", "agent-infra c3"]);

  // legion's c3 takes the first free slot. Its build, of the current head, holds a default share from its start.
  end(q, c1);
  await waitFor("legion's c3 at the first free slot", () => started(q, c3));
  const afterFirst = await order();

  // The second free slot goes to the pull request, as status listed.
  end(q, feature);
  await waitFor(
    "a build at the second free slot",
    () => started(q, pr) || started(q, c3, INFRA_ID)
  );
  assert.ok(
    started(q, pr),
    "agent-infra's default head took the slot that status gave the pull request"
  );
  assert.ok(!started(q, c3, INFRA_ID));
  assert.deepEqual(afterFirst, ["legion pr", "agent-infra c3"], "status after the first start");
});
