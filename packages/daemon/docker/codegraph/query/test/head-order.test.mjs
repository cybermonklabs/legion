// The default branch's head sightings follow the order of the ref reads that made them, across anonymous polls of a
// public repository and queries: a read whose reply arrives after a later read's head was recorded records nothing.
// So a slow poll that read an older head can neither make that head current again nor drop the queued catch-up build
// of the head a later query read.
import assert from "node:assert/strict";
import http from "node:http";
import { after, before, test } from "node:test";
import { LEGION, quickService, sharedGitHub, TOKEN, waitFor } from "./quick-service.mjs";

// The fake GitHub with legion public, as head-poll.test.mjs has it (a request with no credential for legion is passed on
// with the fixture's token), which can hold anonymous replies: while armed, each request with no credential is passed
// on at once and its whole reply is read, and the reply reaches the service only when the test calls release().
// held: the replies held now. anonymous: how many requests with no credential came in.
async function holdingGitHub(gh) {
  const api = { armed: false, held: [], anonymous: 0 };
  const server = http.createServer((req, res) => {
    const headers = { ...req.headers };
    delete headers.host;
    const anonymous = !headers.authorization;
    if (anonymous) {
      api.anonymous++;
      if (req.url.startsWith("/cybermonklabs/legion.git/"))
        headers.authorization = `Basic ${Buffer.from(`x-access-token:${TOKEN}`).toString("base64")}`;
    }
    const hold = anonymous && api.armed;
    const upstream = http.request(
      `${gh.base}${req.url}`,
      { method: req.method, headers },
      (reply) => {
        if (!hold) {
          res.writeHead(reply.statusCode, reply.headers);
          reply.pipe(res);
          return;
        }
        const parts = [];
        reply.on("data", (b) => parts.push(b));
        reply.on("end", () =>
          api.held.push(() => {
            res.writeHead(reply.statusCode, reply.headers);
            res.end(Buffer.concat(parts));
          })
        );
      }
    );
    upstream.on("error", () => res.destroy());
    req.pipe(upstream);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  api.base = `http://127.0.0.1:${server.address().port}`;
  api.release = () => {
    api.armed = false;
    for (const send of api.held.splice(0)) send();
  };
  api.close = () => new Promise((resolve) => server.close(resolve));
  return api;
}

let shared;
let hub;
let q;
before(async () => {
  shared = await sharedGitHub();
  hub = await holdingGitHub(shared.gh);
  q = await quickService({
    shared: { up: shared.up, gh: hub },
    settings: { publicRepos: [LEGION], headPollMs: 100, maxBuilds: 1 },
  });
});
after(async () => {
  hub?.release();
  await q?.stop();
  await hub?.close();
  await shared?.close();
});

const lastHead = () => q.repoStatus().defaultBranch.heads.at(-1)?.commit;
const preparing = (commit) => q.service.status().preparing.find((p) => p.commit === commit);

test("a poll that read an older head and answers after a query recorded a newer one changes neither the head nor the queue", async () => {
  const { c1, c2, c3 } = q.up.commits;
  q.setMain(c2);
  await waitFor("a poll to see c2", () => lastHead() === c2);

  // The sole build slot goes to an explicit commit, so the next default-branch head waits in the queue.
  assert.equal((await q.ask(c1)).status, 202);
  await q.job(c1);

  // A poll reads c2 now; its reply is held.
  hub.armed = true;
  await waitFor("a poll reply to be held", () => hub.held.length > 0);

  // main moves; a query reads c3 after that poll read c2, records it, and queues c3's catch-up build.
  q.setMain(c3);
  const asked = await q.ask("");
  assert.equal(asked.status, 202, JSON.stringify(asked.body));
  assert.equal(asked.body.requestedCommit, c3);
  await waitFor("c3's build to be queued", () => preparing(c3)?.state === "queued");
  assert.equal(lastHead(), c3);
  const mark = q.lines().length;

  // The held poll answers c2. The next poll starts only after the held one ended (polls never overlap).
  const polled = hub.anonymous;
  hub.release();
  await waitFor("the poll after the held one", () => hub.anonymous > polled);

  const since = q.lines().slice(mark);
  assert.deepEqual(
    since.filter((l) => l.event === "default-head" && l.commit === c2),
    [],
    "the held poll's older head c2 was recorded after the query's c3"
  );
  assert.deepEqual(
    since.filter((l) => l.event === "build" && l.state === "dropped" && l.commit === c3),
    [],
    "c3's queued catch-up build was dropped"
  );
  assert.equal(lastHead(), c3);
  assert.equal(preparing(c3)?.state, "queued", JSON.stringify(q.service.status().preparing));
  assert.deepEqual(
    q.service.status().builds.queues.default.map((p) => p.commit),
    [c3]
  );
});
