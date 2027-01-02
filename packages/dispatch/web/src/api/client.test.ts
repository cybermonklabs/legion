import { expect, test } from "bun:test";
import { setImmediate as nextTask } from "node:timers/promises";
import {
  type CommentRead,
  type MessageRead,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
  type Sleep,
  sleep,
} from "@legion/contracts";

import { spyOnRum } from "../__tests__/first-screen-timing";
import { runningPage } from "../__tests__/running-page";
import {
  beginNamedPress,
  identifyBrowserUser,
  type NamedPress,
  startBrowserVisit,
} from "../lib/browser-timings";
import {
  ApiError,
  createApiClient,
  type FetchImplementation,
  inboxMuteRequest,
  isNoRoute,
  type UploadImplementation,
} from "./client";
import { dispatchNow } from "./dispatch-clock";
import { webSocketParameters } from "./request-context";

function noRoute(method: string, path: string): Response {
  return Response.json(
    {
      code: "NOT_FOUND",
      error: `no route for ${method} ${path}`,
      hint: "GET /api/v1 lists every route",
    },
    { status: 404 }
  );
}

function scriptedFetch(answers: readonly (() => Response)[]): {
  fetch: FetchImplementation;
  requests: { path: string; init: RequestInit | undefined }[];
} {
  const requests: { path: string; init: RequestInit | undefined }[] = [];
  return {
    fetch: async (input, init) => {
      requests.push({ path: input.toString(), init });
      const answer = answers[requests.length - 1];
      if (answer === undefined) throw new Error(`unexpected request ${requests.length}`);
      return answer();
    },
    requests,
  };
}

function recordedSleep(): { sleep: (ms: number) => Promise<void>; waits: number[] } {
  const waits: number[] = [];
  return {
    sleep: async (ms) => {
      waits.push(ms);
    },
    waits,
  };
}

test("the machine logins and the sign-ins are read whole from /api/v2, and a revoke of one deletes it there", async () => {
  const logins = Array.from({ length: 201 }, (_, index) => ({ credential_id: `cred-${index}` }));
  const signIns = Array.from({ length: 201 }, (_, index) => ({ signin_id: `signin-${index}` }));
  const pages = (rows: readonly object[]) =>
    [0, 199].map(
      (offset) => () =>
        Response.json({ items: rows.slice(offset, offset + 200), limit: 200, offset, total: 201 })
    );
  const { fetch, requests } = scriptedFetch([
    ...pages(logins),
    ...pages(signIns),
    () => new Response(null, { status: 204 }),
    () => Response.json({ tokens_ended: 3 }),
  ]);
  const client = createApiClient(fetch);

  expect((await client.getMachineLogins()).map(({ credential_id }) => ({ credential_id }))).toEqual(
    logins
  );
  expect((await client.getSignIns()).map(({ signin_id }) => ({ signin_id }))).toEqual(signIns);
  await client.revokeMachineLogin("cred/1", { key: "press-1" });
  await client.revokeSignIn("signin/1", { key: "press-2" });

  expect(requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/machine-logins?limit=200&offset=0"],
    ["GET", "/api/v2/machine-logins?limit=200&offset=199"],
    ["GET", "/api/v2/me/signins?limit=200&offset=0"],
    ["GET", "/api/v2/me/signins?limit=200&offset=199"],
    ["DELETE", "/api/v2/machine-logins/cred%2F1"],
    ["DELETE", "/api/v2/me/signins/signin%2F1"],
  ]);
});

const activeCheckIn = {
  id: "check-in-1",
  interval_hours: 4,
  mark: { kind: "", since: null },
  next_due_at: "2027-01-01T16:00:00.123456Z",
  now: "2027-01-01T12:00:00.000000Z",
  owner: "alice",
  prompt: "What is ready to ship?",
  session_id: "planner",
  session_title: "Release bot",
  state: "active",
  thread_id: "comment-1",
} as const;

test("issue check-in parts are read separately and exclude artifacts", async () => {
  const reminder = {
    due_at: "2027-01-01T12:00:00.123456Z",
    id: "reminder-1",
    recorded_at: "2027-01-01T12:00:01.000000Z",
    session_id: "planner",
    session_title: "Release bot",
    text: "What is ready to ship?",
    thread_id: "comment-1",
  };
  const issue = { key: "CORE-1", title: "Calendar release" };
  const { fetch, requests } = scriptedFetch([
    () => Response.json(issue),
    () => Response.json({ ...issue, check_in: activeCheckIn }),
    () => Response.json({ ...issue, check_in_reminders: [reminder] }),
  ]);
  const client = createApiClient(fetch);

  await client.getIssue("CORE-1");
  const checkIn = await client.getIssueCheckIn("CORE-1");
  const reminders = await client.getIssueCheckInReminders("CORE-1");

  expect(requests.map(({ path }) => path)).toEqual([
    "/api/v1/issues/CORE-1",
    "/api/v2/issues/CORE-1?include=check_in&exclude=artifacts",
    "/api/v2/issues/CORE-1?include=check_in_reminders&exclude=artifacts",
  ]);
  expect(checkIn).toEqual({ check_in: activeCheckIn });
  expect(reminders).toEqual({ reminders: [reminder] });
});

test("setting and removing a check-in PATCH only that issue part with the write key", async () => {
  const issue = { key: "CORE-1", title: "Calendar release" };
  const { fetch, requests } = scriptedFetch([
    () => Response.json({ ...issue, check_in: activeCheckIn }),
    () => Response.json({ ...issue, check_in: null }),
  ]);
  const client = createApiClient(fetch);

  const set = await client.putIssueCheckIn("CORE-1", { interval_hours: 4 }, { key: "press-set" });
  const removed = await client.removeIssueCheckIn("CORE-1", { key: "press-remove" });

  expect(
    requests.map(({ init, path }) => ({
      body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
      key: new Headers(init?.headers).get("Idempotency-Key"),
      method: init?.method,
      path,
    }))
  ).toEqual([
    {
      body: { check_in: { interval_hours: 4 } },
      key: "press-set",
      method: "PATCH",
      path: "/api/v2/issues/CORE-1",
    },
    {
      body: { check_in: null },
      key: "press-remove",
      method: "PATCH",
      path: "/api/v2/issues/CORE-1",
    },
  ]);
  expect(set).toEqual({ check_in: activeCheckIn });
  expect(removed).toEqual({ check_in: null });
});

test("only small check-in PATCHes keep going when the page closes", async () => {
  const { fetch, requests } = scriptedFetch(
    Array.from({ length: 4 }, () => () => Response.json({ key: "CORE-1", check_in: null }))
  );
  const client = createApiClient(fetch);

  await client.putIssueCheckIn("CORE-1", { state: "paused" }, { key: "pause" });
  await client.removeIssueCheckIn("CORE-1", { key: "remove" });
  await client.send(
    { body: { title: "New title" }, method: "PATCH", path: "/api/v2/issues/CORE-1" },
    { key: "rename" }
  );
  await client.putIssueCheckIn("CORE-1", { prompt: "é".repeat(16_000) }, { key: "large" });

  expect(requests.map(({ init }) => init?.keepalive === true)).toEqual([true, true, false, false]);
});

test("a check-in PATCH refusal keeps its conflict code and does not send an issue-status retry", async () => {
  const { fetch, requests } = scriptedFetch([
    () =>
      Response.json(
        { code: "ISSUE_CLOSED", detail: "This issue is closed." },
        { headers: { "Content-Type": "application/problem+json" }, status: 409 }
      ),
  ]);
  const client = createApiClient(fetch);

  await expect(
    client.putIssueCheckIn("CORE-1", { state: "active" }, { key: "press" })
  ).rejects.toMatchObject({ code: "ISSUE_CLOSED", status: 409 });
  expect(requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["PATCH", "/api/v2/issues/CORE-1"],
  ]);
});

test("a no-route answer is sent again, and the next answer resolves the request", async () => {
  const stub = scriptedFetch([
    () => noRoute("GET", "/auth/whoami"),
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
  ]);
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  expect(await api.whoAmI()).toEqual({ event_head: "0", kind: "user", login: "alice" });
  expect(stub.requests.map((request) => request.path)).toEqual(["/auth/whoami", "/auth/whoami"]);
  expect(wait.waits).toHaveLength(1);
  expect(wait.waits[0]).toBeGreaterThanOrEqual(750);
  expect(wait.waits[0]).toBeLessThanOrEqual(1_250);
});

function problem(
  status: number,
  title: string,
  refusal: { code: string; error: string; hint?: string }
): Response {
  const body = {
    type: `https://cybermonklabs.github.io/legion/dispatch/reference/problems/#${refusal.code.toLowerCase()}`,
    title,
    status,
    detail: refusal.error,
    ...refusal,
  };
  return new Response(`${JSON.stringify(body)}\n`, {
    status,
    headers: { "Content-Type": "application/problem+json" },
  });
}

const commentBodyNoRoute = {
  code: "NO_ROUTE",
  error: "no route for GET /api/v2/comments/c-1/body",
  hint: "GET /api/v2 lists every route",
};

for (const [form, noRouteAnswer] of [
  ["a problem", () => problem(404, "Not Found", commentBodyNoRoute)],
  ["a bare {code, error, hint}", () => Response.json(commentBodyNoRoute, { status: 404 })],
] as const) {
  test(`an /api/v2 route answered 404 NO_ROUTE as ${form} is sent again, and the next answer resolves the request`, async () => {
    const stub = scriptedFetch([
      noRouteAnswer,
      () =>
        Response.json(
          { blocks: [], body: "Alpha", id: "c-1", indexed: false },
          { headers: { ETag: '"3"' } }
        ),
    ]);
    const api = createApiClient(stub.fetch, undefined, recordedSleep().sleep);

    expect(await api.getCommentBody("c-1")).toEqual({
      answer: { blocks: [], body: "Alpha", id: "c-1", indexed: false },
      etag: '"3"',
    });
    expect(stub.requests.map((request) => request.path)).toEqual([
      "/api/v2/comments/c-1/body",
      "/api/v2/comments/c-1/body",
    ]);
  });
}

test("an /api/v2 404 problem other than NO_ROUTE is not sent again", async () => {
  const stub = scriptedFetch([
    () =>
      problem(404, "Not Found", { code: "COMMENT_NOT_FOUND", error: "no comment has the id c-1" }),
  ]);
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  await expect(api.getCommentBody("c-1")).rejects.toMatchObject({
    code: "COMMENT_NOT_FOUND",
    message: "no comment has the id c-1",
    status: 404,
  });
  expect(stub.requests).toHaveLength(1);
  expect(wait.waits).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("four no-route answers throw the message that a release is in progress", async () => {
  const stub = scriptedFetch(Array.from({ length: 4 }, () => () => noRoute("GET", "/auth/whoami")));
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  const error = await api.whoAmI().catch((thrown: unknown) => thrown);
  expect(error).toBeInstanceOf(ApiError);
  expect(error).toMatchObject({
    code: "NOT_FOUND",
    message: NO_ROUTE_ROLLING_RELEASE_MESSAGE,
    status: 404,
  });
  expect(isNoRoute(error)).toBe(false);
  expect(stub.requests).toHaveLength(4);
  expect(wait.waits).toHaveLength(3);
  for (const [index, base] of [1_000, 2_000, 4_000].entries()) {
    expect(wait.waits[index]).toBeGreaterThanOrEqual(base * 0.75);
    expect(wait.waits[index]).toBeLessThanOrEqual(base * 1.25);
  }
});

test("a POST answered with no route is sent again with the same body", async () => {
  const stub = scriptedFetch([
    () => noRoute("POST", "/api/v1/issues"),
    () => Response.json({ key: "CORE-1" }, { status: 201 }),
  ]);
  const api = createApiClient(stub.fetch, undefined, recordedSleep().sleep);

  await api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
  expect(stub.requests).toHaveLength(2);
  const [first, second] = stub.requests;
  expect(second?.path).toBe("/api/v1/issues");
  expect(second?.init?.method).toBe("POST");
  expect(second?.init?.headers).toEqual(first?.init?.headers as HeadersInit);
  const headersOf = (init: RequestInit | undefined): Record<string, string> =>
    Object.fromEntries(
      [...new Headers(init?.headers).entries()].map(([name, value]) => [name.toLowerCase(), value])
    );
  expect(headersOf(second?.init)).toMatchObject({
    "content-type": "application/json",
    "idempotency-key": "write-1",
  });
  expect(JSON.parse(String(second?.init?.body))).toEqual({
    project: "CORE",
    title: "Ship the widgets",
  });
  expect(second?.init?.body).toBe(first?.init?.body);
});

test("an older server's refusal retries the named mute under one key", async () => {
  const path = "/api/v2/me/inbox/mute";
  const body = { seen_replies: { "reply:root": { version: 2 } }, threads: ["reply:root"] };
  const stub = scriptedFetch([
    () => Response.json({ code: "NO_ROUTE", error: `no route for POST ${path}` }, { status: 404 }),
    () => Response.json({ dismissed: 1 }),
  ]);
  const client = createApiClient(stub.fetch, undefined, recordedSleep().sleep);
  expect(await client.send(inboxMuteRequest(body), { key: "mute" })).toEqual({ dismissed: 1 });
  expect(
    stub.requests.map((request) => ({
      body: JSON.parse(String(request.init?.body)),
      key: new Headers(request.init?.headers).get("Idempotency-Key"),
      method: request.init?.method,
      path: request.path,
    }))
  ).toEqual([
    { body, key: "mute", method: "POST", path },
    { body, key: "mute", method: "POST", path },
  ]);
});

test("Done retries an old server's missing route with the same cursor", async () => {
  const path = "/api/v2/me/inbox/dismissed";
  const cursor = "2026-10-12T00:00:00Z,00000000-0000-4000-8000-000000000001";
  const page = { as_of: "2026-10-13T00:00:00Z", limit: 200, offset: 0, rows: [], total: 0 };
  const stub = scriptedFetch([
    () =>
      Response.json(
        {
          code: "NO_ROUTE",
          error: `no route for GET ${path}`,
          hint: "GET /api/v2 lists every route",
        },
        { status: 404 }
      ),
    () => Response.json(page),
  ]);
  const wait = recordedSleep();
  const client = createApiClient(stub.fetch, undefined, wait.sleep);
  expect(
    await client.listMyReplies({ cursor, kind: ["reply", "agent"], state: "dismissed" })
  ).toEqual(page);
  expect(wait.waits).toHaveLength(1);
  expect(stub.requests).toHaveLength(2);
  for (const request of stub.requests) {
    const url = new URL(request.path, "https://dispatch.example");
    expect(url.pathname).toBe(path);
    expect(Object.fromEntries(url.searchParams)).toEqual({ cursor, kind: "reply,agent" });
  }
});

test("Done falls back to legacy only after all four attempts receive NO_ROUTE", async () => {
  const path = "/api/v2/me/inbox/dismissed";
  const missing = () =>
    Response.json({ code: "NO_ROUTE", error: `no route for GET ${path}` }, { status: 404 });
  const older = { as_of: "2026-10-13T00:00:00Z", limit: 200, offset: 0, rows: [], total: 0 };
  const stub = scriptedFetch([
    missing,
    missing,
    missing,
    missing,
    () => Response.json({ ...older, mute_held: false }),
  ]);
  const wait = recordedSleep();
  const client = createApiClient(stub.fetch, undefined, wait.sleep);
  expect(await client.listMyReplies({ kind: ["reply", "agent"], state: "dismissed" })).toEqual(
    older
  );
  expect(wait.waits).toHaveLength(3);
  expect(
    stub.requests.map(({ path }) => new URL(path, "https://dispatch.example").pathname)
  ).toEqual([path, path, path, path, "/api/v1/me/replies"]);
});

test("Done does not fall back when a server refuses the supported route", async () => {
  const stub = scriptedFetch([
    () =>
      Response.json(
        { code: "OAUTH_SCOPE_REQUIRED", error: "person scope required" },
        { status: 403 }
      ),
  ]);
  const client = createApiClient(stub.fetch, undefined, recordedSleep().sleep);
  await expect(client.listMyReplies({ state: "dismissed" })).rejects.toMatchObject({
    code: "OAUTH_SCOPE_REQUIRED",
    status: 403,
  });
  expect(stub.requests).toHaveLength(1);
});

test("a rebuild of supplied markdown carries its count of deletes, and one from the latest version none", async () => {
  const stub = scriptedFetch([() => Response.json({}), () => Response.json({})]);
  const api = createApiClient(stub.fetch, undefined, recordedSleep().sleep);

  await api.rebuildArtifact(
    "artifact-1",
    { deleteCount: 2, markdown: "# Notes\n" },
    { key: "rebuild-1" }
  );
  await api.rebuildArtifact("artifact-1", undefined, { key: "rebuild-2" });
  expect(stub.requests.map(({ init, path }) => [path, JSON.parse(String(init?.body))])).toEqual([
    ["/api/v2/artifacts/artifact-1/rebuilds", { delete_count: 2, markdown: "# Notes\n" }],
    ["/api/v2/artifacts/artifact-1/rebuilds", {}],
  ]);
});

test("a 404 NOT_FOUND for a resource the server does not know is not sent again", async () => {
  const stub = scriptedFetch([
    () => Response.json({ code: "NOT_FOUND", error: "issue not found" }, { status: 404 }),
  ]);
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  await expect(api.getIssue("CORE-1")).rejects.toMatchObject({
    code: "NOT_FOUND",
    message: "issue not found",
    status: 404,
  });
  expect(stub.requests).toHaveLength(1);
  expect(wait.waits).toEqual([]);
});

test("a page of the issue list answered with a bare list rejects, and is not read as every issue", async () => {
  const page = { issues: [], limit: 200, offset: 0, total: 0 };
  const stub = scriptedFetch([() => Response.json([]), () => Response.json(page)]);
  const api = createApiClient(stub.fetch, undefined, recordedSleep().sleep);
  const query = { advances: ["ship-it"], limit: 200, offset: 0 };

  const error = await api.listIssuePage(query).catch((thrown: unknown) => thrown);
  expect(error).toBeInstanceOf(ApiError);
  expect(error).toMatchObject({
    code: "NOT_FOUND",
    message: NO_ROUTE_ROLLING_RELEASE_MESSAGE,
    status: 404,
  });
  expect(await api.listIssuePage(query)).toEqual(page);
  expect(stub.requests).toHaveLength(2);
});

test("a request aborted during a no-route wait rejects at once with the abort and is not sent again", async () => {
  const stub = scriptedFetch([
    () => noRoute("GET", "/api/github/rest/user"),
    () => Response.json({ login: "alice" }),
  ]);
  const controller = new AbortController();
  const reason = new Error("a newer read replaced this one");
  const wait: Sleep = (ms, signal) => {
    const waiting = sleep(ms, signal);
    controller.abort(reason);
    return waiting;
  };
  const api = createApiClient(stub.fetch, undefined, wait);

  await expect(api.githubRest("user", { signal: controller.signal })).rejects.toBe(reason);
  expect(stub.requests).toHaveLength(1);
});

test("a large buffered comments response lets another browser task run before the body drains", async () => {
  const comments = [{ body: "a".repeat(2 * 1024 * 1024), id: "comment-a" }];
  const encoded = new TextEncoder().encode(JSON.stringify(comments));
  const chunkBytes = 64 * 1024;
  const { promise: otherTask, resolve: recordOtherTask } = Promise.withResolvers<number>();
  let offset = 0;
  const stub = scriptedFetch([
    () =>
      new Response(
        new ReadableStream<Uint8Array>({
          pull(stream) {
            if (offset === 0) window.setTimeout(() => recordOtherTask(offset), 0);
            if (offset === encoded.length) {
              stream.close();
              return;
            }
            const end = Math.min(encoded.length, offset + chunkBytes);
            stream.enqueue(encoded.subarray(offset, end));
            offset = end;
          },
        })
      ),
  ]);
  const api = createApiClient(stub.fetch);
  const [answer, bytesAtOtherTask] = await Promise.all([api.listComments("ACME-1"), otherTask]);
  expect(answer.map(({ body, id }) => ({ body, id }))).toEqual(comments);
  expect(bytesAtOtherTask).toBeGreaterThan(0);
  expect(bytesAtOtherTask).toBeLessThan(encoded.length);
});

test("a large single fetch chunk reaches the response reader in bounded slices", async () => {
  const bytes = new Uint8Array(2 * 1024 * 1024);
  bytes[bytes.length - 1] = 37;
  const stub = scriptedFetch([
    () =>
      new Response(
        new ReadableStream<Uint8Array>({
          start(stream) {
            stream.enqueue(bytes);
            stream.close();
          },
        })
      ),
  ]);
  const reader = (await createApiClient(stub.fetch).githubRest("user")).body?.getReader();
  if (reader === undefined) throw new Error("expected a streaming body");
  let received = 0;
  let last = 0;
  for (;;) {
    const part = await reader.read();
    if (part.done) break;
    expect(part.value.byteLength).toBeLessThan(bytes.length);
    received += part.value.byteLength;
    last = part.value[part.value.byteLength - 1] ?? 0;
  }
  expect(received).toBe(bytes.length);
  expect(last).toBe(37);
});

test("a media reread can bypass the browser's immutable response cache", async () => {
  const stub = scriptedFetch([
    () => new Response("synthetic", { headers: { "Content-Disposition": "attachment" } }),
  ]);
  const api = createApiClient(stub.fetch);
  await api.getArtifactVersionBytes("artifact-1", 1, { cache: "no-store" });
  expect(stub.requests).toHaveLength(1);
  expect(stub.requests[0]?.init?.cache).toBe("no-store");
});

test("a hidden Inbox tab downloads an attachment without waiting for timers", async () => {
  const bytes = new Uint8Array(2 * 1024 * 1024 + 1).fill(43);
  const api = createApiClient(
    scriptedFetch([
      () =>
        new Response(bytes, {
          headers: {
            "Content-Disposition": "attachment",
            "Content-Type": "application/octet-stream",
          },
        }),
    ]).fetch
  );
  const visible = Object.getOwnPropertyDescriptor(document, "visibilityState");
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  const setTimer = window.setTimeout;
  const timer = Object.getOwnPropertyDescriptor(window, "setTimeout");
  const schedule: Window["setTimeout"] = (handler, delay, ...args) => {
    if (delay === 0) throw new Error("a hidden page cannot depend on a zero-delay timer");
    return setTimer(handler, delay, ...args);
  };
  Object.defineProperty(window, "setTimeout", { configurable: true, value: schedule });
  try {
    const answer = await api.getArtifactVersionBytes("artifact-1", 1);
    expect(new Uint8Array(await answer.blob.arrayBuffer())).toEqual(bytes);
  } finally {
    if (timer === undefined) Reflect.deleteProperty(window, "setTimeout");
    else Object.defineProperty(window, "setTimeout", timer);
    if (visible === undefined) Reflect.deleteProperty(document, "visibilityState");
    else Object.defineProperty(document, "visibilityState", visible);
  }
});

test("an attachment download resumes when its tab hides during a yield", async () => {
  const bytes = new Uint8Array(2 * 1024 * 1024 + 1).fill(43);
  const api = createApiClient(
    scriptedFetch([() => new Response(bytes, { headers: { "Content-Disposition": "attachment" } })])
      .fetch
  );
  const visibility = Object.getOwnPropertyDescriptor(document, "visibilityState");
  const timer = Object.getOwnPropertyDescriptor(window, "setTimeout");
  const setTimer = window.setTimeout;
  const posted = Promise.withResolvers<void>();
  let hidden = false;
  let release: (() => void) | undefined;
  let completed = false;
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => (hidden ? "hidden" : "visible"),
  });
  const schedule: Window["setTimeout"] = (handler, delay, ...args) => {
    if (delay !== 0 || typeof handler !== "function") return setTimer(handler, delay, ...args);
    release = () => handler(...args);
    posted.resolve();
    return -1;
  };
  Object.defineProperty(window, "setTimeout", { configurable: true, value: schedule });
  const download = api.getArtifactVersionBytes("artifact-1", 1).then((answer) => {
    completed = true;
    return answer;
  });
  try {
    await Promise.race([posted.promise, download]);
    expect(release).toBeDefined();
    expect(completed).toBe(false);
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    await nextTask();
    expect(completed).toBe(true);
    const answer = await download;
    expect(new Uint8Array(await answer.blob.arrayBuffer())).toEqual(bytes);
  } finally {
    if (timer === undefined) Reflect.deleteProperty(window, "setTimeout");
    else Object.defineProperty(window, "setTimeout", timer);
    if (visibility === undefined) Reflect.deleteProperty(document, "visibilityState");
    else Object.defineProperty(document, "visibilityState", visibility);
    release?.();
    await download;
  }
});

test("aborting a read stops forwarding slices already buffered by the browser", async () => {
  const stub = scriptedFetch([() => new Response(new Uint8Array(2 * 1024 * 1024))]);
  const abort = new AbortController();
  const api = createApiClient(stub.fetch);
  const reader = (await api.githubRest("user", { signal: abort.signal })).body?.getReader();
  if (reader === undefined) throw new Error("expected a streaming body");
  expect((await reader.read()).done).toBe(false);
  const reason = new Error("the reader left this pane");
  abort.abort(reason);
  await expect(reader.read()).rejects.toBe(reason);
});

const CAPABILITIES = "document-delete,send-at-commit,unsubscribe-request";

test("every request names the page build, its browser, its tab, its purpose and each web capability", async () => {
  const script = runningPage("/assets/index-current.js");
  const stub = scriptedFetch([
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
    () => noRoute("POST", "/api/v1/issues"),
    () => Response.json({ key: "CORE-1" }, { status: 201 }),
  ]);
  const uploads: RequestInit[] = [];
  const upload: UploadImplementation = async (_path, init) => {
    uploads.push(init);
    return Response.json(
      { artifact: { id: "artifact-1", issue_key: "CORE-1", name: "notes.md", slug: "notes-md" } },
      { status: 201 }
    );
  };
  const api = createApiClient(stub.fetch, upload, recordedSleep().sleep);
  try {
    await api.whoAmI();
    await api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
    await api.uploadArtifact(
      { issue: "CORE-1" },
      { file: new File(["# Notes\n"], "notes.md", { type: "text/markdown" }), name: "notes.md" },
      { key: "upload-1" }
    );
    expect(
      [...stub.requests.map((request) => request.init), ...uploads].map((init) => {
        const headers = new Headers(init?.headers);
        return [
          ...["Build", "Browser", "Tab", "Read"].map((name) => headers.get(`Dispatch-Web-${name}`)),
          headers.get("Dispatch-Web-Capabilities"),
        ];
      })
    ).toEqual(
      ["initial", "write", "write", "write"].map((read) => [
        "/assets/index-current.js",
        webSocketParameters().web_browser,
        webSocketParameters().web_tab,
        read,
        CAPABILITIES,
      ])
    );
  } finally {
    script.remove();
  }
});

test("a page with no build names none, and still names its capabilities", async () => {
  const stub = scriptedFetch([
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
  ]);
  await createApiClient(stub.fetch).whoAmI();
  const headers = new Headers(stub.requests[0]?.init?.headers);
  expect(headers.get("Dispatch-Web-Build")).toBeNull();
  expect(headers.get("Dispatch-Web-Capabilities")).toBe(CAPABILITIES);
});

for (const kind of ["comment", "message"] as const) {
  test(`the Inbox's ${kind} thread read times only an Inbox press and preserves its answer`, async () => {
    const rumSpies = spyOnRum("changed");
    const originalURL = location.href;
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    const answer: CommentRead | MessageRead =
      kind === "comment"
        ? ({ comment: { id: "root" }, replies: [] } as unknown as CommentRead)
        : ({ message: { id: "root" }, replies: [] } as unknown as MessageRead);
    const stub = scriptedFetch([
      () => Response.json(answer),
      () =>
        Response.json(answer, {
          headers: { "Dispatch-Timing-Id": "6b8adbc8-9422-4055-9250-4d858c646d17" },
        }),
      () => Response.json(answer),
    ]);
    const client = createApiClient(stub.fetch);
    try {
      history.replaceState(null, "", "/");
      startBrowserVisit("/", "/", "inbox", undefined);
      const read = (press?: NamedPress): Promise<unknown> =>
        kind === "comment"
          ? client.getComment("root", press)
          : client.getMessage("CORE-1", "root", press);
      expect(await read()).toEqual(answer);
      const press = beginNamedPress("dispatch.inbox.open", {
        isTrusted: true,
        target: null,
        timeStamp: performance.now() - 1,
        type: "click",
      });
      expect(press).toBeDefined();
      expect(await read(press)).toEqual(answer);
      expect(press?.request?.fields.request_id).toBe("6b8adbc8-9422-4055-9250-4d858c646d17");
      const params: Readonly<Record<string, string>> =
        kind === "comment" ? { id: "root" } : { id: "root", key: "CORE-1" };
      const route = press?.request?.fields.request_route ?? "";
      const filled = route.replace(/\{(\w+)\}/g, (_, name: string) => params[name] ?? "");
      expect(filled).toBe(stub.requests[1]?.path);
      expect(await read()).toEqual(answer);
      expect(
        stub.requests.map(({ init }) => new Headers(init?.headers).get("Dispatch-Timing"))
      ).toEqual([null, "1", null]);
      const path =
        kind === "comment" ? "/api/v1/comments/root" : "/api/v1/issues/CORE-1/messages/root";
      expect(stub.requests.map((request) => request.path)).toEqual([path, path, path]);
    } finally {
      identifyBrowserUser(undefined);
      history.replaceState(null, "", originalURL);
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      rumSpies.mockRestore();
    }
  });
}

test("the read of an agent's stored messages tells the page Dispatch's time by its Date header", async () => {
  const served = Date.parse("2026-09-27T21:16:16Z");
  const api = createApiClient(
    scriptedFetch([() => Response.json([], { headers: { Date: new Date(served).toUTCString() } })])
      .fetch
  );
  expect(dispatchNow()).toBeUndefined();
  await api.listAgentMessages("planner-session");
  const read = dispatchNow() ?? Number.NaN;
  expect(read - served).toBeGreaterThanOrEqual(0);
  expect(read - served).toBeLessThan(1_000);
});
