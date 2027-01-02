// Spec v45 R35's cutoff for the default branch is decided at the request: from the head sightings and the longest full
// build as they stand when the request arrives, and the request's start time. A build recorded, or time that passes,
// while the request's body arrives, while it is authorized, fetches the head and searches its ancestors changes nothing
// for that request; the next request decides by the new state (review findings H09, F01 and F01-body).
import assert from "node:assert/strict";
import diagnostics from "node:diagnostics_channel";
import fs from "node:fs";
import http from "node:http";
import { after, before, test } from "node:test";
import { ID, LEGION, quickService, sharedGitHub, TOKEN, waitFor } from "./quick-service.mjs";

let shared; // one upstream and fake GitHub for the file's services
before(async () => {
  shared = await sharedGitHub();
});
after(() => shared.close());

// Asks for the default branch and runs act while the request waits in its ancestor search; the request's reply.
async function askDuringSearch(q, act) {
  fs.writeFileSync(q.gitGate.armed, "");
  const pending = q.ask("");
  await waitFor("the ancestor search", () => fs.existsSync(q.gitGate.waiting), 30_000);
  fs.rmSync(q.gitGate.armed);
  act();
  fs.writeFileSync(q.gitGate.go, "");
  const r = await pending;
  fs.rmSync(q.gitGate.waiting);
  fs.rmSync(q.gitGate.go);
  return r;
}

// A proxy in front of the fake GitHub that, while armed, holds each request of the service's access check (its own
// ls-refs call, user agent git/codegraph-query; git's own fetches pass) until released.
async function accessGate(target) {
  const gate = { armed: false, held: null };
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", async () => {
      if (gate.armed && req.headers["user-agent"] === "git/codegraph-query")
        await new Promise((resolve) => {
          gate.held = resolve;
        });
      const up = http.request(
        new URL(req.url, target),
        { method: req.method, headers: req.headers },
        (r) => {
          res.writeHead(r.statusCode, r.headers);
          r.pipe(res);
        }
      );
      up.on("error", () => res.destroy());
      up.end(Buffer.concat(chunks));
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return { gate, base: `http://127.0.0.1:${server.address().port}`, close: () => server.close() };
}

// Asks for the default branch and runs act while the request waits in its access check; the request's reply.
async function askDuringAccess(q, proxy, act) {
  proxy.gate.armed = true;
  const pending = q.ask("");
  await waitFor("the access check", () => proxy.gate.held !== null, 30_000);
  proxy.gate.armed = false;
  act();
  proxy.gate.held();
  proxy.gate.held = null;
  return pending;
}

// Asks for the default branch with its body sent in two parts, and runs act once the server has the request and
// before the body's second part is sent; the request's reply.
async function askDuringBody(q, act) {
  const body = Buffer.from(JSON.stringify({ repo: LEGION, ref: "", argv: ["files"] }));
  let arrived = false;
  const onStart = ({ request }) => {
    if (request.method === "POST" && request.url === "/v1/query") arrived = true;
  };
  diagnostics.subscribe("http.server.request.start", onStart);
  try {
    let req;
    const reply = new Promise((resolve, reject) => {
      req = http.request(
        `${q.base}/v1/query`,
        {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            "Content-Length": String(body.length),
            Authorization: `Bearer ${TOKEN}`,
          },
        },
        (res) => {
          const chunks = [];
          res.on("data", (c) => chunks.push(c));
          res.on("end", () =>
            resolve({
              status: res.statusCode,
              body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
            })
          );
        }
      );
      req.on("error", reject);
    });
    const half = Math.floor(body.length / 2);
    req.write(body.subarray(0, half));
    await waitFor("the request at the server", () => arrived, 30_000);
    act();
    req.end(body.subarray(half));
    return await reply;
  } finally {
    diagnostics.unsubscribe("http.server.request.start", onStart);
  }
}

// c2 is the ready default head, then main moves to c3, which is not ready; the clock then moves on by advanceMs.
async function movedHead(t, advanceMs) {
  const q = await quickService({ shared, gateGit: true });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  q.install(c2, "tree-c2");
  assert.equal((await q.ask("")).body.commit, c2, "c2 is seen as the default head");
  q.setMain(c3);
  q.clock.offset += advanceMs;
  return { q, c2, c3 };
}

test("a longer build recorded during the request does not let an ancestor outside the bound at the request answer", async (t) => {
  // 1,900 s after c2's last sight: outside 2 x 900 s (the initial build time) when the request reads the head.
  const { q, c2, c3 } = await movedHead(t, 1_900_000);
  const r = await askDuringSearch(q, () =>
    q.service.store.noteBuild(ID, { commit: c3, ms: 2_000_000 })
  );
  assert.deepEqual(
    [r.status, r.body.state, r.body.requestedCommit],
    [202, "preparing", c3],
    JSON.stringify(r.body)
  );
  // The next request reads the head after the longer build: c2 is within 2 x 2,000 s for it.
  const next = await q.ask("");
  assert.deepEqual(
    [next.status, next.body.commit, next.body.requestedCommit],
    [200, c2, c3],
    JSON.stringify(next.body)
  );
});

test("time that passes during the request does not expire an ancestor that was within the bound at the request", async (t) => {
  // 1,000 s after c2's last sight: within 2 x 900 s when the request reads the head; 2,000 s by the search's end.
  const { q, c2, c3 } = await movedHead(t, 1_000_000);
  const r = await askDuringSearch(q, () => {
    q.clock.offset += 1_000_000;
  });
  assert.deepEqual(
    [r.status, r.body.commit, r.body.requestedCommit],
    [200, c2, c3],
    JSON.stringify(r.body)
  );
  // The next request starts 2,000 s after c2's last sight: outside the bound.
  const next = await q.ask("");
  assert.deepEqual([next.status, next.body.requestedCommit], [202, c3], JSON.stringify(next.body));
});

test("a longer build recorded during the access check does not let an ancestor outside the bound at the request answer", async (t) => {
  const proxy = await accessGate(shared.gh.base);
  t.after(proxy.close);
  const q = await quickService({ shared, settings: { gitBase: proxy.base } });
  t.after(q.stop);
  const { c2, c3 } = q.up.commits;
  q.setMain(c2);
  q.install(c2, "tree-c2");
  assert.equal((await q.ask("")).body.commit, c2, "c2 is seen as the default head");
  q.setMain(c3);
  // 1,900 s after c2's last sight: outside 2 x 900 s (the initial build time) when the request arrives.
  q.clock.offset += 1_900_000;
  const r = await askDuringAccess(q, proxy, () =>
    q.service.store.noteBuild(ID, { commit: c3, ms: 2_000_000 })
  );
  assert.deepEqual(
    [r.status, r.body.state, r.body.requestedCommit],
    [202, "preparing", c3],
    JSON.stringify(r.body)
  );
  // The control: the next request arrives after the longer build, so c2 is within 2 x 2,000 s for it.
  const next = await q.ask("");
  assert.deepEqual(
    [next.status, next.body.commit, next.body.requestedCommit],
    [200, c2, c3],
    JSON.stringify(next.body)
  );
});

test("a longer build recorded while the request's body arrives does not let an ancestor outside the bound at the request answer", async (t) => {
  // 1,900 s after c2's last sight: outside 2 x 900 s (the initial build time) when the request arrives.
  const { q, c2, c3 } = await movedHead(t, 1_900_000);
  const r = await askDuringBody(q, () =>
    q.service.store.noteBuild(ID, { commit: c3, ms: 2_000_000 })
  );
  assert.deepEqual(
    [r.status, r.body.state, r.body.requestedCommit],
    [202, "preparing", c3],
    JSON.stringify(r.body)
  );
  // The control: the next request arrives after the longer build, so c2 is within 2 x 2,000 s for it.
  const next = await q.ask("");
  assert.deepEqual(
    [next.status, next.body.commit, next.body.requestedCommit],
    [200, c2, c3],
    JSON.stringify(next.body)
  );
});
