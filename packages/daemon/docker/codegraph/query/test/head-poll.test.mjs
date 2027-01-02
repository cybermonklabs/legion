// D7 for public repositories: every CODEGRAPH_QUERY_HEAD_POLL_MS the service reads the default ref of each repository
// of CODEGRAPH_QUERY_PUBLIC_REPOS that it serves, with the access check's ls-refs request and no credential, and records
// each head it sees as a query's ref read does. So the default branch's head sightings are exact to a poll period when
// no one asks. A failed poll is logged once per state change and stops nothing. A repository that is not listed as
// public (a private one) is never read without a credential.
import assert from "node:assert/strict";
import http from "node:http";
import { after, before, test } from "node:test";
import { loadSettings } from "../src/config.mjs";
import { call } from "./helpers.mjs";
import { ID, LEGION, quickService, sharedGitHub, sleep, TOKEN } from "./quick-service.mjs";

const POLL_MS = 100;
const UNSERVED = "github.com/other-owner/unserved";

// Polls fn every 25 ms until it returns a truthy value, which it returns; null after timeoutMs.
async function within(timeoutMs, fn) {
  const started = Date.now();
  for (;;) {
    const value = fn();
    if (value) return value;
    if (Date.now() - started > timeoutMs) return null;
    await sleep(25);
  }
}

// The fake GitHub with legion public, as github.com serves a public repository: a request with no credential for legion
// is passed on with the fixture's token; any other request is passed on as it is (with no credential, the fake GitHub's
// 401). requests: each request's path and whether it had a credential. down: each request with no credential gets 502.
async function publicGitHub(gh) {
  const api = { requests: [], down: false };
  const server = http.createServer((req, res) => {
    const headers = { ...req.headers };
    delete headers.host;
    api.requests.push({ path: req.url, credential: Boolean(headers.authorization) });
    if (!headers.authorization) {
      if (api.down) {
        req.resume();
        res.writeHead(502).end();
        return;
      }
      if (req.url.startsWith("/cybermonklabs/legion.git/"))
        headers.authorization = `Basic ${Buffer.from(`x-access-token:${TOKEN}`).toString("base64")}`;
    }
    const upstream = http.request(
      `${gh.base}${req.url}`,
      { method: req.method, headers },
      (reply) => {
        res.writeHead(reply.statusCode, reply.headers);
        reply.pipe(res);
      }
    );
    upstream.on("error", () => res.destroy());
    req.pipe(upstream);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  api.base = `http://127.0.0.1:${server.address().port}`;
  api.anonymous = () => api.requests.filter((r) => !r.credential);
  api.close = () => new Promise((resolve) => server.close(resolve));
  return api;
}

let shared; // one upstream and fake GitHub for the file's services
let q; // the service that polls
let pub; // its public GitHub
before(async () => {
  shared = await sharedGitHub();
  pub = await publicGitHub(shared.gh);
  q = await quickService({
    shared: { up: shared.up, gh: pub },
    // legion is public; agent-infra is served but private; UNSERVED is public but not served.
    settings: { publicRepos: [LEGION, UNSERVED], headPollMs: POLL_MS },
  });
});
after(async () => {
  await q?.stop();
  await pub?.close();
  await shared?.close();
});

const heads = () => q.repoStatus().defaultBranch.heads;
// The head-poll log rows without the logger's time, which each row has.
const pollRows = () =>
  q
    .lines()
    .filter((l) => l.event === "head-poll")
    .map(({ t, ...row }) => {
      assert.ok(!Number.isNaN(Date.parse(t)), JSON.stringify(row));
      return row;
    });

test("with no query, the default ref of a public repository is read with no credential each poll period, and a moved head is seen within a few periods", async () => {
  const { c3, feature } = q.up.commits;
  q.setMain(c3);
  const first = await within(15_000, () => heads().find((h) => h.commit === c3));
  assert.ok(
    first,
    `with no query, no poll saw c3 as the default branch's head: ${JSON.stringify(heads())}`
  );
  // The same head seen again by a later poll: its last sighting moves on without any query.
  const again = await within(15_000, () =>
    heads().find((h) => h.commit === c3 && Date.parse(h.seenAt) > Date.parse(first.seenAt))
  );
  assert.ok(again, `no later poll saw c3 again: ${JSON.stringify(heads())}`);

  // main moves, and still no one asks.
  const pollsBefore = pub.anonymous().length;
  q.setMain(feature);
  const moved = await within(15_000, () => heads().at(-1)?.commit === feature);
  const polls = pub.anonymous().length - pollsBefore;
  assert.ok(moved, `no poll saw the new head: ${JSON.stringify(heads())}`);
  assert.ok(polls <= 4, `the new head was seen after ${polls} polls`);
  assert.deepEqual(
    heads().map((h) => h.commit),
    [c3, feature]
  );
  assert.ok(
    q.lines().some((l) => l.event === "default-head" && l.commit === feature),
    "the new head is recorded as a query's ref read records it"
  );

  // Each poll is the access check's one ls-refs request, with no credential, for legion alone: agent-infra is served but
  // not public, and UNSERVED is public but not served.
  assert.equal(pub.requests.filter((r) => r.credential).length, 0, "no poll sends a credential");
  for (const r of pub.anonymous())
    assert.equal(r.path, "/cybermonklabs/legion.git/git-upload-pack", JSON.stringify(r));
  // One log row, for the first state; none while it stays ok.
  assert.deepEqual(pollRows(), [{ event: "head-poll", state: "ok", repositoryId: ID }]);
});

test("a failed poll is logged once per state change, with no token or ref text, and polling goes on after it", async () => {
  const { c2, feature } = q.up.commits;
  assert.equal(heads().at(-1)?.commit, feature);
  pub.down = true;
  const failedFrom = pub.anonymous().length;
  assert.ok(
    await within(15_000, () => pub.anonymous().length - failedFrom >= 4),
    "the service polls on while GitHub fails"
  );
  assert.equal((await call(`${q.base}/healthz`)).status, 200, "the service still serves");
  assert.deepEqual(pollRows(), [
    { event: "head-poll", state: "ok", repositoryId: ID },
    { event: "head-poll", state: "failed", repositoryId: ID },
  ]);

  pub.down = false;
  q.setMain(c2);
  assert.ok(
    await within(15_000, () => heads().at(-1)?.commit === c2),
    `no poll saw the new head after GitHub answered again: ${JSON.stringify(heads())}`
  );
  assert.deepEqual(pollRows(), [
    { event: "head-poll", state: "ok", repositoryId: ID },
    { event: "head-poll", state: "failed", repositoryId: ID },
    { event: "head-poll", state: "ok", repositoryId: ID },
  ]);
  const text = q.logs.join("");
  for (const secret of [TOKEN, "refs/heads", "symref"])
    assert.ok(!text.includes(secret), `logs hold ${secret}`);
});

test('CODEGRAPH_QUERY_PUBLIC_REPOS "off" or CODEGRAPH_QUERY_HEAD_POLL_MS 0 reads nothing with no credential', async () => {
  for (const env of [
    { CODEGRAPH_QUERY_PUBLIC_REPOS: "off", CODEGRAPH_QUERY_HEAD_POLL_MS: String(POLL_MS) },
    { CODEGRAPH_QUERY_PUBLIC_REPOS: LEGION, CODEGRAPH_QUERY_HEAD_POLL_MS: "0" },
  ]) {
    const quiet = await publicGitHub(shared.gh);
    const { publicRepos, headPollMs } = loadSettings(env);
    const other = await quickService({
      shared: { up: shared.up, gh: quiet },
      settings: { publicRepos, headPollMs },
    });
    try {
      await sleep(10 * POLL_MS);
      assert.deepEqual(quiet.requests, [], JSON.stringify(env));
      const d = other.repoStatus().defaultBranch;
      assert.deepEqual(d.heads, [], JSON.stringify(env));
      assert.ok(!other.lines().some((l) => l.event === "head-poll"), JSON.stringify(env));
    } finally {
      await other.stop();
      await quiet.close();
    }
  }
});
