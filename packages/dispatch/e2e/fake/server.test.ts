import { afterEach, expect, test } from "bun:test";
import { DISPATCH_WEB_BUILD_HEADER } from "@legion/contracts/dispatch-api-limits";

import { getEndpoint } from "./endpoint";
import { shellEndpoints } from "./endpoints/shell";
import { tree } from "./endpoints/threads";
import { openLive } from "./live-client";
import { shellScenario } from "./scenarios/shell";
import { devSignIn, type Fake, returnPage, startFake } from "./server";
import { person, world } from "./world";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function fake(
  endpoints = shellEndpoints,
  given = world({ signedInAs: person("alice") }),
  hostname?: string
): Fake {
  const running = startFake({ endpoints, hostname, log: () => {}, world: given });
  started.push(running);
  return running;
}

function write(running: Fake, path: string, init: RequestInit): Promise<Response> {
  return fetch(`${running.url}${path}`, {
    ...init,
    headers: { origin: running.url, ...(init.headers as Record<string, string> | undefined) },
  });
}

function upgrade(url: string, headers: Record<string, string>): Promise<Response> {
  return fetch(url, {
    headers: {
      connection: "Upgrade",
      "sec-websocket-key": "dGhlIHNhbXBsZSBub25jZQ==",
      "sec-websocket-version": "13",
      upgrade: "websocket",
      ...headers,
    },
  });
}

test("the fake listens on a port the OS chooses and answers a modelled read", async () => {
  const running = fake();

  expect(running.url).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  expect(running.url).not.toEndWith(":0");
  const response = await fetch(`${running.url}/auth/whoami`);

  expect(response.status).toBe(200);
  expect(await response.json()).toEqual({ event_head: "0", kind: "user", login: "alice" });
});

test("a request no endpoint models gets 501 and joins the unanswered list", async () => {
  const running = fake();

  const response = await fetch(`${running.url}/api/v1/issues/CORE-1/handoffs?limit=5`);

  expect(response.status).toBe(501);
  expect(await response.json()).toEqual({
    code: "FAKE_UNANSWERED",
    error: "GET /api/v1/issues/CORE-1/handoffs?limit=5: no endpoint takes this request",
  });
  const report = await fetch(`${running.url}/__fake/report`);
  expect(await report.json()).toEqual({
    checked: 0,
    hidden: [],
    offContract: [],
    unanswered: ["GET /api/v1/issues/CORE-1/handoffs?limit=5: no endpoint takes this request"],
  });
  expect(running.unanswered).toEqual([
    "GET /api/v1/issues/CORE-1/handoffs?limit=5: no endpoint takes this request",
  ]);
});

test("an answer the contract does not hold reaches the page and joins the off-contract list", async () => {
  const running = fake([
    getEndpoint("/api/v1/projects", () => [{ key: 7 }] as never),
    {
      answer: () => ({ body: { rows: [] }, status: 200 }),
      method: "GET",
      path: "/api/v2/sketched-panel",
    },
  ]);

  const wrong = await fetch(`${running.url}/api/v1/projects`);
  const draft = await fetch(`${running.url}/api/v2/sketched-panel`);

  expect(wrong.status).toBe(200);
  expect(draft.status).toBe(200);
  expect(await draft.json()).toEqual({ rows: [] });
  expect(running.offContract).toEqual([
    expect.stringMatching(/^GET \/api\/v1\/projects 200: the answer fails the contract's schema/u),
    "GET /api/v2/sketched-panel 200: no route of the contract takes this path, so it is a draft route until Dispatch serves it",
  ]);
  expect(running.unanswered).toEqual([]);
});

test("the fake report identifies a response it could not serialize", async () => {
  const body: Record<string, unknown> = {};
  body.self = body;
  const running = fake([
    getEndpoint("/api/v1/projects", () => []),
    {
      answer: () => ({ body, status: 200 }),
      method: "GET",
      path: "/api/v1/issues/{key}/comments",
      queries: ["artifact"],
    },
  ]);
  const reportUrl = `${running.url}/__fake/report`;
  const path = "/api/v1/issues/CORE-12/comments?artifact=019a2c01-0000-7000-8000-00000000d012";

  const good = await fetch(`${running.url}/api/v1/projects`);
  expect(good.status).toBe(200);
  expect(await good.json()).toEqual([]);
  expect(await (await fetch(reportUrl)).json()).toEqual({
    checked: 1,
    hidden: [],
    offContract: [],
    unanswered: [],
  });

  const failed = await fetch(`${running.url}${path}`);
  expect(failed.status).toBe(500);
  expect(await failed.json()).toMatchObject({ code: "FAKE_FAILED" });
  expect(await (await fetch(reportUrl)).json()).toEqual({
    checked: 1,
    hidden: [],
    offContract: [`GET ${path}: could not serialize the answer`],
    unanswered: [],
  });
});

test("the unanswered list keeps each request once", async () => {
  const running = fake();

  await fetch(`${running.url}/api/v1/never`);
  await fetch(`${running.url}/api/v1/never`);

  expect(running.unanswered).toEqual(["GET /api/v1/never: no endpoint takes this request"]);
});

test("an endpoint's refusal reaches the page with its status", async () => {
  const running = fake([
    ...shellEndpoints,
    {
      answer: () => ({ body: { code: "FORBIDDEN", error: "not yours" }, status: 403 }),
      method: "PATCH",
      path: "/api/v1/issues/{key}",
    },
  ]);

  const response = await write(running, "/api/v1/issues/CORE-1", { body: "{}", method: "PATCH" });

  expect(response.status).toBe(403);
  expect(await response.json()).toEqual({ code: "FORBIDDEN", error: "not yours" });
  expect(running.unanswered).toEqual([]);
});

test("a write reaches its endpoint with the body the page sent", async () => {
  let seen = "";
  const running = fake([
    {
      answer: (_world, ask) => {
        seen = ask.body?.toString("utf8") ?? "";
        return { body: { ok: true }, status: 200 };
      },
      method: "POST",
      path: "/api/v1/issues/{key}/comments",
    },
  ]);

  await write(running, "/api/v1/issues/CORE-1/comments", {
    body: '{"body":"hello"}',
    method: "POST",
  });

  expect(seen).toBe('{"body":"hello"}');
});

test("the fake refuses a Host that is not its own, as Dispatch's dev sign-in server does", async () => {
  const running = fake();
  const port = new URL(running.url).port;

  const response = await fetch(`${running.url}/auth/whoami`, {
    headers: { host: `localhost:${port}` },
  });

  expect(response.status).toBe(421);
  expect(await response.json()).toMatchObject({ code: "HOST_MISMATCH" });
});

test("the fake reads its Host in any case, as Dispatch does", async () => {
  const running = fake(shellEndpoints, world({ signedInAs: person("alice") }), "localhost");
  const port = new URL(running.url).port;

  const response = await fetch(`${running.url}/auth/whoami`, {
    headers: { host: `LocalHost:${port}` },
  });

  expect(response.status).toBe(200);
});

test("the fake refuses a write from another origin", async () => {
  const running = fake([
    getEndpoint("/api/v1/projects", () => []),
    {
      answer: () => ({ body: {}, status: 200 }),
      method: "POST",
      path: "/api/v1/projects",
    },
  ]);

  const refused = await fetch(`${running.url}/api/v1/projects`, {
    body: "{}",
    headers: { origin: "http://localhost:5173" },
    method: "POST",
  });
  const same = await fetch(`${running.url}/api/v1/projects`, {
    body: "{}",
    headers: { origin: running.url },
    method: "POST",
  });

  expect(refused.status).toBe(403);
  expect(await refused.json()).toMatchObject({ code: "ORIGIN_REFUSED" });
  expect(same.status).toBe(200);
});

test("a write with no Origin passes only as same-origin, and a bearer caller is not checked, as in Dispatch", async () => {
  const running = fake([
    {
      answer: () => ({ body: {}, status: 200 }),
      method: "POST",
      path: "/api/v1/projects",
    },
  ]);
  const post = (headers: Record<string, string>) =>
    fetch(`${running.url}/api/v1/projects`, { body: "{}", headers, method: "POST" });

  const bare = await post({});
  const crossSite = await post({ referer: "http://evil.test/", "sec-fetch-site": "cross-site" });
  const nullOrigin = await post({ origin: "null", "sec-fetch-site": "same-origin" });
  const sameOrigin = await post({ "sec-fetch-site": "same-origin" });
  const bearer = await post({ authorization: "Bearer agent", origin: "http://evil.test" });

  expect(bare.status).toBe(403);
  expect(crossSite.status).toBe(403);
  expect(nullOrigin.status).toBe(403);
  expect(sameOrigin.status).toBe(200);
  expect(bearer.status).toBe(200);
});

test("dev sign-in signs the login in and redirects to the page on its own origin, as Dispatch does", async () => {
  const running = fake();

  const signIn = await fetch(`${running.url}/auth/_dev/signin?login=Bob&next=/agents?view=all`, {
    redirect: "manual",
  });

  expect(signIn.status).toBe(302);
  expect(signIn.headers.get("location")).toBe(`${running.url}/agents?view=all`);
  const cookie = signIn.headers.get("set-cookie") ?? "";
  expect(cookie).not.toContain("Domain=");
  const whoami = await fetch(`${running.url}/auth/whoami`, {
    headers: { cookie: cookie.split(";")[0] ?? "" },
  });
  expect(await whoami.json()).toMatchObject({ login: "bob" });
  const unsigned = await fetch(`${running.url}/auth/whoami`);
  expect(await unsigned.json()).toMatchObject({ login: "alice" });
});

test("dev sign-in refuses a next that names no page of its origin, and a missing login", async () => {
  const running = fake();
  const asked = [
    "login=bob&next=https%3A%2F%2Fevil.test%2F",
    "login=bob&next=%2F%2Fevil.test%2F",
    "login=bob&next=agents",
    "next=%2F",
    `login=bob&next=${encodeURIComponent("/%2F%2Fevil.test/x")}`,
    `login=bob&next=${encodeURIComponent("/%5Cevil.test")}`,
    `login=bob&next=${encodeURIComponent("/%zz")}`,
  ];

  for (const query of asked) {
    const signIn = await fetch(`${running.url}/auth/_dev/signin?${query}`, { redirect: "manual" });
    expect(signIn.status, query).toBe(400);
    expect(await signIn.json(), query).toMatchObject({ code: "DEV_SIGNIN_INPUT" });
  }
  const own = await fetch(
    `${running.url}/auth/_dev/signin?login=bob&next=${encodeURIComponent(`${running.url}/inbox`)}`,
    { redirect: "manual" }
  );
  expect(own.headers.get("location")).toBe(`${running.url}/inbox`);
  const userInfo = await fetch(
    `${running.url}/auth/_dev/signin?login=bob&next=${encodeURIComponent(
      running.url.replace("http://", "http://user@")
    )}/inbox`,
    { redirect: "manual" }
  );
  expect(userInfo.status).toBe(400);
});

test("the next rule matches Dispatch's on pages of its origin", () => {
  const origin = "http://127.0.0.1:8766";

  expect(returnPage(null, origin)).toBe("/");
  expect(returnPage("/agents?view=all#top", origin)).toBe("/agents?view=all#top");
  expect(returnPage("HTTP://127.0.0.1:8766/inbox", origin)).toBe("/inbox");
  expect(returnPage("http://127.0.0.1:8766", origin)).toBe("/");
  expect(returnPage("/a%2Fb", origin)).toBe("/a%2Fb");
  expect(returnPage("//evil.test", origin)).toBeUndefined();
  expect(returnPage("/%2F%2Fevil.test", origin)).toBeUndefined();
  expect(returnPage("/%5Cevil", origin)).toBeUndefined();
  expect(returnPage("/\u0007", origin)).toBeUndefined();
  expect(returnPage("http://user@127.0.0.1:8766/", origin)).toBeUndefined();
  expect(returnPage("mailto:a@b", origin)).toBeUndefined();
  expect(returnPage("http:/inbox", origin)).toBeUndefined();
  expect(returnPage("http://127.0.0.1:8766?view=all", origin)).toBe("/?view=all");
  expect(returnPage("/\u00fc", origin)).toBe("/%C3%BC");
  expect(returnPage("/a b?q=\u00fc#f g", origin)).toBe("/a%20b?q=\u00fc#f%20g");
  expect(returnPage("/x?", origin)).toBe("/x");
  expect(returnPage("/x#", origin)).toBe("/x");
  expect(returnPage("/agents#%zz", origin)).toBeUndefined();
  expect(returnPage("http://127.0.0.1:8766/%5C/../", origin)).toBeUndefined();
  expect(returnPage("/%C2%85", origin)).toBeUndefined();
});

test("dev sign-in writes a page past ASCII escaped in its Location, as Go's redirect does", async () => {
  const running = fake();

  const signIn = await fetch(
    `${running.url}/auth/_dev/signin?login=bob&next=${encodeURIComponent("/\u00fc?q=\u00fc")}`,
    { redirect: "manual" }
  );

  expect(signIn.status).toBe(302);
  expect(signIn.headers.get("location")).toBe(`${running.url}/%C3%BC?q=%c3%bc`);
});

test("dev sign-in serves loopback peers only, as Dispatch does", () => {
  const origin = "http://127.0.0.1:8766";
  const url = new URL(`${origin}/auth/_dev/signin?login=bob`);
  const request = new Request(url);

  expect(devSignIn(request, url, origin, "10.0.0.5").status).toBe(403);
  expect(devSignIn(request, url, origin, undefined).status).toBe(403);
  expect(devSignIn(request, url, origin, "::ffff:127.0.0.1").status).toBe(403);
  expect(devSignIn(request, url, origin, "127.0.0.1").status).toBe(302);
  expect(devSignIn(request, url, origin, "::1").status).toBe(302);
});

test("dev sign-in refuses a forwarded request, as Dispatch does", async () => {
  const running = fake();

  const signIn = await fetch(`${running.url}/auth/_dev/signin?login=bob`, {
    headers: { "x-forwarded-for": "127.0.0.1" },
    redirect: "manual",
  });

  expect(signIn.status).toBe(403);
  expect(await signIn.json()).toMatchObject({ code: "DEV_SIGNIN_FORBIDDEN" });
});

test("the live socket answers a heartbeat and opens a subscribed view", async () => {
  const running = fake();
  const live = openLive(`${running.url.replace("http", "ws")}/ws/live?web_build=test`, running.url);
  await live.opened;

  live.send({ type: "heartbeat" });
  await live.next(1);
  live.send({ sub: "s1", type: "subscribe", view: { kind: "agent" } });
  await live.next(2);
  live.close();

  expect(live.frames[0]).toMatchObject({ type: "heartbeat" });
  expect(live.frames[1]).toMatchObject({ sub: "s1" });
});

test("the live socket replays a scenario's agent frames after the opening of an agent view, and only there", async () => {
  const turn = {
    kind: "turn",
    running: true,
    seq: 1,
    stoppable: true,
    turnId: "turn-1",
    v: 1,
  } as const;
  const running = startFake({ agentFrames: [turn], endpoints: [], log: () => {}, world: world() });
  started.push(running);
  const live = openLive(`${running.url.replace("http", "ws")}/ws/live?web_build=test`, running.url);
  await live.opened;

  live.send({ sub: "s1", type: "subscribe", view: { kind: "events" } });
  await live.next(1);
  live.send({ sub: "s2", type: "subscribe", view: { kind: "agent", session_id: "s" } });
  await live.next(3);
  live.close();

  expect(live.frames[1]).toMatchObject({ event: "responder", sub: "s2", type: "agent" });
  expect(live.frames[2]).toEqual({
    data: { frames: [turn] },
    event: "replay",
    sub: "s2",
    type: "agent",
  });
  expect(live.frames).toHaveLength(3);
});

test("the live socket refuses another origin, as Dispatch does", async () => {
  const running = fake();

  const refused = await upgrade(`${running.url}/ws/live?web_build=test`, {
    origin: "http://localhost:5173",
  });

  expect(refused.status).toBe(403);
  expect(await refused.text()).toBe("Forbidden\n");
  expect(refused.headers.get("sec-websocket-version")).toBe("13");
});

test("the live socket refuses a broken handshake in the order and form of Dispatch's upgrader", async () => {
  const running = fake();
  const live = `${running.url}/ws/live?web_build=test`;
  const foreign = { origin: "http://evil.test" };

  const noConnection = await upgrade(live, { ...foreign, connection: "keep-alive" });
  const noUpgrade = await upgrade(live, { ...foreign, upgrade: "h2c" });
  const oldVersion = await upgrade(live, { ...foreign, "sec-websocket-version": "8" });
  const badKey = await upgrade(live, { "sec-websocket-key": "short" });

  expect([noConnection.status, await noConnection.text()]).toEqual([400, "Bad Request\n"]);
  expect([noUpgrade.status, noUpgrade.headers.get("upgrade")]).toEqual([426, "websocket"]);
  expect(oldVersion.status).toBe(400);
  expect(badKey.status).toBe(400);
});

test("a refusal under /api/v2 is a problem in Go's form, and the report reads it against the contract", async () => {
  const running = fake();

  const refused = await fetch(`${running.url}/api/v2/issues`, {
    body: "{}",
    headers: { "content-type": "application/json", origin: "http://other.test" },
    method: "POST",
  });
  const misdirected = await fetch(`${running.url}/api/v2/issues`, {
    headers: { host: "localhost:1" },
  });

  expect(refused.status).toBe(403);
  expect(refused.headers.get("content-type")).toBe("application/problem+json");
  expect(await refused.text()).toBe(
    '{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#origin_refused","title":"Forbidden","status":403,"detail":"invalid request origin","code":"ORIGIN_REFUSED","error":"invalid request origin"}'
  );
  expect(misdirected.status).toBe(421);
  expect(await misdirected.json()).toMatchObject({
    code: "HOST_MISMATCH",
    title: "Misdirected Request",
  });
  const report = (await (await fetch(`${running.url}/__fake/report`)).json()) as {
    checked: number;
  };
  expect(report.checked).toBe(2);
});

test("a refusal under a percent-escaped /api/v2 root takes the same problem form, and the report finds it on the contract", async () => {
  const running = fake();

  const refused = await fetch(`${running.url}/%61pi/v2/issues`, {
    body: "{}",
    headers: { "content-type": "application/json", origin: "http://other.test" },
    method: "POST",
  });

  expect(refused.status).toBe(403);
  expect(refused.headers.get("content-type")).toBe("application/problem+json");
  expect(running.checked()).toBe(1);
  expect(running.offContract).toEqual([]);
});

test("the report reads the bytes the page gets, not the value the endpoint returned", async () => {
  const project = {
    created_at: "2026-01-01T00:00:00.000Z",
    gated_steps: [],
    key: "CORE",
    name: "Core",
    open_asks: 0,
    proven_sessions: false,
    rank_revision: 0,
  };
  const running = fake([
    getEndpoint("/api/v1/projects", () => [{ ...project, toJSON: () => ({ key: 7 }) }] as never),
  ]);

  const response = await fetch(`${running.url}/api/v1/projects`);

  expect(await response.text()).toBe('[{"key":7}]');
  expect(running.offContract).toHaveLength(1);
  expect(running.offContract[0]).toMatch(
    /^GET \/api\/v1\/projects 200: the answer fails the contract's schema/u
  );
});

test("a person's own write is checked for its Origin even with a bearer token, and a CSP report is not, as in Dispatch", async () => {
  const running = fake();
  const evil = "http://evil.test";
  const post = (path: string, headers: Record<string, string>) =>
    fetch(`${running.url}${path}`, {
      body: "{}",
      headers: { origin: evil, ...headers },
      method: "POST",
    });

  const signedIn = await post("/api/v2/rum/forward", {
    authorization: "Bearer agent",
    cookie: "dispatch_fake_login=alice",
  });
  const bearerOnly = await post("/api/v2/rum/forward", { authorization: "Bearer agent" });
  const report = await post("/api/csp-reports", {});

  expect(signedIn.status).toBe(403);
  expect(await signedIn.json()).toMatchObject({ code: "ORIGIN_REFUSED" });
  expect(bearerOnly.status).not.toBe(403);
  expect(report.status).not.toBe(403);
});

test("the live socket takes an Origin on its own host on any scheme, as Dispatch's upgrader does", async () => {
  const running = fake();
  const live = openLive(
    `${running.url.replace("http", "ws")}/ws/live?web_build=test`,
    running.url.replace("http://", "https://")
  );

  await live.opened;
  live.close();
});

test("the live socket needs the page's build, as Dispatch does", async () => {
  const running = fake();

  const refused = await upgrade(`${running.url}/ws/live`, { origin: running.url });

  expect(refused.status).toBe(400);
  expect(await refused.json()).toMatchObject({ code: "WEB_BUILD_REQUIRED" });
});

test("an answer of another media type goes out as its own bytes, not as JSON", async () => {
  const running = fake([
    {
      answer: () => ({
        body: "plain words",
        headers: { "content-type": "text/plain" },
        status: 200,
      }),
      method: "GET",
      path: "/files/words",
    },
    {
      answer: () => ({
        body: new Uint8Array([137, 80]),
        headers: { "content-type": "image/png" },
        status: 200,
      }),
      method: "GET",
      path: "/files/picture",
    },
  ]);

  const words = await fetch(`${running.url}/files/words`);
  const picture = await fetch(`${running.url}/files/picture`);

  expect(await words.text()).toBe("plain words");
  expect([...new Uint8Array(await picture.arrayBuffer())]).toEqual([137, 80]);
});

test("a 204 or 304 answer goes out with no body, whatever the endpoint returns", async () => {
  const running = fake([
    {
      answer: () => ({ body: { sentinel: 1 }, status: 204 }),
      method: "PUT",
      path: "/api/v1/me/threads/{id}/read",
    },
    {
      answer: () => ({ body: { sentinel: 1 }, status: 304 }),
      method: "GET",
      path: "/api/v1/projects",
    },
  ]);

  const empty = await write(running, "/api/v1/me/threads/t1/read", { body: "{}", method: "PUT" });
  const unchanged = await fetch(`${running.url}/api/v1/projects`);

  expect(empty.status).toBe(204);
  expect(await empty.text()).toBe("");
  expect(empty.headers.get("content-type")).toBeNull();
  expect(unchanged.status).toBe(304);
  expect(await unchanged.text()).toBe("");
  expect(unchanged.headers.get("content-type")).toBeNull();
});

test("the build poll reports the running build as the one serving", async () => {
  const running = fake();

  const response = await fetch(`${running.url}/api/v2/dashboard-builds`, {
    headers: { [DISPATCH_WEB_BUILD_HEADER]: "/assets/index-abc.js" },
  });

  expect(await response.json()).toEqual({
    items: [{ entry: "/assets/index-abc.js", serving: true }],
    limit: 50,
    offset: 0,
    total: 1,
  });
  expect(running.unanswered).toEqual([]);
});

test("the shell scenario keeps a thread's read mark, and the Inbox counts it read", async () => {
  const scenario = shellScenario();
  const running = fake(scenario.endpoints, scenario.world);
  const thread = scenario.world.threads[0];
  const lastReply = thread?.replies.at(-1)?.at ?? "";
  const counts = async () =>
    (
      (await (await fetch(`${running.url}/api/v2/me/inbox?shape=counts`)).json()) as {
        counts: { threads_unread: number };
      }
    ).counts.threads_unread;

  const before = await counts();
  const marked = await write(running, `/api/v1/me/threads/${thread?.id}/read`, {
    body: JSON.stringify({ read_through: lastReply }),
    method: "PUT",
  });
  const control = await write(running, `/api/v1/me/threads/${thread?.id}/unread`, {
    method: "PUT",
  });

  expect(before).toBe(3);
  expect(marked.status).toBe(204);
  expect(await counts()).toBe(2);
  expect(control.status).toBe(501);
  const report = (await (await fetch(`${running.url}/__fake/report`)).json()) as Record<
    string,
    unknown
  >;
  expect(report).toEqual({
    checked: 3,
    hidden: [],
    offContract: [],
    unanswered: [`PUT /api/v1/me/threads/${thread?.id}/unread: no endpoint takes this request`],
  });
});

test("the conversation with an agent is unread until the world holds its read mark, and its row has the members the server sends", async () => {
  const scenario = shellScenario();
  const [held] = scenario.world.conversations;
  if (held === undefined) throw new Error("the shell scenario holds no conversation");
  const [reply] = held.replies;
  if (reply === undefined) throw new Error("the shell scenario's conversation holds no reply");
  const conversation = async (readThrough: string | null, headers: HeadersInit = {}) => {
    const running = fake(scenario.endpoints, {
      ...scenario.world,
      conversations: [{ ...held, readThrough }],
    });
    const body = (await (await fetch(`${running.url}/api/v2/me/inbox`, { headers })).json()) as {
      counts: { by_type: Record<string, number>; threads_unread: number };
      items: { thread: Record<string, unknown> & { reply: Record<string, unknown> } }[];
    };
    const thread = body.items.find((item) => item.thread.kind === "agent")?.thread;
    return { counts: body.counts, thread };
  };

  const unread = await conversation(null);
  const read = await conversation(reply.created_at);
  const drawn = await conversation(null, { "Dispatch-Trees": "1" });

  expect(unread.thread).toMatchObject({
    unread: true,
    unread_count: 1,
    unread_reply_ids: [reply.id],
  });
  expect(unread.counts).toMatchObject({ by_type: { question: 3, thread: 1 }, threads_unread: 4 });
  expect(read.thread).toMatchObject({ unread: false, unread_count: 0, unread_reply_ids: [] });
  expect(read.counts).toMatchObject({ by_type: { question: 3 }, threads_unread: 3 });
  expect(Object.keys(unread.thread ?? {}).sort()).toEqual([
    "kind",
    "muted",
    "priority_from",
    "question_document",
    "ref",
    "reply",
    "resolved_priority",
    "session",
    "subject",
    "thread_id",
    "unread",
    "unread_count",
    "unread_reply_ids",
  ]);
  expect(unread.thread?.reply.question_document).toBeNull();
  const { subject_tree, reply: drawnReply, ...drawnRow } = drawn.thread ?? { reply: {} };
  const { first_line_tree, ...drawnLine } = drawnReply;
  expect({ ...drawnRow, reply: drawnLine }).toEqual(unread.thread ?? { reply: {} });
  expect([subject_tree, first_line_tree]).toEqual([tree(held.message.body), tree(reply.body)]);
});

test("the shell scenario mutes its conversation with an agent, shows it muted in Done, and Move to Inbox restores it, with the answers the server sends", async () => {
  const scenario = shellScenario();
  const [held] = scenario.world.conversations;
  const reply = held?.replies.at(-1);
  if (held === undefined || reply === undefined) {
    throw new Error("the shell scenario holds no conversation with a reply");
  }
  const older = {
    ...reply,
    body: "The draft is half done.",
    created_at: new Date(Date.parse(reply.created_at) - 30_000).toISOString(),
    id: "019a2c01-0000-7000-8000-000000000143",
  };
  const running = fake(scenario.endpoints, {
    ...scenario.world,
    conversations: [{ ...held, readThrough: null, replies: [older, reply] }],
  });
  const root = held.message.id;
  const row = `agent:${root}`;
  const drawn = { newest_reply: reply.id, unread_replies: [older.id, reply.id] };
  type Row = {
    dismissed_at?: string;
    kind: string;
    muted?: boolean;
    thread_id: string;
    unread: boolean;
  };
  type Mark = Record<string, unknown> & {
    dismissed_at?: string;
    write_recipients?: { event_ids: number[] };
  };
  const json = async (response: Response | Promise<Response>) => (await response).json();
  const rows = async (state: string) => {
    const url = `${running.url}/api/v1/me/replies?kind=reply,agent&state=${state}`;
    const page = (await json(fetch(url))) as { rows: Row[] };
    return page.rows.filter(({ kind }) => kind === "agent");
  };
  const inbox = async () => {
    const page = (await json(fetch(`${running.url}/api/v2/me/inbox`))) as {
      items: { thread: Row; type: string }[];
    };
    return page.items.filter(({ thread }) => thread.kind === "agent");
  };
  const mark = async () =>
    (await json(fetch(`${running.url}/api/v2/me/marks/message/${root}`))) as Mark;
  const send = (method: string, path: string, body: unknown) =>
    write(running, path, {
      body: JSON.stringify(body),
      headers: { "content-type": "application/json" },
      method,
    });
  const mute = (body: unknown) => send("PATCH", `/api/v2/me/marks/message/${root}`, body);
  const dismiss = (body: unknown) => send("POST", "/api/v1/me/inbox/dismiss", body);

  const before = await mark();
  const unread = await inbox();
  const stale = (await json(
    mute({ muted: true, newest_reply: older.id, unread_replies: [older.id] })
  )) as Mark;
  const muted = (await json(mute({ muted: true, ...drawn }))) as Mark;
  const again = (await json(
    mute({ muted: true, newest_reply: reply.id, unread_replies: [] })
  )) as Mark;
  const whileMuted = await inbox();
  const done = await rows("dismissed");
  const restored = await json(dismiss({ restore: true, threads: [row] }));
  const afterRestore = await mark();
  const back = await inbox();
  const dismissed = await json(
    dismiss({
      seen_replies: { [row]: { newest_reply: reply.id, unread_replies: [] } },
      threads: [row],
    })
  );
  const plainDone = await rows("dismissed");
  const unmute = await mute({ muted: false });
  const threadMark = await fetch(`${running.url}/api/v2/me/marks/thread/${root}`);

  const none = { event_ids: [], items: [], known: true };
  expect(before).toEqual({ dismissed: false, id: root, kind: "message", muted: false });
  expect(unread.map(({ thread }) => [thread.unread, thread.muted])).toEqual([[true, false]]);
  expect(stale).toEqual({ ...before, write_recipients: none });
  expect(muted).toMatchObject({ dismissed: true, id: root, kind: "message", muted: true });
  expect(muted.write_recipients?.event_ids).toHaveLength(1);
  expect(again).toEqual({ ...muted, write_recipients: none });
  expect(whileMuted).toEqual([]);
  expect(done).toMatchObject([
    { dismissed_at: muted.dismissed_at, muted: true, thread_id: root, unread: false },
  ]);
  expect(restored).toMatchObject({ dismissed: 1 });
  expect(afterRestore).toEqual(before);
  expect(
    back.map(({ thread, type }) => [type, thread.muted, thread.unread, "dismissed_at" in thread])
  ).toEqual([["thread", false, false, false]]);
  expect(dismissed).toMatchObject({ dismissed: 1 });
  expect(plainDone).toMatchObject([{ muted: false, thread_id: root, unread: false }]);
  expect([unmute.status, threadMark.status]).toEqual([501, 501]);
  expect(await json(fetch(`${running.url}/__fake/report`))).toEqual({
    checked: 12,
    hidden: [],
    offContract: [],
    unanswered: [
      `PATCH /api/v2/me/marks/message/${root}: the fake writes a message mark only to mute: muted true`,
      `GET /api/v2/me/marks/thread/${root}: the fake keeps the marks of conversations with agents, not thread`,
    ],
  });
});

test("the shell scenario's Inbox gives each item its issue's labels and the conversation with an agent none, answers Everyone as it answers the reader's own, and leaves one person unanswered", async () => {
  const scenario = shellScenario();
  const running = fake(scenario.endpoints, scenario.world);
  const [release, review] = scenario.world.agentSessions;
  type Scope = { question_document: string | null };
  type Thread = Scope & { kind: string; reply: Scope; subject: string };
  type Items = { items: { labels: string[]; thread: Thread }[] };
  const inbox = async (query: string) =>
    (await (await fetch(`${running.url}/api/v2/me/inbox${query}`)).json()) as Items;
  const comments = async (session: string | undefined) =>
    (
      (await (await fetch(`${running.url}/api/v2/agents/${session}/comments`)).json()) as {
        items: { body: string }[];
      }
    ).items;

  const own = await inbox("");
  const everyone = await inbox("?waiting_on=anyone");
  const me = await inbox("?waiting_on=me");
  const one = await fetch(`${running.url}/api/v2/me/inbox?waiting_on=bob%40example.com`);

  expect(own.items.map(({ labels, thread }) => [thread.kind, thread.subject, labels])).toEqual([
    ["ask", "The lease handover passed its checks. Ship it to the merge queue now?", ["release"]],
    ["agent", "Post the release notes draft here when it is ready.", []],
    ["ask", "Wait for the mirror restart, or restart it now?", ["ops"]],
    ["ask", "Which wording should the search timeout notice use?", ["Frontend"]],
  ]);
  const [lease, mirror, search] = scenario.world.issues.map((issue) => issue.spec?.id ?? "no spec");
  expect(own.items.map(({ thread }) => thread.question_document)).toEqual([
    lease ?? "no issue",
    null,
    mirror ?? "no issue",
    search ?? "no issue",
  ]);
  expect(own.items.map(({ thread }) => thread.reply.question_document)).toEqual(
    own.items.map(({ thread }) => thread.question_document)
  );
  expect(everyone).toEqual(own);
  expect(me).toEqual(own);
  expect(one.status).toBe(501);
  expect((await comments(release?.session_id)).map(({ body }) => body)).toEqual([
    "Post the release notes draft here when it is ready.",
  ]);
  expect(await comments(review?.session_id)).toEqual([]);
  expect(await (await fetch(`${running.url}/__fake/report`)).json()).toEqual({
    checked: 5,
    hidden: [],
    offContract: [],
    unanswered: [
      "GET /api/v2/me/inbox?waiting_on=bob%40example.com: waiting_on=bob@example.com names one person, whom no world holds",
    ],
  });
});

test("the shell scenario answers a search from the texts it holds, with or without keywords_only, and nothing when no text holds a typed word", async () => {
  const scenario = shellScenario();
  const running = fake(scenario.endpoints, scenario.world);
  const [lease, mirror, notice] = scenario.world.threads;
  const search = async (query: string) =>
    (await fetch(`${running.url}/api/v2/search-results?${query}`)).json();

  const keywords = await search("q=MIRROR&keywords_only=true");
  const fused = await search("q=mirror&number_project=INFRA");
  const words = await search("q=timeout+notice+wording&keywords_only=true");
  const option = await search("q=hold");
  const none = await search("q=astrolabe&keywords_only=true");
  const refused = [
    await fetch(`${running.url}/api/v2/search-results?q=-mirror`),
    await fetch(`${running.url}/api/v2/search-results?q=INFRA-7`),
  ];

  const owner = { key: "INFRA-7", kind: "issue", status: "triage", title: "Mirror restart" };
  expect(keywords).toMatchObject({
    items: [
      { href: "/issues/INFRA-7", id: "INFRA-7", kind: "issue", owner, snippet: "Mirror restart" },
      {
        ask: { state: "answered" },
        href: `/issues/INFRA-7/asks/${mirror?.id}`,
        id: mirror?.id,
        kind: "ask",
        owner,
        snippet: "Wait for the mirror restart, or restart it now?",
      },
      {
        href: `/issues/INFRA-7/comments/${mirror?.replies[0]?.id}`,
        id: mirror?.replies[0]?.id,
        kind: "comment",
        owner,
        snippet: "The mirror is still syncing.",
      },
    ],
    total: 3,
  });
  expect(fused).toEqual(keywords);
  expect(words).toMatchObject({
    items: [
      { href: "/issues/CORE-9", kind: "issue" },
      { href: `/issues/CORE-9/asks/${notice?.id}`, kind: "ask" },
      { href: `/issues/CORE-9/comments/${notice?.replies[0]?.id}`, kind: "comment" },
    ],
  });
  expect(option).toMatchObject({
    items: [{ href: `/issues/CORE-12/asks/${lease?.id}`, kind: "ask" }],
  });
  expect(none).toMatchObject({ items: [], total: 0 });
  expect(refused.map(({ status }) => status)).toEqual([501, 501]);
  expect(await (await fetch(`${running.url}/__fake/report`)).json()).toEqual({
    checked: 5,
    hidden: [],
    offContract: [],
    unanswered: [
      "GET /api/v2/search-results?q=-mirror: a search of anything but plain words is not modelled",
      "GET /api/v2/search-results?q=INFRA-7: a search of anything but plain words is not modelled",
    ],
  });
});
