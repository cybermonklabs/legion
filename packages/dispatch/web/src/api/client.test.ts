import { expect, spyOn, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE, type Sleep, sleep } from "@legion/contracts";

import { runningPage } from "../__tests__/running-page";
import {
  beginNamedPress,
  identifyBrowserUser,
  type NamedPress,
  startBrowserVisit,
} from "../lib/browser-timings";
import * as rum from "../lib/rum";
import {
  ApiError,
  createApiClient,
  type FetchImplementation,
  isNoRoute,
  type UploadImplementation,
} from "./client";
import type { CommentRead, MessageRead } from "./types";

// While a release rolls out, an older Dispatch process answers a route only the newer build serves
// with this 404. No handler ran, so the page sends the request again, and the next attempt may
// reach the newer process.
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

/** A fetch that answers each request with the next of `answers`, recording what it was sent. */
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

/** A sleep that returns at once and records each wait it was asked for. */
function recordedSleep(): { sleep: (ms: number) => Promise<void>; waits: number[] } {
  const waits: number[] = [];
  return {
    sleep: async (ms) => {
      waits.push(ms);
    },
    waits,
  };
}

test("a no-route answer is sent again, and the next answer resolves the request", async () => {
  const stub = scriptedFetch([
    () => noRoute("GET", "/auth/whoami"),
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
  ]);
  const wait = recordedSleep();
  const api = createApiClient(stub.fetch, undefined, wait.sleep);

  expect(await api.whoAmI()).toEqual({ event_head: "0", kind: "user", login: "alice" });
  expect(stub.requests.map((request) => request.path)).toEqual(["/auth/whoami", "/auth/whoami"]);
  // One wait of a second, jittered by a quarter either way.
  expect(wait.waits).toHaveLength(1);
  expect(wait.waits[0]).toBeGreaterThanOrEqual(750);
  expect(wait.waits[0]).toBeLessThanOrEqual(1_250);
});

// An older process answers an `/api/v2` path it has no route for `404 NO_ROUTE` rather than
// `404 NOT_FOUND` (`writeNoRoute`): the same no-route answer, sent again the same way. The
// comment editor's body read is such a route, which a release before it does not serve.
test("an /api/v2 route answered 404 NO_ROUTE is sent again, and the next answer resolves the request", async () => {
  const stub = scriptedFetch([
    () =>
      Response.json(
        {
          code: "NO_ROUTE",
          error: "no route for GET /api/v2/comments/c-1/body",
          hint: "GET /api/v2 lists every route",
        },
        { status: 404 }
      ),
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
  expect(NO_ROUTE_ROLLING_RELEASE_MESSAGE).toBe(
    "The Dispatch process that answered does not offer this action yet, because a new release " +
      "of Dispatch is in progress. Try again in one minute."
  );
  expect(isNoRoute(error)).toBe(false);
  expect(stub.requests).toHaveLength(4);
  // Waits of 1 s, 2 s and 4 s, each jittered by a quarter either way.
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
  // The same intent, so the same key: no handler ran under the first attempt's no-route answer.
  expect(second?.init?.headers).toEqual(first?.init?.headers as HeadersInit);
  // The client sends its headers as pairs, and a header name is case-insensitive - Bun's own
  // Headers lower-cases every name while the DOM this suite preloads keeps the case it was given -
  // so the names are folded here rather than written as one runtime spells them.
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

// This server and the release before it answer a page of the issue list, a request that names
// `limit`, with the page object. A bare list there is a wrong answer, so the read rejects it, as a
// thread page's read does, rather than reading it as a page that holds every issue.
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
  // The shared wait, with the caller's abort arriving once the wait has begun.
  const wait: Sleep = (ms, signal) => {
    const waiting = sleep(ms, signal);
    controller.abort(reason);
    return waiting;
  };
  // `githubRest` hands the caller's init to the one request path every method shares, so the
  // caller's signal is the one the wait is given.
  const api = createApiClient(stub.fetch, undefined, wait);

  await expect(api.githubRest("user", { signal: controller.signal })).rejects.toBe(reason);
  expect(stub.requests).toHaveLength(1);
});

// Every request the page makes names its build, so Dispatch's request log tells the requests of
// a tab of one build from another's: a read, a write, a write answered with no route and sent
// again, and an upload, which goes through the upload transport rather than fetch.
test("every request names the page's entry chunk in Dispatch-Web-Build", async () => {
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
      [...stub.requests.map((request) => request.init), ...uploads].map((init) =>
        new Headers(init?.headers).get("Dispatch-Web-Build")
      )
    ).toEqual([
      "/assets/index-current.js",
      "/assets/index-current.js",
      "/assets/index-current.js",
      "/assets/index-current.js",
    ]);
  } finally {
    script.remove();
  }
});

// A page that names no entry chunk and has no build id - bun's test runner defines none - names no
// build, rather than an empty one.
test("a page with no build names none", async () => {
  const stub = scriptedFetch([
    () => Response.json({ event_head: "0", kind: "user", login: "alice" }),
  ]);
  await createApiClient(stub.fetch).whoAmI();
  expect(new Headers(stub.requests[0]?.init?.headers).get("Dispatch-Web-Build")).toBeNull();
});

for (const kind of ["comment", "message"] as const) {
  test(`a focused ${kind} read times only an Inbox press and preserves its answer`, async () => {
    const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
    const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
    const originalURL = location.href;
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    const answer = (
      kind === "comment"
        ? { comment: { id: "root" }, replies: [] }
        : { message: { id: "root" }, replies: [] }
    ) as unknown as CommentRead | MessageRead;
    const stub = scriptedFetch([
      () => Response.json(answer),
      () =>
        Response.json(answer, {
          headers: {
            "Dispatch-Timing-Id": "6b8adbc8-9422-4055-9250-4d858c646d17",
          },
        }),
      () => Response.json({ code: "NOT_FOUND", error: "missing" }, { status: 404 }),
    ]);
    const client = createApiClient(stub.fetch);
    try {
      history.replaceState(null, "", "/");
      startBrowserVisit("/", "/", "inbox", undefined);
      const read = (press?: NamedPress) =>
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
      const route =
        kind === "comment" ? "/api/v1/comments/{id}" : "/api/v1/issues/{key}/messages/{id}";
      expect(press?.request?.fields).toMatchObject({
        request_id: "6b8adbc8-9422-4055-9250-4d858c646d17",
        request_route: route,
      });
      expect(
        stub.requests
          .slice(0, 2)
          .map(({ init }) => new Headers(init?.headers).get("Dispatch-Timing"))
      ).toEqual([null, "1"]);
      expect(stub.requests.map(({ path }) => path)).toEqual([
        kind === "comment" ? "/api/v1/comments/root" : "/api/v1/issues/CORE-1/messages/root",
        kind === "comment" ? "/api/v1/comments/root" : "/api/v1/issues/CORE-1/messages/root",
      ]);
      await expect(read()).rejects.toMatchObject({ status: 404 });
    } finally {
      identifyBrowserUser(undefined);
      history.replaceState(null, "", originalURL);
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      startView.mockRestore();
      tracking.mockRestore();
    }
  });
}
