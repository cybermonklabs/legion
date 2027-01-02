// GET /v1/status with a Bearer token when GitHub did not answer the access check (a 5xx, a closed connection): the
// reply is /v1/query's for that case, 502 with the same reason, and one log row with the reason word access-unchecked,
// never 200 with an empty or shorter repository list, which would say that the token may not clone the repository
// (HostedLead's F12b). A definite refusal still gets an empty list, and a decision held from an earlier answer still
// decides.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { call, fakeGitHub, flakyProxy, tmpdir, upstream } from "./helpers.mjs";
import { ID, LEGION, quickService, TOKEN } from "./quick-service.mjs";

const AGENT_INFRA = "github.com/theorem-labs/agent-infra";
const INFRA_ID = 1418087578;
const REFUSED = "ghs_status_refused_token_7e0a"; // GitHub knows no such token
const LATE = "ghs_status_late_token_93c4"; // may clone both; first checked while GitHub does not answer

let gh;
let proxy;
let q;
before(async () => {
  const root = tmpdir("cgq-gh.");
  const up = upstream(root);
  // agent-infra is legion's repository served under a second name, as in service-status.test.mjs.
  fs.mkdirSync(path.join(root, "theorem-labs"));
  fs.symlinkSync(up.bare, path.join(root, "theorem-labs", "agent-infra.git"));
  gh = await fakeGitHub(root, { [TOKEN]: "*", [LATE]: "*" });
  proxy = await flakyProxy(gh.base);
  q = await quickService({ shared: { up, gh: proxy } });
});
after(async () => {
  await q?.stop();
  await proxy?.close();
  await gh?.close();
});

const bearer = (token) => ({ Authorization: `Bearer ${token}` });
const json = (r) => JSON.parse(r.body.toString("utf8"));
const statusRows = () => q.lines().filter((l) => l.event === "status");
const legionFails = (how) => (p) => (p.startsWith("/cybermonklabs/legion.git/") ? how : "pass");

async function query(token) {
  const r = await call(`${q.base}/v1/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...bearer(token) },
    body: JSON.stringify({ repo: LEGION, ref: "", argv: ["files"] }),
  });
  return { status: r.status, body: json(r) };
}

async function status(token) {
  const r = await call(`${q.base}/v1/status`, { headers: bearer(token) });
  return { status: r.status, body: json(r) };
}

// The status reply of a token whose check GitHub did not answer: /v1/query's 502 and body, one row, no repository.
async function assertUnchecked(token, label) {
  const asked = await query(token);
  assert.equal(asked.status, 502, `${label}: /v1/query: ${JSON.stringify(asked.body)}`);
  const rows = statusRows().length;
  const got = await status(token);
  assert.deepEqual(
    [got.status, got.body],
    [asked.status, asked.body],
    `${label}: /v1/status answers as /v1/query`
  );
  const added = statusRows().slice(rows);
  assert.deepEqual(
    added.map(({ t, ms, ...rest }) => rest),
    [{ event: "status", status: 502, reason: "access-unchecked" }],
    `${label}: one log row`
  );
  assert.ok(Number.isSafeInteger(added[0].ms) && added[0].ms >= 0, JSON.stringify(added[0]));
  const text = JSON.stringify(got.body);
  for (const name of [LEGION, AGENT_INFRA, String(ID), String(INFRA_ID)])
    assert.ok(!text.includes(name), `${label}: the reply names ${name}: ${text}`);
}

test("a token whose check GitHub answers with a 503 or a closed connection gets /v1/query's 502, not an empty list", async () => {
  for (const [how, label] of [
    [503, "a 503"],
    ["close", "a closed connection"],
  ]) {
    proxy.setFail(() => how);
    await assertUnchecked(TOKEN, label);
  }
});

test("one repository GitHub did not check makes the status 502, though the token may clone the other", async () => {
  proxy.setFail(legionFails(503));
  await assertUnchecked(LATE, "legion unchecked, agent-infra allowed");
  proxy.setFail(() => "pass");
  const got = await status(LATE);
  assert.equal(got.status, 200, "GitHub answers again: nothing unchecked was held");
  assert.deepEqual(got.body.repositories.map((r) => r.repositoryId).sort(), [ID, INFRA_ID].sort());
});

test("controls: a refused token gets an empty list and an allowed token its rows, also from held decisions while GitHub does not answer", async () => {
  proxy.setFail(() => "pass");
  const rows = statusRows().length;
  const refused = await status(REFUSED);
  assert.deepEqual([refused.status, refused.body.repositories], [200, []], "a refused token");
  const allowed = await status(TOKEN);
  assert.equal(allowed.status, 200);
  assert.deepEqual(
    allowed.body.repositories.map((r) => [r.repo, r.repositoryId]).sort(),
    [
      [AGENT_INFRA, INFRA_ID],
      [LEGION, ID],
    ].sort()
  );
  proxy.setFail(() => 503);
  const heldRefusal = await status(REFUSED);
  assert.deepEqual(
    [heldRefusal.status, heldRefusal.body.repositories],
    [200, []],
    "the held refusal"
  );
  const heldAllow = await status(TOKEN);
  assert.deepEqual(
    [heldAllow.status, heldAllow.body.repositories.length],
    [200, 2],
    "the held decisions"
  );
  assert.deepEqual(statusRows().slice(rows), [], "a status with an answer writes no status row");
});
