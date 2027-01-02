// The service end to end, its refusals: who may ask, for which repository, with which argv, and what the omp tool reads
// back when it may not. No commit is built here.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { call } from "./helpers.mjs";
import {
  AGENT_INFRA,
  assertCleanLogs,
  ID,
  LEGION,
  NARROW,
  startService,
  TOKEN,
} from "./service-setup.mjs";

// Token-like strings the refusal tests plant in a body, a header or a ref; none may reach a log line.
const PLANTED = [
  "ghs_planted_in_argv_9c3e",
  "ghs_planted_in_header_41d0",
  "ghs_planted_in_body_7e2a",
  "ghs_planted_in_ref_b5f8",
];

let s;
before(async () => {
  s = await startService({ infra: true });
  s.runJobs = false; // a request may create a build Job; none of these tests waits for one
});
after(() => s.stop());

test("a request without a credential is refused with 401", async () => {
  const r = await s.query({ repo: LEGION, argv: ["query", "beta"] }, null);
  assert.equal(r.status, 401);
  assert.deepEqual(r.body, { state: "refused", reason: "no credential" });
});

test("a caller whose credential cannot clone the repository is refused with 403", async () => {
  const r = await s.query({ repo: LEGION, argv: ["query", "beta"] }, NARROW);
  assert.equal(r.status, 403);
  assert.deepEqual(r.body, {
    state: "refused",
    reason: "the caller's GitHub credential cannot clone github.com/cybermonklabs/legion",
  });
  const bad = await s.query({ repo: LEGION, argv: ["query", "beta"] }, "ghs_not_a_token");
  assert.equal(bad.status, 403);
});

test("the error replies the omp tool reads: an unlisted repository, an unknown ref, an unknown commit, bad argv", async () => {
  assert.equal(
    (await s.query({ repo: LEGION, argv: ["query", "beta", "--path", "/"] })).status,
    400
  );
  assert.equal((await s.query({ repo: LEGION, argv: ["status"] })).status, 400);
  const unlisted = await s.query({ repo: "github.com/someone/else", argv: ["query", "beta"] });
  assert.equal(unlisted.status, 404);
  assert.deepEqual(unlisted.body, { state: "error", reason: "the repository is not served here" });
  for (const ref of ["no-such-branch", "pr:999"]) {
    const unknown = await s.query({ repo: LEGION, ref, argv: ["query", "beta"] });
    assert.equal(unknown.status, 404, ref);
    assert.deepEqual(
      unknown.body,
      { state: "error", reason: "the ref does not exist in the repository" },
      ref
    );
  }
  const commit = await s.query({
    repo: LEGION,
    ref: "0123456789abcdef0123456789abcdef01234567",
    argv: ["query", "beta"],
  });
  assert.equal(commit.status, 404);
  assert.deepEqual(commit.body, {
    state: "error",
    reason: "the commit does not exist in the repository",
  });
  assert.equal((await s.query("{not json")).status, 400);
});

test("a right to one repository never answers for another: a token for agent-infra is refused for legion after an agent-infra request", async () => {
  const allowed = await s.query({ repo: AGENT_INFRA, argv: ["files"] }, NARROW);
  assert.ok([200, 202].includes(allowed.status), JSON.stringify(allowed.body));
  const refused = await s.query({ repo: LEGION, ref: s.up.commits.c3, argv: ["files"] }, NARROW);
  assert.equal(refused.status, 403);
  assert.deepEqual(refused.body, {
    state: "refused",
    reason: "the caller's GitHub credential cannot clone github.com/cybermonklabs/legion",
  });
});

test("each refusal is logged with its status, a reason word, the repository's ID and its times, and nothing else", async () => {
  const refusals = () =>
    s.logs.map((l) => JSON.parse(l)).filter((r) => r.event === "query" && r.status >= 400);
  const earlier = refusals().length;
  const [inArgv, inHeader, inBody, inRef] = PLANTED;
  await s.query({ repo: LEGION, argv: ["query", inArgv] }, null);
  const header = await call(`${s.base}/v1/query`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `token ${inHeader}` },
    body: JSON.stringify({ repo: LEGION, argv: ["files"] }),
  });
  assert.equal(header.status, 401);
  await s.query({ repo: LEGION, argv: ["query", "beta", "--path", `/${inArgv}`] });
  await s.query(`{"repo":"${inBody}"`);
  await s.query({ repo: LEGION, argv: ["query", inArgv] }, NARROW);
  await s.query({ repo: LEGION, ref: `a..${inRef}`, argv: ["files"] });
  await s.query({ repo: "github.com/someone/else", argv: ["files"] });
  const rows = refusals().slice(earlier);
  assert.deepEqual(
    rows.map((r) => [r.status, r.reason, r.repositoryId]),
    [
      [401, "no-credential", ID],
      [401, "no-credential", ID],
      [400, "bad-argv", ID],
      [400, "bad-body", undefined],
      [403, "no-access", ID],
      [400, "bad-ref", ID],
      [404, "not-served", undefined],
    ]
  );
  for (const row of rows) {
    assert.ok(Number.isSafeInteger(row.ms) && row.ms >= 0, JSON.stringify(row));
    const allowed = ["t", "event", "status", "reason", "repositoryId", "ms", "authMs", "action"];
    assert.deepEqual(
      Object.keys(row).filter((k) => !allowed.includes(k)),
      [],
      JSON.stringify(row)
    );
  }
  const checked = rows.filter((r) => r.status === 403 || r.reason === "bad-ref");
  for (const row of checked)
    assert.ok(Number.isSafeInteger(row.authMs), `the access check's time: ${JSON.stringify(row)}`);
});

test("no token, query text, symbol, path or source appears in the service's logs", () => {
  assertCleanLogs(s, ["ghs_not_a_token", TOKEN, ...PLANTED]);
});
