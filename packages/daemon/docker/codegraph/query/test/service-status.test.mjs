// GET /v1/status answers a caller with no credential with the service's state, its engine and the code it runs, and
// nothing of any repository. With a Bearer token it adds each listed repository that token may clone (the access
// check's ls-refs), and only those repositories' preparations and queued builds (review finding H01, R18). GET
// /healthz stays open.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { createService } from "../src/server.mjs";
import { call, fakeGitHub, STOCK_ROOT, tmpdir, upstream } from "./helpers.mjs";
import { ID, LEGION, quickService, TOKEN, waitFor } from "./quick-service.mjs";

const AGENT_INFRA = "github.com/theorem-labs/agent-infra";
const INFRA_ID = 1418087578;
const NARROW = "ghs_status_narrow_token_61c2"; // may clone agent-infra only
const CODE = { commit: "c0de".repeat(10), tree: "7ree".repeat(10) };

let up;
let gh;
let q;
let legionTree; // the digest of legion's ready tree
let infraHead; // the commit agent-infra prepares
let legionSecrets; // what no reply without legion's access may name
before(async () => {
  const root = tmpdir("cgq-gh.");
  up = upstream(root);
  // agent-infra is legion's repository served under a second name (a second upstream costs seconds in a pod); it
  // prepares feature, which legion never asks about.
  fs.mkdirSync(path.join(root, "theorem-labs"));
  fs.symlinkSync(up.bare, path.join(root, "theorem-labs", "agent-infra.git"));
  infraHead = up.commits.feature;
  gh = await fakeGitHub(root, { [TOKEN]: "*", [NARROW]: ["theorem-labs/agent-infra"] });
  q = await quickService({
    shared: { up, gh },
    settings: { codeCommit: CODE.commit, codeTree: CODE.tree },
  });
  const { c2, c3 } = up.commits;
  // main is c3, which is not ready: legion prepares it (its Job waits, unrun); c2 is ready, never seen as head.
  q.setMain(c3);
  q.install(c2, "tree-c2");
  assert.equal((await q.ask("")).status, 202, "c3 is preparing");
  const other = await call(`${q.base}/v1/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${NARROW}` },
    body: JSON.stringify({ repo: AGENT_INFRA, ref: infraHead, argv: ["files"] }),
  });
  assert.equal(other.status, 202, `agent-infra's commit is preparing: ${other.body}`);
  // Both preparations reach their build Job (created, never run) before any status is read.
  await waitFor("both build Jobs", () => q.service.status().builds.running === 2, 30_000);
  legionTree = q.repoStatus().trees.find((t) => t.commit === c2).database.sha256;
  legionSecrets = [c2, c3, legionTree, String(ID), LEGION];
});
after(async () => {
  await q?.stop();
  await gh?.close();
});

async function status(headers = {}) {
  const r = await call(`${q.base}/v1/status`, { headers });
  assert.equal(r.status, 200);
  return JSON.parse(r.body.toString("utf8"));
}
const bearer = (token) => ({ Authorization: `Bearer ${token}` });
const PUBLIC_KEYS = ["code", "engine", "engineHash", "state"];

// Nothing of legion's state: no commit of it, no digest, no repository ID or name, no preparation.
function assertNoLegion(reply, label) {
  const text = JSON.stringify(reply);
  for (const secret of legionSecrets)
    assert.ok(!text.includes(secret), `${label}: the reply names ${secret}: ${text}`);
}

test("with no credential, status names only the service's state, engine and code, and /healthz answers", async () => {
  const health = await call(`${q.base}/healthz`);
  assert.deepEqual(
    [health.status, JSON.parse(health.body.toString("utf8"))],
    [200, { state: "ok" }]
  );
  for (const [label, headers] of [
    ["no Authorization", {}],
    ["not a Bearer token", { Authorization: `token ${TOKEN}` }],
  ]) {
    const reply = await status(headers);
    assert.deepEqual(Object.keys(reply).sort(), PUBLIC_KEYS, `${label}: ${JSON.stringify(reply)}`);
    assert.equal(reply.state, "ok");
    assert.deepEqual(reply.code, CODE, label);
    assert.match(reply.engineHash, /^[0-9a-f]{64}$/);
    assertNoLegion(reply, label);
    assert.ok(!JSON.stringify(reply).includes(infraHead), `${label}: agent-infra's commit`);
  }
});

test("a token GitHub refuses sees no repository; a token for agent-infra sees agent-infra and nothing of legion", async () => {
  const refused = await status(bearer("ghs_not_a_token"));
  assert.deepEqual(Object.keys(refused).sort(), [...PUBLIC_KEYS, "repositories"].sort());
  assert.deepEqual(refused.repositories, []);
  assertNoLegion(refused, "refused token");

  const narrow = await status(bearer(NARROW));
  assert.deepEqual(
    narrow.repositories.map((r) => [r.repo, r.repositoryId]),
    [[AGENT_INFRA, INFRA_ID]]
  );
  assert.deepEqual(
    narrow.preparing.map((p) => [p.repositoryId, p.commit]),
    [[INFRA_ID, infraHead]]
  );
  assert.equal(narrow.builds.running, 1, "agent-infra's build alone");
  assertNoLegion(narrow, "agent-infra's token");
});

test("the fixture's own token sees legion's trees, default branch, preparations and builds", async () => {
  const { c2, c3 } = up.commits;
  const reply = await status(bearer(TOKEN));
  const legion = reply.repositories.find((r) => r.repo === LEGION);
  assert.deepEqual(legion.commits, [c2]);
  assert.equal(legion.trees.find((t) => t.commit === c2).database.sha256, legionTree);
  assert.deepEqual(
    legion.defaultBranch.heads.map((h) => h.commit),
    [c3]
  );
  assert.ok(reply.preparing.some((p) => p.repositoryId === ID && p.commit === c3));
  assert.equal(reply.builds.running, 2, "legion's and agent-infra's builds");
  assert.deepEqual(reply.code, CODE);
});

test("the code comes from CODEGRAPH_QUERY_CODE_COMMIT and _TREE, else the mounted ConfigMap's files, else empty", () => {
  const archive = tmpdir("cgq-code.");
  const codeOf = (env) =>
    createService(
      loadSettings({
        CODEGRAPH_QUERY_DATA: tmpdir("cgq-data."),
        CODEGRAPH_QUERY_ENGINE_ROOT: STOCK_ROOT,
        CODEGRAPH_QUERY_BUCKETS: "off",
        CODEGRAPH_QUERY_CODE_ARCHIVE: archive,
        ...env,
      }),
      { log: () => {} }
    ).status().code;
  // A Deployment with the worker image's code: no ConfigMap and no variables.
  assert.deepEqual(codeOf({}), { commit: "", tree: "" });
  fs.writeFileSync(path.join(archive, "code.commit"), `${"a".repeat(40)}\n`);
  fs.writeFileSync(path.join(archive, "code.tree"), `${"b".repeat(40)}\n`);
  assert.deepEqual(codeOf({}), { commit: "a".repeat(40), tree: "b".repeat(40) });
  assert.deepEqual(
    codeOf({
      CODEGRAPH_QUERY_CODE_COMMIT: "c".repeat(40),
      CODEGRAPH_QUERY_CODE_TREE: "d".repeat(40),
    }),
    { commit: "c".repeat(40), tree: "d".repeat(40) }
  );
});
