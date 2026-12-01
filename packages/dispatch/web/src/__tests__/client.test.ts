import { expect, jest, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { QueryClient } from "@tanstack/react-query";

import {
  AnswerNotKeptError,
  ApiError,
  apiErrorMessage,
  createApiClient,
  type DispatchApiClient,
  type FetchImplementation,
  isCredentialFeatureOff,
  isDeliveryNotConfigured,
  isDocumentNewerContent,
  isDocumentSchemaError,
  isReferencesTimeout,
  isRetryableQueryError,
  isSearchTimeout,
  isUnauthorized,
  NetworkError,
  REQUEST_DEADLINE_MS,
  RequestTimeoutError,
  UnreadableAnswerError,
  type UploadImplementation,
  WRITE_METHODS,
  type WriteMethod,
} from "../api/client";
import { QUERY_RETRY_DELAY_MS, queryRetryDelay } from "../api/query-client";
import { FIRST_BACKOFF_MS, writeUnderKey } from "../features/writes/keyed-write";
import { onFakeClock, settle } from "./fake-clock";

interface RecordedRequest {
  body?: BodyInit | null;
  init?: RequestInit;
  path: string;
}

/** A list route's page holding no row, as `/api/v2` answers one. A test's Dispatch answers it to
 *  every request it names no answer for: a list read reads it whole, and any other read or write
 *  takes it as an answer whose members the test does not read. */
const EMPTY_PAGE = { items: [], limit: 50, offset: 0, total: 0 };

function stubFetch(
  handler: (request: RecordedRequest) => Response | Promise<Response> = () =>
    Response.json(EMPTY_PAGE)
): { fetch: FetchImplementation; requests: RecordedRequest[] } {
  const requests: RecordedRequest[] = [];

  return {
    fetch: async (input, init) => {
      const request = {
        body: init?.body,
        init,
        path: input.toString(),
      };
      requests.push(request);
      return handler(request);
    },
    requests,
  };
}

/** A fetch Dispatch answers only when the test says so (`answer`, in request order), and that
 *  rejects as a browser's does once the request's signal aborts: with the signal's reason. */
function heldFetch(): {
  answer: (response: Response) => void;
  fetch: FetchImplementation;
  requests: RecordedRequest[];
} {
  const requests: RecordedRequest[] = [];
  const answers: ((response: Response) => void)[] = [];
  return {
    answer: (response) => answers.shift()?.(response),
    fetch: (input, init) => {
      requests.push({ body: init?.body, init, path: input.toString() });
      const { promise, reject, resolve } = Promise.withResolvers<Response>();
      answers.push(resolve);
      const signal = init?.signal;
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
    requests,
  };
}

/** What `pending` settled with: its value, or what it rejected with. */
function outcome(pending: Promise<unknown>): Promise<unknown> {
  return pending.then(
    (value) => value,
    (error: unknown) => error
  );
}

/** The bounds one press of a write gives the client: its key, which every write - a `POST`, a
 *  `PATCH`, a `PUT` and a `DELETE` - sends as `Idempotency-Key`. */
function keyed(key: string): { key: string } {
  return { key };
}

// A read Dispatch never answers would leave its page loading for good: every GET gives up at the
// deadline as a timeout, which the shared retry policy asks again, as it does a dropped connection.
test("a GET past the deadline fails with RequestTimeoutError", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const read = outcome(api.getIssueSummary("CORE-1"));
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    expect(stub.requests[0]?.init?.signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);
    const error = await read;

    expect(error).toBeInstanceOf(RequestTimeoutError);
    expect(error).toMatchObject({ path: "/api/v2/issues/CORE-1" });
    expect(apiErrorMessage(error, "fallback")).toBe("Dispatch did not answer within 30 seconds");
    expect(isRetryableQueryError(error)).toBe(true);
  });
});

// The deadline is the wait for Dispatch's answer, not the download of it: headers that arrive in
// time start a body that may take as long as the line needs, so a large read on a slow line is
// never cut off and asked again from the start.
test("a GET whose headers arrive at 29 s reads a body that streams for another 20 s", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);
    const encoder = new TextEncoder();
    let stream: ReadableStreamDefaultController<Uint8Array> | undefined;

    const read = outcome(api.getIssue("CORE-1"));
    const signal = stub.requests[0]?.init?.signal;
    jest.advanceTimersByTime(29_000);
    stub.answer(
      new Response(
        new ReadableStream<Uint8Array>({
          start(body) {
            stream = body;
            body.enqueue(encoder.encode('{"key":'));
            // A browser errors the body of a request its signal aborts.
            signal?.addEventListener("abort", () => body.error(signal.reason), { once: true });
          },
        }),
        { headers: { "Content-Type": "application/json" } }
      )
    );
    await Promise.resolve();
    jest.advanceTimersByTime(10_000);
    stream?.enqueue(encoder.encode('"CORE-1",'));
    jest.advanceTimersByTime(10_000);
    expect(stub.requests[0]?.init?.signal?.aborted).toBe(false);
    stream?.enqueue(encoder.encode('"title":"Slow line"}'));
    stream?.close();

    expect(await read).toEqual({ key: "CORE-1", title: "Slow line" } as never);
  });
});

// W13. The deadline is on Dispatch's silence, not on the download: a body that keeps arriving is
// read however long it takes, so a slow line is never cut off and asked for again from the start.
test("a GET whose body streams a chunk every 10 s for a minute is read in full", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);
    const encoder = new TextEncoder();
    let stream: ReadableStreamDefaultController<Uint8Array> | undefined;

    const read = outcome(api.getIssue("CORE-1"));
    const signal = stub.requests[0]?.init?.signal;
    stub.answer(
      new Response(
        new ReadableStream<Uint8Array>({
          start(body) {
            stream = body;
            signal?.addEventListener("abort", () => body.error(signal.reason), { once: true });
          },
        }),
        { headers: { "Content-Type": "application/json" } }
      )
    );
    await Promise.resolve();
    const pieces = ['{"key":', '"CORE-1",', '"title":', '"Slow', ' line"', "}"];
    for (const piece of pieces) {
      jest.advanceTimersByTime(10_000);
      await Promise.resolve();
      expect(stub.requests[0]?.init?.signal?.aborted).toBe(false);
      stream?.enqueue(encoder.encode(piece));
      await Promise.resolve();
    }
    stream?.close();

    expect(await read).toEqual({ key: "CORE-1", title: "Slow line" } as never);
  });
});

// W13. And the silence between pieces is bounded as the wait for the headers is: a body that
// stops arriving is given up as a timeout, which the shared retry policy asks again, rather than
// holding one of the browser's few connections to Dispatch for good.
test("a GET whose body stalls past the deadline fails with RequestTimeoutError", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const read = outcome(api.getIssue("CORE-1"));
    const signal = stub.requests[0]?.init?.signal;
    stub.answer(
      new Response(
        new ReadableStream<Uint8Array>({
          start(body) {
            body.enqueue(new TextEncoder().encode('{"key":'));
            signal?.addEventListener("abort", () => body.error(signal.reason), { once: true });
          },
        }),
        { headers: { "Content-Type": "application/json" } }
      )
    );
    await Promise.resolve();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    await Promise.resolve();
    expect(stub.requests[0]?.init?.signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);

    const error = await read;
    expect(error).toBeInstanceOf(RequestTimeoutError);
    expect(isRetryableQueryError(error)).toBe(true);
  });
});

// A refusal's own body is read under the same deadline: `errorFrom` reads it before the error is
// raised, so a 500 whose reason never finishes arriving would otherwise hold the request, and
// one of the browser's few connections to Dispatch, for good. Given up, the request settles as
// the refusal Dispatch's headers named, with whatever reason reached the page.
test("a refusal whose body stalls is given up at the deadline and settles as the refusal", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const read = outcome(api.getIssue("CORE-1"));
    const signal = stub.requests[0]?.init?.signal;
    stub.answer(
      new Response(
        new ReadableStream<Uint8Array>({
          start(body) {
            body.enqueue(new TextEncoder().encode('{"error":'));
            signal?.addEventListener("abort", () => body.error(signal.reason), { once: true });
          },
        }),
        { headers: { "Content-Type": "application/json" }, status: 500 }
      )
    );
    await Promise.resolve();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    await Promise.resolve();
    expect(signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);

    const error = await read;
    expect(signal?.aborted).toBe(true);
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 500 });
  });
});

// A write is not abandoned at the read deadline: a comment that mentions agents can take the
// server longer, and its answer is still the write's outcome.
test("a POST carries no deadline", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const created = api.createIssue({ project: "CORE", title: "Slow to create" }, keyed("write-1"));
    jest.advanceTimersByTime(10 * 60_000);
    expect(stub.requests[0]?.init?.signal).toBeUndefined();
    stub.answer(Response.json({ key: "CORE-1" }));

    expect(await created).toEqual({ key: "CORE-1" } as never);
  });
});

// One attempt of a keyed send to a session is a write its caller bounds itself, and repeats.
test("a write given a deadline is held to it", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const sent = outcome(
      api.createAgentMessage(
        "planner-session",
        { body: "Ready?", delivery: "btw" },
        { ...keyed("send-1"), deadlineMs: 15_000 }
      )
    );
    jest.advanceTimersByTime(15_000);
    const error = await sent;

    expect(error).toBeInstanceOf(RequestTimeoutError);
    expect(apiErrorMessage(error, "fallback")).toBe("Dispatch did not answer within 15 seconds");
  });
});

// An attempt's deadline is on Dispatch's silence, its body included: headers that arrive in time
// with a body that then stops are no answer, and the attempt is made again under its key.
test("a write given a deadline is held to it once its body goes silent", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const sent = outcome(
      api.createBroadcast(
        { body: "Ready?", delivery: "btw", session_ids: ["planner"] },
        { ...keyed("send-1"), deadlineMs: 15_000 }
      )
    );
    const signal = stub.requests[0]?.init?.signal;
    stub.answer(
      new Response(
        new ReadableStream({
          start(body) {
            body.enqueue(new TextEncoder().encode('{"id":'));
            signal?.addEventListener("abort", () => body.error(signal.reason), { once: true });
          },
        }),
        { headers: { "Content-Type": "application/json" } }
      )
    );
    await Promise.resolve();
    jest.advanceTimersByTime(15_000);

    expect(await sent).toBeInstanceOf(RequestTimeoutError);
  });
});

/** An upload transport the test drives: `progress` as each piece of the body goes up, `answer`
 *  once Dispatch has it, and it fails as the browser's does once its signal aborts. */
function heldUpload(): {
  answer: (response: Response) => void;
  progress: () => void;
  upload: UploadImplementation;
  uploads: number;
} {
  const held = {
    answer: (_response: Response) => {},
    progress: () => {},
    upload: ((_path, init, progress) => {
      held.uploads += 1;
      const { promise, reject, resolve } = Promise.withResolvers<Response>();
      held.answer = resolve;
      held.progress = progress;
      init.signal?.addEventListener("abort", () => reject(init.signal?.reason), { once: true });
      return promise;
    }) as UploadImplementation,
    uploads: 0,
  };
  return held;
}

// W23. An attempt is cut off only after 15 s with no progress, so an upload whose body keeps going
// up lands however long it takes - here 60 s - while one that goes silent for 16 s is given up,
// for the caller to make again under its key.
test("an upload that streams for 60 s lands, and one silent for 16 s is cut off", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    const api = createApiClient(stubFetch().fetch, transport.upload);
    const file = new File(["x".repeat(1024)], "big.bin");
    const uploaded = outcome(
      api.uploadArtifact(
        { issue: "CORE-1" },
        { file, name: "big.bin" },
        {
          ...keyed("upload-1"),
          deadlineMs: 15_000,
        }
      )
    );
    for (let second = 0; second < 60; second += 5) {
      jest.advanceTimersByTime(5_000);
      transport.progress();
    }
    transport.answer(
      Response.json({ artifact: { id: "a" }, version: { number: 1 } }, { status: 201 })
    );
    expect(await uploaded).toMatchObject({ artifact: { id: "a" } });

    const silent = outcome(
      api.uploadArtifact(
        { issue: "CORE-1" },
        { file, name: "big.bin" },
        {
          ...keyed("upload-2"),
          deadlineMs: 15_000,
        }
      )
    );
    transport.progress();
    jest.advanceTimersByTime(16_000);
    expect(await silent).toBeInstanceOf(RequestTimeoutError);
    expect(transport.uploads).toBe(2);
  });
});

// W28. Errors are classified by kind: a connection that failed is a `NetworkError`, a 2xx whose
// body is not JSON is an `UnreadableAnswerError` (both tried again under the key), and a replayed
// 2xx reading ANSWER_NOT_KEPT is a landing with no answer. A 2xx that only happens to say
// ANSWER_NOT_KEPT without being a replay is the resource itself.
test("a write's failures are classified by kind", async () => {
  const failing = createApiClient(async () => {
    throw new TypeError("Failed to fetch");
  });
  expect(
    await outcome(failing.createIssue({ project: "CORE", title: "x" }, keyed("k")))
  ).toBeInstanceOf(NetworkError);

  const proxyPage = createApiClient(async () => new Response("<html>502</html>", { status: 200 }));
  expect(
    await outcome(proxyPage.createIssue({ project: "CORE", title: "x" }, keyed("k")))
  ).toBeInstanceOf(UnreadableAnswerError);

  const notKept = { code: "ANSWER_NOT_KEPT", error: "answer too large" };
  const replayed = createApiClient(async () =>
    Response.json(notKept, { headers: { "Idempotency-Replayed": "?1" }, status: 201 })
  );
  const landed = await outcome(replayed.createIssue({ project: "CORE", title: "x" }, keyed("k")));
  expect(landed).toBeInstanceOf(AnswerNotKeptError);
  expect(landed).toMatchObject({ code: "ANSWER_NOT_KEPT", status: 201 });

  const fresh = createApiClient(async () => Response.json(notKept, { status: 201 }));
  expect(await fresh.createIssue({ project: "CORE", title: "x" }, keyed("k"))).toEqual(
    notKept as never
  );

  const busy = createApiClient(async () =>
    Response.json(
      { code: "KEY_IN_FLIGHT", error: "running" },
      { headers: { "Retry-After": "2" }, status: 409 }
    )
  );
  expect(
    await outcome(busy.createIssue({ project: "CORE", title: "x" }, keyed("k")))
  ).toMatchObject({
    code: "KEY_IN_FLIGHT",
    retryAfterMs: 2_000,
  });
});

// W28. An answer whose body stops part way down says nothing of what Dispatch did, as a
// connection that never answered says nothing: it is a `NetworkError`, which the write waits out
// and asks again under its own key. Refused instead, its Retry would mint a new key and Dispatch
// would make the person's write a second time.
test("a 2xx whose body read fails is a NetworkError, retried under its key", async () => {
  // A browser errors the body of a response whose connection dropped under it.
  const cutOff = () =>
    new Response(
      new ReadableStream<Uint8Array>({
        start: (body) => body.error(new TypeError("network error")),
      }),
      { status: 201 }
    );

  const dropped = createApiClient(async () => cutOff());
  expect(
    await outcome(dropped.createIssue({ project: "CORE", title: "x" }, keyed("k")))
  ).toBeInstanceOf(NetworkError);

  // And the write's policy admits it: `retryAfter` gives a `NetworkError` a wait rather than
  // `undefined`, so the write waits its first backoff and asks again under the same key.
  await onFakeClock(async () => {
    let attempts = 0;
    const api = createApiClient(async () => {
      attempts += 1;
      return attempts === 1 ? cutOff() : Response.json({ key: "CORE-1" }, { status: 201 });
    });

    const made = writeUnderKey(
      (bounds) => api.createIssue({ project: "CORE", title: "x" }, bounds),
      "k",
      { carried: null }
    );
    await settle();
    expect(attempts).toBe(1);
    jest.advanceTimersByTime(FIRST_BACKOFF_MS);

    expect(await made).toMatchObject({ key: "CORE-1" });
    expect(attempts).toBe(2);
  });
});

// W26. Every write names the person who pressed it (`Dispatch-Login`), so Dispatch refuses it
// under anyone else's session; a write with no login says nothing.
test("a write carries the login of the person who pressed it", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);
  await api.patchIssue("CORE-1", { status: "done" }, { key: "k", login: "alice" });
  await api.putIssueState("CORE-1", { pinned: true }, { key: "p", login: "alice" });
  await api.patchIssue("CORE-1", { status: "done" }, { key: "k" });
  expect(stub.requests.map(({ init }) => new Headers(init?.headers).get("Dispatch-Login"))).toEqual(
    ["alice", "alice", null]
  );
});

// Chromium and WebKit hand a fetched 204 an empty, non-null `body` stream, and refuse to build a
// new 204 Response around one, as the Fetch standard says (Bun builds it, so the test enforces
// the rule). A keyed write's answer is watched for silence (`deadlineMs`), so an answered DELETE
// with no content - an agent token revoked - is still a landing with nothing, never an error of
// the page's own.
test("a keyed DELETE answered 204 with an empty body stream lands", async () => {
  const BunResponse = globalThis.Response;
  class FetchResponse extends BunResponse {
    constructor(body?: BodyInit | null, init?: ResponseInit) {
      if (body != null && [101, 204, 205, 304].includes(init?.status ?? 200)) {
        throw new TypeError("Response with null body status cannot have body");
      }
      super(body, init);
    }
  }
  const answered = createApiClient(async () => {
    const response = new BunResponse(null, { status: 204 });
    const empty = new ReadableStream({ start: (controller) => controller.close() });
    Object.defineProperty(response, "body", { value: empty });
    return response;
  });
  globalThis.Response = FetchResponse as typeof Response;
  try {
    expect(
      await answered.revokeAgentToken("token-1", { deadlineMs: 15_000, key: "k", login: "alice" })
    ).toBeUndefined();
  } finally {
    globalThis.Response = BunResponse;
  }
});

// The caller's own abort is the caller's: it ends the request as itself, not as a timeout, and
// a request the caller lets run is still held to the deadline.
test("a caller's signal still aborts", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);
    const caller = new AbortController();

    const left = outcome(api.githubRest("repos/acme/dispatch/pulls/7", { signal: caller.signal }));
    const reason = new Error("the reader left");
    caller.abort(reason);
    expect(await left).toBe(reason);

    const kept = outcome(
      api.githubRest("repos/acme/dispatch/pulls/8", { signal: new AbortController().signal })
    );
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS);
    expect(await kept).toBeInstanceOf(RequestTimeoutError);
  });
});

// A version's bytes can be a large file on a slow line: its download is the one GET with no
// deadline.
test("a version download carries no deadline", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const download = api.getArtifactVersion("artifact-1", 3);
    jest.advanceTimersByTime(10 * 60_000);
    expect(stub.requests[0]?.init?.signal).toBeUndefined();
    stub.answer(new Response(new Blob(["bytes"]), { headers: { "Content-Type": "image/png" } }));

    expect(await download).toMatchObject({ mime: "image/png", version: 3 });
  });
});

test("API client does not invoke its default fetch as a client method", async () => {
  const originalFetch = globalThis.fetch;
  let receiver: unknown;

  globalThis.fetch = function (this: unknown): Promise<Response> {
    receiver = this;
    return Promise.resolve(Response.json({ login: "alice" }));
  } as unknown as typeof fetch;

  try {
    const api = createApiClient();
    await api.whoAmI();
    expect(receiver).not.toBe(api);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("API client uploads inline artifact content as JSON and files as multipart", async () => {
  const stub = stubFetch(() => Response.json({ artifact: {}, version: {} }));
  const api = createApiClient(stub.fetch);

  await api.uploadArtifact(
    { issue: "CORE-1" },
    { content: "# Spec\n", name: "spec.md" },
    keyed("upload-1")
  );
  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      file: new File(["spec"], "spec.md", { type: "text/markdown" }),
      name: "spec.md",
    },
    keyed("upload-2")
  );

  const [inline, multipart] = stub.requests;
  expect(inline?.path).toBe("/api/v2/issues/CORE-1/artifacts");
  expect(inline?.init?.method).toBe("POST");
  expect(JSON.parse(String(inline?.init?.body))).toEqual({
    content: "# Spec\n",
    name: "spec.md",
  });
  expect(multipart?.init?.body).toBeInstanceOf(FormData);
  expect((multipart?.init?.body as FormData | undefined)?.get("name")).toBe("spec.md");
});

test("API client sends the documented method and JSON body for mutations", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.createProject(
    {
      actor: { id: "session-1", kind: "session" },
      key: "CORE",
      name: "Core",
    },
    keyed("write-1")
  );
  await api.patchIssue("CORE-1", { status: "done" }, keyed("write-2"));
  await api.answerAsk(
    "ask-1",
    {
      selected: ["Ship"],
      text: "Approved",
      expected_edited_at: "2026-09-12T12:00:00Z",
    },
    keyed("write-3")
  );

  expect(stub.requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["POST", "/api/v2/projects"],
    ["PATCH", "/api/v2/issues/CORE-1"],
    ["PUT", "/api/v2/asks/ask-1/state"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({
    actor: { id: "session-1", kind: "session" },
    key: "CORE",
    name: "Core",
  });
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({ status: "done" });
  // An answer is the ask's state moving to `answered`, carrying what was picked and written.
  expect(JSON.parse(stub.requests[2]?.body as string)).toEqual({
    expected_edited_at: "2026-09-12T12:00:00Z",
    selected: ["Ship"],
    state: "answered",
    text: "Approved",
  });
});

test("API client sends comment edits to their endpoint, and the reopen as the comment's state", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.editComment("comment-1", { body: "Revised comment" }, keyed("write-1"));
  await api.reopenComment("comment-1", keyed("write-2"));

  expect(stub.requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["PATCH", "/api/v2/comments/comment-1"],
    ["PUT", "/api/v2/comments/comment-1/state"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({ body: "Revised comment" });
  // A reopen is the comment's state moving back to `open`; the person is the caller's own
  // credential, so the body names nothing else.
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({ state: "open" });
});

test("API client sends project default repository requests to their route", async () => {
  const stub = stubFetch(() => Response.json({ default_repository: "owner/repo", key: "CORE" }));
  const settingsApi = createApiClient(stub.fetch);

  await settingsApi.putProjectDefaultRepository("CORE", "owner/repo", keyed("put-1"));
  await settingsApi.putProjectDefaultRepository("CORE", null, keyed("put-2"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["PATCH", "/api/v2/projects/CORE"],
    ["PATCH", "/api/v2/projects/CORE"],
  ]);
  // A set names the repository, and a clear sends null rather than leaving the member out.
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({
    default_repository: "owner/repo",
  });
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({ default_repository: null });
});

test("API client sends architecture source requests to their routes", async () => {
  // `/api/v2` lists sources one project at a time, so every project's list is the projects'
  // list read first, then each project's own.
  const stub = stubFetch((request) =>
    Response.json(
      request.path === "/api/v2/projects"
        ? { ...EMPTY_PAGE, items: [{ key: "CORE", name: "Core" }], total: 1 }
        : EMPTY_PAGE
    )
  );
  const settingsApi = createApiClient(stub.fetch);

  await settingsApi.listArchitectureSources();
  await settingsApi.listProjectArchitectureSources("CORE");
  await settingsApi.putArchitectureSource(
    "CORE",
    "legion/arch",
    { branch: "main" },
    keyed("write-1")
  );
  await settingsApi.syncArchitectureSource("CORE", "legion/arch", keyed("write-2"));
  await settingsApi.deleteArchitectureSource("CORE", "acme/infra", keyed("write-3"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects"],
    ["GET", "/api/v2/projects/CORE/architecture-sources"],
    ["GET", "/api/v2/projects/CORE/architecture-sources"],
    ["PUT", "/api/v2/projects/CORE/architecture-sources/legion/arch"],
    ["POST", "/api/v2/projects/CORE/architecture-syncs"],
    ["DELETE", "/api/v2/projects/CORE/architecture-sources/acme/infra"],
  ]);
  // The repository is the address; the body carries only the branch.
  expect(JSON.parse(stub.requests[3]?.body as string)).toEqual({ branch: "main" });
  // A sync names the one repository it imports.
  expect(JSON.parse(stub.requests[4]?.body as string)).toEqual({ repos: ["legion/arch"] });
});

test("API client sends project default assignee requests to their routes", async () => {
  const stub = stubFetch();
  const settingsApi = createApiClient(stub.fetch);

  await settingsApi.listProjectDefaultAssignees();
  await settingsApi.putProjectDefaultAssignee("CORE", "alice@example.com", keyed("put-1"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects?include=default_assignee"],
    ["PATCH", "/api/v2/projects/CORE"],
  ]);
  // The write always names a person: no body of this route clears a default.
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({
    default_assignee: "alice@example.com",
  });
});

test("API client sends inline artifacts as JSON", async () => {
  const stub = stubFetch(() => Response.json({ artifact: {}, version: {} }));
  const api = createApiClient(stub.fetch);

  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      content: "# Draft",
      name: "spec.md",
      summary: "Initial",
    },
    keyed("upload-1")
  );

  expect(stub.requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["POST", "/api/v2/issues/CORE-1/artifacts"],
  ]);
  // Every request the page makes carries `Dispatch-Trees: 1`, which is how the server is asked
  // for the reading it made of each stored text in its answer (`api/display_trees.go`); the
  // headers reach `fetch` as the pairs `answered` builds.
  expect(stub.requests[0]?.init?.headers).toEqual([
    ["Idempotency-Key", "upload-1"],
    ["Content-Type", "application/json"],
    ["Dispatch-Trees", "1"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({
    content: "# Draft",
    name: "spec.md",
    summary: "Initial",
  });
});

test("API client encodes list filters and artifact version query parameters", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.listIssues({
    pinned: true,
    open: true,
    project: ["CORE"],
    status: ["in progress"],
    parent: "CORE-1",
    updated_from: "2026-09-10T12:00:00Z",
    label: ["frontend", "docs"],
  });
  // An event's position is a string on `/api/v2`, and `ids` a list, each id its own value.
  await api.getIssueEvents("CORE-1", { after: "3", limit: 20 });
  await api.getIssueEvents("CORE-1", { before: "40", sort: "-seq" });
  await api.getIssueEvents("CORE-1", { ids: [42, 10] });
  await api.listComments("CORE-1", "spec");

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/issues?pinned=true&open=true&project=CORE&status=in+progress&parent=CORE-1&updated_from=2026-09-10T12%3A00%3A00Z&label=frontend&label=docs",
    "/api/v2/issues/CORE-1/events?after=3&limit=20",
    "/api/v2/issues/CORE-1/events?before=40&sort=-seq",
    "/api/v2/issues/CORE-1/events?ids=42&ids=10",
    "/api/v2/issues/CORE-1/comments?artifact=spec",
  ]);
});
// `/api/v2` searches on one route, whatever the search narrows by: each filter is a query key of
// its own, `project` repeated for each project and `from` bounding the rows' update.
test("API client searches with the documented query parameters", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.search("astrolabe");
  await api.search("astrolabe", { project: ["LEGION", "CORE"], limit: 5, offset: 10 });
  await api.search("astrolabe", { status: "in_progress" });
  await api.search("astrolabe", { number_project: "INFRA", keywords_only: true });
  await api.search("astrolabe", { author: "sami@example.com", from: "2026-11-01T00:00:00Z" });

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/search-results?q=astrolabe",
    "/api/v2/search-results?q=astrolabe&project=LEGION&project=CORE&limit=5&offset=10",
    "/api/v2/search-results?q=astrolabe&status=in_progress",
    "/api/v2/search-results?q=astrolabe&number_project=INFRA&keywords_only=true",
    "/api/v2/search-results?q=astrolabe&author=sami%40example.com&from=2026-11-01T00%3A00%3A00Z",
  ]);
});
test("API client reaches project artifact and owner-scoped document endpoints", async () => {
  const stub = stubFetch((request) => {
    // A slug read is the project's list narrowed to the one document the slug names.
    if (request.path.includes("slug=")) {
      return Response.json({ ...EMPTY_PAGE, items: [{ id: "artifact-1" }], total: 1 });
    }
    if (request.path.endsWith("?include=blocks")) return Response.json({ blocks: [] });
    return Response.json(EMPTY_PAGE);
  });
  const api = createApiClient(stub.fetch);

  await api.listProjectArtifacts("CORE");
  await api.listProjectArtifacts("CORE", true);
  await api.uploadArtifact(
    { project: "CORE" },
    { content: "# Design notes\n", name: "Design notes" },
    keyed("upload-1")
  );
  await api.getProjectArtifact("CORE", "design-notes");
  await api.getIssueSummary("CORE-1");
  await api.listArtifactAsks("artifact-1", "open");
  await api.createArtifactAsk("artifact-1", { question: "Ship?" }, keyed("write-1"));
  await api.listArtifactComments("artifact-1");
  await api.createArtifactComment("artifact-1", { body: "Looks good" }, keyed("write-2"));
  await api.getArtifactBlocks("artifact-1");
  await api.getIssueReferences("CORE-1");

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects/CORE/artifacts"],
    ["GET", "/api/v2/projects/CORE/artifacts?issue=none"],
    ["POST", "/api/v2/projects/CORE/artifacts"],
    ["GET", "/api/v2/projects/CORE/artifacts?issue=none&slug=design-notes"],
    ["GET", "/api/v2/issues/CORE-1"],
    ["GET", "/api/v2/artifacts/artifact-1/asks?state=open"],
    ["POST", "/api/v2/artifacts/artifact-1/asks"],
    ["GET", "/api/v2/artifacts/artifact-1/comments"],
    ["POST", "/api/v2/artifacts/artifact-1/comments"],
    ["GET", "/api/v2/artifacts/artifact-1?include=blocks"],
    ["GET", "/api/v2/issues/CORE-1/references"],
  ]);
  expect(JSON.parse(stub.requests[2]?.body as string)).toEqual({
    content: "# Design notes\n",
    name: "Design notes",
  });
});
test("a slug that names no document of a project is refused as the document's own read refuses it", async () => {
  const api = createApiClient(stubFetch().fetch);

  await expect(api.getProjectArtifact("CORE", "gone")).rejects.toMatchObject({
    code: "ARTIFACT_NOT_FOUND",
    status: 404,
  });
});
test("API client reaches an agent conversation's artifacts under the agent's session", async () => {
  const stub = stubFetch((request) =>
    Response.json(
      request.path.includes("slug=")
        ? { ...EMPTY_PAGE, items: [{ id: "artifact-9" }], total: 1 }
        : EMPTY_PAGE
    )
  );
  const api = createApiClient(stub.fetch);

  await api.uploadArtifact(
    { session: "ses/1" },
    { file: new File(["png"], "shot.png", { type: "image/png" }), name: "shot.png" },
    keyed("upload-1")
  );
  expect(await api.getAgentArtifact("ses/1", "shot-png")).toEqual({ id: "artifact-9" } as never);

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["POST", "/api/v2/agents/ses%2F1/artifacts"],
    ["GET", "/api/v2/agents/ses%2F1/artifacts?slug=shot-png"],
  ]);
});

test("API client exposes response status and server error code on failure", async () => {
  const stub = stubFetch(() =>
    Response.json({ error: "Issue is closed", code: "ISSUE_CLOSED" }, { status: 409 })
  );
  const api = createApiClient(stub.fetch);

  await expect(api.getIssue("CORE-1")).rejects.toMatchObject({
    code: "ISSUE_CLOSED",
    message: "Issue is closed",
    status: 409,
  });
});
test("isUnauthorized distinguishes a 401 from a transient 5xx failure", async () => {
  const unauthorized = createApiClient(stubFetch(() => new Response(null, { status: 401 })).fetch);
  const serverError = createApiClient(stubFetch(() => new Response(null, { status: 503 })).fetch);

  const [unauthorizedError, serverErrorResult] = await Promise.all([
    unauthorized.whoAmI().catch((error: unknown) => error),
    serverError.whoAmI().catch((error: unknown) => error),
  ]);

  expect(isUnauthorized(unauthorizedError)).toBe(true);
  expect(isUnauthorized(serverErrorResult)).toBe(false);
  expect(isUnauthorized(new TypeError("network error"))).toBe(false);
});

// A read refused with a `Retry-After` in seconds is asked again once that wait is out (the query
// client's `retryDelay`, which adds a random share of the wait again, here drawn at none), rather
// than after the page's own 500 ms, which would ask a refusing server again while it still
// refuses; Dispatch sends one with its `503 DATABASE_BUSY` and `503 REQUEST_TIMEOUT`
// (INFRA-592). A refusal without one, and a failed connection, keep the 500 ms. A write is
// stricter: it waits out only Dispatch's own busy codes (`busyRetryAfterMs`, write-store tests).
test("a read refused with a Retry-After waits it out, and a failure without one does not", async () => {
  const answered = async (status: number, code: string | undefined, retryAfter?: string) => {
    const client = createApiClient(
      stubFetch(
        () =>
          new Response(JSON.stringify({ code, error: "not now" }), {
            headers: retryAfter === undefined ? {} : { "Retry-After": retryAfter },
            status,
          })
      ).fetch
    );
    return client.whoAmI().catch((error: unknown) => error);
  };
  const none = () => 0;

  expect(queryRetryDelay(0, await answered(503, "DATABASE_BUSY", "7"), none)).toBe(7_000);
  expect(queryRetryDelay(1, await answered(503, "REQUEST_TIMEOUT", "2"), none)).toBe(2_000);
  expect(queryRetryDelay(0, await answered(503, "UNAVAILABLE", "7"), none)).toBe(7_000);
  // A refusal naming no wait, and a failed connection, keep the page's own wait.
  expect(queryRetryDelay(0, await answered(503, "DATABASE_BUSY"))).toBe(QUERY_RETRY_DELAY_MS);
  expect(queryRetryDelay(0, await answered(500, "INTERNAL"))).toBe(QUERY_RETRY_DELAY_MS);
  expect(queryRetryDelay(0, new TypeError("network error"))).toBe(QUERY_RETRY_DELAY_MS);
  // Both are still worth asking again: the policy decides whether, the delay decides when.
  expect(isRetryableQueryError(await answered(503, "DATABASE_BUSY", "7"))).toBe(true);
});

test(
  "isRetryableQueryError exempts an auth outcome (401), a credential-feature-off 404, an " +
    "unconfigured delivery timeline and a document outside the schema, but retries a transient 5xx",
  async () => {
    const unauthorized = createApiClient(
      stubFetch(() => new Response(null, { status: 401 })).fetch
    );
    const featureOff = createApiClient(
      stubFetch(() =>
        Response.json({ error: "not configured", code: "FEATURE_OFF" }, { status: 404 })
      ).fetch
    );
    const documentSchema = createApiClient(
      stubFetch(() =>
        Response.json(
          {
            error:
              "document is outside the Proof schema. A replacement from markdown discards every part of the document's current content that the markdown leaves out. A person decides whether to replace the document",
            code: "DOC_SCHEMA",
          },
          { status: 409 }
        )
      ).fetch
    );
    const serverError = createApiClient(stubFetch(() => new Response(null, { status: 503 })).fetch);
    const deliveryUnset = createApiClient(
      stubFetch(() =>
        Response.json(
          { error: "delivery is not configured", code: "DELIVERY_NOT_CONFIGURED" },
          { status: 404 }
        )
      ).fetch
    );
    const referencesTimeout = createApiClient(
      stubFetch(() =>
        Response.json(
          {
            error: "the issue's reference closure ran past its 2s bound",
            code: "REFERENCES_TIMEOUT",
          },
          { status: 503 }
        )
      ).fetch
    );
    const searchTimeout = createApiClient(
      stubFetch(() =>
        Response.json(
          {
            error:
              "the search statement ran past its 15s bound, so nothing was found; try again later or narrow the query",
            code: "SEARCH_TIMEOUT",
          },
          { status: 503 }
        )
      ).fetch
    );

    const [
      unauthorizedError,
      featureOffError,
      documentSchemaError,
      serverErrorResult,
      deliveryUnsetError,
      referencesTimeoutError,
      searchTimeoutError,
    ] = await Promise.all([
      unauthorized.whoAmI().catch((error: unknown) => error),
      featureOff.getCredentialGrants().catch((error: unknown) => error),
      documentSchema.getArtifactText("artifact-1").catch((error: unknown) => error),
      serverError.whoAmI().catch((error: unknown) => error),
      // The run route answers 404 DELIVERY_NOT_CONFIGURED while no settings row exists.
      deliveryUnset.getDeliveryRun(7).catch((error: unknown) => error),
      referencesTimeout.getIssueReferences("CORE-1").catch((error: unknown) => error),
      searchTimeout.search("astrolabe").catch((error: unknown) => error),
    ]);

    expect(isRetryableQueryError(unauthorizedError)).toBe(false);
    expect(isCredentialFeatureOff(featureOffError)).toBe(true);
    expect(isRetryableQueryError(featureOffError)).toBe(false);
    expect(isRetryableQueryError(documentSchemaError)).toBe(false);
    expect(isRetryableQueryError(serverErrorResult)).toBe(true);
    expect(isDeliveryNotConfigured(deliveryUnsetError)).toBe(true);
    expect(isRetryableQueryError(deliveryUnsetError)).toBe(false);
    // A references walk cut at its bound costs the database the bound again on each retry.
    expect(isReferencesTimeout(referencesTimeoutError)).toBe(true);
    expect(isRetryableQueryError(referencesTimeoutError)).toBe(false);
    // So does a search whose statement ran past its bound; any other 503 is still retried.
    expect(isSearchTimeout(searchTimeoutError)).toBe(true);
    expect(isRetryableQueryError(searchTimeoutError)).toBe(false);
    expect(isSearchTimeout(serverErrorResult)).toBe(false);
  }
);

test("a refusal keeps the server's Retry-After in delta-seconds, and no delay for a date or junk", async () => {
  const refusal = (headers: Record<string, string>) =>
    createApiClient(
      stubFetch(() =>
        Response.json({ code: "OVERLOADED", error: "busy" }, { headers, status: 503 })
      ).fetch
    )
      .whoAmI()
      .catch((error: unknown) => error);

  const [seconds, date, junk, none] = await Promise.all([
    refusal({ "Retry-After": "2" }),
    refusal({ "Retry-After": "Wed, 21 Oct 2026 07:28:00 GMT" }),
    refusal({ "Retry-After": "-1" }),
    refusal({}),
  ]);

  expect(seconds).toMatchObject({ code: "OVERLOADED", retryAfterMs: 2_000, status: 503 });
  expect(date).toMatchObject({ retryAfterMs: undefined, status: 503 });
  expect(junk).toMatchObject({ retryAfterMs: undefined, status: 503 });
  expect(none).toMatchObject({ retryAfterMs: undefined, status: 503 });
  expect(isRetryableQueryError(seconds)).toBe(true);
});

test(
  "a document holding content this build cannot read is DOC_NEWER_CONTENT, not the repair state, " +
    "and its read is retried, since another build may answer the next one",
  async () => {
    const newer = createApiClient(
      stubFetch(() =>
        Response.json(
          {
            error:
              "this Dispatch process's build cannot read an element of this document. Try again in one minute.",
            code: "DOC_NEWER_CONTENT",
          },
          { status: 409 }
        )
      ).fetch
    );
    const newerError = await newer.getArtifactText("artifact-1").catch((error: unknown) => error);

    expect(isDocumentNewerContent(newerError)).toBe(true);
    expect(isDocumentSchemaError(newerError)).toBe(false);
    expect(isRetryableQueryError(newerError)).toBe(true);
  }
);

test(
  "the production retry policy issues one credential request when the broker is unconfigured, " +
    "not three (every query shares this policy from main.tsx)",
  async () => {
    const stub = stubFetch(() =>
      Response.json({ error: "not configured", code: "FEATURE_OFF" }, { status: 404 })
    );
    const client = createApiClient(stub.fetch);
    // Mirrors main.tsx's shared QueryClient retry options exactly.
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: {
          retry: (failureCount, error) => failureCount < 2 && isRetryableQueryError(error),
          retryDelay: queryRetryDelay,
        },
      },
    });

    try {
      await expect(
        queryClient.fetchQuery({
          queryFn: () => client.getCredentialGrants(),
          queryKey: ["credential-grants"],
        })
      ).rejects.toMatchObject({ code: "FEATURE_OFF" });

      // isRetryableQueryError must treat FEATURE_OFF as non-retryable: if it doesn't, every
      // credential page opened where DISPATCH_AGENT_SECRETS_URL is unset issues three requests
      // (and logs three failed fetches) instead of one, the same shape as an unconfigured
      // architecture source.
      expect(stub.requests).toHaveLength(1);
    } finally {
      queryClient.clear();
    }
  }
);
test("API client reaches every remaining documented endpoint", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.listProjects();
  await api.listIssues();
  await api.search("astrolabe");
  await api.createIssue({ project: "CORE", title: "Ship it" }, keyed("write-1"));
  await api.getIssue("CORE-1");
  await api.getInbox("CORE");
  await api.createAsk("CORE-1", { question: "Ship?" }, keyed("write-2"));
  await api.listIssueAsks("CORE-1");
  await api.listIssueAskThreads("CORE-1");
  await api.getAsk("ask-1");
  await api.listMyAnswers({ limit: 50, offset: 100 });
  await api.listMyThreads({ limit: 50 });
  await api.listMyThreads({ issue: "CORE-1", limit: 200 });
  await api.listMyThreads({ artifact: "artifact-1", limit: 200 });
  await api.markThreadRead("comment-1", "2026-10-12T00:00:00.000Z", keyed("put-1"));
  await api.createComment("CORE-1", { body: "Looks good" }, keyed("write-3"));
  await api.resolveComment("comment-1", keyed("write-4"));
  await api.acceptComment("comment-1", keyed("write-5"));
  await api.rejectComment("comment-1", keyed("write-6"));
  await api.createCommentDelivery(
    "comment-1",
    "session:planner-session",
    "steer",
    keyed("write-7")
  );
  await api.createMessage("CORE-1", { body: "Ready" }, keyed("write-8"));
  await api.createAgentMessage(
    "planner-session",
    { body: "Ready?", delivery: "btw" },
    keyed("send-1")
  );
  await api.listAgentMessages("planner-session");
  await api.listArtifacts("CORE-1");
  await api.listAgents();
  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      file: new File(["spec"], "spec.md", { type: "text/markdown" }),
      name: "spec.md",
    },
    keyed("upload-1")
  );
  await api.getArtifact("artifact-1");
  await api.getArtifactText("artifact-1");
  await api.getArtifactVersion("artifact-1", 3);
  await api.createArtifactVersion("artifact-1", { summary: "Save" }, keyed("write-9"));
  await api.listArtifactReviews("artifact-1");
  await api.createArtifactReview("artifact-1", { state: "approved" }, keyed("write-10"));
  await api.getMyState();
  await api.putIssueState("CORE-1", { pinned: true }, keyed("put-2"));
  await api.getMyAgentState();
  await api.putAgentState(
    "planner-session",
    { cleared_before: "2026-09-15T20:51:00.000Z" },
    keyed("put-3")
  );
  await api.whoAmI();
  await api.logout();
  await api.githubRest("repos/acme/dispatch");
  await api.getDeliverySettings();
  await api.putDeliverySettings(
    {
      deploy_repo: "acme/widgets",
      deploy_workflow_path: ".github/workflows/deploy.yml",
      excluded_repos: [],
      population_authors: ["octocat"],
      pr_checks_workflow_path: ".github/workflows/pr-checks.yml",
      production_job_names: ["widgets-release"],
    },
    keyed("put-4")
  );

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects"],
    ["GET", "/api/v2/issues"],
    ["GET", "/api/v2/search-results?q=astrolabe"],
    ["POST", "/api/v2/issues"],
    [
      "GET",
      "/api/v2/issues/CORE-1?include=open_asks&include=children&include=progress&include=design_gates&include=reach&include=referenced_by_count",
    ],
    ["GET", "/api/v2/asks?include=thread&include=mark&project=CORE"],
    ["POST", "/api/v2/issues/CORE-1/asks"],
    ["GET", "/api/v2/issues/CORE-1/asks?state=all"],
    ["GET", "/api/v2/issues/CORE-1/asks?include=thread&state=all"],
    ["GET", "/api/v2/asks/ask-1?include=thread"],
    ["GET", "/api/v2/me/answers?limit=50&offset=100"],
    ["GET", "/api/v2/me/threads?limit=50"],
    ["GET", "/api/v2/me/threads?issue=CORE-1&limit=200"],
    ["GET", "/api/v2/me/threads?artifact=artifact-1&limit=200"],
    ["PATCH", "/api/v2/me/marks/thread/comment-1"],
    ["POST", "/api/v2/issues/CORE-1/comments"],
    ["PUT", "/api/v2/comments/comment-1/state"],
    ["PUT", "/api/v2/comments/comment-1/state"],
    ["PUT", "/api/v2/comments/comment-1/state"],
    ["POST", "/api/v2/comments/comment-1/deliveries"],
    ["POST", "/api/v2/issues/CORE-1/messages"],
    ["POST", "/api/v2/agents/planner-session/messages"],
    ["GET", "/api/v2/agents/planner-session/messages"],
    ["GET", "/api/v2/issues/CORE-1/artifacts"],
    ["GET", "/api/v2/agents"],
    ["POST", "/api/v2/issues/CORE-1/artifacts"],
    ["GET", "/api/v2/artifacts/artifact-1"],
    ["GET", "/api/v2/artifacts/artifact-1?include=text"],
    ["GET", "/api/v2/artifacts/artifact-1/versions/3"],
    ["POST", "/api/v2/artifacts/artifact-1/versions"],
    ["GET", "/api/v2/artifacts/artifact-1/reviews"],
    ["POST", "/api/v2/artifacts/artifact-1/reviews"],
    ["GET", "/api/v2/me/marks?kind=issue"],
    ["PATCH", "/api/v2/me/marks/issue/CORE-1"],
    ["GET", "/api/v2/me/marks?kind=agent"],
    ["PATCH", "/api/v2/me/marks/agent/planner-session"],
    ["GET", "/auth/whoami"],
    ["POST", "/auth/logout"],
    ["GET", "/api/github/rest/repos/acme/dispatch"],
    ["GET", "/api/v2/settings/delivery"],
    ["PUT", "/api/v2/settings/delivery"],
  ]);
  // Each state route carries the state it moves to: a resolve, an accept and a reject of a
  // comment are one route apart only by their body.
  expect(
    stub.requests
      .filter(({ path }) => path === "/api/v2/comments/comment-1/state")
      .map(({ body }) => JSON.parse(body as string))
  ).toEqual([{ state: "resolved" }, { state: "accepted" }, { state: "rejected" }]);
});

test("API client lists an issue's handoffs and reads one handoff by id", async () => {
  const summary = {
    author: { id: "session-1", kind: "session" as const },
    created_at: "2026-10-26T00:00:00Z",
    id: "handoff/1",
    issue_key: "CORE-1",
    phase: "implement",
    version: 2,
  };
  const handoff = { ...summary, body: '{"proof":["a"]}' };
  const stub = stubFetch((request) =>
    request.path === "/api/v2/issues/CORE-1/handoffs"
      ? Response.json({ ...EMPTY_PAGE, items: [summary], total: 1 })
      : Response.json(handoff)
  );
  const api = createApiClient(stub.fetch);

  expect(await api.listHandoffs("CORE-1")).toEqual([summary]);
  expect(await api.getHandoff("handoff/1")).toEqual(handoff);
  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/issues/CORE-1/handoffs"],
    ["GET", "/api/v2/handoffs/handoff%2F1"],
  ]);
});

// Every write in `/api/v2` carries its `Idempotency-Key`, so `keepalive` is set only when the
// page is going (`pagehide` until `pageshow`) and the write has no body or a JSON body under
// `maxKeepaliveBodyBytes`. `setup.ts` resets `pageGoing` after each row (`resetPageGoing`), and
// the row itself fires `pageshow` so it leaves no state behind either way.
test("API client keeps only small writes alive while the page is going", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);
  const oversizedDismissed = Array.from(
    { length: 3_000 },
    (_unused, index) => `pinned_items:event:${index}`
  );

  // Page not going: no write carries `keepalive`, whatever its method.
  await api.putArchitectureSource("CORE", "legion/arch", { branch: "main" }, keyed("put-1"));
  await api.revokeAgentToken("token-1", keyed("delete-1"));
  await api.createAgentToken({ name: "planner" }, keyed("post-1"));

  window.dispatchEvent(new Event("pagehide"));
  try {
    // Page going: a small PUT, a DELETE with no body and a small POST carry `keepalive: true`,
    // while an oversized PUT does not.
    await api.putArchitectureSource("CORE", "legion/arch", { branch: "main" }, keyed("put-2"));
    await api.revokeAgentToken("token-1", keyed("delete-2"));
    await api.createAgentToken({ name: "planner" }, keyed("post-2"));
    await api.send(
      {
        body: { dismissed: oversizedDismissed },
        method: "PUT",
        path: "/api/v2/me/marks/issue/CORE-1",
      },
      keyed("put-3")
    );
  } finally {
    window.dispatchEvent(new Event("pageshow"));
  }

  // Page back (`pageshow`): no write carries `keepalive` again.
  await api.putArchitectureSource("CORE", "legion/arch", { branch: "main" }, keyed("put-4"));
  await api.revokeAgentToken("token-1", keyed("delete-3"));
  await api.createAgentToken({ name: "planner" }, keyed("post-3"));

  const [
    idlePut,
    idleDelete,
    idlePost,
    goingPut,
    goingDelete,
    goingPost,
    oversizedPut,
    backPut,
    backDelete,
    backPost,
  ] = stub.requests;

  expect(idlePut?.init?.method).toBe("PUT");
  expect(idleDelete?.init?.method).toBe("DELETE");
  expect(idlePost?.init?.method).toBe("POST");
  expect([idlePut, idleDelete, idlePost].map((request) => request?.init?.keepalive)).toEqual([
    undefined,
    undefined,
    undefined,
  ]);

  expect(goingPut?.init?.method).toBe("PUT");
  expect(goingDelete?.init?.method).toBe("DELETE");
  expect(goingDelete?.body).toBeUndefined();
  expect(goingPost?.init?.method).toBe("POST");
  expect([goingPut, goingDelete, goingPost].map((request) => request?.init?.keepalive)).toEqual([
    true,
    true,
    true,
  ]);

  expect(oversizedPut?.init?.method).toBe("PUT");
  expect(new TextEncoder().encode(String(oversizedPut?.body)).byteLength).toBeGreaterThan(
    64 * 1024
  );
  expect(oversizedPut?.init?.keepalive).toBeUndefined();

  expect([backPut, backDelete, backPost].map((request) => request?.init?.keepalive)).toEqual([
    undefined,
    undefined,
    undefined,
  ]);
});

// W38. Every write the page makes is one write of the store, which hands it the bounds of its
// press - the key it is kept under, and the login that pressed it (`Dispatch-Login`) - so a client
// method called bare, as the Conversation's read mark once was, does not type-check.
test("a write without its press's bounds does not type-check", () => {
  const api = createApiClient(stubFetch().fetch);
  const bare = () => {
    // @ts-expect-error a mark's write goes with the bounds of the press it belongs to
    void api.putIssueState("CORE-1", { last_read_seq: 3 });
    // @ts-expect-error so does a DELETE
    void api.releaseIssueClaim("CORE-1");
    // @ts-expect-error and either one made as a bare request
    void api.send({ method: "PATCH", path: "/api/v2/me/marks/issue/CORE-1" });
  };
  expect(bare).toBeInstanceOf(Function);
});

/** The client's own plumbing, which every read and write method goes through and which takes no
 *  argument a census could fill: not a read or a write a page makes. */
const CLIENT_PLUMBING = new Set([
  "constructor",
  "exchange",
  "answered",
  "response",
  "json",
  "send",
  "post",
  "put",
  "remove",
  "read",
  "readWholeList",
  "patch",
]);

/** The requests that are no write and so go outside the keyed write path, under no key. One is
 *  `/auth/logout`, which sits outside Dispatch's keyed layer, is the same however often it is
 *  made, and ends a session rather than writing anything a reload should resume. The other is
 *  `POST /api/v2/projects/{key}/related-searches`, the related-item check over a title, a
 *  computation that writes nothing: Dispatch runs a request to it that carries no key unkeyed
 *  (`keyedWrites`), and a key would have it keep the answer of every keystroke's check. */
const UNKEYED_REQUESTS = [/^\/auth\/logout$/u, /^\/api\/v2\/projects\/[^/]+\/related-searches$/u];

/** Stands for any argument a method of the client takes: a string where a path wants one
 *  (`owner/repo`, which a repository path also takes), an empty JSON object where a body does, an
 *  artifact's owner, and a press's bounds - its key, its login and the `sent` hook every write
 *  tells as it goes out, which puts each request it is told into `told`. `issue` names the owner
 *  an upload's three routes are picked by, so a census reaches one of them rather than building a
 *  path with no owner in it. */
function standIn(told: string[]) {
  return Object.assign(new String("owner/repo"), {
    issue: "CORE-1",
    key: "census-key",
    login: "alice",
    sent: (request: { method: string; path: string }) =>
      told.push(`${request.method} ${request.path}`),
    toJSON: () => ({}),
  });
}

/** Every method the client has but its plumbing, found from the client itself rather than from a
 *  list, so a method added later is in each census without anyone naming it. */
function clientMethods(api: DispatchApiClient): string[] {
  return Object.getOwnPropertyNames(Object.getPrototypeOf(api)).filter(
    (name) => !CLIENT_PLUMBING.has(name) && typeof Reflect.get(api, name) === "function"
  );
}

/** What the method `name` of `api` settled with, called with `anything` for each argument it
 *  declares, and for four at least: its value, or what it threw. A method the census's answer does
 *  not fit throws, and a census judges it by the requests it made. */
async function calledWith(
  api: DispatchApiClient,
  name: string,
  anything: unknown
): Promise<{ value: unknown } | { error: unknown }> {
  const call = Reflect.get(api, name) as (...args: unknown[]) => unknown;
  try {
    return {
      value: await call.apply(
        api,
        Array.from({ length: Math.max(call.length, 4) }, () => anything)
      ),
    };
  } catch (error) {
    return { error };
  }
}

/**
 * The one keyed write path, over every method the client has, found from the client itself rather
 * than from a list, so a write method added later is in the census without anyone naming it. Each
 * method is called with one argument that stands for any of them: a string where a path wants one
 * (`owner/repo`, which a repository path also takes), an empty JSON object where a body does, and
 * the press's bounds - its key, its login and the `sent` hook every write tells as it goes out.
 * Every request that is not a GET must be a write method, have gone out through `send` (it told
 * `sent`), and carry the presser's login (`Dispatch-Login`) and the press's key
 * (`Idempotency-Key`) - a `POST`, a `PATCH`, a `PUT` and a `DELETE` alike - but for the requests
 * that are no write (`UNKEYED_REQUESTS`), which carry no key.
 */
test("every write method of the client goes through the one keyed path", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);
  const told: string[] = [];
  const anything = standIn(told);
  const methods = clientMethods(api);
  /** Every method that made a request that is not a GET, with those requests. */
  const writers = new Map<
    string,
    { method: string; path: string; key: string | null; login: string | null }[]
  >();
  const silent: string[] = [];
  for (const name of methods) {
    const before = stub.requests.length;
    // A read the census's answer does not fit throws; only the requests it made are judged.
    await calledWith(api, name, anything);
    const made = stub.requests.slice(before);
    if (made.length === 0) silent.push(name);
    const writes = made
      .filter(({ init }) => (init?.method ?? "GET") !== "GET")
      .map(({ init, path }) => {
        const headers = new Headers(init?.headers);
        return {
          key: headers.get("Idempotency-Key"),
          login: headers.get("Dispatch-Login"),
          method: init?.method ?? "GET",
          path,
        };
      });
    if (writes.length > 0) writers.set(name, writes);
  }

  // Every method reached Dispatch, so none is out of the census for want of a fitting argument.
  expect(silent).toEqual([]);
  // The census found the client's writes, not a handful: every write of the page is one of these.
  expect(writers.size).toBeGreaterThan(45);
  const problems: string[] = [];
  const unkeyed: string[] = [];
  for (const [name, writes] of writers) {
    for (const { key, login, method, path } of writes) {
      if (UNKEYED_REQUESTS.some((pattern) => pattern.test(path))) {
        unkeyed.push(`${method} ${path}`);
        if (key !== null) problems.push(`${name}: ${method} ${path} carries a key`);
        continue;
      }
      if (!WRITE_METHODS.includes(method as WriteMethod)) {
        problems.push(`${name}: ${method} ${path} is no write method`);
      }
      if (!told.includes(`${method} ${path}`)) {
        problems.push(`${name}: ${method} ${path} bypassed send`);
      }
      if (login !== "alice") problems.push(`${name}: ${method} ${path} carries no Dispatch-Login`);
      if (key !== "census-key") problems.push(`${name}: ${method} ${path} carries no key`);
    }
  }
  expect(problems).toEqual([]);
  // Both exceptions were made, so the census judged them rather than missing them.
  expect(unkeyed.sort()).toEqual([
    "POST /api/v2/projects/owner%2Frepo/related-searches",
    "POST /auth/logout",
  ]);
  // Every write method was made, the `PUT`s and the `DELETE`s among them.
  const madeMethods = new Set([...writers.values()].flat().map(({ method }) => method));
  expect([...madeMethods].sort()).toEqual([...WRITE_METHODS]);
});

/** What the whole-list census reads of `dispatch-openapi-v2.json`: each route's GET, and the
 *  schema of its `200` answer, a `$ref` into `components.schemas` or the schema itself. */
interface OpenApiSchema {
  $ref?: string;
  properties?: Record<string, unknown>;
}

interface OpenApiDocument {
  components: { schemas: Record<string, OpenApiSchema> };
  paths: Record<
    string,
    {
      get?: {
        responses?: Record<string, { content?: Record<string, { schema?: OpenApiSchema }> }>;
      };
    }
  >;
}

/** One GET route of the `/api/v2` document: its path pattern, split into its segments, and
 *  whether it is a list route, an operation whose `200` answer holds `items` and `limit` - the
 *  page `/api/v2` answers a list with. */
interface ReadRoute {
  list: boolean;
  route: string;
  segments: string[];
}

/** Every GET route of the `/api/v2` document, read from the contracts package's committed copy
 *  when the census runs, so a route the document gains or loses is in the census as it stands. */
function v2ReadRoutes(): ReadRoute[] {
  const document = JSON.parse(
    readFileSync(
      fileURLToPath(
        new URL("../../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url)
      ),
      "utf8"
    )
  ) as OpenApiDocument;
  const resolved = (schema: OpenApiSchema | undefined): OpenApiSchema | undefined =>
    schema?.$ref === undefined
      ? schema
      : resolved(document.components.schemas[schema.$ref.replace("#/components/schemas/", "")]);
  return Object.entries(document.paths).flatMap(([route, operations]) => {
    if (operations.get === undefined) return [];
    const answer = operations.get.responses?.["200"]?.content?.["application/json"]?.schema;
    const properties = resolved(answer)?.properties ?? {};
    const list = "items" in properties && "limit" in properties;
    return [{ list, route, segments: route.split("/") }];
  });
}

/** The route of `routes` that `pathname` is an instance of, a `{name}` segment taking any one
 *  segment, or undefined where none is. Where two match, the one with more literal segments wins,
 *  so a path is read as the more specific route's. */
function routeOf(routes: readonly ReadRoute[], pathname: string): ReadRoute | undefined {
  const wanted = pathname.split("/");
  let best: ReadRoute | undefined;
  let bestLiterals = -1;
  for (const held of routes) {
    if (held.segments.length !== wanted.length) continue;
    let literals = 0;
    const matches = held.segments.every((segment, index) => {
      if (segment.startsWith("{") && segment.endsWith("}")) return true;
      literals += 1;
      return segment === wanted[index];
    });
    if (matches && literals > bestLiterals) {
      best = held;
      bestLiterals = literals;
    }
  }
  return best;
}

/** How many rows the census's Dispatch holds on every list route: it answers them a page of one
 *  row at a time, so a read that holds every row has asked for two pages. */
const WHOLE_LIST_TOTAL = 2;

/** The rows an answer holds, as the whole-list census counts them: an array's length, or the
 *  length of the `items` array of an object that holds one. Anything else - one row picked out of
 *  a list, rows keyed by id, nothing at all - holds no rows the census can count: undefined. */
function rowsIn(answer: unknown): number | undefined {
  if (Array.isArray(answer)) return answer.length;
  const items = typeof answer === "object" && answer !== null ? Reflect.get(answer, "items") : null;
  return Array.isArray(items) ? items.length : undefined;
}

/** The methods that read a list route a page at a time by design, each with the caller that pages
 *  it or the reason one page is all there is. An entry is added only with that caller named. */
const PAGED_BY_ITS_VIEW: Record<string, string> = {
  search:
    "the search palette (features/search/useTieredSearch.ts) and the reference picker " +
    "(features/refs/useRefPicker.ts) each read the first page of ranked hits and no page past it",
  getIssueEvents:
    "the history's Show more (features/issue-page/IssueHistory.tsx) and threadEventsQuery " +
    "(features/issue-page/threads/thread-reads.ts) page it by `before`",
  listMyAnswers:
    "takes its page from its caller: the Answers page (features/answers/AnswersPage.tsx) pages it " +
    "by `offset`",
  listCommentThreads:
    "takes its page from its caller: commentThreadsQuery (features/issue-page/threads/" +
    "thread-reads.ts) pages it by `before`, the position of the last thread of the page above",
  listMessageThreads:
    "takes its page from its caller: messageThreadsQuery (features/issue-page/threads/" +
    "thread-reads.ts) pages it by `before`, the position of the last thread of the page above",
  listAskThreads:
    "takes its page from its caller: askThreadsQuery (features/issue-page/threads/" +
    "thread-reads.ts) pages it by `before`, the position of the last thread of the page above",
  listPersonNodes:
    "takes its page from its caller: the person page (features/people/PersonPage.tsx) pages it " +
    "with `nextOffsetPage`",
  listMyThreads:
    "takes its page from its caller: dismissedThreadsQuery, myRepliesCountQuery and " +
    "myRepliesOwnerQuery (api/queries.ts)",
  getPrioritySummary: "`limit=0`: counts, no rows (prioritySummaryQuery, api/queries.ts)",
  getProjectArtifact: "a lookup by `slug`, at most one row",
  getAgentArtifact: "a lookup by `slug`, at most one row",
  ownerArtifactText: "a lookup by `slug`, at most one row",
};

/**
 * Every read of a list route reads the whole list, over every method the client has
 * (`clientMethods`), each called with the stand-in argument as the keyed-write census calls it.
 * The census's Dispatch answers each GET of a list route of the `/api/v2` document with a page of
 * one row, `limit` 1, and a `total` of `WHOLE_LIST_TOTAL`: no `offset`, or `offset` 0, gets the
 * first row, `offset` 1 the second, and a later one none; it answers every other request `{}`.
 *
 * A method fails when it sends a GET to an `/api/v1` path, and when it reads a list route and its
 * answer holds fewer rows than the total (`rowsIn`), unless its view pages it (`PAGED_BY_ITS_VIEW`).
 * A method that threw, or whose answer holds no rows `rowsIn` can count, is judged by the requests
 * it made instead, as the keyed-write census judges a method that throws: it read the whole of
 * each list it read when it asked that list's path for its page at `offset` 1 too.
 */
test("every read of a list route through the client reads every row, or is one its view pages itself", async () => {
  const routes = v2ReadRoutes();
  /** The list route `pathname` reads, or undefined where it reads none. */
  const listOf = (pathname: string) => {
    const read = routeOf(routes, pathname);
    return read?.list === true ? read.route : undefined;
  };
  // The census holds the document's lists, not a handful: with none it would pass by matching none.
  expect(routes.filter(({ list }) => list).length).toBeGreaterThan(50);
  const origin = "http://dispatch.invalid";
  const stub = stubFetch(({ init, path }) => {
    const url = new URL(path, origin);
    if ((init?.method ?? "GET") !== "GET" || listOf(url.pathname) === undefined) {
      return Response.json({});
    }
    const offset = Number(url.searchParams.get("offset") ?? "0");
    return Response.json({
      items: offset < WHOLE_LIST_TOTAL ? [{ id: `row-${offset + 1}` }] : [],
      limit: 1,
      offset,
      total: WHOLE_LIST_TOTAL,
    });
  });
  const api = createApiClient(stub.fetch);
  const anything = standIn([]);
  const problems: string[] = [];
  let readers = 0;
  for (const name of clientMethods(api)) {
    const before = stub.requests.length;
    const settled = await calledWith(api, name, anything);
    const reads = stub.requests
      .slice(before)
      .filter(({ init }) => (init?.method ?? "GET") === "GET")
      .map(({ path }) => new URL(path, origin));
    if (reads.length > 0) readers += 1;
    for (const { pathname } of reads) {
      if (/^\/api\/v1(\/|$)/u.test(pathname)) {
        problems.push(`${name}: GET ${pathname} reads /api/v1`);
      }
    }
    const lists = reads.filter(({ pathname }) => listOf(pathname) !== undefined);
    if (lists.length === 0 || Object.hasOwn(PAGED_BY_ITS_VIEW, name)) continue;
    const read = [...new Set(lists.map(({ pathname }) => listOf(pathname)))].join(", ");
    const rows = "value" in settled ? rowsIn(settled.value) : undefined;
    if (rows !== undefined) {
      if (rows < WHOLE_LIST_TOTAL) {
        problems.push(`${name}: answered ${rows} of the ${WHOLE_LIST_TOTAL} rows of ${read}`);
      }
      continue;
    }
    const firstPageOnly = lists.some(
      ({ pathname }) =>
        !lists.some((page) => page.pathname === pathname && page.searchParams.get("offset") === "1")
    );
    if (firstPageOnly) {
      const outcome =
        "error" in settled ? `threw ${String(settled.error)}` : "answered no rows to count";
      problems.push(`${name}: read the first page of ${read} alone, and ${outcome}`);
    }
  }
  // The census went through the client's reads, not a handful.
  expect(readers).toBeGreaterThan(60);
  expect(problems).toEqual([]);
});

test("API client exposes the mark Dispatch holds with a stale mark's write", async () => {
  const staleMark = {
    id: "CORE-1",
    kind: "issue" as const,
    last_read_seq: 0,
    pinned: false,
    pinned_items: ["event:1"],
    seq: 2,
  };
  const stub = stubFetch(() =>
    Response.json(
      { code: "STATE_STALE", error: "the mark was updated by another write", state: staleMark },
      { status: 409 }
    )
  );
  const api = createApiClient(stub.fetch);

  const error = await api
    .putIssueState("CORE-1", { pinned_items: ["event:1"], seq: 1 }, keyed("put-1"))
    .then(
      () => undefined,
      (caught) => caught
    );

  expect(error).toMatchObject({ code: "STATE_STALE", state: staleMark, status: 409 });
});
