import { expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { request as httpRequest } from "node:http";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { roleToken } from "@legion/contracts";

import type { FakeInterest, FakeSession } from "../agents";
import { withoutHarnessPort } from "../harness-ports";

// The fake Envoy is the browser harness's own fixture (e2e/fake-envoy.ts) and no browser varies
// it, so these tests run here: each starts a fake of its own on a port of its own rather than
// reseeding the listener a browser run shares. With the fake Envoy port unset under every name
// this stack carries it under, the fake binds a port the OS chooses, and the test reads it from
// the fake's listening line. The fake is a `bun` process of its own, as the harness starts it,
// and this file asks with `Bun.fetch`, which is also what the global `fetch` is here: this half
// loads no preload and registers no DOM, so nothing puts happy-dom's `fetch` on globalThis.
const fakeEnvoyModule = fileURLToPath(new URL("../fake-envoy.ts", import.meta.url));

/** A fake Envoy of the test's own, listening, and the way to stop it. It is started with no bus,
 *  whatever the shell running the tests exported, so no claim a test asks for reaches a NATS
 *  server another stack's Dispatch reads. */
async function startFakeEnvoy(): Promise<{
  origin: string;
  port: number;
  stop: () => Promise<void>;
}> {
  const env = withoutHarnessPort("fakeEnvoy");
  delete env.DISPATCH_E2E_NATS_URLS;
  const fake = spawn("bun", [fakeEnvoyModule], { env, stdio: ["ignore", "pipe", "inherit"] });
  const exited = once(fake, "exit");
  const stop = async () => {
    fake.kill();
    await exited;
  };
  try {
    const ready = Promise.withResolvers<number>();
    let output = "";
    fake.stdout.setEncoding("utf8");
    fake.stdout.on("data", (chunk: string) => {
      output += chunk;
      const listening = /fake envoy listener on 127\.0\.0\.1:(\d+)\n/.exec(output);
      if (listening !== null) ready.resolve(Number(listening[1]));
    });
    fake.once("exit", (code) => {
      ready.reject(new Error(`the fake Envoy exited ${code} before it listened: ${output}`));
    });
    fake.once("error", ready.reject);
    const port = await ready.promise;
    return { origin: `http://127.0.0.1:${port}`, port, stop };
  } catch (error) {
    await stop();
    throw error;
  }
}

/** A fixture write to the fake listening at `origin`: a PUT, or the PATCH that changes one seeded
 *  session (`/__fixture/sessions/<id>`). */
function putFixture(
  origin: string,
  path: string,
  body: unknown,
  method: "PUT" | "PATCH" = "PUT"
): Promise<Response> {
  return Bun.fetch(`${origin}${path}`, {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method,
  });
}

test("an interests seed whose body arrives during a session reseed is kept", async () => {
  const { origin, port, stop } = await startFakeEnvoy();
  try {
    // The interests PUT's headers go first and its body last, with a whole session reseed in
    // between: `conversation.e2e.ts` and `inbox.e2e.ts` send the two seeds at once, and a client
    // that splits a request's headers from its body puts the reseed inside the handler's await.
    const interests: FakeInterest[] = [{ session_id: "e2e-interest", topics: ["dispatch.CORE"] }];
    const body = JSON.stringify(interests);
    const answered = Promise.withResolvers<number>();
    const interestsPut = httpRequest(
      {
        headers: { "Content-Length": Buffer.byteLength(body), "Content-Type": "application/json" },
        host: "127.0.0.1",
        method: "PUT",
        path: "/__fixture/interests",
        port,
      },
      (response) => {
        response.resume();
        response.on("end", () => answered.resolve(response.statusCode ?? 0));
      }
    ).on("error", answered.reject);
    interestsPut.flushHeaders();
    // Long enough for the fixture to have entered the handler and be waiting on the body. A
    // reseed that lands before the handler starts cannot show the loss, so too short a wait
    // passes a broken fixture, never fails a sound one.
    await sleep(100);
    const sessions: FakeSession[] = [{ session_id: "e2e-reseeded", title: "Reseeded" }];
    const reseed = await putFixture(origin, "/__fixture/sessions", sessions);
    expect(reseed.status).toBe(200);
    interestsPut.end(body);
    expect(await answered.promise).toBe(200);

    const stored = await Bun.fetch(`${origin}/v1/interests/`);
    expect(await stored.json()).toEqual(interests);
  } finally {
    await stop();
  }
});

// The refilling answer carries the real listener's `Retry-After: 5` (writeListRefilling) unless a
// test sets its own with the state: a row that waits through several refilling reads waits each
// one's two retries, and only the row pinning what Dispatch passes on needs the listener's 5. The
// figure outlives a session reseed, as the state does, and a value no header can carry is refused.
test("the refilling list answer carries Retry-After 5 unless a test set its own", async () => {
  const { origin, stop } = await startFakeEnvoy();
  const reads = () =>
    Promise.all([Bun.fetch(`${origin}/v1/sessions`), Bun.fetch(`${origin}/v1/interests/`)]);
  try {
    expect((await putFixture(origin, "/__fixture/lists", { state: "refilling" })).status).toBe(200);
    const listener = await reads();
    expect(listener.map((answer) => answer.status)).toEqual([503, 503]);
    expect(listener.map((answer) => answer.headers.get("Retry-After"))).toEqual(["5", "5"]);
    expect(await listener[0].json()).toMatchObject({ code: "refilling" });

    const set = await putFixture(origin, "/__fixture/lists", {
      retry_after_seconds: 1,
      state: "refilling",
    });
    expect(await set.json()).toEqual({ retry_after_seconds: 1, state: "refilling" });
    expect((await reads()).map((answer) => answer.headers.get("Retry-After"))).toEqual(["1", "1"]);
    const sessions: FakeSession[] = [{ session_id: "planner", title: "Planner" }];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    expect((await reads()).map((answer) => answer.headers.get("Retry-After"))).toEqual(["1", "1"]);

    for (const refused of [0, 1.5, -1, "1"]) {
      const answer = await putFixture(origin, "/__fixture/lists", {
        retry_after_seconds: refused,
        state: "refilling",
      });
      expect(answer.status).toBe(400);
    }
    expect((await reads()).map((answer) => answer.headers.get("Retry-After"))).toEqual(["1", "1"]);

    // Set back to the listener's own figure by a state that names none.
    expect((await putFixture(origin, "/__fixture/lists", { state: "refilling" })).status).toBe(200);
    expect((await reads()).map((answer) => answer.headers.get("Retry-After"))).toEqual(["5", "5"]);
  } finally {
    await stop();
  }
});

// The three filtered reads the real listener serves, which Dispatch's subscriber routes make: the
// session list by `ids` lists the named sessions alone, and none for no ids; the interest list by
// `subject` lists the rows with a topic that delivers the subject, a form of the topic matching
// (`*` one token, `>` the rest), each narrowed to those topics; and one session's interest by
// `subject` narrows its row so, to no topic where none matches. A read without its filter answers
// whole.
test("the session read by ids and the interest reads by subject answer as the real listener's", async () => {
  const { origin, stop } = await startFakeEnvoy();
  const read = async <T>(path: string): Promise<T> => {
    const answer = await Bun.fetch(`${origin}${path}`);
    expect(answer.status).toBe(200);
    return (await answer.json()) as T;
  };
  const listed = async (query: string) =>
    (await read<{ session_id: string }[]>(`/v1/sessions${query}`)).map((row) => row.session_id);
  try {
    const sessions: FakeSession[] = [
      { session_id: "planner", title: "Planner" },
      { session_id: "reviewer", title: "Reviewer" },
      { session_id: "writer", title: "Writer" },
    ];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    expect(await listed("?include=unresponsive")).toEqual(["planner", "reviewer", "writer"]);
    expect(await listed("?ids=writer,%20planner,,absent&include=unresponsive")).toEqual([
      "planner",
      "writer",
    ]);
    expect(await listed("?ids=")).toEqual([]);

    const legacy = "notifications.dispatch.issue.CORE-1.>";
    const project = "notifications.dispatch.issue.CORE.CORE-1.>";
    const planner: FakeInterest = {
      session_id: "planner",
      topics: [legacy, "notifications.team.planner.>"],
    };
    const interests: FakeInterest[] = [
      planner,
      { session_id: "reviewer", topics: [project, "notifications.dispatch.issue.*.marker"] },
      { session_id: "writer", topics: ["notifications.dispatch.issue.CORE-2.>"] },
    ];
    expect((await putFixture(origin, "/__fixture/interests", interests)).status).toBe(200);
    const subject = encodeURIComponent("notifications.dispatch.issue.CORE-1.marker");
    expect(await read<FakeInterest[]>(`/v1/interests/?subject=${subject}`)).toEqual([
      { session_id: "planner", topics: [legacy] },
      { session_id: "reviewer", topics: [project, "notifications.dispatch.issue.*.marker"] },
    ]);
    expect(await read<FakeInterest[]>("/v1/interests/")).toEqual(interests);
    expect(await read<FakeInterest>(`/v1/interests/planner?subject=${subject}`)).toEqual({
      session_id: "planner",
      topics: [legacy],
    });
    expect(await read<FakeInterest>(`/v1/interests/writer?subject=${subject}`)).toEqual({
      session_id: "writer",
      topics: [],
    });
    expect(await read<FakeInterest>("/v1/interests/planner")).toEqual(planner);
  } finally {
    await stop();
  }
});

/** A send to `target` as Dispatch's listener client writes one, under `key`, asking for a
 *  session that is running now when `connectedOnly` is set. */
function send(origin: string, target: string, key: string, connectedOnly = false) {
  return Bun.fetch(`${origin}/v1/messages/send`, {
    body: JSON.stringify({
      expects_reply: false,
      idempotency_key: key,
      message: "Report status.",
      payload: "{}",
      source: "dispatch",
      target_session: target,
      urgency: "normal",
      ...(connectedOnly ? { connected_only: true } : {}),
    }),
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
}

// A stopped session is one the listener knows only by its known-session record: the per-session
// route answers it only to a read with `stopped` in its `include=` list
// (`include=unresponsive,stopped`, as Dispatch's delivery read asks), a send to it is stored and
// answered 200 `state: "stopped"` beside `recipient_state: "gone"`, and a send that asked for a
// running session is refused 409 with nothing stored. An entry still in place whose plugin has
// gone - the probe's no-responders - answers `stopped` with its own age's state.
test("a stopped session is read only with stopped in include=, and a send to it is stored, or refused under connected_only", async () => {
  const { origin, stop } = await startFakeEnvoy();
  try {
    const sessions: FakeSession[] = [
      { capabilities: ["steer"], session_id: "stopped", title: "Stopped" },
      { capabilities: ["steer"], session_id: "crashed", title: "Crashed" },
    ];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    expect(
      (await putFixture(origin, "/__fixture/sessions/stopped", { stopped: true }, "PATCH")).status
    ).toBe(200);

    const read = (query: string) => Bun.fetch(`${origin}/v1/registry/stopped${query}`);
    expect((await read("")).status).toBe(404);
    expect((await read("?include=unresponsive")).status).toBe(404);
    const known = await read("?include=unresponsive,stopped");
    expect(known.status).toBe(200);
    expect(await known.json()).toEqual({
      capabilities: ["steer"],
      last_seen: expect.any(Number),
      session_id: "stopped",
      state: "stopped",
      title: "Stopped",
      topics: [],
    });
    // The list holds the sessions that are running, whatever a caller asks for.
    const listed = await Bun.fetch(`${origin}/v1/sessions?include=unresponsive,stopped`);
    expect(await listed.json()).toMatchObject([{ session_id: "crashed", state: "live" }]);

    const queued = await send(origin, "stopped", "key-1");
    expect(queued.status).toBe(200);
    expect(await queued.json()).toEqual({
      event_id: "envelope-1",
      last_seen: expect.any(Number),
      recipient: "stopped",
      recipient_state: "gone",
      state: "stopped",
    });
    const refused = await send(origin, "stopped", "key-2", true);
    expect(refused.status).toBe(409);
    expect(await refused.json()).toEqual({ error: "the session is stopped" });

    // The entry the registry still reads live, whose send finds no plugin.
    expect(
      (await putFixture(origin, "/__fixture/sessions/crashed", { send_state: "stopped" }, "PATCH"))
        .status
    ).toBe(200);
    expect((await Bun.fetch(`${origin}/v1/registry/crashed`)).status).toBe(200);
    const crashed = await send(origin, "crashed", "key-3");
    expect(crashed.status).toBe(200);
    expect(await crashed.json()).toMatchObject({ recipient_state: "live", state: "stopped" });
    expect((await send(origin, "crashed", "key-4", true)).status).toBe(409);

    // Started again, the session is a running one on every route.
    expect(
      (await putFixture(origin, "/__fixture/sessions/stopped", { stopped: false }, "PATCH")).status
    ).toBe(200);
    expect((await read("")).status).toBe(200);
    const sent = await send(origin, "stopped", "key-5", true);
    expect(sent.status).toBe(200);
    expect(await sent.json()).toMatchObject({ recipient_state: "live", state: "connected" });
  } finally {
    await stop();
  }
});

/** The Dispatch post a role publish here delivers, named as Dispatch's store names a message: by
 *  its kind and its UUID in lower case. */
const DELIVERED_POST = { id: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c", kind: "message" } as const;

/** A role publish as Dispatch's listener client writes one for a role it keeps a message for,
 *  under a key of the role's own, with `fields` added to it or written over its own: Dispatch's
 *  own names no source session, sets `keep` and names the post it delivers (`dispatch_post`). */
function publish(origin: string, role: string, fields: Record<string, unknown> = {}) {
  return Bun.fetch(`${origin}/v1/messages/publish`, {
    body: JSON.stringify({
      expects_reply: "optional",
      idempotency_key: `key-${role}`,
      message: "Who planned this?",
      payload: "{}",
      source: "dispatch",
      topic: `notifications.role.${role}`,
      ...fields,
    }),
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
}

// The publish route for a role topic, as Dispatch uses it to keep a message for a Legion role no
// live session holds while the role's read says its project answers
// (packages/envoy/cmd/listener/confirmed.go roleSend): a role no live session holds keeps
// Dispatch's publish of a post, answered 202 `kept` with the end of its hour, unless the publish
// asked `keep: false`, which keeps nothing and is the role lookup's 404; a role a live session
// holds takes it, answered 200 naming that holder. Every publish is recorded.
test("a role publish is kept while no live session holds the role, and every publish is recorded", async () => {
  const { origin, stop } = await startFakeEnvoy();
  try {
    const planner = roleToken("e2elegion", "E2E-2", "planner");
    const reviewer = roleToken("e2elegion", "E2E-2", "reviewer");
    const sessions: FakeSession[] = [{ roles: [reviewer], session_id: "holder", title: "Holder" }];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);

    const before = Date.now();
    const kept = await publish(origin, planner, { dispatch_post: DELIVERED_POST, keep: true });
    expect(kept.status).toBe(202);
    const keptAnswer = (await kept.json()) as Record<string, unknown>;
    expect(keptAnswer).toEqual({
      event_id: "publish-1",
      kept: true,
      kept_reason: "unclaimed",
      kept_until: expect.any(Number),
      topic: `notifications.role.${planner}`,
    });
    expect(Number(keptAnswer.kept_until)).toBeGreaterThanOrEqual(before + 3_600_000);
    const refused = await publish(origin, planner, { dispatch_post: DELIVERED_POST, keep: false });
    expect(refused.status).toBe(404);
    expect(await refused.json()).toEqual({
      claim_revision: 0,
      error: `no holder for role ${planner}`,
      reason: "unclaimed",
    });
    const delivered = await publish(origin, reviewer);
    expect(delivered.status).toBe(200);
    expect(await delivered.json()).toEqual({
      event_id: "publish-3",
      holder: "holder",
      holder_state: "live",
      topic: `notifications.role.${reviewer}`,
    });
    expect(
      (
        await Bun.fetch(`${origin}/v1/messages/publish`, {
          body: JSON.stringify({ message: "m", topic: "notifications.team.ops" }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        })
      ).status
    ).toBe(400);

    const recorded = await Bun.fetch(`${origin}/__fixture/publishes`);
    expect(await recorded.json()).toMatchObject([
      {
        dispatch_post: DELIVERED_POST,
        idempotency_key: `key-${planner}`,
        keep: true,
        topic: `notifications.role.${planner}`,
      },
      { dispatch_post: DELIVERED_POST, keep: false, topic: `notifications.role.${planner}` },
      { topic: `notifications.role.${reviewer}` },
      { topic: "notifications.team.ops" },
    ]);
  } finally {
    await stop();
  }
});

/** The fake's answer to a read of `path`, its status and its body. */
async function readAt(origin: string, path: string) {
  const answer = await Bun.fetch(`${origin}${path}`);
  return { body: (await answer.json()) as Record<string, unknown>, status: answer.status };
}

// The role lookup's 404 of a role no live session holds says whether a Legion daemon takes a send
// for it (listenerwire.RoleRefusal.Answering): `answering: true` for a Legion role token while the
// Legion projects answer, whether nobody claims the role or its holder is not live, and no
// `answering` key at all otherwise, as the real 404 leaves a false out. A role that is no Legion
// role token has no Legion project to answer for it, and the publish route's 404 never carries
// the key. The flag outlives a session reseed, and a value that is not a boolean is refused.
test("the role lookup's no-holder 404 says answering while the Legion projects answer, and leaves it out otherwise", async () => {
  const { origin, stop } = await startFakeEnvoy();
  try {
    const planner = roleToken("e2elegion", "E2E-4", "planner");
    const reviewer = roleToken("e2elegion", "E2E-4", "reviewer");
    const sessions: FakeSession[] = [{ roles: [reviewer], session_id: "silent", title: "Silent" }];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    const lapse = { state: "unresponsive" };
    expect((await putFixture(origin, "/__fixture/sessions/silent", lapse, "PATCH")).status).toBe(
      200
    );
    const lookup = (role: string) => readAt(origin, `/v1/roles/${role}`);

    // Control: while the projects do not answer, neither 404 carries the key.
    for (const role of [planner, reviewer]) {
      const { body, status } = await lookup(role);
      expect(status).toBe(404);
      expect(body).not.toHaveProperty("answering");
    }

    const answering = await putFixture(origin, "/__fixture/legion-answering", { answering: true });
    expect(await answering.json()).toEqual({ answering: true });
    expect(await lookup(planner)).toEqual({
      body: {
        answering: true,
        claim_revision: 0,
        error: `no holder for role ${planner}`,
        reason: "unclaimed",
      },
      status: 404,
    });
    expect(await lookup(reviewer)).toMatchObject({
      body: { answering: true, code: "holder_lapsed", holder: "silent" },
      status: 404,
    });
    const notLegion = await lookup("nobody-holds");
    expect(notLegion.status).toBe(404);
    expect(notLegion.body).not.toHaveProperty("answering");
    const refused = await publish(origin, planner, { dispatch_post: DELIVERED_POST, keep: false });
    expect(refused.status).toBe(404);
    expect(await refused.json()).not.toHaveProperty("answering");

    expect((await putFixture(origin, "/__fixture/sessions", [])).status).toBe(200);
    expect((await lookup(planner)).body).toMatchObject({ answering: true });
    expect(
      (await putFixture(origin, "/__fixture/legion-answering", { answering: false })).status
    ).toBe(200);
    expect((await lookup(planner)).body).not.toHaveProperty("answering");
    expect(
      (await putFixture(origin, "/__fixture/legion-answering", { answering: "yes" })).status
    ).toBe(400);
  } finally {
    await stop();
  }
});

// The per-session read's 404 of a Legion agent that has gone says that a send to it would now go
// to its daemon (listenerwire.NoLiveSessionRefusal.Handoff), by the test the send applies: the
// session is a Legion agent's (`legion_agent`), the Legion projects answer, and it has gone, its
// record absent or known only by its known-session record. Such a send is handed off, answered 200
// with the session as recipient, `recipient_state: "gone"` and no `state`, unless it asked for a
// running session. Short of any of the three, the 404 has no `handoff` key and the send is
// answered as before: a session that is not a Legion agent's, an agent past the live window that
// has not gone, and every session while the projects do not answer. A reseed clears the mark.
test("a gone Legion agent's 404 says handoff while the Legion projects answer, and a send to it is handed off", async () => {
  const { origin, stop } = await startFakeEnvoy();
  try {
    const sessions: FakeSession[] = [
      { session_id: "agent", title: "Agent" },
      { session_id: "stopped-agent", title: "Stopped agent" },
      { session_id: "quiet-agent", title: "Quiet agent" },
      { session_id: "person", title: "Person" },
    ];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    const patch = (id: string, body: Record<string, unknown>) =>
      putFixture(origin, `/__fixture/sessions/${id}`, body, "PATCH");
    const marked = await patch("agent", { legion_agent: true, record: "absent" });
    expect(await marked.json()).toMatchObject({ legion_agent: true, record: "absent" });
    expect((await patch("stopped-agent", { legion_agent: true, stopped: true })).status).toBe(200);
    expect((await patch("quiet-agent", { legion_agent: true, state: "unresponsive" })).status).toBe(
      200
    );
    expect((await patch("person", { record: "absent" })).status).toBe(200);
    const read = (id: string, query = "") => readAt(origin, `/v1/registry/${id}${query}`);
    const withoutHandoff = async (ids: string[]) => {
      for (const id of ids) {
        const { body, status } = await read(id);
        expect(status).toBe(404);
        expect(body).not.toHaveProperty("handoff");
      }
    };

    // Control: while the projects do not answer, no 404 carries the key and the gone agent's send
    // is refused.
    await withoutHandoff(["agent", "stopped-agent", "quiet-agent", "person"]);
    expect((await send(origin, "agent", "key-1")).status).toBe(404);

    expect(
      (await putFixture(origin, "/__fixture/legion-answering", { answering: true })).status
    ).toBe(200);
    for (const id of ["agent", "stopped-agent"]) {
      expect(await read(id)).toEqual({
        body: { error: `no live session ${id}`, handoff: true },
        status: 404,
      });
    }
    expect((await read("stopped-agent", "?include=unresponsive,stopped")).body).toMatchObject({
      state: "stopped",
    });
    await withoutHandoff(["quiet-agent", "person"]);

    const handed = await send(origin, "agent", "key-2");
    expect(handed.status).toBe(200);
    expect(await handed.json()).toEqual({
      event_id: "envelope-2",
      recipient: "agent",
      recipient_state: "gone",
    });
    expect(await (await send(origin, "agent", "key-2")).json()).toMatchObject({
      duplicate: true,
      recipient_state: "gone",
    });
    expect(await (await send(origin, "stopped-agent", "key-3")).json()).toEqual({
      event_id: "envelope-4",
      recipient: "stopped-agent",
      recipient_state: "gone",
    });
    // A send that asked for a running session is not handed off.
    expect((await send(origin, "stopped-agent", "key-4", true)).status).toBe(409);
    expect((await send(origin, "agent", "key-5", true)).status).toBe(404);
    expect((await send(origin, "person", "key-6")).status).toBe(404);

    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    expect((await patch("agent", { record: "absent" })).status).toBe(200);
    await withoutHandoff(["agent"]);
  } finally {
    await stop();
  }
});

/** The end of the listener's no-holder error for a role publish that names no source session and
 *  delivers no Dispatch post (`noSourceSessionNotKept` in
 *  packages/envoy/cmd/listener/confirmed.go). */
const NOTHING_KEPT =
  "; nothing was kept, because the publish names no source_session: " +
  "a kept copy that no session took within its hour would expire with no notice to its sender";

// A publish that names no source session is kept for a role no live session holds only when it
// delivers a Dispatch post (packages/envoy/cmd/listener/confirmed.go roleSend.keepTellsNobody):
// without one, no dead letter could tell anyone its copy's hour ended, so it keeps nothing and is
// answered the no-holder 404 - unclaimed, or holder_lapsed for a holder that is not live - its
// error saying why, which is what a Dispatch that stopped sending the post would be answered. A
// publish naming its sender's session is kept as before. A publish that asks `keep: false` keeps
// nothing whatever it delivers, and is answered the same no-holder 404 with no such ending. A post
// the route does not take - on a topic that is not a role's, from a source other than dispatch,
// beside a source_session, or naming no comment or message by its lower-case UUID - is refused
// 400 naming dispatch_post (packages/envoy/cmd/listener/api.go refuseDispatchPost). Every publish
// is recorded.
test("a role publish naming no source session is kept only for a Dispatch post, and a post the route does not take is refused", async () => {
  const { origin, stop } = await startFakeEnvoy();
  try {
    const planner = roleToken("e2elegion", "E2E-3", "planner");
    const reviewer = roleToken("e2elegion", "E2E-3", "reviewer");
    const sessions: FakeSession[] = [{ roles: [reviewer], session_id: "silent", title: "Silent" }];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    const lastSeen = 1762000000000;
    const lapse = { last_seen: lastSeen, state: "unresponsive" };
    expect((await putFixture(origin, "/__fixture/sessions/silent", lapse, "PATCH")).status).toBe(
      200
    );

    const unclaimed = await publish(origin, planner, { keep: true });
    expect(unclaimed.status).toBe(404);
    expect(await unclaimed.json()).toEqual({
      claim_revision: 0,
      error: `no holder for role ${planner}${NOTHING_KEPT}`,
      reason: "unclaimed",
    });
    const lapsed = await publish(origin, reviewer);
    expect(lapsed.status).toBe(404);
    expect(await lapsed.json()).toEqual({
      claim_released: false,
      error: `role ${reviewer} holder silent lapsed; claim retained (last seen ${lastSeen})${NOTHING_KEPT}`,
      holder: "silent",
      holder_state: "unresponsive",
      last_seen: lastSeen,
      reason: "holder_lapsed",
    });
    const notKept = await publish(origin, reviewer, { dispatch_post: DELIVERED_POST, keep: false });
    expect(notKept.status).toBe(404);
    expect(await notKept.json()).toEqual({
      claim_released: false,
      error: `role ${reviewer} holder silent lapsed; claim retained (last seen ${lastSeen})`,
      holder: "silent",
      holder_state: "unresponsive",
      last_seen: lastSeen,
      reason: "holder_lapsed",
    });

    const agent = await publish(origin, planner, { source: "agent", source_session: "sender" });
    expect(agent.status).toBe(202);
    expect(await agent.json()).toMatchObject({ kept: true, kept_reason: "unclaimed" });
    const comment = { ...DELIVERED_POST, kind: "comment" };
    const keptComment = await publish(origin, planner, { dispatch_post: comment });
    expect(keptComment.status).toBe(202);
    expect(await keptComment.json()).toMatchObject({ kept: true, kept_reason: "unclaimed" });
    const keptMessage = await publish(origin, reviewer, { dispatch_post: DELIVERED_POST });
    expect(keptMessage.status).toBe(202);
    expect(await keptMessage.json()).toMatchObject({
      holder: "silent",
      holder_state: "unresponsive",
      kept: true,
      kept_reason: "holder_lapsed",
    });

    const notAPost = (kind: string, id: string) =>
      `dispatch_post names no Dispatch post: its kind must be comment or message and its id a UUID in lower case, not kind "${kind}" and id "${id}"`;
    const upperCase = DELIVERED_POST.id.toUpperCase();
    const refusals: [Record<string, unknown>, string][] = [
      [
        { dispatch_post: DELIVERED_POST, topic: "notifications.team.ops" },
        "dispatch_post is taken only on a publish to a role's topic (notifications.role.<role>)",
      ],
      [
        { dispatch_post: DELIVERED_POST, source: "agent" },
        "dispatch_post is taken only on a publish whose source is dispatch",
      ],
      [
        { dispatch_post: DELIVERED_POST, source_session: "sender" },
        "dispatch_post is taken only on a publish that names no source_session",
      ],
      [
        { dispatch_post: { id: DELIVERED_POST.id, kind: "issue" } },
        notAPost("issue", DELIVERED_POST.id),
      ],
      [{ dispatch_post: { id: upperCase, kind: "message" } }, notAPost("message", upperCase)],
      [{ dispatch_post: {} }, notAPost("", "")],
    ];
    for (const [fields, error] of refusals) {
      const refused = await publish(origin, planner, fields);
      expect(refused.status).toBe(400);
      expect(await refused.json()).toEqual({ error, expected: ["dispatch_post"] });
    }

    const recorded = await Bun.fetch(`${origin}/__fixture/publishes`);
    expect(await recorded.json()).toHaveLength(6 + refusals.length);
  } finally {
    await stop();
  }
});

test("a role claim on the bus names the live holder the role lookup answers, and a listener with no bus writes none", async () => {
  const { origin, stop } = await startFakeEnvoy();
  try {
    const sessions: FakeSession[] = [
      { capabilities: ["steer"], roles: ["shared"], session_id: "first", title: "First" },
      { capabilities: ["steer"], roles: ["shared"], session_id: "second", title: "Second" },
    ];
    expect((await putFixture(origin, "/__fixture/sessions", sessions)).status).toBe(200);
    const claim = (role: string, method: "PUT" | "DELETE" = "PUT") =>
      Bun.fetch(`${origin}/__fixture/role-claims/${role}`, { method });
    const lookup = async () => (await Bun.fetch(`${origin}/v1/roles/shared`)).json();

    // A role no running session holds has no holder to claim it for, bus or none.
    const unheld = await claim("nobody-holds");
    expect(unheld.status).toBe(404);
    expect(await unheld.json()).toEqual({ error: "no live holder for role nobody-holds" });
    // A held role is refused without a bus, writing nothing, and the lookup answers as before.
    const noBus = { error: "this listener has no bus: DISPATCH_E2E_NATS_URLS is unset" };
    const refused = await claim("shared");
    expect(refused.status).toBe(409);
    expect(await refused.json()).toEqual(noBus);
    expect(await lookup()).toMatchObject({ holder: "first" });
    // The holder a claim names is the one the lookup answers, which moves once the first stops.
    expect(
      (await putFixture(origin, "/__fixture/sessions/first", { live: false }, "PATCH")).status
    ).toBe(200);
    expect(await lookup()).toMatchObject({ holder: "second" });
    const release = await claim("shared", "DELETE");
    expect(release.status).toBe(409);
    expect(await release.json()).toEqual(noBus);
    // The read of what the outbox published is refused the same way, whatever it narrows to: a
    // bus row on a stack with no bus must fail on it, never read it as nothing sent.
    for (const path of ["/__fixture/bus-frames", "/__fixture/bus-frames?session=first"]) {
      const frames = await Bun.fetch(`${origin}${path}`);
      expect(frames.status).toBe(409);
      expect(await frames.json()).toEqual(noBus);
    }
  } finally {
    await stop();
  }
});
