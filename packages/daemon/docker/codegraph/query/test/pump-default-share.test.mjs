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
import { quickService, TOKEN, waitFor } from "./quick-service.mjs";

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
