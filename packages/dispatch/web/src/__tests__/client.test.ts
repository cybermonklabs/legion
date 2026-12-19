import { expect, jest, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { QueryClient } from "@tanstack/react-query";

import { isText } from "../api/artifact-version";
import {
  AnswerNotKeptError,
  ApiError,
  apiErrorMessage,
  commentBodyRequest,
  createApiClient,
  type FetchImplementation,
  isArtifactDeleted,
  isCredentialFeatureOff,
  isDeliveryNotConfigured,
  isDocumentNewerContent,
  isDocumentRemoved,
  isDocumentSchemaError,
  isPreconditionFailed,
  isReferencesTimeout,
  isRetryableQueryError,
  isSearchTimeout,
  isUnauthorized,
  NetworkError,
  REQUEST_DEADLINE_MS,
  RequestTimeoutError,
  UnreadableAnswerError,
  type UploadImplementation,
} from "../api/client";
import { QUERY_RETRY_DELAY_MS, queryRetryDelay } from "../api/query-client";
import { FIRST_BACKOFF_MS, writeUnderKey } from "../features/writes/keyed-write";
import { onFakeClock, settle } from "./fake-clock";

interface RecordedRequest {
  body?: BodyInit | null;
  init?: RequestInit;
  path: string;
}

function stubFetch(
  handler: (request: RecordedRequest) => Response | Promise<Response> = () => Response.json({})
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

test("write recipients survive browser writes and stay absent from older answers", async () => {
  for (const recipients of [undefined, { known: true, items: [], event_ids: [] }]) {
    const payload = {
      id: "comment-recipient",
      issue_key: "CORE-1",
      body: "Review.",
      ...(recipients === undefined ? {} : { write_recipients: recipients }),
    };
    const stub = stubFetch(({ init }) =>
      Response.json(payload, {
        status: 201,
        headers: { "Idempotency-Key": new Headers(init?.headers).get("Idempotency-Key") ?? "" },
      })
    );
    const answer = await createApiClient(stub.fetch).createComment(
      "CORE-1",
      { body: "Review." },
      keyed("recipient-write")
    );
    expect(answer).toEqual(expect.objectContaining(payload));
    expect("write_recipients" in answer).toBe(recipients !== undefined);
  }
});

/** Enforces Fetch's null-body-status constructor rule, which Bun does not. */
async function withFetchResponse(
  run: (BunResponse: typeof Response) => Promise<void>
): Promise<void> {
  const BunResponse = globalThis.Response;
  class FetchResponse extends BunResponse {
    constructor(body?: BodyInit | null, init?: ResponseInit) {
      if (body != null && [101, 204, 205, 304].includes(init?.status ?? 200)) {
        throw new TypeError("Response with null body status cannot have body");
      }
      super(body, init);
    }
  }
  globalThis.Response = FetchResponse as typeof Response;
  try {
    await run(BunResponse);
  } finally {
    globalThis.Response = BunResponse;
  }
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

/** A response whose bytes the row supplies. Like fetch, its body fails with the request's abort
 *  reason even after the headers have returned. The source buffers no bytes of its own. */
function streamedFetch(responseInit: ResponseInit = {}) {
  let stream: ReadableStreamDefaultController<Uint8Array>;
  let signal: AbortSignal | undefined;
  let pulls = 0;
  let cancelled: unknown;
  const encoder = new TextEncoder();
  const stub = stubFetch((request) => {
    signal = request.init?.signal ?? undefined;
    return new Response(
      new ReadableStream<Uint8Array>(
        {
          start(body) {
            stream = body;
            signal?.addEventListener("abort", () => body.error(signal?.reason), { once: true });
          },
          pull() {
            pulls += 1;
          },
          cancel(reason) {
            cancelled = reason;
          },
        },
        { highWaterMark: 0 }
      ),
      responseInit
    );
  });
  return {
    ...stub,
    get signal() {
      return signal;
    },
    get pulls() {
      return pulls;
    },
    get cancelled() {
      return cancelled;
    },
    give(piece: string) {
      stream.enqueue(encoder.encode(piece));
    },
    close() {
      stream.close();
    },
    fail(reason: unknown) {
      stream.error(reason);
    },
  };
}

/** What `pending` settled with: its value, or what it rejected with. */
function outcome(pending: Promise<unknown>): Promise<unknown> {
  return pending.then(
    (value) => value,
    (error: unknown) => error
  );
}

/** The bounds one press of a write gives the client: its key, which a `POST` or a `PATCH` sends as
 *  `Idempotency-Key` and a `PUT` or a `DELETE` leaves off. */
function keyed(key: string): { key: string } {
  return { key };
}

// A read Dispatch never answers would leave its page loading for good: every GET gives up at the
// deadline as a timeout, which the shared retry policy asks again, as it does a dropped connection.
test("a GET past the deadline fails with RequestTimeoutError", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const read = outcome(api.getIssue("CORE-1"));
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    expect(stub.requests[0]?.init?.signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);
    const error = await read;

    expect(error).toBeInstanceOf(RequestTimeoutError);
    expect(error).toMatchObject({ path: "/api/v1/issues/CORE-1" });
    expect(apiErrorMessage(error, "fallback")).toBe("Dispatch did not answer within 30 seconds");
    expect(isRetryableQueryError(error)).toBe(true);
  });
});

// The deadline is the wait for Dispatch's answer, not the download of it: headers that arrive in
// time start a body that is read for as long as a piece of it arrives within each deadline, so a
// large read on a slow line is not given up and asked again from the start while it still arrives.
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

// W13. The deadline is on Dispatch's silence, not on the download: a body of which a piece arrives
// within each deadline is read however long it takes, and not asked for again from the start.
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

/** The route an upload asks of how much of its body Dispatch has read (`askReceived`). */
const RECEIVED_PATH = "/api/v1/request-keys/upload-3/received";

/** Moves the fake clock `ms` on, 10 ms before each turn of the real event loop, so each ask an
 *  upload sends, and its answer, is read as it comes: the asks chain promises across turns of the
 *  event loop, which a move of the clock alone does not wait for. */
async function step(ms: number): Promise<void> {
  const until = performance.now() + ms;
  await turnsUntil(`the fake clock ${ms} ms on`, () => performance.now() >= until, {
    each: () => jest.advanceTimersByTime(10),
  });
}

/** A keyed upload of a 15 s attempt bound through `transport`, whose body the browser reports as
 *  gone up at once and then reports nothing more of: what a slow line does once the connection's
 *  buffers have taken the body. */
function bufferedUpload(fetch: FetchImplementation) {
  const transport = heldUpload();
  const api = createApiClient(fetch, transport.upload);
  const file = new File(["x".repeat(1024)], "big.bin");
  const uploaded = outcome(
    api.uploadArtifact(
      { issue: "CORE-1" },
      { file, name: "big.bin" },
      { ...keyed("upload-3"), deadlineMs: 15_000 }
    )
  );
  transport.progress();
  return { transport, uploaded };
}

// W23b. The browser reports an upload's body as gone up once the connection's buffers take it,
// megabytes ahead of a slow line, so its progress events stop long before Dispatch has the body.
// While the attempt waits, the page asks Dispatch how much of the body it has read, and a larger
// number than the one before restarts the attempt's 15 s: here Dispatch reads more on every ask
// for 60 s, with no progress event after the first, and the upload lands in one attempt.
test("an upload whose progress events stop lands while Dispatch reports more of its body read", async () => {
  await onFakeClock(async () => {
    let read = 0;
    const stub = stubFetch((request) => {
      if (request.path !== RECEIVED_PATH) return Response.json({});
      read += 1_000;
      return Response.json({ length: 1_000_000, received: read });
    });
    const { transport, uploaded } = bufferedUpload(stub.fetch);

    await step(60_000);
    transport.answer(
      Response.json({ artifact: { id: "a" }, version: { number: 1 } }, { status: 201 })
    );

    expect(await uploaded).toMatchObject({ artifact: { id: "a" } });
    expect(transport.uploads).toBe(1);
    const asks = stub.requests.filter((request) => request.path === RECEIVED_PATH);
    // One ask each 3.75 s the attempt does not move, and nothing else is sent.
    expect(asks.length).toBeGreaterThanOrEqual(15);
    expect(stub.requests).toHaveLength(asks.length);
    for (const ask of asks) {
      expect(ask.init?.method ?? "GET").toBe("GET");
      expect(ask.init?.credentials).toBe("same-origin");
    }
  });
});

// A line that goes silent: Dispatch reads 1,000 bytes a second for 20 s and then nothing, so its
// count grows between the asks, which go out each quarter of the bound, and then stands still. An
// increase is dated at the ask before it, so the attempt is given up 15 s after the ask before the
// one that first reports the last byte, which is within 15 s of that byte.
test("an upload whose count stops growing is given up 15 s after the ask before its last increase", async () => {
  await onFakeClock(async () => {
    const started = performance.now();
    const lastReadAt = started + 20_000;
    const readBy = (at: number) => Math.floor((Math.min(at, lastReadAt) - started) / 1_000) * 1_000;
    const asks: { readonly at: number; readonly received: number }[] = [];
    const stub = stubFetch((request) => {
      if (request.path !== RECEIVED_PATH) return Response.json({});
      const at = performance.now();
      const received = readBy(at);
      asks.push({ at, received });
      return Response.json({ length: 1_000_000, received });
    });
    const { uploaded } = bufferedUpload(stub.fetch);
    let endedAt: number | undefined;
    void uploaded.then(() => {
      endedAt = performance.now();
    });

    await step(60_000);

    expect(await uploaded).toBeInstanceOf(RequestTimeoutError);
    const last = asks.findIndex((ask) => ask.received === readBy(lastReadAt));
    expect(last).toBeGreaterThan(0);
    const before = asks[last - 1] as (typeof asks)[number];
    const reported = asks[last] as (typeof asks)[number];
    expect(reported.at).toBeGreaterThan(lastReadAt);
    expect((endedAt as number) - before.at).toBeGreaterThanOrEqual(15_000);
    expect((endedAt as number) - before.at).toBeLessThan(15_500);
    expect((endedAt as number) - lastReadAt).toBeLessThanOrEqual(15_000);
  });
});

// A Dispatch without the route (its 404 for no route), a replica that is not reading the body, an
// ask that fails at the connection and one Dispatch never answers each tell the page nothing: the
// attempt keeps its 15 s on the progress events alone, with no count from Dispatch, and a no-route
// answer is not sent again.
for (const [how, answer] of [
  [
    "answered 404 for no route",
    () =>
      Response.json(
        { code: "NOT_FOUND", error: `no route for GET ${RECEIVED_PATH}` },
        { status: 404 }
      ),
  ],
  [
    "answered 404 KEY_NOT_RECEIVING",
    () => Response.json({ code: "KEY_NOT_RECEIVING", error: "not receiving" }, { status: 404 }),
  ],
  [
    "failed at the connection",
    () => {
      throw new TypeError("Failed to fetch");
    },
  ],
] as const) {
  test(`an upload whose ask is ${how} is given up at 15 s with no count from Dispatch`, async () => {
    await onFakeClock(async () => {
      const stub = stubFetch((request) =>
        request.path === RECEIVED_PATH ? answer() : Response.json({})
      );
      const started = performance.now();
      const { uploaded } = bufferedUpload(stub.fetch);
      let endedAt: number | undefined;
      void uploaded.then(() => {
        endedAt = performance.now();
      });

      await step(20_000);

      expect(await uploaded).toBeInstanceOf(RequestTimeoutError);
      expect((endedAt as number) - started).toBeGreaterThanOrEqual(15_000);
      expect((endedAt as number) - started).toBeLessThan(15_500);
      // An ask each 3.75 s of the 15: three before the bound ends, none sent again.
      expect(stub.requests.filter((request) => request.path === RECEIVED_PATH)).toHaveLength(3);
    });
  });
}

test("an upload whose ask Dispatch never answers is given up at 15 s, each ask ended", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const started = performance.now();
    const { uploaded } = bufferedUpload(stub.fetch);
    let endedAt: number | undefined;
    void uploaded.then(() => {
      endedAt = performance.now();
    });

    await step(20_000);

    expect(await uploaded).toBeInstanceOf(RequestTimeoutError);
    expect((endedAt as number) - started).toBeGreaterThanOrEqual(15_000);
    expect((endedAt as number) - started).toBeLessThan(15_500);
    expect(stub.requests.length).toBeGreaterThan(0);
    for (const ask of stub.requests) {
      expect(ask.path).toBe(RECEIVED_PATH);
      expect(ask.init?.signal?.aborted).toBe(true);
    }
  });
});

// The ask is for an upload under a key whose progress events have stopped: while the browser
// reports the body going up within each quarter of the bound, the page asks nothing.
test("an upload whose progress events keep coming asks nothing", async () => {
  await onFakeClock(async () => {
    const stub = stubFetch();
    const { transport, uploaded } = bufferedUpload(stub.fetch);
    for (let second = 0; second < 30; second += 3) {
      await step(3_000);
      transport.progress();
    }
    transport.answer(
      Response.json({ artifact: { id: "a" }, version: { number: 1 } }, { status: 201 })
    );

    expect(await uploaded).toMatchObject({ artifact: { id: "a" } });
    expect(stub.requests).toHaveLength(0);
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
  await withFetchResponse(async (BunResponse) => {
    const answered = createApiClient(async () => {
      const response = new BunResponse(null, { status: 204 });
      const empty = new ReadableStream({ start: (controller) => controller.close() });
      Object.defineProperty(response, "body", { value: empty });
      return response;
    });
    expect(
      await answered.revokeAgentToken("token-1", { deadlineMs: 15_000, key: "k", login: "alice" })
    ).toBeUndefined();
  });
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

test("a raw response's pending first-byte read aborts at exactly thirty seconds", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch();
    const response = await createApiClient(stub.fetch).githubRest("user");
    if (response.body === null) throw new Error("GitHub returned no body");
    const reader = response.body.getReader();
    const reading = outcome(reader.read());
    await settle();

    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    expect(stub.signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);
    expect(stub.signal?.aborted).toBe(true);
    expect(await reading).toBe(stub.signal?.reason);
    expect(stub.signal?.reason).toMatchObject({ name: "AbortError" });
    expect(stub.signal?.reason).not.toBeInstanceOf(RequestTimeoutError);
  });
});

test("a raw response left unread for sixty seconds starts its body clock only when read", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch();
    const response = await createApiClient(stub.fetch).githubRest("user");
    await settle();
    expect(stub.pulls).toBe(0);
    jest.advanceTimersByTime(60_000);
    expect(stub.signal?.aborted).toBe(false);

    const reading = outcome(response.json());
    await settle();
    expect(stub.pulls).toBe(1);
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    expect(stub.signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);
    expect(stub.signal?.aborted).toBe(true);
    expect(await reading).toBe(stub.signal?.reason);
  });
});

test("a raw response streaming for a minute completes without a later abort", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch({ headers: { "Content-Type": "application/json" } });
    const response = await createApiClient(stub.fetch).githubRest("user");
    const reading = outcome(response.json());
    await settle();
    for (const piece of ['{"login":', '"slow",', '"id":', "7,", '"type":', '"User"}']) {
      jest.advanceTimersByTime(10_000);
      expect(stub.signal?.aborted).toBe(false);
      stub.give(piece);
      await settle();
    }
    stub.close();
    expect(await reading).toEqual({ id: 7, login: "slow", type: "User" });
    jest.advanceTimersByTime(10 * 60_000);
    expect(stub.signal?.aborted).toBe(false);
  });
});

test("a raw response resumes after a sixty-second consumer pause between reads", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch();
    const response = await createApiClient(stub.fetch).githubRest("user");
    if (response.body === null) throw new Error("GitHub returned no body");
    const reader = response.body.getReader();
    const first = reader.read();
    await settle();
    stub.give("first");
    expect(await first).toEqual({ done: false, value: new TextEncoder().encode("first") });
    await settle();
    expect(stub.pulls).toBe(1);

    jest.advanceTimersByTime(60_000);
    expect(stub.signal?.aborted).toBe(false);
    const rest = reader.read();
    stub.give("rest");
    stub.close();
    expect(await rest).toEqual({ done: false, value: new TextEncoder().encode("rest") });
    expect(await reader.read()).toEqual({ done: true, value: undefined });
    jest.advanceTimersByTime(10 * 60_000);
    expect(stub.signal?.aborted).toBe(false);
  });
});

for (const inFlight of [false, true]) {
  test(`a raw response cancelled ${inFlight ? "during a pending read" : "between reads"} releases its body clock`, async () => {
    await onFakeClock(async () => {
      const stub = streamedFetch();
      const response = await createApiClient(stub.fetch).githubRest("user");
      if (response.body === null) throw new Error("GitHub returned no body");
      const reader = response.body.getReader();
      const first = reader.read();
      await settle();
      stub.give("first");
      expect(await first).toEqual({ done: false, value: new TextEncoder().encode("first") });
      const pending = inFlight ? outcome(reader.read()) : undefined;
      await settle();

      const reason = new Error("the reader stopped");
      await reader.cancel(reason);
      expect(stub.cancelled).toBe(reason);
      if (pending !== undefined) expect(await pending).toEqual({ done: true, value: undefined });
      expect(await reader.read()).toEqual({ done: true, value: undefined });
      jest.advanceTimersByTime(10 * 60_000);
      expect(stub.signal?.aborted).toBe(false);
    });
  });
}

test("a raw response whose pending read fails keeps the stream error and releases its clock", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch();
    const response = await createApiClient(stub.fetch).githubRest("user");
    if (response.body === null) throw new Error("GitHub returned no body");
    const reader = response.body.getReader();
    const first = reader.read();
    await settle();
    stub.give("first");
    expect(await first).toEqual({ done: false, value: new TextEncoder().encode("first") });
    const pending = outcome(reader.read());
    await settle();
    const reason = new TypeError("the connection dropped");
    stub.fail(reason);
    expect(await pending).toBe(reason);
    expect(await outcome(reader.read())).toBe(reason);
    jest.advanceTimersByTime(10 * 60_000);
    expect(stub.signal?.aborted).toBe(false);
  });
});

for (const inFlight of [false, true]) {
  test(`a raw response preserves the caller's abort reason after return ${inFlight ? "during a read" : "before a read"}`, async () => {
    await onFakeClock(async () => {
      const stub = streamedFetch();
      const caller = new AbortController();
      const response = await createApiClient(stub.fetch).githubRest("user", {
        signal: caller.signal,
      });
      if (response.body === null) throw new Error("GitHub returned no body");
      const reader = response.body.getReader();
      const reading = inFlight ? outcome(reader.read()) : undefined;
      await settle();
      const reason = new Error("a newer read replaced this one");
      caller.abort(reason);
      expect(stub.signal?.reason).toBe(reason);
      expect(await (reading ?? outcome(reader.read()))).toBe(reason);
      jest.advanceTimersByTime(10 * 60_000);
      expect(stub.signal?.reason).toBe(reason);
    });
  });
}

for (const status of [200, 204]) {
  test(`a raw response with status ${status} and no body completes without a body clock`, async () => {
    await onFakeClock(async () => {
      const stub = stubFetch(() => new Response(null, { status }));
      const response = await createApiClient(stub.fetch).githubRest("user");
      expect(response.status).toBe(status);
      expect(response.body).toBeNull();
      expect(await response.text()).toBe("");
      jest.advanceTimersByTime(10 * 60_000);
      expect(stub.requests[0]?.init?.signal?.aborted).toBe(false);
    });
  });
}

test("a raw 204 response whose body is an empty stream reads as empty and arms no body clock", async () => {
  await onFakeClock(async () => {
    await withFetchResponse(async (BunResponse) => {
      const answer = new BunResponse(null, { status: 204 });
      const empty = new ReadableStream<Uint8Array>({ start: (body) => body.close() });
      Object.defineProperty(answer, "body", { value: empty });
      const stub = stubFetch(() => answer);
      const response = await createApiClient(stub.fetch).githubRest("user");
      expect(response.status).toBe(204);
      expect(await response.body?.getReader().read()).toEqual({ done: true, value: undefined });
      jest.advanceTimersByTime(10 * 60_000);
      expect(stub.requests[0]?.init?.signal?.aborted).toBe(false);
    });
  });
});

test("a raw response refusal streams past thirty seconds and keeps its status and reason", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch({ headers: { "Retry-After": "7" }, status: 503 });
    const reading = outcome(createApiClient(stub.fetch).githubRest("user"));
    await settle();
    for (const piece of ['{"code":', '"GITHUB_UPSTREAM",', '"error":', '"GitHub unavailable"}']) {
      jest.advanceTimersByTime(10_000);
      expect(stub.signal?.aborted).toBe(false);
      stub.give(piece);
      await settle();
    }
    stub.close();
    const error = await reading;
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({
      code: "GITHUB_UPSTREAM",
      message: "GitHub unavailable",
      retryAfterMs: 7_000,
      status: 503,
    });
    jest.advanceTimersByTime(10 * 60_000);
    expect(stub.signal?.aborted).toBe(false);
  });
});

test("a raw response refusal stalled before its first byte still settles at thirty seconds", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch({ status: 503 });
    const reading = outcome(createApiClient(stub.fetch).githubRest("user"));
    await settle();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    expect(stub.signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);
    expect(stub.signal?.aborted).toBe(true);
    const error = await reading;
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 503 });
  });
});

for (const attachment of [false, true]) {
  test(`an artifact ${attachment ? "attachment" : "document"} stream keeps its null deadline while waiting for bytes`, async () => {
    await onFakeClock(async () => {
      const stub = streamedFetch({
        headers: {
          "Content-Type": "application/json",
          ...(attachment ? { "Content-Disposition": 'attachment; filename="version.json"' } : {}),
        },
      });
      const reading = createApiClient(stub.fetch).getArtifactVersion("artifact-1", 2);
      await settle();
      jest.advanceTimersByTime(10 * 60_000);
      expect(stub.signal).toBeUndefined();
      const text = '{"markdown":"","number":2}';
      stub.give(text.slice(0, 12));
      await settle();
      jest.advanceTimersByTime(10 * 60_000);
      stub.give(text.slice(12));
      stub.close();
      const version = await reading;
      expect(isText(version)).toBe(!attachment);
      if (isText(version)) {
        expect(version).toMatchObject({ markdown: "", number: 2 });
      } else {
        expect(version).toMatchObject({ mime: "application/json", version: 2 });
        expect(await version.blob.text()).toBe(text);
      }
    });
  });
}

// A version's bytes can be a large file on a slow line: its download is the one GET with no
// deadline. A stored file's version is its bytes whatever their type: Dispatch names them an
// attachment (`serveFileVersion`) and a document version's JSON never, so a file saved as JSON,
// which can spell a document version holding "", stays the bytes it holds, and a document
// version's own JSON holding "" is its text.
test("a version download carries no deadline, and a file saved as JSON stays its bytes", async () => {
  const storedFile = '{"markdown":"","number":1,"version":{"number":1},"blocks":[]}';
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const download = api.getArtifactVersion("artifact-1", 1);
    jest.advanceTimersByTime(10 * 60_000);
    expect(stub.requests[0]?.init?.signal).toBeUndefined();
    stub.answer(
      new Response(storedFile, {
        headers: {
          "Content-Disposition": `attachment; filename="plan-v1.md"; filename*=UTF-8''plan-v1.md`,
          "Content-Type": "application/json",
        },
      })
    );

    const file = await download;
    if (isText(file)) throw new Error(`a file saved as JSON read as text: ${JSON.stringify(file)}`);
    expect(file).toMatchObject({ mime: "application/json", version: 1 });
    expect(await file.blob.text()).toBe(storedFile);
  });

  const texts = createApiClient(stubFetch(() => Response.json({ markdown: "", number: 2 })).fetch);
  const empty = await texts.getArtifactVersion("artifact-1", 2);
  expect(isText(empty)).toBe(true);
  expect(empty).toMatchObject({ markdown: "", number: 2 });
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
  expect(inline?.path).toBe("/api/v1/issues/CORE-1/artifacts");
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
    ["POST", "/api/v1/projects"],
    ["PATCH", "/api/v1/issues/CORE-1"],
    ["POST", "/api/v1/asks/ask-1/answer"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({
    actor: { id: "session-1", kind: "session" },
    key: "CORE",
    name: "Core",
  });
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({ status: "done" });
  expect(JSON.parse(stub.requests[2]?.body as string)).toEqual({
    expected_edited_at: "2026-09-12T12:00:00Z",
    selected: ["Ship"],
    text: "Approved",
  });
});

// A save of a comment's edit is a `PUT` of its body held to the ETag the editor read, which it
// sends as `If-Match`; a `PUT` sends no key, so the request names none even where its bounds do.
test("API client saves a comment's body held to its ETag, and sends the reopen with no body at all", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.saveCommentBody(
    commentBodyRequest(
      "comment-1",
      { blocks: [{ from: 0, id: "b1" }], body: "Revised comment" },
      '"7"'
    ),
    keyed("write-1")
  );
  await api.reopenComment("comment-1", keyed("write-2"));

  expect(stub.requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["PUT", "/api/v2/comments/comment-1/body"],
    ["POST", "/api/v1/comments/comment-1/reopen"],
  ]);
  const saved = new Headers(stub.requests[0]?.init?.headers);
  expect({
    body: JSON.parse(stub.requests[0]?.body as string),
    ifMatch: saved.get("If-Match"),
    key: saved.get("Idempotency-Key"),
  }).toEqual({
    body: { blocks: [{ from: 0, id: "b1" }], body: "Revised comment" },
    ifMatch: '"7"',
    key: null,
  });
  // `POST /api/v1/comments/{id}/reopen` takes no request body: the route reads the person from
  // the caller's own credential (`comment_actions.go`), so the document declares none for it and
  // the client sends none, which leaves the request without a body and without a Content-Type.
  expect(stub.requests[1]?.body).toBeUndefined();
  expect(stub.requests[1]?.init?.headers).not.toHaveProperty("Content-Type");
});

// The revision of a comment's body travels only as the read's strong ETag, so the read answers
// that header beside the body, and a read with no strong ETag names nothing a save could be held
// to, so it rejects rather than answering a body.
test("API client reads a comment's body with the ETag it was answered under, and refuses one with none or a weak one", async () => {
  const body = {
    blocks: [{ from: 0, id: "b1", text: "Alpha.", to: 6 }],
    body: "Alpha.",
    id: "comment-1",
    indexed: true,
  };
  const answered = (etag: string | undefined) =>
    stubFetch(() => Response.json(body, etag === undefined ? {} : { headers: { ETag: etag } }));
  const strong = answered('"7"');
  expect(await createApiClient(strong.fetch).getCommentBody("comment-1")).toEqual({
    answer: body,
    etag: '"7"',
  });
  expect(strong.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/comments/comment-1/body"],
  ]);
  for (const etag of [undefined, 'W/"7"']) {
    const read = createApiClient(answered(etag).fetch).getCommentBody("comment-1");
    const refused = await outcome(read);
    expect(refused).toBeInstanceOf(Error);
  }
});

// A save of a comment's body whose If-Match is no longer the body's ETag is refused, and the
// client names that refusal so the editor can read the comment again rather than offer a Retry.
test("API client names a stale If-Match refusal of a comment body save", async () => {
  const stub = stubFetch(() =>
    Response.json(
      { code: "PRECONDITION_FAILED", error: "If-Match names no ETag of this comment's body" },
      { status: 409 }
    )
  );
  const refused = await outcome(
    createApiClient(stub.fetch).saveCommentBody(
      commentBodyRequest("comment-1", { body: "Revised comment" }, '"6"'),
      keyed("write-1")
    )
  );
  expect({
    named: isPreconditionFailed(refused),
    other: isPreconditionFailed(new ApiError(409, { code: "POST_DELETED", error: "gone" })),
  }).toEqual({ named: true, other: false });
});

test("API client sends project default repository requests to their route", async () => {
  const stub = stubFetch(() => Response.json({ project: "CORE", repo: "owner/repo" }));
  const settingsApi = createApiClient(stub.fetch);

  await settingsApi.putProjectDefaultRepository("CORE", { repo: "owner/repo" }, keyed("put-1"));
  await settingsApi.putProjectDefaultRepository("CORE", { repo: null }, keyed("put-2"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["PUT", "/api/v1/projects/CORE/default-repository"],
    ["PUT", "/api/v1/projects/CORE/default-repository"],
  ]);
  // A set names the repository, and a clear sends null rather than leaving the member out.
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({ repo: "owner/repo" });
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({ repo: null });
});

test("API client sends architecture source requests to their routes", async () => {
  const stub = stubFetch(() =>
    Response.json({ project: "CORE", repo: "legion/arch", branch: "main" })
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
    ["GET", "/api/v1/settings/architecture-sources"],
    ["GET", "/api/v1/projects/CORE/architecture-sources"],
    ["PUT", "/api/v1/projects/CORE/architecture-sources/legion/arch"],
    ["POST", "/api/v1/projects/CORE/architecture-sources/legion/arch/sync"],
    ["DELETE", "/api/v1/projects/CORE/architecture-sources/acme/infra"],
    ["POST", "/api/v1/projects/CORE/architecture-sources/owner/x.git.git/sync"],
    ["DELETE", "/api/v1/projects/CORE/architecture-sources/owner/x.git.git"],
  ]);
  // The repository is the address; the body carries only the branch.
  expect(JSON.parse(stub.requests[2]?.body as string)).toEqual({ branch: "main" });
});

test("API client sends project default assignee requests to their routes", async () => {
  const stub = stubFetch(() => Response.json({ assignee: "alice@example.com", project: "CORE" }));
  const settingsApi = createApiClient(stub.fetch);

  await settingsApi.listProjectDefaultAssignees();
  await settingsApi.putProjectDefaultAssignee(
    "CORE",
    { assignee: "alice@example.com" },
    keyed("put-1")
  );

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v1/settings/project-default-assignees"],
    ["PUT", "/api/v1/projects/CORE/default-assignee"],
  ]);
  // The write always names a person: no body of this route clears a default.
  expect(JSON.parse(stub.requests[1]?.body as string)).toEqual({ assignee: "alice@example.com" });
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
    ["POST", "/api/v1/issues/CORE-1/artifacts"],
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
  const stub = stubFetch(() => Response.json({ markdown: "", token: "t", version: 1 }));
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
    ["/api/v1/artifacts/artifact-1/text", readsAsks],
    ["/api/v1/issues/CORE-1/artifacts/spec/text", readsAsks],
    ["/api/v1/projects/CORE/artifacts/guide-md/text", readsAsks],
    ["/api/v1/artifacts/artifact-1", [["Dispatch-Trees", "1"]]],
  ]);
});

test("API client encodes list filters and artifact version query parameters", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.listIssues({
    pinned: true,
    open: true,
    project: "CORE",
    status: ["in progress"],
    parent: "CORE-1",
    updated_since: "2026-09-10T12:00:00Z",
    label: ["frontend", "docs"],
  });
  await api.getIssueEvents("CORE-1", { after: 3, limit: 20 });
  await api.getIssueEvents("CORE-1", { before: 40, order: "desc" });
  await api.getIssueEvents("CORE-1", { ids: "42,10" });
  await api.listComments("CORE-1", "spec");

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v1/issues?pinned=true&open=true&project=CORE&status=in+progress&parent=CORE-1&updated_since=2026-09-10T12%3A00%3A00Z&label=frontend&label=docs",
    "/api/v1/issues/CORE-1/events?after=3&limit=20",
    "/api/v1/issues/CORE-1/events?before=40&order=desc",
    "/api/v1/issues/CORE-1/events?ids=42%2C10",
    "/api/v1/issues/CORE-1/comments?artifact=spec",
  ]);
});
test("API client searches with the documented query parameters", async () => {
  const stub = stubFetch(() => Response.json({ results: [], took_ms: 1 }));
  const api = createApiClient(stub.fetch);

  await api.search("astrolabe", { project: "LEGION", limit: 5 });

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v1/search?q=astrolabe&project=LEGION&limit=5",
  ]);
});
test("a search of the members every build reads goes to /api/v1/search", async () => {
  const stub = stubFetch(() => Response.json({ results: [], took_ms: 1 }));
  const api = createApiClient(stub.fetch);

  await api.search("astrolabe");
  await api.search("astrolabe", { project: "LEGION", limit: 5, offset: 10 });

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v1/search?q=astrolabe",
    "/api/v1/search?q=astrolabe&project=LEGION&limit=5&offset=10",
  ]);
});
// The bar's own filters ask for a path of their own: a Dispatch released before them answers it
// `404 no route`, which is a refusal, where it answers `/api/v1/search` `200` with the filter
// dropped, which is unnarrowed rows under the filters a person chose.
test("a search carrying a member everyBuildReadsSearch drops goes to /api/v1/search/results", async () => {
  const stub = stubFetch(() => Response.json({ results: [], took_ms: 1 }));
  const api = createApiClient(stub.fetch);

  await api.search("astrolabe", { status: "in_progress" });
  await api.search("astrolabe", { number_project: "INFRA", keywords_only: true });
  await api.search("astrolabe", { author: "sami@example.com", updated_since: "2026-11-01" });

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v1/search/results?q=astrolabe&status=in_progress",
    "/api/v1/search/results?q=astrolabe&number_project=INFRA&keywords_only=true",
    "/api/v1/search/results?q=astrolabe&author=sami%40example.com&updated_since=2026-11-01",
  ]);
});
test("API client reaches project artifact and owner-scoped document endpoints", async () => {
  const stub = stubFetch((request) =>
    request.path.startsWith("/api/v1/artifacts/artifact-1/asks?")
      ? Response.json([])
      : Response.json({})
  );
  const api = createApiClient(stub.fetch);

  await api.listProjectArtifacts("CORE");
  await api.listProjectArtifacts("CORE", { unlinked: true });
  await api.listProjectArtifacts("CORE", { include_deleted: true });
  await api.uploadArtifact(
    { project: "CORE" },
    { content: "# Design notes\n", name: "Design notes" },
    keyed("upload-1")
  );
  await api.getProjectArtifact("CORE", "design-notes");
  await api.getProjectDocumentSummary("CORE", "design notes.md");
  await api.getIssueSummary("CORE-1");
  await api.listArtifactAsks("artifact-1", "open");
  await api.createArtifactAsk("artifact-1", { question: "Ship?" }, keyed("write-1"));
  await api.listArtifactComments("artifact-1");
  await api.createArtifactComment("artifact-1", { body: "Looks good" }, keyed("write-2"));
  await api.getArtifactBlocks("artifact-1");
  await api.getIssueReferences("CORE-1");

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v1/projects/CORE/artifacts"],
    ["GET", "/api/v1/projects/CORE/artifacts?unlinked=true"],
    ["GET", "/api/v1/projects/CORE/artifacts?include_deleted=true"],
    ["POST", "/api/v1/projects/CORE/artifacts"],
    ["GET", "/api/v1/projects/CORE/artifacts/design-notes"],
    ["GET", "/api/v1/projects/CORE/artifacts/design%20notes.md/summary"],
    ["GET", "/api/v1/issues/CORE-1/summary"],
    ["GET", "/api/v1/artifacts/artifact-1/asks?state=open"],
    ["POST", "/api/v1/artifacts/artifact-1/asks"],
    ["GET", "/api/v1/artifacts/artifact-1/comments"],
    ["POST", "/api/v1/artifacts/artifact-1/comments"],
    ["GET", "/api/v1/artifacts/artifact-1/blocks"],
    ["GET", "/api/v1/issues/CORE-1/references?versions=latest"],
  ]);
  expect(JSON.parse(stub.requests[3]?.body as string)).toEqual({
    content: "# Design notes\n",
    name: "Design notes",
  });
});

// A deleted document's page reads its mark from its owner's list asked with `include_deleted`,
// since a read of the document by its own address answers `410 ARTIFACT_DELETED`; the delete is
// a `DELETE` with no key.
test("API client reads an owner's deleted documents and deletes a document", async () => {
  const stub = stubFetch(() => Response.json({}));
  const api = createApiClient(stub.fetch);

  await api.listArtifacts("CORE-1");
  await api.listArtifacts("CORE-1", { include_deleted: true });
  await api.deleteArtifact("artifact-1", keyed("delete-1"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v1/issues/CORE-1/artifacts"],
    ["GET", "/api/v1/issues/CORE-1/artifacts?include_deleted=true"],
    ["DELETE", "/api/v1/artifacts/artifact-1"],
  ]);
  expect(new Headers(stub.requests[2]?.init?.headers).has("Idempotency-Key")).toBe(false);
});
test("API client reaches an agent conversation's artifacts under the agent's session", async () => {
  const stub = stubFetch(() => Response.json({}));
  const api = createApiClient(stub.fetch);

  await api.uploadArtifact(
    { session: "ses/1" },
    { file: new File(["png"], "shot.png", { type: "image/png" }), name: "shot.png" },
    keyed("upload-1")
  );
  await api.getAgentArtifact("ses/1", "shot-png");

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["POST", "/api/v1/agents/ses%2F1/artifacts"],
    ["GET", "/api/v1/agents/ses%2F1/artifacts/shot-png"],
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
              "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound",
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

test("a GitHub read answered 404 GITHUB_APP_NOT_INSTALLED is final, as 503 GITHUB_TOKEN_UNAVAILABLE is", async () => {
  for (const [status, code, retryable] of [
    [503, "GITHUB_TOKEN_UNAVAILABLE", false],
    [502, "GITHUB_UPSTREAM", true],
    [404, undefined, true],
    [404, "GITHUB_TOKEN_UNAVAILABLE", true],
    [503, "GITHUB_APP_NOT_INSTALLED", true],
    [404, "GITHUB_APP_NOT_INSTALLED", false],
  ] as const) {
    const client = createApiClient(
      stubFetch(() => Response.json({ code, error: "GitHub could not be read" }, { status })).fetch
    );
    const error: unknown = await client.githubRest("repos/acme/widgets/pulls/7").catch((e) => e);
    expect(error).toBeInstanceOf(ApiError);
    expect(isRetryableQueryError(error)).toBe(retryable);
  }
});

// A deleted document answers `410 ARTIFACT_DELETED` until someone restores it, so a reload of its
// address shows the deleted page at once rather than asking again; a `410` of any other code is
// no answer about a document, and is retried as any other failure is.
test("isRetryableQueryError does not retry a deleted document's 410", async () => {
  const answered = (code: string) =>
    createApiClient(
      stubFetch(() =>
        Response.json(
          {
            code,
            deleted_at: "2026-11-30T10:00:00Z",
            deleted_by: { id: "alice", kind: "user" },
            error:
              "artifact launch-notes (Launch notes) was deleted by user alice at 2026-11-30T10:00:00Z; dispatch artifact-restore brings it back",
          },
          { status: 410 }
        )
      ).fetch
    )
      .getProjectArtifact("CORE", "launch-notes")
      .catch((error: unknown) => error);

  const deleted = await answered("ARTIFACT_DELETED");
  expect(isArtifactDeleted(deleted)).toBe(true);
  expect(isRetryableQueryError(deleted)).toBe(false);
  const other = await answered("GONE");
  expect(isArtifactDeleted(other)).toBe(false);
  expect(isRetryableQueryError(other)).toBe(true);
});

// A by-id text read that finds no document answers `404 ARTIFACT_TEXT_NOT_FOUND` from this
// build's server and `404 ARTIFACT_NOT_FOUND` from a server of legion-envoy-v36.7.0: both name a
// document whose saved edits the page cannot send. Any other 404 - a proxy's, a route a server
// does not serve - says nothing of the document, and stays retryable.
test("a removed document is the by-id text read's 404 of either build's code, and no other 404", async () => {
  const answered = (code: string) =>
    createApiClient(stubFetch(() => Response.json({ code, error: "gone" }, { status: 404 })).fetch)
      .getArtifactText("artifact-1")
      .catch((error: unknown) => error);

  expect(isDocumentRemoved(await answered("ARTIFACT_TEXT_NOT_FOUND"))).toBe(true);
  expect(isDocumentRemoved(await answered("ARTIFACT_NOT_FOUND"))).toBe(true);
  for (const code of ["PROXY_NOT_FOUND", "NOT_FOUND", "SOURCE_NOT_FOUND"]) {
    expect(isDocumentRemoved(await answered(code))).toBe(false);
  }
});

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
  const stub = stubFetch((request) => {
    if (
      request.path.startsWith("/api/v1/inbox") ||
      request.path.startsWith("/api/v1/issues/CORE-1/asks?")
    ) {
      return Response.json([]);
    }
    if (request.path === "/api/v1/asks/ask-1") {
      return Response.json({
        ask: {
          anchor: null,
          answer: null,
          author: { id: "session-1", kind: "session" },
          created_at: "2026-09-09T00:00:00Z",
          custom: false,
          id: "ask-1",
          issue_key: "CORE-1",
          multiple: false,
          opened_event_id: 1,
          options: [],
          question: "Ship?",
          state: "open",
          urgency: "med",
        },
        replies: [],
      });
    }
    return Response.json({});
  });
  const api = createApiClient(stub.fetch);

  await api.listProjects();
  await api.listIssues();
  await api.search("astrolabe");
  await api.createIssue({ project: "CORE", title: "Ship it" }, keyed("write-1"));
  await api.getIssue("CORE-1");
  await api.getInbox();
  await api.getAsksWaitingCount();
  await api.getProjectAsksWaitingCount("CORE");
  await api.getSessionAskCounts();
  await api.createAsk("CORE-1", { question: "Ship?" }, keyed("write-2"));
  await api.listIssueAsks("CORE-1");
  await api.listIssueAskThreads("CORE-1");
  await api.getAsk("ask-1");
  await api.listMyAnswers({ limit: 50, offset: 100 });
  await api.listMyAnswers({
    project: ["CORE", "OPS"],
    root: "CORE-1",
    through_token: "reviewer",
    since: "2026-01-01T00:00:00Z",
    until: "2026-02-01T00:00:00Z",
    limit: 10,
    offset: 20,
  });
  await api.listMyReplies({ limit: 50 });
  await api.listMyReplies({ issue: "CORE-1", limit: 200 });
  await api.listMyReplies({ artifact: "artifact-1", limit: 200 });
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
  await api.listAgentStates(["planner-session", "reviewer-session"], ["implementer"]);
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
    ["GET", "/api/v1/projects"],
    ["GET", "/api/v1/issues"],
    ["GET", "/api/v1/search?q=astrolabe"],
    ["POST", "/api/v1/issues"],
    ["GET", "/api/v1/issues/CORE-1"],
    ["GET", "/api/v1/inbox"],
    ["GET", "/api/v1/me/asks/waiting-count"],
    ["GET", "/api/v1/projects/CORE/asks/waiting-count"],
    ["GET", "/api/v1/me/asks/by-session"],
    ["POST", "/api/v1/issues/CORE-1/asks"],
    ["GET", "/api/v1/issues/CORE-1/asks?state=all"],
    ["GET", "/api/v1/issues/CORE-1/asks?state=all&thread=1"],
    ["GET", "/api/v1/asks/ask-1"],
    ["GET", "/api/v1/me/answers?limit=50&offset=100"],
    [
      "GET",
      "/api/v1/me/answers?project=CORE&project=OPS&root=CORE-1&through_token=reviewer&since=2026-01-01T00%3A00%3A00Z&until=2026-02-01T00%3A00%3A00Z&limit=10&offset=20",
    ],
    ["GET", "/api/v1/me/replies?limit=50"],
    ["GET", "/api/v1/me/replies?issue=CORE-1&limit=200"],
    ["GET", "/api/v1/me/replies?artifact=artifact-1&limit=200"],
    ["PUT", "/api/v1/me/threads/comment-1/read"],
    ["POST", "/api/v1/issues/CORE-1/comments"],
    ["POST", "/api/v1/comments/comment-1/resolve"],
    ["POST", "/api/v1/comments/comment-1/accept"],
    ["POST", "/api/v1/comments/comment-1/reject"],
    ["POST", "/api/v1/comments/comment-1/deliveries"],
    ["POST", "/api/v1/issues/CORE-1/messages"],
    ["POST", "/api/v1/agents/planner-session/messages"],
    ["GET", "/api/v1/agents/planner-session/messages"],
    ["GET", "/api/v1/issues/CORE-1/artifacts"],
    ["GET", "/api/v1/agents"],
    ["GET", "/api/v1/agents/states?id=planner-session&id=reviewer-session&role=implementer"],
    ["POST", "/api/v1/issues/CORE-1/artifacts"],
    ["GET", "/api/v1/artifacts/artifact-1"],
    ["GET", "/api/v1/artifacts/artifact-1/text"],
    ["GET", "/api/v1/artifacts/artifact-1/versions/3"],
    ["POST", "/api/v1/artifacts/artifact-1/versions"],
    ["GET", "/api/v1/artifacts/artifact-1/reviews"],
    ["POST", "/api/v1/artifacts/artifact-1/reviews"],
    ["GET", "/api/v1/me/state"],
    ["PUT", "/api/v1/me/issues/CORE-1/state"],
    ["GET", "/api/v1/me/agents/state"],
    ["PUT", "/api/v1/me/agents/planner-session/state"],
    ["GET", "/auth/whoami"],
    ["POST", "/auth/logout"],
    ["GET", "/api/github/rest/repos/acme/dispatch"],
    ["GET", "/api/v1/settings/delivery"],
    ["PUT", "/api/v1/settings/delivery"],
  ]);
});

test("listAgentStates names each session and role in a parameter of its own and answers the page's rows", async () => {
  const row = {
    capabilities: ["steer"],
    dir: "/work/legion",
    host: "devbox",
    last_seen: null,
    machine_id: "devbox",
    roles: ["implementer"],
    session_id: "planner-session",
    state: "live" as const,
    title: "Planner",
  };
  const stub = stubFetch((request) =>
    request.path.includes("role=")
      ? Response.json({ items: [row], limit: 100, offset: 0, total: 1 })
      : Response.json({ items: null, limit: 100, offset: 0, total: 0 })
  );
  const api = createApiClient(stub.fetch);

  expect(await api.listAgentStates(["planner-session", "gone-session"], ["implementer"])).toEqual([
    row,
  ]);
  expect(await api.listAgentStates(["gone-session"], [])).toEqual([]);
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v1/agents/states?id=planner-session&id=gone-session&role=implementer",
    "/api/v1/agents/states?id=gone-session",
  ]);
});

// A Dispatch from before the states route - one a release is rolling out from, or one rolled back
// to - answers it as every path under /api/v1 no route serves (`writeNoRoute` in the server's
// router), on every attempt. The read then takes the full list, which every build serves, and
// answers from it the rows the states route would: each session an id names and each session that
// holds a role a role names, ordered by session id, the live one with no `last_seen`. Once a read
// has met no route on every attempt, the client asks the states route no more.
test("listAgentStates against a Dispatch with no states route answers the same rows from the full list, and asks the states route no more", async () => {
  const listed = [
    {
      capabilities: ["btw"],
      dir: "/work/review",
      host: "box-r",
      last_activity: "2026-12-01T00:00:00Z",
      last_seen: 1_700_000_000_900,
      machine_id: "listener-r",
      open_asks: 2,
      roles: ["legion-reviewer"],
      session_id: "reviewer-session",
      state: "unresponsive",
      title: "Reviewer",
    },
    {
      capabilities: ["steer", "aside"],
      dir: "/work/legion",
      host: "devbox",
      last_activity: null,
      last_seen: 1_700_000_000_500,
      machine_id: "devbox",
      open_asks: 0,
      roles: ["legion-planner"],
      session_id: "planner-session",
      state: "live",
      title: "Planner",
    },
    {
      capabilities: null,
      dir: "/work/other",
      host: "devbox",
      last_activity: null,
      last_seen: 1_700_000_000_100,
      machine_id: "devbox",
      open_asks: 0,
      roles: null,
      session_id: "other-session",
      state: "live",
      title: "Other",
    },
  ];
  const stub = stubFetch(({ path }) => {
    if (path.startsWith("/api/v1/agents/states")) {
      return Response.json(
        {
          code: "NOT_FOUND",
          error: "no route for GET /api/v1/agents/states",
          hint: "GET /api/v1 lists every route",
        },
        { status: 404 }
      );
    }
    if (path === "/api/v1/agents") return Response.json(listed);
    return Response.json({ code: "UNEXPECTED", error: path }, { status: 500 });
  });
  const api = createApiClient(stub.fetch, undefined, async () => {});

  expect(
    await api.listAgentStates(["planner-session", "gone-session"], ["legion-reviewer"])
  ).toEqual([
    {
      capabilities: ["steer", "aside"],
      dir: "/work/legion",
      host: "devbox",
      last_seen: null,
      machine_id: "devbox",
      roles: ["legion-planner"],
      session_id: "planner-session",
      state: "live",
      title: "Planner",
    },
    {
      capabilities: ["btw"],
      dir: "/work/review",
      host: "box-r",
      last_seen: 1_700_000_000_900,
      machine_id: "listener-r",
      roles: ["legion-reviewer"],
      session_id: "reviewer-session",
      state: "unresponsive",
      title: "Reviewer",
    },
  ]);
  const states = "/api/v1/agents/states?id=planner-session&id=gone-session&role=legion-reviewer";
  expect(stub.requests.map(({ path }) => path)).toEqual([
    states,
    states,
    states,
    states,
    "/api/v1/agents",
  ]);

  expect(await api.listAgentStates(["other-session"], [])).toEqual([
    {
      capabilities: null,
      dir: "/work/other",
      host: "devbox",
      last_seen: null,
      machine_id: "devbox",
      roles: null,
      session_id: "other-session",
      state: "live",
      title: "Other",
    },
  ]);
  expect(stub.requests.slice(5).map(({ path }) => path)).toEqual(["/api/v1/agents"]);
});

// A page reads the records its references name in one request. A Dispatch from before that route
// - `legion-envoy-v37.0.0`, which a release rolls out from, and which answers a page of this
// build while the roll runs - answers it no route on every attempt. Every record is then read at
// its own route, which every build serves, and the page draws what it would have drawn; from
// then on the client asks the route no more.
test("the read of several records against a Dispatch with no such route reads each record at its own route, and asks it no more", async () => {
  const reads = ["/api/v1/issues/CORE-1", "/api/v1/asks/ask-1/thread"];
  const stub = stubFetch(({ path }) => {
    if (path.startsWith("/api/v1/reference-reads")) {
      return Response.json(
        {
          code: "NOT_FOUND",
          error: "no route for GET /api/v1/reference-reads",
          hint: "GET /api/v1 lists every route",
        },
        { status: 404 }
      );
    }
    if (path === reads[0]) return Response.json({ key: "CORE-1", title: "Ship it" });
    if (path === reads[1]) {
      return Response.json(
        {
          code: "ASK_NOT_FOUND",
          error: "ask ask-1 not found",
          hint: "the ask was withdrawn",
          state: "withdrawn",
        },
        { headers: { "Retry-After": "Wed, 16 Dec 2026 04:00:00 GMT" }, status: 404 }
      );
    }
    return Response.json({ code: "UNEXPECTED", error: path }, { status: 500 });
  });
  const api = createApiClient(stub.fetch, undefined, async () => {});

  // A refusal's member carries its whole body and the `Retry-After` its route wrote, as written,
  // as the read of several would have handed them on.
  expect(await api.getReferenceReads(reads)).toEqual({
    items: [
      { body: { key: "CORE-1", title: "Ship it" }, read: reads[0] as string, status: 200 },
      {
        body: {
          code: "ASK_NOT_FOUND",
          error: "ask ask-1 not found",
          hint: "the ask was withdrawn",
          state: "withdrawn",
        },
        read: reads[1] as string,
        retry_after: "Wed, 16 Dec 2026 04:00:00 GMT",
        status: 404,
      },
    ],
    limit: 2,
    offset: 0,
    total: 2,
  });
  const several = stub.requests.filter(({ path }) => path.startsWith("/api/v1/reference-reads"));
  expect(several.length).toBeGreaterThan(0);
  expect(stub.requests.slice(several.length).map(({ path }) => path)).toEqual(reads);

  expect((await api.getReferenceReads([reads[0] as string])).items).toEqual([
    { body: { key: "CORE-1", title: "Ship it" }, read: reads[0] as string, status: 200 },
  ]);
  expect(stub.requests.slice(several.length + 2).map(({ path }) => path)).toEqual([reads[0]]);
});

// Where it reads each record alone, the page holds at most as many of those reads open at once as
// a browser opens to one host: a page can name a few hundred records.
test("the reads of each record alone run a few at a time, and answer in the order asked", async () => {
  const reads = Array.from({ length: 40 }, (_, index) => `/api/v1/issues/CORE-${index + 1}`);
  let open = 0;
  let most = 0;
  const fetcher = async (input: RequestInfo | URL): Promise<Response> => {
    const path = new URL(String(input), "http://dispatch.test").pathname;
    if (path.startsWith("/api/v1/reference-reads")) {
      return Response.json(
        { code: "NOT_FOUND", error: "no route for GET /api/v1/reference-reads" },
        { status: 404 }
      );
    }
    open += 1;
    most = Math.max(most, open);
    // Each read stays open until the microtasks of every other started read have run.
    await Promise.resolve();
    await Promise.resolve();
    open -= 1;
    return Response.json({ key: path.split("/").at(-1) });
  };
  const api = createApiClient(fetcher as typeof fetch, undefined, async () => {});

  const answer = await api.getReferenceReads(reads);

  expect(answer.items?.map((item) => item.read)).toEqual(reads);
  expect(most).toBeGreaterThan(1);
  expect(most).toBeLessThanOrEqual(6);
});

// The bound is the page's, not each read's: a page sends its references in several reads of
// several at once (`features/refs/reference-reads-together.ts`), and against a Dispatch with no
// such route all of their reads of each record alone share the six.
test("the reads of each record alone stay a few at a time across reads of several made at once", async () => {
  const named = (from: number) =>
    Array.from({ length: 20 }, (_, index) => `/api/v1/issues/CORE-${from + index}`);
  let open = 0;
  let most = 0;
  const fetcher = async (input: RequestInfo | URL): Promise<Response> => {
    const path = new URL(String(input), "http://dispatch.test").pathname;
    if (path.startsWith("/api/v1/reference-reads")) {
      return Response.json(
        { code: "NOT_FOUND", error: "no route for GET /api/v1/reference-reads" },
        { status: 404 }
      );
    }
    open += 1;
    most = Math.max(most, open);
    // Each read stays open until the microtasks of every other started read have run.
    await Promise.resolve();
    await Promise.resolve();
    open -= 1;
    return Response.json({ key: path.split("/").at(-1) });
  };
  const api = createApiClient(fetcher as typeof fetch, undefined, async () => {});
  // The first read finds the route absent, so the three below each read record by record.
  await api.getReferenceReads([]);
  most = 0;

  const batches = [named(1), named(21), named(41)];
  const answers = await Promise.all(batches.map((reads) => api.getReferenceReads(reads)));

  expect(answers.map((answer) => answer.items?.map((item) => item.read))).toEqual(batches);
  expect(most).toBeGreaterThan(1);
  expect(most).toBeLessThanOrEqual(6);
});

// Only a Dispatch that serves no states route is read through the full list: a states read the
// route refuses rejects with its refusal - here the listener's refill, which a view says in place
// of a gone agent - reads no full list, and leaves the next read asking the states route.
test("a states read refused for another reason rejects with that refusal, reads no full list, and the next read asks the states route", async () => {
  let refuse = true;
  const stub = stubFetch(({ path }) => {
    if (!path.startsWith("/api/v1/agents/states")) {
      return Response.json({ code: "UNEXPECTED", error: path }, { status: 500 });
    }
    if (refuse) {
      return Response.json(
        { code: "ENVOY_REFILLING", error: "The agent list is refilling." },
        { status: 503 }
      );
    }
    return Response.json({ items: [], limit: 100, offset: 0, total: 0 });
  });
  const api = createApiClient(stub.fetch, undefined, async () => {});

  await expect(api.listAgentStates(["planner-session"], [])).rejects.toMatchObject({
    code: "ENVOY_REFILLING",
    status: 503,
  });
  refuse = false;
  expect(await api.listAgentStates(["planner-session"], [])).toEqual([]);
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v1/agents/states?id=planner-session",
    "/api/v1/agents/states?id=planner-session",
  ]);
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
    request.path === "/api/v1/issues/CORE-1/handoffs"
      ? Response.json([summary])
      : Response.json(handoff)
  );
  const api = createApiClient(stub.fetch);

  expect(await api.listHandoffs("CORE-1")).toEqual([summary]);
  expect(await api.getHandoff("handoff/1")).toEqual(handoff);
  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v1/issues/CORE-1/handoffs"],
    ["GET", "/api/v1/handoffs/handoff%2F1"],
  ]);
});

test("API client keeps only small idempotent /me/ writes alive during navigation", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);
  const oversizedDismissed = Array.from(
    { length: 3_000 },
    (_unused, index) => `pinned_items:event:${index}`
  );

  await api.putIssueState("CORE-1", { pinned: true }, keyed("put-1"));
  await api.putAgentState(
    "planner-session",
    { cleared_before: "2026-09-15T20:51:00.000Z" },
    keyed("put-2")
  );
  await api.revokeAgentToken("token-1", keyed("delete-1"));
  await api.createAgentToken({ name: "planner" }, keyed("write-1"));
  await api.putIssueState("CORE-1", { dismissed: oversizedDismissed }, keyed("put-3"));

  const [smallIssueState, agentState, revokedToken, createdToken, oversizedIssueState] =
    stub.requests;
  expect(smallIssueState?.init?.keepalive).toBe(true);
  expect(agentState?.init?.keepalive).toBe(true);
  expect(revokedToken?.init?.keepalive).toBe(true);
  expect(createdToken?.init?.keepalive).toBeUndefined();
  expect(createdToken?.init?.method).toBe("POST");
  expect(new TextEncoder().encode(String(oversizedIssueState?.body)).byteLength).toBeGreaterThan(
    64 * 1024
  );
  expect(oversizedIssueState?.init?.keepalive).toBeUndefined();
});

// W38. Every PUT and DELETE the page makes is one write of the store, which hands it the bounds of
// its press - the key it is kept under, and the login that pressed it (`Dispatch-Login`) - so a
// client method called bare, as the Conversation's read mark once was, does not type-check.
test("a PUT or a DELETE without its press's bounds does not type-check", () => {
  const api = createApiClient(stubFetch().fetch);
  const bare = () => {
    // @ts-expect-error a PUT goes with the bounds of the press it belongs to
    void api.putIssueState("CORE-1", { last_read_seq: 3 });
    // @ts-expect-error so does a DELETE
    void api.releaseIssueClaim("CORE-1");
    // @ts-expect-error and either one made as a bare request
    void api.send({ method: "PUT", path: "/api/v1/me/issues/CORE-1/state" });
  };
  expect(bare).toBeInstanceOf(Function);
});

/** The client's own plumbing, which every write method goes through and which takes no argument a
 *  census could fill: not a write a page makes. `askReceived` is an upload's ask of how much of its
 *  body Dispatch has read, a GET that `exchange` starts while an upload waits for its answer. */
const CLIENT_PLUMBING = new Set([
  "constructor",
  "exchange",
  "askReceived",
  "answered",
  "response",
  "json",
  "send",
  "post",
  "put",
  "remove",
  "read",
  "patch",
]);

/** The one write Dispatch's keyed layer does not take, and so the one the page makes outside the
 *  write path: `/auth/logout` is the same however often it is made, ends a session rather than
 *  writing anything a reload should resume, and sits outside the layer. */
const UNKEYED_POSTS = new Set(["/auth/logout"]);

/** The writes that make a request their press prepared and kept, so a Retry and a reload send it
 *  as it went (`commentBodyRequest`), with the request each is called with in the census: no
 *  stand-in argument names a route, so each is given one of its own route, and is judged as every
 *  other write is. A `Map`, since the census looks up names it reads off the client. */
const PREPARED_REQUESTS = new Map<string, unknown>([
  ["saveCommentBody", commentBodyRequest("c-1", { body: "Census." }, '"1"')],
]);

/**
 * The one keyed write path, over every method the client has, found from the client itself rather
 * than from a list, so a write method added later is in the census without anyone naming it. Each
 * method is called with one argument that stands for any of them: a string where a path wants one
 * (`owner/repo`, which a repository path also takes), an empty JSON object where a body does, and
 * the press's bounds - its key, its login and the `sent` hook every write tells as it goes out.
 * Every request that is not a GET must have gone out through `send` (it told `sent`), carry the
 * presser's login (`Dispatch-Login`), and carry the key when it is a `POST` or a `PATCH` and none
 * when it is a `PUT` or a `DELETE`.
 */
test("every write method of the client goes through the one keyed path", async () => {
  const stub = stubFetch(() => Response.json({}));
  const api = createApiClient(stub.fetch);
  const told: string[] = [];
  /** Stands for any argument: a path segment, a JSON body, an artifact's owner, and a press's
   *  bounds. `issue` names the owner an upload's three routes are picked by, so the census
   *  reaches one of them rather than building a path with no owner in it. */
  const anything = Object.assign(new String("owner/repo"), {
    issue: "CORE-1",
    key: "census-key",
    login: "alice",
    sent: (request: { method: string; path: string }) =>
      told.push(`${request.method} ${request.path}`),
    toJSON: () => ({}),
  });
  const methods = Object.getOwnPropertyNames(Object.getPrototypeOf(api)).filter(
    (name) => !CLIENT_PLUMBING.has(name) && typeof Reflect.get(api, name) === "function"
  );
  /** Every method that made a request that is not a GET, with those requests. */
  const writers = new Map<
    string,
    { method: string; path: string; key: string | null; login: string | null }[]
  >();
  const silent: string[] = [];
  for (const name of methods) {
    const call = Reflect.get(api, name) as (...args: unknown[]) => unknown;
    const before = stub.requests.length;
    const prepared = PREPARED_REQUESTS.get(name);
    try {
      const args =
        prepared !== undefined
          ? [prepared, anything]
          : name === "getAgentStreamHistory"
            ? [anything, anything, new AbortController().signal]
            : Array.from({ length: Math.max(call.length, 4) }, () => anything);
      await call.apply(api, args);
    } catch {
      // A read the census's answer does not fit; only the requests it made are judged.
    }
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
  for (const [name, writes] of writers) {
    for (const { key, login, method, path } of writes) {
      const keyed = method === "POST" || method === "PATCH";
      if (UNKEYED_POSTS.has(path)) continue;
      if (!told.includes(`${method} ${path}`)) {
        problems.push(`${name}: ${method} ${path} bypassed send`);
      }
      if (login !== "alice") problems.push(`${name}: ${method} ${path} carries no Dispatch-Login`);
      if (keyed && key !== "census-key") problems.push(`${name}: ${method} ${path} carries no key`);
      if (!keyed && key !== null) problems.push(`${name}: ${method} ${path} carries a key`);
      if (!keyed && method !== "PUT" && method !== "DELETE") {
        problems.push(`${name}: ${method} ${path} is no write method`);
      }
    }
  }
  expect(problems).toEqual([]);
});

test("API client exposes the current state with a stale state-write conflict", async () => {
  const staleState = {
    dismissed: ["pinned_items:event:1"],
    last_read_seq: 0,
    pinned: false,
    seq: 2,
  };
  const stub = stubFetch(() =>
    Response.json(
      { code: "STATE_STALE", error: "user state was updated by another write", state: staleState },
      { status: 409 }
    )
  );
  const api = createApiClient(stub.fetch);

  const error = await api
    .putIssueState("CORE-1", { dismissed: ["pinned_items:event:1"], seq: 1 }, keyed("put-1"))
    .then(
      () => undefined,
      (caught) => caught
    );

  expect(error).toMatchObject({ code: "STATE_STALE", state: staleState, status: 409 });
});
