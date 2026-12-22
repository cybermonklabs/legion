import { expect, test } from "bun:test";
import { setImmediate as nextTask } from "node:timers/promises";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE, type Sleep, sleep } from "@legion/contracts";
import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";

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
            // A real task distinguishes yielding the browser from draining only microtasks.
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
    const answer = await api.getArtifactVersion("artifact-1", 1);
    if (!("blob" in answer)) throw new Error("expected an attachment");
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
  const download = api.getArtifactVersion("artifact-1", 1).then((answer) => {
    completed = true;
    return answer;
  });
  try {
    await Promise.race([posted.promise, download]);
    expect(release).toBeDefined();
    expect(completed).toBe(false);
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    // Advance another task without releasing the timer the hidden browser would throttle.
    await nextTask();
    expect(completed).toBe(true);
    const answer = await download;
    if (!("blob" in answer)) throw new Error("expected an attachment");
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

// The readiness read alone sends no `Dispatch-Trees`: the early form draws no display tree of its
// ask (`blockReadiness`), while the thread reads draw theirs.
for (const kind of ["comment", "message", "readiness"] as const) {
  test(`the Inbox's ${kind} read times only an Inbox press, preserves its answer, and asks for display trees only where they are drawn`, async () => {
    // `setRumUser` must answer a change for `identifyBrowserUser` below to end the visit the row
    // starts.
    const rumSpies = spyOnRum("changed");
    const originalURL = location.href;
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    const answer: CommentRead | MessageRead | BlockReadiness =
      kind === "comment"
        ? ({ comment: { id: "root" }, replies: [] } as unknown as CommentRead)
        : kind === "message"
          ? ({ message: { id: "root" }, replies: [] } as unknown as MessageRead)
          : {
              admission: { state: "writable" },
              ask: null,
              document: "sha256:0",
              node: { type: "ask" },
            };
    const stub = scriptedFetch([
      () => Response.json(answer),
      () =>
        Response.json(answer, {
          headers: {
            "Dispatch-Timing-Id": "6b8adbc8-9422-4055-9250-4d858c646d17",
          },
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
          : kind === "message"
            ? client.getMessage("CORE-1", "root", press)
            : client.blockReadiness("doc-1", "ask-1", 1, 1, undefined, press);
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
        kind === "comment"
          ? "/api/v1/comments/{id}"
          : kind === "message"
            ? "/api/v1/issues/{key}/messages/{id}"
            : "/api/v2/artifacts/{id}/blocks/{block_id}/readiness";
      expect(press?.request?.fields).toMatchObject({
        request_id: "6b8adbc8-9422-4055-9250-4d858c646d17",
        request_route: route,
      });
      expect(await read()).toEqual(answer);
      expect(
        stub.requests.map(({ init }) => new Headers(init?.headers).get("Dispatch-Timing"))
      ).toEqual([null, "1", null]);
      const path =
        kind === "comment"
          ? "/api/v1/comments/root"
          : kind === "message"
            ? "/api/v1/issues/CORE-1/messages/root"
            : "/api/v2/artifacts/doc-1/blocks/ask-1/readiness?schema_creatable=1&schema_version=1";
      expect(stub.requests.map((request) => request.path)).toEqual([path, path, path]);
      const trees = kind === "readiness" ? null : "1";
      expect(
        stub.requests.map(({ init }) => new Headers(init?.headers).get("Dispatch-Trees"))
      ).toEqual([trees, trees, trees]);
    } finally {
      identifyBrowserUser(undefined);
      history.replaceState(null, "", originalURL);
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      rumSpies.mockRestore();
    }
  });
}
