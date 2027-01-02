// The service end to end, its refusals: who may ask, for which repository, with which argv, and what the omp tool reads
// back when it may not. No commit is built here.
import assert from "node:assert/strict";
import http from "node:http";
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
  "ghs_planted_in_big_body_3a61",
];
const TOO_LARGE = "the body must be JSON of at most 64 KiB";

// A query body of exactly size bytes: valid JSON, padded with the planted string and x.
function bigBody(size, repo = LEGION) {
  const head = `{"repo":"${repo}","argv":["files"],"pad":"${PLANTED[4]}`;
  return `${head}${"x".repeat(size - head.length - 2)}"}`;
}

// One POST on its own connection: { status, headers, body }, or { error } with the client's error code when the
// connection fails before the reply is read whole.
function rawPost(body) {
  return new Promise((resolve) => {
    const req = http.request(
      `${s.base}/v1/query`,
      {
        method: "POST",
        agent: false,
        headers: {
          "Content-Type": "application/json",
          Authorization: `Bearer ${TOKEN}`,
          "Content-Length": Buffer.byteLength(body),
        },
      },
      (res) => {
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () =>
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: Buffer.concat(chunks).toString("utf8"),
          })
        );
        res.on("error", (e) => resolve({ error: e.code ?? e.message }));
      }
    );
    req.on("error", (e) => resolve({ error: e.code ?? e.message }));
    req.end(body);
  });
}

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

test("each refusal is logged with exactly its status, a reason word, the repository's ID once known and its times", async () => {
  const refusals = () =>
    s.logs.map((l) => JSON.parse(l)).filter((r) => r.event === "query" && r.status >= 400);
  const earlier = refusals().length;
  const [inArgv, inHeader, inBody, inRef] = PLANTED;
  const asked = [];
  const ask = async (label, send) => asked.push([label, (await send()).status]);
  await ask("no credential", () => s.query({ repo: LEGION, argv: ["query", inArgv] }, null));
  await ask("no Bearer credential", () =>
    call(`${s.base}/v1/query`, {
      method: "POST",
      headers: { "Content-Type": "application/json", Authorization: `token ${inHeader}` },
      body: JSON.stringify({ repo: LEGION, argv: ["files"] }),
    })
  );
  await ask("bad argv", () =>
    s.query({ repo: LEGION, argv: ["query", "beta", "--path", `/${inArgv}`] })
  );
  await ask("bad body", () => s.query(`{"repo":"${inBody}"`));
  await ask("oversized body", () => rawPost(bigBody((64 << 10) + 1)));
  await ask("no access", () => s.query({ repo: LEGION, argv: ["query", inArgv] }, NARROW));
  await ask("bad ref", () => s.query({ repo: LEGION, ref: `a..${inRef}`, argv: ["files"] }));
  await ask("not served", () => s.query({ repo: "github.com/someone/else", argv: ["files"] }));
  await ask("no ref", () => s.query({ repo: LEGION, ref: "no-such-branch", argv: ["files"] }));
  await ask("unknown commit", () =>
    s.query({ repo: LEGION, ref: "0123456789abcdef0123456789abcdef01234567", argv: ["files"] })
  );
  const rows = refusals().slice(earlier);
  const expected = [
    ["no credential", 401, "no-credential", ID, "early"],
    ["no Bearer credential", 401, "no-credential", ID, "early"],
    ["bad argv", 400, "bad-argv", ID, "early"],
    ["bad body", 400, "bad-body", undefined, "early"],
    ["oversized body", 400, "bad-body", undefined, "early"],
    ["no access", 403, "no-access", ID, "checked"],
    ["bad ref", 400, "bad-ref", ID, "checked"],
    ["not served", 404, "not-served", undefined, "early"],
    ["no ref", 404, "no-ref", ID, "checked"],
    ["unknown commit", 404, "no-commit", ID, "checked"],
  ];
  assert.deepEqual(
    rows.map((r) => [r.status, r.reason, r.repositoryId]),
    expected.map(([, status, reason, id]) => [status, reason, id]),
    "one row per refusal, in order"
  );
  // Each row's keys, and its authMs: 0 where no access check ran, the check's time where one did.
  const shape = (row, when) => [
    Object.keys(row).sort(),
    when === "early" ? row.authMs : row.authMs >= 0 && row.authMs <= row.ms,
  ];
  assert.deepEqual(
    rows.map((row, i) => [expected[i][0], ...shape(row, expected[i][4])]),
    expected.map(([label, , , id, when]) => [
      label,
      ["t", "event", "status", "reason", ...(id ? ["repositoryId"] : []), "ms", "authMs"].sort(),
      when === "early" ? 0 : true,
    ]),
    "each row holds exactly event, status, reason, repositoryId once known, ms and authMs"
  );
  for (const row of rows)
    assert.ok(Number.isSafeInteger(row.ms) && row.ms >= 0, JSON.stringify(row));
  assert.deepEqual(
    asked,
    expected.map(([label, status]) => [label, status]),
    "the replies"
  );
});

test("a body over 64 KiB gets its 400 reply with Connection: close before the connection ends, not a reset", async () => {
  for (const size of [(64 << 10) + 1, 1 << 20]) {
    const r = await rawPost(bigBody(size));
    assert.equal(r.error, undefined, `${size} bytes: the connection failed with ${r.error}`);
    assert.equal(r.status, 400, `${size} bytes`);
    assert.equal(r.headers.connection, "close", `${size} bytes`);
    assert.deepEqual(JSON.parse(r.body), { state: "error", reason: TOO_LARGE }, `${size} bytes`);
  }
  // A body of exactly 64 KiB is read whole: its repository is read and refused as not served, quickly.
  const r = await rawPost(bigBody(64 << 10, "github.com/someone/else"));
  assert.deepEqual(
    [r.status, r.body && JSON.parse(r.body).reason],
    [404, "the repository is not served here"]
  );
});

test("no token, query text, symbol, path or source appears in the service's logs", () => {
  assertCleanLogs(s, ["ghs_not_a_token", TOKEN, ...PLANTED]);
});
