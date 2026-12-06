import { expect, jest, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import {
  AnswerNotKeptError,
  ApiError,
  apiErrorMessage,
  createApiClient,
  type DispatchApiClient,
  type FetchImplementation,
  isApiV1Ended,
  isCredentialFeatureOff,
  isDeliveryNotConfigured,
  isDocumentNewerContent,
  isDocumentSchemaError,
  isReferencesTimeout,
  isRetryableQueryError,
  isSearchTimeout,
  isUnauthorized,
  marksById,
  NetworkError,
  REQUEST_DEADLINE_MS,
  RequestTimeoutError,
  UnreadableAnswerError,
  type UploadImplementation,
  WRITE_METHODS,
  type WriteMethod,
} from "../api/client";
import { QUERY_RETRY_DELAY_MS, queryRetryDelay } from "../api/query-client";
import {
  type InstantRead,
  LIST_CHANGED_MESSAGE,
  ListChangedError,
  leavesOutDrawn,
} from "../api/whole-list";
import { INSTANT_READS } from "../api/whole-list-census";
import { markOf } from "../features/agents/marks-fixture";
import { FIRST_BACKOFF_MS, writeUnderKey } from "../features/writes/keyed-write";
import { onFakeClock, settle } from "./fake-clock";
import { emptyPage } from "./network";
import {
  at,
  CENSUS_ORIGIN,
  type CensusEntry,
  censusAnswer,
  censusScripts,
  changingAfterTheFirstRead,
  entryProblems,
  everyRowProblems,
  FIRST,
  type InstantCensus,
  type PageScript,
  podBeforeAfter,
  type ReadRoute,
  routeOf,
  STEADY,
  scriptProblems,
  sentOf,
  v2ReadRoutes,
} from "./whole-list-census-support";

interface RecordedRequest {
  body?: BodyInit | null;
  init?: RequestInit;
  path: string;
}

/** A Dispatch that answers every request the handler names no answer for with a list route's page
 *  holding no row (`emptyPage`): a list read reads it whole, and any other read or write takes it
 *  as an answer whose members the test does not read. */
function stubFetch(
  handler: (request: RecordedRequest) => Response | Promise<Response> = () =>
    Response.json(emptyPage)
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

test("API client keeps a decision through the document the read names for it, else through its issue", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.keepDecision("CORE-1", "d1", "sum-second", "artifact-second", keyed("keep-1"));
  await api.keepDecision("CORE-1", "d1", "sum-oldest", undefined, keyed("keep-2"));

  // A decision of a document is kept through that document, which keeps the decision it holds at
  // the block though another document of the issue holds one under the same id; an entry that
  // names no document is kept through the issue, whose oldest document holding the block is read.
  expect(stub.requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["PUT", "/api/v2/artifacts/artifact-second/decisions/d1/state"],
    ["PUT", "/api/v2/issues/CORE-1/decisions/d1/state"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({
    state: "kept",
    text_sha256: "sum-second",
  });
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({
    state: "kept",
    text_sha256: "sum-oldest",
  });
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
        ? { ...emptyPage, items: [{ key: "CORE", name: "Core" }], total: 1 }
        : emptyPage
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
  // A stored name that ends in `.git` takes one more in the path, which the route's trim takes
  // away; read as a typed name, `owner/x.git` would address `owner/x`.
  await settingsApi.syncArchitectureSource("CORE", "owner/x.git", keyed("write-4"));
  await settingsApi.deleteArchitectureSource("CORE", "owner/x.git", keyed("write-5"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects"],
    ["GET", "/api/v2/projects/CORE/architecture-sources"],
    ["GET", "/api/v2/projects/CORE/architecture-sources"],
    ["PUT", "/api/v2/projects/CORE/architecture-sources/legion/arch"],
    ["POST", "/api/v2/projects/CORE/architecture-syncs"],
    ["DELETE", "/api/v2/projects/CORE/architecture-sources/acme/infra"],
    ["POST", "/api/v2/projects/CORE/architecture-syncs"],
    ["DELETE", "/api/v2/projects/CORE/architecture-sources/owner/x.git.git"],
  ]);
  // The repository is the address; the body carries only the branch.
  expect(JSON.parse(stub.requests[3]?.body as string)).toEqual({ branch: "main" });
  // A sync names the one repository it imports.
  expect(JSON.parse(stub.requests[4]?.body as string)).toEqual({ repos: ["legion/arch"] });
  // The stored `owner/x.git` is named with its one more `.git`, as its path would be.
  expect(JSON.parse(stub.requests[6]?.body as string)).toEqual({ repos: ["owner/x.git.git"] });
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

test("API client reads the text routes under Dispatch-Asks and no other route", async () => {
  // A document's list row at the slug, which the list reads of the owner's documents answer; the
  // document's own read answers the same members.
  const stub = stubFetch(() =>
    Response.json({
      items: [
        { kind: "document", markdown: "", name: "Doc", slug: "spec", token: "t", version: 1 },
      ],
      markdown: "",
      token: "t",
      version: 1,
    })
  );
  const api = createApiClient(stub.fetch);

  await api.getArtifactText("artifact-1");
  await api.ownerArtifactText({ issue: "CORE-1" }, "spec");
  await api.ownerArtifactText({ project: "CORE" }, "guide-md");
  await api.getArtifact("artifact-1");

  // The page reads each ask's state and answer from a text route's `asks`, so its reads of those
  // routes send `Dispatch-Asks: 1` and are served markdown with none of an ask block's
  // server-owned attributes (`contracts.DispatchAsksHeader`, generated from
  // `DISPATCH_ASKS_HEADER`); no other read sends it.
  const readsAsks: [string, string][] = [
    ["Dispatch-Asks", "1"],
    ["Dispatch-Trees", "1"],
  ];
  expect(stub.requests.map(({ init, path }) => [path, init?.headers])).toEqual([
    ["/api/v2/artifacts/artifact-1?include=text", readsAsks],
    ["/api/v2/issues/CORE-1/artifacts?include=text&slug=spec", readsAsks],
    ["/api/v2/projects/CORE/artifacts?include=text&issue=none&slug=guide-md", readsAsks],
    ["/api/v2/artifacts/artifact-1", [["Dispatch-Trees", "1"]]],
  ]);
});

// A document with no version yet answers its text and token with a `null` version (`include=text`
// gives each document's row its text), so it is the base an upload of the same name replaces and
// no `NOT_DOCUMENT`; a file or a picture carries no text.
test("an owner's document with no version yet reads as a document, and a file does not", async () => {
  const stub = stubFetch(({ path }) =>
    Response.json({
      ...emptyPage,
      items: path.startsWith("/api/v2/issues/")
        ? [
            {
              kind: "doc",
              markdown: "# New",
              name: "new.md",
              slug: "new",
              token: "t-1",
              version: null,
            },
          ]
        : [{ kind: "file", name: "chart.png", slug: "chart-png" }],
      total: 1,
    })
  );
  const api = createApiClient(stub.fetch);

  expect(await api.ownerArtifactText({ issue: "CORE-1" }, "new")).toEqual({
    markdown: "# New",
    token: "t-1",
    version: null,
  });
  await expect(api.ownerArtifactText({ project: "CORE" }, "chart-png")).rejects.toMatchObject({
    code: "NOT_DOCUMENT",
    status: 400,
  });
});

// The end of `/api/v1` is the `410` that names `API_V1_ENDED`; another `410`, a gateway's, is no
// such answer, and a write kept for it is not dropped.
test("only a 410 that names API_V1_ENDED is the end of /api/v1", () => {
  expect(isApiV1Ended(new ApiError(410, { code: "API_V1_ENDED", error: "ended" }))).toBe(true);
  expect(isApiV1Ended(new ApiError(410, { error: "gone" }))).toBe(false);
  expect(isApiV1Ended(new ApiError(404, { code: "API_V1_ENDED", error: "ended" }))).toBe(false);
  expect(isApiV1Ended(new Error("API_V1_ENDED"))).toBe(false);
});

test("marksById keys the marks of a page by the id each names, and a page with none holds none", () => {
  const mark = { id: "CORE-1", kind: "issue" as const, pinned: true };
  expect(marksById({ items: [mark] })).toEqual({ "CORE-1": mark });
  expect(marksById({ items: null })).toEqual({});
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
      return Response.json({ ...emptyPage, items: [{ id: "artifact-1" }], total: 1 });
    }
    if (request.path.endsWith("?include=blocks")) return Response.json({ blocks: [] });
    return Response.json(emptyPage);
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
        ? { ...emptyPage, items: [{ id: "artifact-9" }], total: 1 }
        : emptyPage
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
      ? Response.json({ ...emptyPage, items: [summary], total: 1 })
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
  "pageReader",
  "read",
  "readWholeList",
  "readWholeListAt",
  "readMarks",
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

/** The methods that read a list route whole by calling other methods that do: each of those is in
 *  the census under its own name. */
const COMPOSED_OF_WHOLE_LISTS: Record<string, string> = {
  listArchitectureSources:
    "reads the projects (`listProjects`), then each project's sources " +
    "(`listProjectArchitectureSources`)",
};

/**
 * The census of whole-list reads: for each client method that reads a list route whole, whether
 * its list can change while its pages are read (a row moves or leaves its place, whoever writes
 * it), why - the route's order and filters, from its OpenAPI description or handler - and how the
 * read meets that (`how`):
 * - `instant`: the route takes `as_of`; the first page reads at the present and names the instant
 *   of its read, every later page reads at that instant, and each row is kept once by its key.
 *   The read's entry in `INSTANT_READS` (`api/whole-list-census.ts`) names the members a cut can
 *   leave out that its views draw: a later page that leaves out one starts the read again at the
 *   present, and a page that leaves out only others is kept;
 * - `by key`: no cut serves the read - the route takes no `as_of`, or at a cut it leaves out a
 *   member the views draw of every row it can (the issue list's `route_status`), or refuses the
 *   query - so every page reads at the present and each row is kept once by its key;
 * - `fixed`: the list cannot change while it is read, so its pages are read by `offset` alone;
 * - `after`: the list is a log on a key a row never changes, read by position on that key.
 * A write is dated by the start of its transaction, so a write that began before a read's instant
 * and ends during the read can reach a later page of a list at that instant: each row is kept once
 * by its key at a cut or not. Rows, and so a total, can also change between the statement that
 * counts a list and the one that reads its page.
 */
const WHOLE_LIST_CENSUS: Record<string, CensusEntry> = {
  getArtifactSubscribers: {
    changes: true,
    how: "by key",
    why:
      "`/artifacts/{id}/subscribers`: a project document's subscribed sessions, newest heartbeat " +
      "first; a heartbeat moves a session to the front, and a session that subscribes or leaves " +
      "joins or leaves. The route takes no `as_of`",
  },
  getCredentialGrants: {
    changes: true,
    how: "by key",
    why:
      "`/credential-grants`: the broker's live grants, newest first, sliced by Dispatch on each " +
      "page; a grant that is made, revoked or expires moves every later row. The route takes no " +
      "`as_of`",
  },
  getCredentialPending: {
    changes: true,
    how: "by key",
    why:
      "`/credential-requests`: the broker's pending requests newest first, then its expired ones " +
      "newest first, sliced by Dispatch on each page; a request that is made, decided or expires " +
      "moves rows. The route takes no `as_of`",
  },
  getInbox: {
    changes: true,
    how: "by key",
    why:
      "`/asks`, the open asks the viewer can see by the priority their issue resolves to, whose " +
      "turn it is, then latest activity; a priority, an assignee, a reply or an answer moves or " +
      "drops an ask. No cut serves it: the Inbox reads include=mark, which is 400 " +
      "AS_OF_NOT_SERVED at a cut, and draws each ask's question (InboxRow), which an answer at a cut " +
      "can leave out",
  },
  getIssueCollaborators: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/collaborators`: people first, newest first, then sessions; a comment, a " +
      "claim or an answer moves a person to the front or adds one. The route takes no `as_of`",
  },
  getIssueDecisions: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/decisions`: each `decision` block of the issue's documents and each " +
      "answered ask, in the order of the read's entries (an answer's time, else a resolution's, " +
      "else the version a decision's words last changed in); an answer adds a row, and a write " +
      "to a document moves, adds or removes a decision. Two rows can share a `block_id` (a " +
      "decision of each of two documents, or answered asks of the issue itself, which name " +
      "none), so a row is kept by its `ref`. The route takes no `as_of`",
  },
  getIssueReferences: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/references`: one row for each node, in the order of its kind then its id; " +
      "a post that links or stops linking adds or removes a row. The route takes no `as_of`",
  },
  getIssueResults: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/checks`: the checks of the Verification document's newest version in " +
      "document order; a new version moves, adds or removes a check. The route takes `as_of`, but " +
      "at a cut it leaves out compared_with and pass_stands of every check, which the issue " +
      "page draws the check's state from (statement-rules.ts `checkState`)",
  },
  getIssueSubscribers: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/subscribers`: an issue's subscribed sessions, newest heartbeat first; a " +
      "heartbeat moves a session to the front, and a session that subscribes or leaves joins or " +
      "leaves. The route takes no `as_of`",
  },
  getKnownSessions: {
    changes: false,
    how: "fixed",
    why:
      "`/known-sessions`: the sessions the `id` parameters name, in the order asked, found by " +
      "one statement; its limit is the 100 that `id` allows, so the first page holds the whole " +
      "batch and there is no later page to move",
  },
  getMachineLogins: {
    changes: true,
    how: "by key",
    why:
      "`/machine-logins`: the broker's machine logins, newest first, sliced by Dispatch on each " +
      "page; a login that is made, revoked or expires moves every later row. The route takes no " +
      "`as_of`",
  },
  getMyAgentState: {
    changes: true,
    how: "by key",
    why:
      "`/me/marks?kind=agent`: the caller's marks by id; a clear, a read or a pin the caller " +
      "writes, and an unread reply, adds a mark in its place. The route takes no `as_of`",
  },
  getMyState: {
    changes: true,
    how: "by key",
    why:
      "`/me/marks?kind=issue`: the caller's marks by issue key; a mark the caller writes adds a " +
      "row in its place. The route takes no `as_of`",
  },
  getPriorityHistory: {
    changes: true,
    how: "by key",
    why:
      "`/priorities/{id}/acts`: newest first (sort=-at); an edit of the priority or a statement " +
      "of its advances relation adds an act at the front. The route takes no `as_of`",
  },
  getReferenceQuestions: {
    changes: true,
    how: "by key",
    why:
      "`/asks?source=`: one row for each ask block of the source's document in its latest " +
      "version; a new version adds, moves or drops a block. A query that names `source` is 400 " +
      "AS_OF_NOT_SERVED at a cut, so no cut serves it",
  },
  getReferenceTargets: {
    changes: false,
    how: "fixed",
    why:
      "`/reference-targets`: one member for each `ref` named, in the order asked; its limit is " +
      "the 256 that `ref` allows, so the first page holds the whole answer and there is no " +
      "later page to move",
  },
  getReferences: {
    changes: true,
    how: "by key",
    why:
      "`/references`: the edges of one node, newest first (sort=-created_at); a mention adds an " +
      "edge at the front. The route takes no `as_of`",
  },
  getSignIns: {
    changes: true,
    how: "by key",
    why:
      "`/me/signins`: the caller's sign-ins, newest first, sliced by Dispatch on each page; a " +
      "sign-in that is made or revoked moves every later row. The route takes no `as_of`",
  },
  listAgentArtifacts: {
    changes: true,
    how: "by key",
    why:
      "`/agents/{session_id}/artifacts`: a conversation's files oldest first; a file made lands " +
      "after, one removed leaves. The route takes `as_of`, but a query that names no `slug` is " +
      "400 AS_OF_NOT_SERVED at a cut, and this read names none",
  },
  listAgentMessages: {
    changes: true,
    how: "by key",
    why:
      "`/agents/{session_id}/messages`: a session's conversations, the one that moved last " +
      "first; each message moves its thread to the front. The route takes no `as_of`",
  },
  listAgentTokens: {
    changes: true,
    how: "by key",
    why:
      "`/me/agent-tokens`: the caller's tokens, newest first, a revoked one kept; a token minted " +
      "lands at the front. The route takes no `as_of`",
  },
  listAgents: {
    changes: true,
    how: "after",
    why:
      "`/agents`: a log on the session id, in the order of the id; a session joins or leaves " +
      "the list all the time, and the list answers no cut. Each page sends `after` with the last " +
      "session id the read holds and offset 0, until a page is short, so a session that joins " +
      "or leaves before the position moves no later page: the read keeps no count against total " +
      "and reads nothing again",
  },
  listArtifactAsks: {
    changes: true,
    how: "instant",
    why:
      "`/artifacts/{id}/asks`: a project document's asks oldest first, by state (all, open, " +
      "answered): an ask that is answered leaves an open list, one asked lands after, and a write " +
      "dated by its transaction's start can land before the rows already read. The route takes " +
      "`as_of`, and this read names none of the queries it refuses at a cut",
  },
  listArtifactComments: {
    changes: true,
    how: "instant",
    why:
      "`/artifacts/{id}/comments`: a project document's comments oldest first; a comment is " +
      "added, and a write dated by its transaction's start can land before the rows already " +
      "read. The route takes `as_of`",
  },
  listArtifactReviews: {
    changes: true,
    how: "by key",
    why:
      "`/artifacts/{id}/reviews`: a document's reviews, newest first; a review lands at the " +
      "front. The route takes no `as_of`",
  },
  listArtifactVersions: {
    changes: false,
    how: "fixed",
    why:
      "`/artifacts/{id}/versions`: a document's versions by number, oldest first (sort=number); " +
      "a version made takes the next number and lands after the last, and none is removed or " +
      "moved",
  },
  listArtifacts: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/artifacts`: an issue's documents, files and images oldest first; one " +
      "uploaded lands after, an untouched one removed leaves, and a write dated by its " +
      "transaction's start can land before the rows already read. The route takes `as_of`",
  },
  listBroadcasts: {
    changes: true,
    how: "by key",
    why:
      "`/broadcasts`: newest first; a broadcast sent lands at the front. The route takes no " +
      "`as_of`",
  },
  listComments: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/comments`: an issue's comments oldest first, `artifact` narrowing them to " +
      "one document's; a comment is added, and a write dated by its transaction's start can land " +
      "before the rows already read. The route takes `as_of`",
  },
  listEveryMyThread: {
    changes: true,
    how: "by key",
    why:
      "`/me/threads`: the caller's threads, newest reply first, or newest dismissal first under " +
      "state=dismissed; a reply, a read mark or a dismissal moves or drops a row. The route takes " +
      "no `as_of` (its body names the snapshot's `as_of`, which no request sends back)",
  },
  listHandoffs: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/handoffs`: newest first (sort=-created_at); a handoff lands at the front. " +
      "The route takes no `as_of`",
  },
  listIssueAskThreads: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/asks` with include=thread: an issue's asks oldest first, by state (all, " +
      "open, answered): an ask that is answered leaves an open list, one asked lands after, and a " +
      "write dated by its transaction's start can land before the rows already read. The route " +
      "takes `as_of`, and answers include=thread at a cut",
  },
  listIssueAsks: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/asks`: an issue's asks oldest first, by state (all, open, answered): an " +
      "ask that is answered leaves an open list, one asked lands after, and a write dated by " +
      "its transaction's start can land before the rows already read. The route takes `as_of`",
  },
  listIssueMessages: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/messages`: an issue's message threads oldest first; a message is sent, and " +
      "a write dated by its transaction's start can land before the rows already read. The " +
      "route takes `as_of`",
  },
  listIssues: {
    changes: true,
    how: "by key",
    why:
      "`/issues`: in the lifecycle order of the issue's status, then by rank, creation time and " +
      "key, under the filters; a status or a rank that changes moves a row across a page, and an " +
      "issue that no longer matches a filter leaves. The route takes `as_of`, but at a cut it " +
      "leaves out route_status of an issue with a route, which UnreachableRouteMarker draws on " +
      "each Board card and each table row, so no cut serves the read",
  },
  listPriorities: {
    changes: true,
    how: "by key",
    why:
      "`/priorities`: the live priorities in rank order; a move of a rank reorders them, and a " +
      "priority made or ended joins or leaves. The route takes no `as_of`",
  },
  listProjectArchitectureSources: {
    changes: true,
    how: "by key",
    why:
      "`/projects/{key}/architecture-sources`: a project's sources in the order they were " +
      "added; a source added lands after, one removed leaves. The route takes no `as_of`",
  },
  listProjectArtifacts: {
    changes: true,
    how: "instant",
    why:
      "`/projects/{key}/artifacts`: a project's documents, files and images oldest first, " +
      "`issue=none` keeping its own; one uploaded lands after, an untouched one removed " +
      "leaves, and a write dated by its transaction's start can land before the rows already " +
      "read. The route takes `as_of`; a query that names `issue` is 400 AS_OF_NOT_SERVED at a " +
      "cut, which the read meets by taking the list again at the present",
  },
  listProjectDefaultAssignees: {
    changes: true,
    how: "by key",
    why:
      "`/projects?include=default_assignee`: the projects by key; a project made lands in its " +
      "place and moves every later row. The route takes no `as_of`",
  },
  listProjects: {
    changes: true,
    how: "by key",
    why:
      "`/projects`: the projects by key; a project made lands in its place and moves every " +
      "later row. The route takes no `as_of`",
  },
  listSteps: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/step-tasks`: the tasks of the newest plan in the plan's order, then each " +
      "other task by its first run; a new plan or a first run moves or adds tasks. The route " +
      "takes no `as_of`",
  },
  listUsers: {
    changes: true,
    how: "by key",
    why:
      "`/users`: everyone who has signed in, by lowercase email; a first sign-in lands a login " +
      "in its place and moves every later row. The route takes no `as_of`",
  },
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
  // The census holds the document's lists, not a handful: with none it would pass by matching none.
  expect(routes.filter(({ list }) => list).length).toBeGreaterThan(50);
  const stub = scriptedDispatch(routes, STEADY);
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
      .map(({ path }) => new URL(path, CENSUS_ORIGIN));
    if (reads.length > 0) readers += 1;
    problems.push(
      ...everyRowProblems(name, reads, routes, settled, Object.hasOwn(PAGED_BY_ITS_VIEW, name))
    );
  }
  // The census went through the client's reads, not a handful.
  expect(readers).toBeGreaterThan(60);
  expect(problems).toEqual([]);
});

/** A Dispatch that answers each GET of a list route of the `/api/v2` document as `script` says,
 *  and every other request `{}` (`censusAnswer`). */
function scriptedDispatch(routes: readonly ReadRoute[], script: PageScript) {
  const answer = censusAnswer(routes, script);
  return stubFetch(({ init, path }) => answer(init?.method ?? "GET", new URL(path, CENSUS_ORIGIN)));
}

/** The client's census of reads at an instant, as the entry checks read it. */
const INSTANT_CENSUS: InstantCensus = { entries: INSTANT_READS, label: "INSTANT_READS" };

/**
 * One whole-list method of the census, read under each script of `censusScripts` (the steady
 * list, each change, each cut, and the pages that leave out members) as its class says it reads.
 * Answers what it found wrong, each line naming the method; none when the method reads as its
 * census entry says.
 */
async function censusReadProblems(
  name: string,
  how: Exclude<CensusEntry["how"], "after">,
  routes: readonly ReadRoute[],
  instant: { read: InstantRead; route: ReadRoute } | undefined
): Promise<string[]> {
  const problems: string[] = [];
  for (const [script, run] of censusScripts(instant, "/items/*/question")) {
    const dispatch = scriptedDispatch(routes, run);
    const api = createApiClient(dispatch.fetch);
    const settled = await calledWith(api, name, standIn([]));
    const sent = dispatch.requests
      .filter(({ init }) => (init?.method ?? "GET") === "GET")
      .map(({ path }) => new URL(path, CENSUS_ORIGIN))
      .filter(({ pathname }) => routeOf(routes, pathname)?.list === true)
      .map(sentOf);
    const thrown = "error" in settled ? settled.error : undefined;
    problems.push(
      ...scriptProblems({
        how,
        name,
        refused: thrown instanceof ApiError && thrown.code === "QUERY_KEY_UNKNOWN",
        rejected: thrown instanceof ListChangedError,
        script,
        sent,
      })
    );
  }
  return problems;
}

/**
 * Every whole-list read of the client says in `WHOLE_LIST_CENSUS` whether its list can change
 * while it is read, why, and how it is read, and reads as it says. Over every method the client
 * has (`clientMethods`), found from the client itself, a method that reads a list route whole -
 * one its view does not page (`PAGED_BY_ITS_VIEW`) - has an entry, and every entry is a method
 * that does. The census's Dispatch (`scriptedDispatch`) answers each page of a route that takes
 * `as_of` at the present with a `Dispatch-As-Of` instant, and each method is read under the
 * scripts of `censusScripts` (`whole-list-census-support.ts`):
 *
 * - `instant`: the first page sends no `as_of`, and every later page sends the instant the first
 *   answer named. `instant` and `by key`: a page whose rows repeat a key an earlier page held, a
 *   later page whose total is not the first page's, and a count of kept rows that is not the
 *   total each start the read again from its first page, and after the third read again the
 *   method rejects with `ListChangedError`. `instant`: a later page that the route refuses
 *   (`AS_OF_NOT_SERVED`, `INVALID_AS_OF`, or `QUERY_KEY_UNKNOWN` naming `as_of`, which a release
 *   before this change answers where its route declares no `as_of`), or that leaves out a member
 *   a view of the read draws (`INSTANT_READS`, `whole-list-census.ts`: the members its entry
 *   names, each held to the list the route's description gives) or a member of the page itself,
 *   starts the read of the whole list again at the present with no `as_of`, and that read counts
 *   toward the three. So does a first answer that names no instant, which never sends one. A
 *   `QUERY_KEY_UNKNOWN` that names another key is no such refusal: the read fails with it, though
 *   its message lists `as_of`. A later page that leaves out only members no view of the read
 *   draws, every other member the route's description lists, is kept, and the read stays at its
 *   instant.
 * - `by key`: no page sends `as_of`, whatever the route takes.
 * - `fixed`: no `as_of` and no read again.
 * - `after`: see its own row.
 */
test("every whole-list read of the client is in the census and reads as the census says", async () => {
  const routes = v2ReadRoutes();
  const api = createApiClient(scriptedDispatch(routes, STEADY).fetch);
  const problems: string[] = [];
  const read = new Set<string>();
  for (const name of clientMethods(api)) {
    if (Object.hasOwn(PAGED_BY_ITS_VIEW, name) || Object.hasOwn(COMPOSED_OF_WHOLE_LISTS, name)) {
      continue;
    }
    const dispatch = scriptedDispatch(routes, STEADY);
    await calledWith(createApiClient(dispatch.fetch), name, standIn([]));
    const lists = dispatch.requests
      .filter(({ init }) => (init?.method ?? "GET") === "GET")
      .map(({ path }) => new URL(path, CENSUS_ORIGIN))
      .filter(({ pathname }) => routeOf(routes, pathname)?.list === true);
    if (lists.length === 0) continue;
    read.add(name);
    const entry = WHOLE_LIST_CENSUS[name];
    if (entry === undefined) {
      problems.push(`${name}: reads ${lists[0]?.pathname} whole and has no entry in the census`);
      continue;
    }
    const route = routeOf(routes, lists[0]?.pathname ?? "");
    const instant = entry.how === "instant" ? INSTANT_CENSUS.entries[name] : undefined;
    problems.push(
      ...entryProblems({
        census: INSTANT_CENSUS,
        entry,
        instant,
        lists,
        membersFromDescription: false,
        name,
        route,
      })
    );
    if (entry.how !== "after") {
      problems.push(
        ...(await censusReadProblems(
          name,
          entry.how,
          routes,
          instant !== undefined && route !== undefined ? { read: instant, route } : undefined
        ))
      );
    }
  }
  for (const name of Object.keys(WHOLE_LIST_CENSUS)) {
    if (!read.has(name)) problems.push(`${name}: is in the census and reads no list whole`);
  }
  for (const name of Object.keys(INSTANT_READS)) {
    if (!read.has(name)) problems.push(`${name}: is in INSTANT_READS and reads no list whole`);
  }
  // The census went through the client's whole-list reads, not a handful.
  expect(read.size).toBeGreaterThan(35);
  expect(problems).toEqual([]);
});

/**
 * A later page at an instant is unusable when the pointers it names in `Dispatch-As-Of-Absent`
 * name a member a view draws (`leavesOutDrawn`): the member itself, one inside it, or one that
 * holds it, under any index of a row, and a member of the page or a whole row, which every read
 * goes by. A page that names only other members of a row is kept.
 */
test("a page that names a member a view draws is unusable, and one that names others is kept", () => {
  const drawn = ["question", "thread/replies/*/body"];
  expect(leavesOutDrawn(["/items/*/question"], drawn)).toBe(true);
  expect(leavesOutDrawn(["/items/0/question"], drawn)).toBe(true);
  expect(leavesOutDrawn(["/items/*/thread/replies/*/body"], drawn)).toBe(true);
  // A member inside a drawn one is drawn with it, and one that holds a drawn one takes it away.
  expect(leavesOutDrawn(["/items/*/question/tree"], drawn)).toBe(true);
  expect(leavesOutDrawn(["/items/*/thread"], drawn)).toBe(true);
  // The members of the page, and a whole row, are what every read goes by.
  expect(leavesOutDrawn(["/total"], drawn)).toBe(true);
  expect(leavesOutDrawn(["/items"], drawn)).toBe(true);
  expect(leavesOutDrawn(["/items/*"], [])).toBe(true);
  expect(leavesOutDrawn(["/items/*/route_holder", "/items/*/question"], drawn)).toBe(true);
  // Other members of a row, and a page that names none, are kept.
  expect(leavesOutDrawn(["/items/*/route_holder", "/items/*/components/ids"], drawn)).toBe(false);
  expect(leavesOutDrawn(["/items/*/thread/route_status"], drawn)).toBe(false);
  expect(leavesOutDrawn([], drawn)).toBe(false);
  expect(leavesOutDrawn(["/items/*/question"], [])).toBe(false);
});

/**
 * The agents list is read by position: a log on the session id, so each page after the first
 * sends `after` with the last session id the read holds and `offset` 0, and the read ends on a page
 * that comes back short. Sessions that join or leave move no later page, so the read holds no count
 * against `total` (a total that changes from page to page is no reason to read again) and reads
 * nothing again.
 */
test("the agents list is read by the last session id it holds, to a short page", async () => {
  const routes = v2ReadRoutes();
  const read = async (script: PageScript) => {
    const dispatch = scriptedDispatch(routes, script);
    const sessions = await createApiClient(dispatch.fetch).listAgents();
    return {
      sent: dispatch.requests.map(({ path }) => sentOf(new URL(path, CENSUS_ORIGIN))),
      sessions: sessions.map(({ session_id }) => session_id),
    };
  };

  // A page of one session, full, then another, then none: the total counts what the position
  // selects, so it falls as the read goes on.
  const byOne = await read(({ after }) =>
    after === null
      ? { limit: 1, rows: [1], total: 2 }
      : after === "row-1"
        ? { limit: 1, rows: [2], total: 1 }
        : { limit: 1, rows: [], total: 0 }
  );
  expect(byOne.sent).toEqual([
    FIRST,
    "offset=0 as_of=- after=row-1",
    "offset=0 as_of=- after=row-2",
  ]);
  expect(byOne.sessions).toEqual(["row-2", "row-1"]);

  // A page that holds fewer rows than its limit is the last, whatever the total says.
  const short = await read(({ after }) =>
    after === null ? { limit: 2, rows: [1, 2], total: 9 } : { limit: 2, rows: [3], total: 9 }
  );
  expect(short.sent).toEqual([FIRST, "offset=0 as_of=- after=row-2"]);
  expect(short.sessions).toEqual(["row-3", "row-2", "row-1"]);
});

/** What a read of the agents list sent and kept under `script`: each request, and the session ids
 *  it answered or what it threw. */
async function readAgents(script: PageScript) {
  const dispatch = scriptedDispatch(v2ReadRoutes(), script);
  let sessions: string[] | undefined;
  let error: unknown;
  try {
    sessions = (await createApiClient(dispatch.fetch).listAgents()).map(
      ({ session_id }) => session_id
    );
  } catch (thrown) {
    error = thrown;
  }
  return {
    error,
    sent: dispatch.requests.map(({ path }) => sentOf(new URL(path, CENSUS_ORIGIN))),
    sessions,
  };
}

/**
 * A pod of the release before this change declares no `after`, and it refuses one `400
 * QUERY_KEY_UNKNOWN`. A read of the agents whose `after` is refused takes the whole list again by
 * offset at the present, keeping each session once by its key, and that read counts toward the
 * three. The refusal is told from another by the key it names: one that names another key, whose
 * message lists `after` all the same, fails the read.
 */
test("the agents list whose after is refused QUERY_KEY_UNKNOWN is read again by offset, each session once", async () => {
  const refused = await readAgents(podBeforeAfter([1, 2, 3], 2));
  expect(refused.error).toBeUndefined();
  expect(refused.sent).toEqual([FIRST, "offset=0 as_of=- after=row-2", FIRST, at(2)]);
  expect(refused.sessions).toEqual(["row-3", "row-2", "row-1"]);

  // The read after the refusal is the first of the three: a list that changes in each read of it
  // is read by offset three times, and the third finds it changed.
  const never = await readAgents(changingAfterTheFirstRead(podBeforeAfter([1, 2, 3], 2)));
  expect(never.error).toBeInstanceOf(ListChangedError);
  expect(never.sent).toEqual([
    FIRST,
    "offset=0 as_of=- after=row-2",
    ...Array.from({ length: 3 }, () => [FIRST, at(2)]).flat(),
  ]);

  // A refusal that names another key is the error it is: no read again.
  const other = await readAgents(podBeforeAfter([1, 2, 3], 2, "limit"));
  expect(other.error).toMatchObject({ code: "QUERY_KEY_UNKNOWN", status: 400 });
  expect(other.sent).toEqual([FIRST, "offset=0 as_of=- after=row-2"]);
});

/**
 * A pod of the release before this change answers a page that sends no `after`, the first page
 * among them, newest heartbeat first. A first page of `limit` sessions whose ids do not ascend is
 * no page of a log on the session id, so the read takes the whole list again by offset at the
 * present, keeping each session once by its key, and that read counts toward the three. It sends
 * no `after`: a position read from a heartbeat-ordered page would skip each session whose id
 * sorts before the page's last id.
 */
test("the agents list whose first page of limit sessions does not ascend by id is read again by offset, each session once", async () => {
  const heartbeatFirst = podBeforeAfter([2, 1, 3], 2);
  const read = await readAgents(heartbeatFirst);
  expect(read.error).toBeUndefined();
  expect(read.sent).toEqual([FIRST, FIRST, at(2)]);
  expect(read.sessions).toEqual(["row-3", "row-2", "row-1"]);

  const never = await readAgents(changingAfterTheFirstRead(heartbeatFirst));
  expect(never.error).toBeInstanceOf(ListChangedError);
  expect(never.sent).toEqual([FIRST, ...Array.from({ length: 3 }, () => [FIRST, at(2)]).flat()]);
});

/**
 * Each later page of the read must start after the `after` it sent. A page whose first id does
 * not, whether it holds `limit` sessions or fewer, makes the read take the whole list again by
 * offset at the present, keeping each session once by its key, and that read counts toward the
 * three. A page whose own ids do not ascend is no log either.
 */
test("the agents list whose later page does not start after its after is read again by offset, each session once", async () => {
  // The page after `row-2` is answered once: a read that took it as it came and sent the same
  // `after` again would be answered nothing, so it ends rather than asks without end.
  const laterPage = (later: readonly number[]): PageScript => {
    let asked = 0;
    return (request) => {
      if (request.after === null) return podBeforeAfter([1, 2, 3], 2)(request);
      asked += 1;
      return { limit: 2, rows: asked === 1 ? later : [], total: 3 };
    };
  };
  const afterTheAfter = "offset=0 as_of=- after=row-2";
  for (const later of [[1, 3], [1], [3, 2]]) {
    const read = await readAgents(laterPage(later));
    expect(read.error, `a later page of ${later}`).toBeUndefined();
    expect(read.sent, `a later page of ${later}`).toEqual([FIRST, afterTheAfter, FIRST, at(2)]);
    expect(read.sessions, `a later page of ${later}`).toEqual(["row-3", "row-2", "row-1"]);
  }

  const never = await readAgents(changingAfterTheFirstRead(laterPage([1, 3])));
  expect(never.error).toBeInstanceOf(ListChangedError);
  expect(never.sent).toEqual([
    FIRST,
    afterTheAfter,
    ...Array.from({ length: 3 }, () => [FIRST, at(2)]).flat(),
  ]);
});

/**
 * A first page shorter than `limit` holds the whole list, and it needs no check: its sessions are
 * kept as they came, in whatever order, with no read again.
 */
test("the agents list whose first page is shorter than its limit is kept with no check", async () => {
  const read = await readAgents(podBeforeAfter([2, 1], 3));
  expect(read.error).toBeUndefined();
  expect(read.sent).toEqual([FIRST]);
  expect(read.sessions).toEqual(["row-2", "row-1"]);
});

/** The order every view of the agents draws: the newest heartbeat first, and a session id breaks a
 *  tie. The route answers by session id alone (it is a log on it), so the list is sorted from what
 *  was read. */
test("the agents list is sorted newest heartbeat first, then by session id, from what it read", async () => {
  const dispatch = scriptedDispatch(v2ReadRoutes(), ({ after }) =>
    after === null
      ? {
          limit: 2,
          rows: [
            { last_seen: 5, session_id: "a" },
            { last_seen: 5, session_id: "b" },
          ],
          total: 3,
        }
      : { limit: 2, rows: [{ last_seen: 9, session_id: "c" }], total: 1 }
  );
  const sessions = await createApiClient(dispatch.fetch).listAgents();
  expect(sessions.map(({ session_id }) => session_id)).toEqual(["c", "a", "b"]);
});

// A list that changed under each read of it is an error a page draws as its read error with
// Retry, in words a reader understands, and the shared policy leaves its retry to the reader.
test("a whole list that changed in every read is an error the policy does not ask again", () => {
  const error = new ListChangedError();
  expect(error.message).toBe(LIST_CHANGED_MESSAGE);
  expect(error.message).toMatch(/changed while it was being loaded/u);
  expect(isRetryableQueryError(error)).toBe(false);
  expect(isRetryableQueryError(new NetworkError("/api/v2/issues", new TypeError("x")))).toBe(true);
});

// An issue's decision records are its decision nodes: a decision of each of two of its documents
// can share a block_id, and an answered ask of the issue itself names none. The read keeps each
// record once by its ref, the address of its node, so it reads every one of them on one pass.
test("an issue's decisions that share a block_id are each read once, by their ref", async () => {
  const records = [
    { block_id: "", ref: "dispatch://CORE-1/ask/a1" },
    { block_id: "d1", ref: "dispatch://CORE-1/spec#b-d1" },
    { block_id: "d1", ref: "dispatch://CORE-1/plan-md#b-d1" },
    { block_id: "", ref: "dispatch://CORE-1/ask/a2" },
  ];
  const dispatch = stubFetch(() =>
    Response.json({
      document: null,
      entries: [],
      items: records,
      limit: 50,
      offset: 0,
      open_questions: [],
      total: records.length,
    })
  );
  const read = await createApiClient(dispatch.fetch).getIssueDecisions("CORE-1");
  expect(read.items.map(({ ref }) => ref)).toEqual(records.map(({ ref }) => ref));
  expect(dispatch.requests).toHaveLength(1);
});

test("API client exposes the mark Dispatch holds with a stale mark's write", async () => {
  const staleMark = markOf("issue", "CORE-1", {
    last_read_seq: 0,
    pinned: false,
    pinned_items: ["event:1"],
    seq: 2,
  });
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
