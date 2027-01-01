import { afterEach, expect, test } from "bun:test";
import { DISPATCH_WEB_BUILD_HEADER } from "@legion/contracts/dispatch-api-limits";

import { getEndpoint } from "./endpoint";
import { shellEndpoints } from "./endpoints/shell";
import { openLive } from "./live-client";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";
import { person, world } from "./world";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function fake(endpoints = shellEndpoints, given = world({ signedInAs: person("alice") })): Fake {
  const running = startFake({ endpoints, log: () => {}, world: given });
  started.push(running);
  return running;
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

  const response = await fetch(`${running.url}/api/v1/issues/CORE-1`, {
    body: "{}",
    method: "PATCH",
  });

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

  await fetch(`${running.url}/api/v1/issues/CORE-1/comments`, {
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
  const live = openLive(`${running.url.replace("http", "ws")}/ws/live`, running.url);
  await live.opened;

  live.send({ type: "heartbeat" });
  await live.next(1);
  live.send({ sub: "s1", type: "subscribe", view: { kind: "agent" } });
  await live.next(2);
  live.close();

  expect(live.frames[0]).toMatchObject({ type: "heartbeat" });
  expect(live.frames[1]).toMatchObject({ sub: "s1" });
});

test("the live socket refuses another origin, as Dispatch does", async () => {
  const running = fake();

  const upgrade = await fetch(`${running.url}/ws/live`, {
    headers: {
      connection: "Upgrade",
      origin: "http://localhost:5173",
      "sec-websocket-key": "dGhlIHNhbXBsZSBub25jZQ==",
      "sec-websocket-version": "13",
      upgrade: "websocket",
    },
  });

  expect(upgrade.status).toBe(403);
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
  const marked = await fetch(`${running.url}/api/v1/me/threads/${thread?.id}/read`, {
    body: JSON.stringify({ read_through: lastReply }),
    method: "PUT",
  });
  const control = await fetch(`${running.url}/api/v1/me/threads/${thread?.id}/unread`, {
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
    offContract: [],
    unanswered: [`PUT /api/v1/me/threads/${thread?.id}/unread: no endpoint takes this request`],
  });
});
