// The default branch's head sightings follow the order of the ref reads that made them, across anonymous polls of a
// public repository and queries. A read whose head differs from the one recorded, and which overlapped the last read
// that saw the recorded head, cannot tell which head is newer: a new read decides. So a slow poll that read an older
// head can neither make that head current again nor drop the queued catch-up build of the head a later query read;
// and a request that started first but reached GitHub after the branch moved still records the newer head it saw.
import assert from "node:assert/strict";
import http from "node:http";
import { after, before, test } from "node:test";
import { LEGION, quickService, sharedGitHub, TOKEN, waitFor } from "./quick-service.mjs";

// The fake GitHub with legion public, as head-poll.test.mjs has it (a request with no credential for legion is passed on
// with the fixture's token). It can hold anonymous replies: while armed, each request with no credential is passed on
// at once and its whole reply is read, and the reply reaches the service only when the test calls release(). It can
// also hold a query's access check before GitHub sees it: while holdQuery, the next request with a credential from the
// service's access check (User-Agent git/codegraph-query) waits, and is passed on only when the test calls forward().
// held: the replies held now; heldRequests: the requests held now; anonymous: how many requests with no credential came.
async function holdingGitHub(gh) {
  const api = { armed: false, held: [], holdQuery: false, heldRequests: [], anonymous: 0 };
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
    const pass = (body) => {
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
      upstream.end(body);
    };
    const parts = [];
    req.on("data", (b) => parts.push(b));
    req.on("end", () => {
      const body = Buffer.concat(parts);
      if (!anonymous && api.holdQuery && headers["user-agent"] === "git/codegraph-query") {
        api.holdQuery = false;
        api.heldRequests.push(() => pass(body));
      } else pass(body);
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  api.base = `http://127.0.0.1:${server.address().port}`;
  api.release = () => {
    api.armed = false;
    for (const send of api.held.splice(0)) send();
  };
  api.forward = () => {
    api.holdQuery = false;
    for (const send of api.heldRequests.splice(0)) send();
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
  hub?.forward();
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

  // The held poll answers c2. Polls never overlap, so once two more requests with no credential came in (the next poll,
  // or a read that decides between c2 and c3, then the next poll), the held poll has ended.
  const polled = hub.anonymous;
  hub.release();
  await waitFor("the held poll to end", () => hub.anonymous >= polled + 2);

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
  const { queues } = q.service.status().builds;
  assert.deepEqual(
    [...queues.defaultFirst, ...queues.default].map((p) => p.commit),
    [c3],
    "c3, the one queued default-branch build"
  );
});

test("a request that started first but reached GitHub after the branch moved records the newer head it saw, and its build stays queued", async () => {
  const q2 = await quickService({ shared: { up: shared.up, gh: hub }, settings: { maxBuilds: 1 } });
  try {
    const { c2, c3 } = q2.up.commits;
    const head2 = () => q2.repoStatus().defaultBranch.heads.at(-1)?.commit;
    const prep2 = (commit) => q2.service.status().preparing.find((p) => p.commit === commit);
    q2.setMain(c2);
    // The first request's access check (its read of the default ref) is held before GitHub sees it.
    hub.holdQuery = true;
    const first = q2.ask("");
    await waitFor("the first request's ref read to be held", () => hub.heldRequests.length > 0);
    // A second request reads c2, records it, and its build takes the sole slot.
    const second = await q2.ask("");
    assert.equal(second.body.requestedCommit, c2, JSON.stringify(second.body));
    await q2.job(c2);
    assert.equal(head2(), c2);
    const mark = q2.lines().length;

    // main moves; only then does the first request's read reach GitHub, and it reads c3.
    q2.setMain(c3);
    hub.forward();
    const answered = await first;
    const dropped = () =>
      q2
        .lines()
        .slice(mark)
        .filter((l) => l.event === "build" && l.state === "dropped" && l.commit === c3);
    await waitFor(
      "c3's preparation to be queued or dropped",
      () => prep2(c3)?.state === "queued" || dropped().length > 0,
      30_000
    );
    assert.deepEqual(dropped(), [], "c3's catch-up build was dropped as superseded");
    assert.equal(head2(), c3, "the newer head c3 that the first request read was not recorded");
    assert.equal(answered.status, 202, JSON.stringify(answered.body));
    assert.equal(answered.body.requestedCommit, c3);
    const { queues } = q2.service.status().builds;
    assert.deepEqual(
      [...queues.defaultFirst, ...queues.default].map((p) => p.commit),
      [c3],
      "c3, the one queued default-branch build"
    );
  } finally {
    await q2.stop();
  }
});
