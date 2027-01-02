import { expect, jest, mock, test } from "bun:test";
import type { BroadcastRead, BroadcastSummary } from "@legion/contracts/dispatch-api-v2";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { QueryClient } from "@tanstack/react-query";
import { isText } from "../api/artifact-version";
import {
  AnswerNotKeptError,
  ApiError,
  apiErrorMessage,
  askSnoozeRequest,
  canReadAgain,
  commentBodyRequest,
  createApiClient,
  errorWorthRetry,
  type FetchImplementation,
  isArtifactDeleted,
  isCredentialFeatureOff,
  isDocumentNewerContent,
  isDocumentRemoved,
  isDocumentSchemaError,
  isPreconditionFailed,
  isReadRefusal,
  isReferencesTimeout,
  isRetryableQueryError,
  isSearchTimeout,
  isUnauthorized,
  NetworkError,
  notOfferedYetError,
  REQUEST_DEADLINE_MS,
  RequestTimeoutError,
  requestTimeoutMessage,
  UnreadableAnswerError,
  type UploadImplementation,
  type UploadProgress,
  type WriteBounds,
  type WriteRequest,
} from "../api/client";
import { QUERY_RETRY_DELAY_MS, queryRetryDelay } from "../api/query-client";
import { FIRST_BACKOFF_MS, writeUnderKey } from "../features/writes/keyed-write";
import { onFakeClock, settle } from "./fake-clock";
import { issueListAnswer } from "./issue-list-answers";

type Api = ReturnType<typeof createApiClient>;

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

function outcome(pending: Promise<unknown>): Promise<unknown> {
  return pending.then(
    (value) => value,
    (error: unknown) => error
  );
}

function keyed(key: string): { key: string } {
  return { key };
}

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

test("a write given a deadline is held to it", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const sent = outcome(
      api.createDirectPost(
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

function heldUpload(): {
  answer: (response: Response) => void;
  progress: (part?: UploadProgress) => void;
  upload: UploadImplementation;
  uploads: number;
} {
  const held = {
    answer: (_response: Response) => {},
    progress: (_part?: UploadProgress) => {},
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

const RECEIVED_PATH = "/api/v2/request-keys/upload-3/received";

async function step(ms: number): Promise<void> {
  const until = performance.now() + ms;
  await turnsUntil(`the fake clock ${ms} ms on`, () => performance.now() >= until, {
    each: () => jest.advanceTimersByTime(10),
  });
}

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
    expect(asks.length).toBeGreaterThanOrEqual(15);
    expect(stub.requests).toHaveLength(asks.length);
    for (const ask of asks) {
      expect(ask.init?.method ?? "GET").toBe("GET");
      expect(ask.init?.credentials).toBe("same-origin");
      expect(new Headers(ask.init?.headers).get("Dispatch-Web-Read")).toBe("write");
    }
  });
});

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

function notFoundProblem(refusal: { code: string; error: string; received?: number }): Response {
  return Response.json(
    { detail: refusal.error, status: 404, title: "Not Found", type: "about:blank", ...refusal },
    { headers: { "Content-Type": "application/problem+json" }, status: 404 }
  );
}

for (const [how, answer] of [
  [
    "answered 404 for no route",
    () => notFoundProblem({ code: "NO_ROUTE", error: `no route for GET ${RECEIVED_PATH}` }),
  ],
  [
    "answered 404 KEY_NOT_RECEIVING",
    () => notFoundProblem({ code: "KEY_NOT_RECEIVING", error: "not receiving" }),
  ],
  [
    "answered 404 with a growing count in the refusal",
    () =>
      notFoundProblem({
        code: "KEY_NOT_RECEIVING",
        error: "not receiving",
        received: performance.now(),
      }),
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

const KIB = 1024;
const MIB = 1024 * KIB;

async function handedOver(
  bytes: number,
  line: {
    readonly api: Api;
    readonly key: string;
    readonly kibPerSecond: number;
    readonly transport: ReturnType<typeof heldUpload>;
  }
) {
  const { api, key, kibPerSecond, transport } = line;
  const uploaded = outcome(
    api.uploadArtifact(
      { issue: "CORE-1" },
      { file: new File(["x"], "big.bin"), name: "big.bin" },
      { ...keyed(key), deadlineMs: 15_000 }
    )
  );
  transport.progress({ loaded: Math.min(MIB, bytes), total: bytes });
  for (let loaded = MIB; loaded < bytes; ) {
    await pass(4_000);
    loaded = Math.min(bytes, loaded + 4 * kibPerSecond * KIB);
    transport.progress({ loaded, total: bytes });
  }
  const from = performance.now();
  const ended = uploaded.then((result) => ({ ms: performance.now() - from, result }));
  return { ended, uploaded };
}

async function pass(ms: number): Promise<void> {
  const until = performance.now() + ms;
  await turnsUntil(`the fake clock ${ms} ms on`, () => performance.now() >= until, {
    each: () => jest.advanceTimersByTime(250),
  });
}

async function expectGivenUpAfter(
  seconds: number,
  { ended }: { readonly ended: Promise<{ readonly ms: number; readonly result: unknown }> }
): Promise<void> {
  await pass(seconds * 1_000 + 1_000);
  const given = await Promise.race([ended, settle().then(() => undefined)]);
  expect(given?.result).toBeInstanceOf(RequestTimeoutError);
  const { ms, result } = given as NonNullable<typeof given>;
  expect(ms).toBeGreaterThanOrEqual(seconds * 1_000);
  expect(ms).toBeLessThanOrEqual(seconds * 1_000 + 500);
  expect((result as RequestTimeoutError).message).toBe(
    `Dispatch did not answer within ${Math.round(seconds)} seconds`
  );
}

for (const { bytes, kibPerSecond, seconds, what } of [
  {
    bytes: 5 * MIB,
    kibPerSecond: 32,
    seconds: 64,
    what: "a file of 5 MiB at 32 KiB/s, twice the time of its last 1 MiB",
  },
  {
    bytes: 5 * MIB,
    kibPerSecond: 1_024,
    seconds: 15,
    what: "a file of 5 MiB at 1 MiB/s, the 15 s of every write",
  },
  {
    bytes: 5 * MIB,
    kibPerSecond: 8,
    seconds: 240,
    what: "a file of 5 MiB at 8 KiB/s, no more than 4 minutes",
  },
  {
    bytes: 700 * KIB,
    kibPerSecond: 32,
    seconds: 22,
    what: "a file of 700 KiB, which shows no speed, twice its time at 64 KiB/s",
  },
]) {
  test(`once the browser has handed it over and no question is answered, an upload waits: ${what}`, async () => {
    await onFakeClock(async () => {
      const transport = heldUpload();
      const api = createApiClient(heldFetch().fetch, transport.upload);
      const line = { api, kibPerSecond, transport };

      await expectGivenUpAfter(seconds, await handedOver(bytes, { ...line, key: "slow-1" }));

      const landed = await handedOver(bytes, { ...line, key: "slow-2" });
      await pass(seconds * 1_000 - 1_000);
      transport.answer(Response.json({ artifact: { id: "a" } }, { status: 201 }));
      expect(await landed.uploaded).toMatchObject({ artifact: { id: "a" } });
    });
  });
}

test("each repeat of an upload under one key waits twice as long for the last part, until the key has its answer", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    const api = createApiClient(heldFetch().fetch, transport.upload);
    const again = (key = "slow-1") =>
      handedOver(700 * KIB, { api, key, kibPerSecond: 32, transport });

    await expectGivenUpAfter(22, await again());
    await expectGivenUpAfter(44, await again());
    for (const { code, status } of [
      { code: "KEY_IN_FLIGHT", status: 409 },
      { code: "UNAUTHORIZED", status: 401 },
    ]) {
      const running = await again();
      transport.answer(Response.json({ code, error: "not yet" }, { status }));
      expect(await running.uploaded).toMatchObject({ code, status });
    }
    await expectGivenUpAfter(88, await again());
    await expectGivenUpAfter(22, await again("slow-2"));
    await expectGivenUpAfter(176, await again());
    await expectGivenUpAfter(240, await again());

    const landed = await again();
    transport.answer(Response.json({ artifact: { id: "a" } }, { status: 201 }));
    expect(await landed.uploaded).toMatchObject({ artifact: { id: "a" } });
    await expectGivenUpAfter(22, await again());
  });
});

function questionsAnswered(answer: () => Response) {
  const questions = {
    fetch: ((_path, init) => {
      const { promise, reject, resolve } = Promise.withResolvers<Response>();
      const now = performance.now();
      const waits = Math.max(0, questions.from - now);
      if (Number.isFinite(waits) && now <= questions.until) {
        setTimeout(() => resolve(answer()), waits);
      }
      init?.signal?.addEventListener("abort", () => reject(init.signal?.reason), { once: true });
      return promise;
    }) as FetchImplementation,
    from: Number.POSITIVE_INFINITY,
    until: Number.POSITIVE_INFINITY,
  };
  return questions;
}

const standsStill = () => Response.json({ length: 5 * MIB, received: MIB });
const notReceiving = () =>
  Response.json({ code: "KEY_NOT_RECEIVING", error: "not receiving" }, { status: 404 });
const stored = () => Response.json({ artifact: { id: "a" } }, { status: 201 });

for (const [how, answer] of [
  ["a count that stands still", standsStill],
  ["a refusal", notReceiving],
] as const) {
  test(`once the browser has handed it over, an upload has 15 s from the first question answered with ${how}`, async () => {
    await onFakeClock(async () => {
      const transport = heldUpload();
      const api = createApiClient(stubFetch(answer).fetch, transport.upload);

      await expectGivenUpAfter(
        18.75,
        await handedOver(700 * KIB, { api, key: "slow-1", kibPerSecond: 32, transport })
      );
    });
  });
}

for (const { answeredAt, bytes, kibPerSecond, landsAt, what } of [
  {
    answeredAt: 21_000,
    bytes: 700 * KIB,
    kibPerSecond: 32,
    landsAt: 23_000,
    what: "1 s before the end of a wait of 22 s, 2 s before its own answer",
  },
  {
    answeredAt: 14_900,
    bytes: 5 * MIB,
    kibPerSecond: 1_024,
    landsAt: 15_200,
    what: "0.1 s before the end of a wait of 15 s, 0.3 s before its own answer",
  },
  {
    answeredAt: 29_500,
    bytes: 5 * MIB,
    kibPerSecond: 32,
    landsAt: 44_000,
    what: "in the middle of a wait of 64 s, 14.5 s before its own answer",
  },
]) {
  test(`an upload lands whose first question is answered ${what}`, async () => {
    await onFakeClock(async () => {
      const transport = heldUpload();
      const questions = questionsAnswered(notReceiving);
      const api = createApiClient(questions.fetch, transport.upload);
      const upload = await handedOver(bytes, { api, key: "slow-1", kibPerSecond, transport });
      questions.from = performance.now() + answeredAt;

      await step(landsAt);
      transport.answer(stored());

      expect(await upload.uploaded).toMatchObject({ artifact: { id: "a" } });
    });
  });
}

test("an upload whose count still grows more than 15 s after the first answered question lands", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    let received = 0;
    const api = createApiClient(
      stubFetch(() => {
        received += 64 * KIB;
        return Response.json({ length: 700 * KIB, received });
      }).fetch,
      transport.upload
    );
    const upload = await handedOver(700 * KIB, {
      api,
      key: "slow-1",
      kibPerSecond: 32,
      transport,
    });

    await pass(40_000);
    transport.answer(stored());

    expect(await upload.uploaded).toMatchObject({ artifact: { id: "a" } });
  });
});

test("an upload given up after an answered question waits twice as long for the last part at its next try", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    const questions = questionsAnswered(notReceiving);
    const api = createApiClient(questions.fetch, transport.upload);
    const line = { api, key: "slow-1", kibPerSecond: 32, transport };

    const first = await handedOver(700 * KIB, line);
    questions.from = performance.now() + 21_000;
    await expectGivenUpAfter(36, first);

    questions.from = Number.POSITIVE_INFINITY;
    await expectGivenUpAfter(44, await handedOver(700 * KIB, line));
  });
});

test("a second event of the whole file leaves an upload its 15 s after the first answered question", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    const questions = questionsAnswered(notReceiving);
    const api = createApiClient(questions.fetch, transport.upload);
    const upload = await handedOver(700 * KIB, {
      api,
      key: "slow-1",
      kibPerSecond: 32,
      transport,
    });
    questions.from = performance.now() + 21_000;
    await pass(22_000);
    questions.from = Number.POSITIVE_INFINITY;

    transport.progress({ loaded: 700 * KIB, total: 700 * KIB });
    await pass(16_000);

    const given = await Promise.race([upload.ended, settle().then(() => undefined)]);
    expect(given?.result).toBeInstanceOf(RequestTimeoutError);
    expect(given?.ms).toBeGreaterThanOrEqual(36_000);
    expect(given?.ms).toBeLessThanOrEqual(36_500);
  });
});

test("a second event of the whole file leaves an upload its wait while no question is answered", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    const api = createApiClient(heldFetch().fetch, transport.upload);
    const upload = await handedOver(700 * KIB, {
      api,
      key: "slow-1",
      kibPerSecond: 32,
      transport,
    });
    await pass(10_000);
    transport.progress({ loaded: 700 * KIB, total: 700 * KIB });
    await pass(13_000);

    const given = await Promise.race([upload.ended, settle().then(() => undefined)]);
    expect(given?.result).toMatchObject({ message: "Dispatch did not answer within 22 seconds" });
    expect(given?.ms).toBeLessThanOrEqual(22_500);
  });
});

test("an upload hears Dispatch as soon as its line is free, at each moment of its wait", async () => {
  for (const freeAt of [8_000, 12_000, 16_000, 19_500, 21_000]) {
    await onFakeClock(async () => {
      const transport = heldUpload();
      const questions = questionsAnswered(notReceiving);
      const api = createApiClient(questions.fetch, transport.upload);
      const uploaded = outcome(
        api.uploadArtifact(
          { issue: "CORE-1" },
          { file: new File(["x"], "big.bin"), name: "big.bin" },
          { ...keyed("slow-1"), deadlineMs: 15_000 }
        )
      );
      await pass(500);
      transport.progress({ loaded: 700 * KIB, total: 700 * KIB });
      questions.from = performance.now() + freeAt;
      questions.until = questions.from + 250;
      await pass(freeAt + 14_000);
      transport.answer(stored());

      expect(await uploaded, `free after ${freeAt} ms`).toMatchObject({ artifact: { id: "a" } });
    });
  }
});

test("an upload whose count still grows lands though its first question is never answered", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    const held = heldFetch();
    let asked = 0;
    const api = createApiClient((input, init) => {
      asked += 1;
      if (asked === 1) return held.fetch(input, init);
      return Promise.resolve(Response.json({ length: 700 * KIB, received: asked * 50 * KIB }));
    }, transport.upload);
    const upload = await handedOver(700 * KIB, { api, key: "slow-1", kibPerSecond: 32, transport });

    await pass(40_000);
    transport.answer(stored());

    expect(await upload.uploaded).toMatchObject({ artifact: { id: "a" } });
  });
});

test("the question under way ends with its upload", async () => {
  await onFakeClock(async () => {
    const transport = heldUpload();
    const questions: (AbortSignal | null | undefined)[] = [];
    const api = createApiClient((_input, init) => {
      questions.push(init?.signal);
      return new Promise<Response>(() => undefined);
    }, transport.upload);
    const upload = await handedOver(700 * KIB, { api, key: "slow-1", kibPerSecond: 32, transport });
    await pass(4_000);
    expect(questions.map((signal) => signal?.aborted)).toEqual([false]);

    transport.answer(stored());
    await upload.uploaded;

    expect(questions.map((signal) => signal?.aborted)).toEqual([true]);
  });
});

for (const [how, answer] of [
  [
    "a refused connection",
    () => {
      throw new TypeError("Failed to fetch");
    },
  ],
  ["a 503", () => Response.json({ code: "UNAVAILABLE", error: "down" }, { status: 503 })],
] as const) {
  test(`an upload whose question ends at once with ${how} asks again only after 3.75 s`, async () => {
    await onFakeClock(async () => {
      const transport = heldUpload();
      const askedAt: number[] = [];
      const api = createApiClient(
        stubFetch(() => {
          askedAt.push(performance.now());
          return answer();
        }).fetch,
        transport.upload
      );
      const from = performance.now();
      const upload = await handedOver(700 * KIB, {
        api,
        key: "slow-1",
        kibPerSecond: 32,
        transport,
      });
      await pass(15_000);

      expect(askedAt.map((at) => at - from)).toEqual([3_750, 7_500, 11_250, 15_000]);
      await pass(10_000);
      expect(await upload.uploaded).toBeInstanceOf(RequestTimeoutError);
    });
  });
}

test("a deadline below a second keeps its fraction in the words of the page", () => {
  expect(requestTimeoutMessage(400)).toBe("Dispatch did not answer within 0.4 seconds");
});

test("a 4xx refuses a read, but for the 408 and the 429 of a slow or busy server", () => {
  const refuses = (status: number) => isReadRefusal(new ApiError(status, { error: "no" }));
  expect([400, 403, 404, 408, 409, 429, 500, 503].filter(refuses)).toEqual([400, 403, 404, 409]);
  expect(isReadRefusal(new NetworkError("/", new Error("lost")))).toBe(false);
});

test("a second try can help after a lost answer, a busy server, a sign-in that ended and a release in progress", () => {
  const helps = (status: number) => canReadAgain(new ApiError(status, { error: "no" }));
  expect([400, 401, 403, 404, 408, 409, 422, 429, 500, 503].filter(helps)).toEqual([
    401, 408, 429, 500, 503,
  ]);
  expect(canReadAgain(new NetworkError("/", new Error("lost")))).toBe(true);
  expect(canReadAgain(notOfferedYetError())).toBe(true);
  const noAnswer = new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER", error: "no answer" });
  expect(canReadAgain(noAnswer)).toBe(true);
});

test("of several failed reads, one that a second try can help decides", () => {
  const missing = new ApiError(404, { error: "no" });
  const forbidden = new ApiError(403, { error: "no" });
  const busy = new ApiError(503, { error: "no" });
  expect(errorWorthRetry([missing, busy])).toBe(busy);
  expect(errorWorthRetry([missing, forbidden])).toBe(missing);
  const rolling = notOfferedYetError();
  expect(errorWorthRetry([missing, rolling])).toBe(rolling);
  expect(errorWorthRetry([])).toBeUndefined();
});

test("a read whose body breaks off, or is a page and not JSON, is no refusal", async () => {
  const breaking = () =>
    new Response(
      new ReadableStream({
        pull: (body) => body.error(new TypeError("network lost")),
      }),
      { headers: { "Content-Type": "application/json" }, status: 200 }
    );
  const page = () =>
    new Response("<html>proxy</html>", { headers: { "Content-Type": "text/html" }, status: 200 });
  for (const answer of [breaking, page]) {
    const error = await outcome(createApiClient(async () => answer()).getIssue("CORE-1"));
    expect(error).toHaveProperty("message");
    expect(isReadRefusal(error)).toBe(false);
  }
});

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

test("a 2xx whose body read fails is a NetworkError, retried under its key", async () => {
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

for (const [write, method, path, body, missing, send] of [
  [
    "a revoke of a machine login",
    "DELETE",
    "/api/v2/machine-logins/one",
    undefined,
    "MACHINE_LOGIN_NOT_FOUND",
    (api, bounds) => api.revokeMachineLogin("one", bounds),
  ],
  [
    "a revoke of a sign-in",
    "DELETE",
    "/api/v2/me/signins/one",
    undefined,
    "SIGNIN_NOT_FOUND",
    (api, bounds) => api.revokeSignIn("one", bounds),
  ],
  [
    "a revoke of a grant",
    "DELETE",
    "/api/v2/credential-grants/one",
    undefined,
    "CREDENTIAL_GRANT_NOT_FOUND",
    (api, bounds) => api.revokeCredentialGrant("one", bounds),
  ],
  [
    "a denial of a machine login",
    "PUT",
    "/api/v2/credential-requests/one/state",
    { code: "ABCD-1234", state: "denied" },
    "CREDENTIAL_REQUEST_NOT_FOUND",
    (api, bounds) => api.denyCredentialRecord("one", { code: "ABCD-1234" }, bounds),
  ],
  [
    "a dismissal of an expired request",
    "PUT",
    "/api/v2/credential-requests/one/state",
    { state: "dismissed" },
    "CREDENTIAL_REQUEST_NOT_FOUND",
    (api, bounds) => api.dismissCredentialRequest("one", bounds),
  ],
  [
    "a lookup of a machine login's code",
    "POST",
    "/api/v2/machine-login-lookups",
    { code: "ABCD-1234" },
    "NO_SUCH_CODE",
    (api, bounds) => api.lookupMachineCredential("ABCD-1234", bounds),
  ],
] satisfies [
  string,
  string,
  string,
  object | undefined,
  string,
  (api: Api, bounds: WriteBounds) => Promise<unknown>,
][]) {
  test(`${write} whose first send got no answer goes again as it was, under the same key`, async () => {
    await onFakeClock(async () => {
      const stub = stubFetch(() => {
        if (stub.requests.length === 1) throw new TypeError("Failed to fetch");
        return Response.json({ state: "answered" });
      });
      const api = createApiClient(stub.fetch);

      const ended = outcome(
        writeUnderKey<unknown>((bounds) => send(api, bounds), "press-1", { carried: null })
      );
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await ended;

      const sent = {
        body,
        key: "press-1",
        method,
        path,
      };
      expect(
        stub.requests.map(({ init, path: address }) => ({
          body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
          key: new Headers(init?.headers).get("Idempotency-Key"),
          method: init?.method,
          path: address,
        }))
      ).toEqual([sent, sent]);
    });
  });

  test(`${write} whose first send got no answer is not done when the next answers 404`, async () => {
    await onFakeClock(async () => {
      const stub = stubFetch(() => {
        if (stub.requests.length === 1) throw new TypeError("Failed to fetch");
        return Response.json({ code: missing, error: "no such row" }, { status: 404 });
      });
      const api = createApiClient(stub.fetch);

      const ended = outcome(
        writeUnderKey<unknown>((bounds) => send(api, bounds), "press-1", { carried: null })
      );
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);

      expect(await ended).toMatchObject({ code: missing, status: 404 });
      expect(
        stub.requests.map(({ init, path }) => [
          init?.method,
          path,
          new Headers(init?.headers).get("Idempotency-Key"),
        ])
      ).toEqual([
        [method, path, "press-1"],
        [method, path, "press-1"],
      ]);
    });
  });
}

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

test("a stream read carries every read's headers and its last id, and no deadline cuts a quiet one", async () => {
  await onFakeClock(async () => {
    const stub = streamedFetch({ headers: { "Content-Type": "text/event-stream" } });
    const caller = new AbortController();
    const response = await createApiClient(stub.fetch).readStream(
      "/api/v1/asks/a/rewrite/stream",
      caller.signal,
      "7"
    );
    const sent = stub.requests[0];
    expect(sent?.path).toBe("/api/v1/asks/a/rewrite/stream");
    expect(sent?.init?.credentials).toBe("same-origin");
    expect(sent?.init?.cache).toBe("no-store");
    const headers = new Headers(sent?.init?.headers);
    expect(headers.get("Dispatch-Trees")).toBe("1");
    expect(headers.get("Accept")).toBe("text/event-stream");
    expect(headers.get("Last-Event-ID")).toBe("7");

    const reader = (response.body as ReadableStream<Uint8Array>).getReader();
    const reading = outcome(reader.read());
    await settle();
    jest.advanceTimersByTime(3 * REQUEST_DEADLINE_MS);
    expect(stub.signal?.aborted).toBe(false);
    caller.abort();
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

for (const [name, read, answered] of [
  [
    "text",
    (api: ReturnType<typeof createApiClient>) => api.getArtifactVersion("artifact-1", 2),
    { markdown: "", number: 2 },
  ],
  [
    "download",
    async (api: ReturnType<typeof createApiClient>) => {
      const { blob, ...file } = await api.getArtifactVersionBytes("artifact-1", 2);
      return { ...file, text: await blob.text() };
    },
    {
      mime: "application/json",
      text: '{"markdown":"","selected_version":{"number":2}}',
      version: 2,
    },
  ],
] as const) {
  test(`a version's ${name} stream keeps its null deadline while waiting for bytes`, async () => {
    await onFakeClock(async () => {
      const stub = streamedFetch({
        headers: {
          "Content-Type": "application/json",
          ...(name === "download"
            ? { "Content-Disposition": 'attachment; filename="version.json"' }
            : {}),
        },
      });
      const reading = read(createApiClient(stub.fetch));
      await settle();
      jest.advanceTimersByTime(10 * 60_000);
      expect(stub.signal).toBeUndefined();
      const text = '{"markdown":"","selected_version":{"number":2}}';
      stub.give(text.slice(0, 12));
      await settle();
      jest.advanceTimersByTime(10 * 60_000);
      stub.give(text.slice(12));
      stub.close();
      expect<object>(await reading).toEqual(answered);
    });
  });
}

test("a version download carries no deadline, and a file saved as JSON stays its bytes", async () => {
  const storedFile = '{"markdown":"","number":1,"version":{"number":1},"blocks":[]}';
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);

    const download = api.getArtifactVersionBytes("artifact-1", 1);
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
    expect(file).toMatchObject({ mime: "application/json", version: 1 });
    expect(await file.blob.text()).toBe(storedFile);
  });

  const answering = (answer: object) =>
    createApiClient(stubFetch(() => Response.json(answer)).fetch).getArtifactVersion(
      "artifact-1",
      2
    );
  const record = { number: 2, summary: "The first cut" };
  const empty = await answering({ latest_version: 3, markdown: "", selected_version: record });
  expect(isText(empty)).toBe(true);
  expect<object>(empty).toEqual({ ...record, markdown: "" });
  const file = await answering({ latest_version: 3, selected_version: record });
  expect(isText(file)).toBe(false);
  expect<object>(file).toEqual(record);
  await expect(answering({ latest_version: 3, markdown: "" })).rejects.toThrow(
    "the document answered no selected version"
  );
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

test("API client's default fetch starts the request after its caller's synchronous work", async () => {
  const originalFetch = globalThis.fetch;
  let started = false;

  globalThis.fetch = (() => {
    started = true;
    return Promise.resolve(Response.json({ login: "alice" }));
  }) as unknown as typeof fetch;

  try {
    const { fetchImpl } = createApiClient() as unknown as {
      fetchImpl: (path: string, init?: RequestInit) => Promise<Response>;
    };
    const answer = fetchImpl("/api/v1/whoami");
    expect(started).toBe(false);
    await answer;
    expect(started).toBe(true);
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
    key: "write-1",
  });
  expect(stub.requests[1]?.body).toBeUndefined();
  expect(stub.requests[1]?.init?.headers).not.toHaveProperty("Content-Type");
});

test("API client puts a Rewrite with its instructions, and a Rewrite without them with no body", async () => {
  const stub = stubFetch();
  const api = createApiClient(stub.fetch);

  await api.rewriteAsk("ask-1", keyed("write-1"), "Make it shorter.");
  await api.rewriteAsk("ask-1", keyed("write-2"));

  expect(stub.requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["PUT", "/api/v2/asks/ask-1/rewrite"],
    ["PUT", "/api/v2/asks/ask-1/rewrite"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({
    instructions: "Make it shorter.",
  });
  expect(stub.requests[1]?.body).toBeUndefined();
  expect(stub.requests[1]?.init?.headers).not.toHaveProperty("Content-Type");
});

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

test("API client patches a project's default repository and default assignee under the write's key", async () => {
  const stub = stubFetch(() => Response.json({ key: "CORE" }));
  const settingsApi = createApiClient(stub.fetch);

  await settingsApi.patchProject("CORE", { default_repository: "owner/repo" }, keyed("patch-1"));
  await settingsApi.patchProject("CORE", { default_repository: null }, keyed("patch-2"));
  await settingsApi.patchProject(
    "CORE",
    { default_assignee: "alice@example.com" },
    keyed("patch-3")
  );

  expect(
    stub.requests.map(({ body, init, path }) => ({
      body: JSON.parse(body as string),
      key: new Headers(init?.headers).get("Idempotency-Key"),
      method: init?.method,
      path,
    }))
  ).toEqual([
    {
      body: { default_repository: "owner/repo" },
      key: "patch-1",
      method: "PATCH",
      path: "/api/v2/projects/CORE",
    },
    {
      body: { default_repository: null },
      key: "patch-2",
      method: "PATCH",
      path: "/api/v2/projects/CORE",
    },
    {
      body: { default_assignee: "alice@example.com" },
      key: "patch-3",
      method: "PATCH",
      path: "/api/v2/projects/CORE",
    },
  ]);
});

test("a sign-out reports its request before it goes out, so that a lost one counts as sent", async () => {
  const stub = stubFetch(() => Response.json({ ok: true }));
  const sent = mock((_request: WriteRequest) => expect(stub.requests).toEqual([]));

  await createApiClient(stub.fetch).logout({ sent });

  expect(sent.mock.calls).toEqual([[{ method: "POST", path: "/auth/logout" }]]);
  expect(stub.requests).toHaveLength(1);
});

test("API client sends architecture source requests to their routes", async () => {
  const stub = stubFetch(() =>
    Response.json({ project: "CORE", repo: "legion/arch", branch: "main" })
  );
  const settingsApi = createApiClient(stub.fetch);

  await settingsApi.listProjectArchitectureSources("CORE");
  await settingsApi.putArchitectureSource(
    "CORE",
    "legion/arch",
    { branch: "main" },
    keyed("write-1")
  );
  await settingsApi.syncArchitectureSource("CORE", "legion/arch", keyed("write-2"));
  await settingsApi.deleteArchitectureSource("CORE", "acme/infra", keyed("write-3"));
  await settingsApi.syncArchitectureSource("CORE", "owner/x.git", keyed("write-4"));
  await settingsApi.deleteArchitectureSource("CORE", "owner/x.git", keyed("write-5"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v1/projects/CORE/architecture-sources"],
    ["PUT", "/api/v2/projects/CORE/architecture-sources/legion/arch"],
    ["POST", "/api/v2/projects/CORE/architecture-syncs"],
    ["DELETE", "/api/v2/projects/CORE/architecture-sources/acme/infra"],
    ["POST", "/api/v2/projects/CORE/architecture-syncs"],
    ["DELETE", "/api/v2/projects/CORE/architecture-sources/owner/x.git.git"],
  ]);
  expect([1, 2, 4].map((request) => JSON.parse(stub.requests[request]?.body as string))).toEqual([
    { branch: "main" },
    { repos: ["legion/arch"] },
    { repos: ["owner/x.git.git"] },
  ]);
});

test("API client reads the default assignee of every project, page by page", async () => {
  const projects = Array.from({ length: 201 }, (_, index) => ({
    default_assignee: `person-${index}@example.com`,
    key: `P${index}`,
  }));
  const stub = stubFetch(({ path }) => {
    const query = new URL(path, "http://dispatch.test").searchParams;
    const offset = Number(query.get("offset"));
    const limit = Number(query.get("limit"));
    return Response.json({
      items: projects.slice(offset, offset + limit),
      limit,
      offset,
      total: projects.length,
    });
  });

  expect(await createApiClient(stub.fetch).listProjectDefaultAssignees()).toEqual(
    projects.map((row) => ({ assignee: row.default_assignee, project: row.key }))
  );
  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects?include=default_assignee&limit=200&offset=0"],
    ["GET", "/api/v2/projects?include=default_assignee&limit=200&offset=199"],
  ]);
});

test("API client reads every agent token of the reader, page by page", async () => {
  const tokens = Array.from({ length: 201 }, (_, index) => ({ id: `token-${index}` }));
  const stub = stubFetch(({ path }) => {
    const query = new URL(path, "http://dispatch.test").searchParams;
    const offset = Number(query.get("offset"));
    const limit = Number(query.get("limit"));
    return Response.json({
      items: tokens.slice(offset, offset + limit),
      limit,
      offset,
      total: tokens.length,
    });
  });

  const listed = await createApiClient(stub.fetch).listAgentTokens();
  expect(listed.map(({ id }) => id)).toEqual(tokens.map(({ id }) => id));
  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/me/agent-tokens?limit=200&offset=0"],
    ["GET", "/api/v2/me/agent-tokens?limit=200&offset=199"],
  ]);
});

test("API client reads every live grant of the reader, page by page", async () => {
  const grants = Array.from({ length: 201 }, (_, index) => ({ grant_id: `grant-${index}` }));
  const stub = stubFetch(({ path }) => {
    const query = new URL(path, "http://dispatch.test").searchParams;
    const offset = Number(query.get("offset"));
    const limit = Number(query.get("limit"));
    return Response.json({
      items: grants.slice(offset, offset + limit),
      limit,
      offset,
      total: grants.length,
    });
  });

  const listed = await createApiClient(stub.fetch).getCredentialGrants();
  expect(listed.map(({ grant_id }) => grant_id)).toEqual(grants.map(({ grant_id }) => grant_id));
  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/credential-grants?limit=200&offset=0"],
    ["GET", "/api/v2/credential-grants?limit=200&offset=199"],
  ]);
});

const SUBSCRIBER_READS: [string, (api: Api) => ReturnType<Api["getIssueSubscribers"]>, string][] = [
  ["an issue", (api) => api.getIssueSubscribers("CORE-1"), "/api/v2/issues/CORE-1/subscribers"],
  [
    "a document",
    (api) => api.getArtifactSubscribers("artifact-1"),
    "/api/v2/artifacts/artifact-1/subscribers",
  ],
];

function followers(count: number) {
  return Array.from({ length: count }, (_, index) => ({
    last_seen: 1_000 + index,
    session_id: `session-${String(index).padStart(3, "0")}`,
  }));
}

test.each(SUBSCRIBER_READS)(
  "API client lists each follower of %s once, newest first, while a heartbeat moves one between two pages",
  async (_owner, read, path) => {
    const sessions = followers(201);
    const stub = stubFetch((request) => {
      const query = new URL(request.path, "http://dispatch.test").searchParams;
      const offset = Number(query.get("offset"));
      const limit = Number(query.get("limit"));
      const listed = [...sessions].sort((left, right) =>
        query.get("sort") === "session_id"
          ? left.session_id.localeCompare(right.session_id)
          : right.last_seen - left.last_seen
      );
      const answer = { items: listed.slice(offset, offset + limit), limit, offset };
      sessions[0] = { ...sessions[0], last_seen: 9_000 } as (typeof sessions)[number];
      return Response.json({ ...answer, total: sessions.length });
    });

    const { rows } = await read(createApiClient(stub.fetch));

    expect(rows.map(({ session_id }) => session_id)).toEqual(
      followers(201)
        .map(({ session_id }) => session_id)
        .reverse()
    );
    expect(stub.requests.map((request) => request.path)).toEqual([
      `${path}?limit=200&offset=0&sort=session_id`,
      `${path}?limit=200&offset=199&sort=session_id`,
    ]);
  }
);

test.each(SUBSCRIBER_READS)(
  "API client answers no followers of %s when the second page is an error",
  async (_owner, read) => {
    const stub = stubFetch(({ path }) => {
      const offset = Number(new URL(path, "http://dispatch.test").searchParams.get("offset"));
      if (offset > 0) {
        return Response.json({ code: "ENVOY_UNAVAILABLE", error: "no listener" }, { status: 503 });
      }
      return Response.json({ items: followers(200), limit: 200, offset, total: 201 });
    });

    await expect(read(createApiClient(stub.fetch))).rejects.toMatchObject({
      code: "ENVOY_UNAVAILABLE",
      status: 503,
    });
  }
);

test("API client reads what the secrets broker serves from its v2 settings", async () => {
  const broker = { dispatch_sign_in: true, machine_code_page: false };
  const stub = stubFetch(() => Response.json(broker));

  expect(await createApiClient(stub.fetch).getCredentialCapabilities()).toEqual(broker);
  expect(stub.requests.map(({ path }) => path)).toEqual(["/api/v2/settings/credential-broker"]);
});

test("API client mints an agent token and sets its scopes on v2 under the write's key", async () => {
  const stub = stubFetch(() => Response.json({ id: "token-1", token: "dsp_shown-once" }));
  const api = createApiClient(stub.fetch);

  const minted = await api.createAgentToken(
    { name: "planner", projects: ["CORE"], scopes: ["person"] },
    keyed("mint-1")
  );
  await api.setAgentTokenScopes("token-1", ["person", "approve"], keyed("scopes-1"));

  expect(minted.token).toBe("dsp_shown-once");
  expect(
    stub.requests.map(({ body, init, path }) => ({
      body: JSON.parse(body as string),
      key: new Headers(init?.headers).get("Idempotency-Key"),
      method: init?.method,
      path,
    }))
  ).toEqual([
    {
      body: { name: "planner", projects: ["CORE"], scopes: ["person"] },
      key: "mint-1",
      method: "POST",
      path: "/api/v2/me/agent-tokens",
    },
    {
      body: { scopes: ["person", "approve"] },
      key: "scopes-1",
      method: "PATCH",
      path: "/api/v2/me/agent-tokens/token-1",
    },
  ]);
});

test("API client reads every person who can sign in, page by page", async () => {
  const people = Array.from({ length: 201 }, (_, index) => ({
    login: `person-${index}@example.com`,
  }));
  const stub = stubFetch(({ path }) => {
    const query = new URL(path, "http://dispatch.test").searchParams;
    const offset = Number(query.get("offset"));
    const limit = Number(query.get("limit"));
    return Response.json({
      items: people.slice(offset, offset + limit),
      limit,
      offset,
      total: people.length,
    });
  });

  expect(await createApiClient(stub.fetch).listUsers()).toEqual(people);
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/users?limit=200&offset=0",
    "/api/v2/users?limit=200&offset=199",
  ]);
});

test("API client reads a project's architecture and a person's nodes from their routes", async () => {
  const stub = stubFetch();
  const client = createApiClient(stub.fetch);

  await client.getArchitecture("CORE");
  await client.listPersonNodes("a&b@example.com", { limit: 50, offset: 100 });

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects/CORE/architecture"],
    ["GET", "/api/v2/nodes?person=a%26b%40example.com&limit=50&offset=100"],
  ]);
});

function headersBesideThePages(init: RequestInit | undefined): [string, string][] {
  return [...((init?.headers ?? []) as [string, string][])].filter(
    ([name]) => !/^Dispatch-Web-(?:Browser|Tab|Read)$/.test(name)
  );
}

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
  expect(headersBesideThePages(stub.requests[0]?.init)).toEqual([
    ["Idempotency-Key", "upload-1"],
    ["Content-Type", "application/json"],
    ["Dispatch-Trees", "1"],
    ["Dispatch-Web-Capabilities", "document-delete,send-at-commit,unsubscribe-request"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({
    content: "# Draft",
    name: "spec.md",
    summary: "Initial",
  });
});

test("API client reads the text routes under Dispatch-Asks and no other route", async () => {
  const text = { markdown: "", token: "t", version: 1 };
  const stub = stubFetch(({ path }) => {
    const slug = new URLSearchParams(path.split("?")[1]).get("slug");
    return Response.json(
      slug === null ? text : { items: [{ id: `id-of-${slug}`, kind: "doc", slug }] }
    );
  });
  const api = createApiClient(stub.fetch);

  await api.getArtifactText("artifact-1");
  await api.ownerArtifactText({ issue: "CORE-1" }, "spec");
  await api.ownerArtifactText({ project: "CORE" }, "guide-md");
  await api.getArtifact("artifact-1");

  const capabilities: [string, string] = [
    "Dispatch-Web-Capabilities",
    "document-delete,send-at-commit,unsubscribe-request",
  ];
  const readsNoAsks: [string, string][] = [["Dispatch-Trees", "1"], capabilities];
  const readsAsks: [string, string][] = [["Dispatch-Asks", "1"], ...readsNoAsks];
  expect(stub.requests.map(({ init, path }) => [path, headersBesideThePages(init)])).toEqual([
    ["/api/v1/artifacts/artifact-1/text", readsAsks],
    ["/api/v2/issues/CORE-1/artifacts?include_deleted=true&slug=spec", readsNoAsks],
    ["/api/v2/artifacts/id-of-spec?include=text", readsAsks],
    ["/api/v2/projects/CORE/artifacts?issue=none&include_deleted=true&slug=guide-md", readsNoAsks],
    ["/api/v2/artifacts/id-of-guide-md?include=text", readsAsks],
    ["/api/v2/artifacts/artifact-1", readsNoAsks],
  ]);
});

const namedRow = (slug: string, name: string, more: object = {}) => ({
  delete_count: 2,
  id: `id-of-${slug}`,
  kind: "doc",
  markdown: `# ${slug}`,
  name,
  slug,
  token: `sha256:${slug}`,
  unsettled: false,
  version: 3,
  ...more,
});

function answerNamed(rows: readonly ReturnType<typeof namedRow>[]) {
  return stubFetch(({ path }) => {
    const { pathname } = new URL(path, "http://dispatch.test");
    return Response.json(
      pathname.startsWith("/api/v2/artifacts/")
        ? rows.find(({ id }) => pathname.endsWith(`/${id}`))
        : { items: rows, limit: 50, offset: 0, total: rows.length }
    );
  });
}

test("a document named by its owner is the one at that slug, or else the only one of that file name", async () => {
  const rows = [namedRow("old-notes", "notes-md"), namedRow("notes-md", "renamed.md")];
  const api = createApiClient(answerNamed(rows).fetch);

  expect(await api.ownerArtifactText({ issue: "CORE-1" }, "notes-md")).toMatchObject({
    delete_count: 2,
    markdown: "# notes-md",
    token: "sha256:notes-md",
    version: 3,
  });

  rows.pop();
  expect(await api.ownerArtifactText({ issue: "CORE-1" }, "notes-md")).toMatchObject({
    token: "sha256:old-notes",
  });
});

test("a named document's text is read past another one the name can mean that is outside the schema", async () => {
  const block = { id: "intro", references: { asks: 0, comments: 0 }, token: "sha256:intro" };
  const named = namedRow("notes-md", "renamed.md", { blocks: [block] });
  const rows = [namedRow("old-notes", "notes-md"), named];
  const stub = stubFetch(({ path }) => {
    if (path.startsWith(`/api/v2/artifacts/${named.id}?`)) return Response.json(named);
    return path.includes("include=")
      ? Response.json({ code: "DOC_SCHEMA", error: "outside the Proof schema" }, { status: 409 })
      : Response.json({ items: rows, limit: 50, offset: 0, total: rows.length });
  });
  const api = createApiClient(stub.fetch);

  const text = { markdown: "# notes-md", token: "sha256:notes-md" };
  expect(await api.ownerArtifactText({ issue: "CORE-1" }, "notes-md")).toMatchObject(text);
  expect(await api.getIssueArtifactTextWithBlocks("CORE-1", "notes-md")).toMatchObject({
    ...text,
    blocks: [block],
  });
});

test("a picture at the slug has no text: it is refused as no document, and nothing more is read", async () => {
  const stub = answerNamed([namedRow("shot-png", "shot.png", { kind: "image" })]);

  await expect(
    createApiClient(stub.fetch).ownerArtifactText({ issue: "CORE-1" }, "shot-png")
  ).rejects.toMatchObject({ code: "NOT_DOCUMENT", status: 400 });
  expect(stub.requests).toHaveLength(1);
});

test.each([
  [
    "no document",
    [],
    {
      code: "ARTIFACT_NOT_FOUND",
      message: "No document notes.md on CORE-1.",
      status: 404,
    },
  ],
  [
    "two documents of one file name",
    [namedRow("notes-md", "notes.md"), namedRow("notes-md-2", "notes.md")],
    {
      code: "ARTIFACT_REFERENCE_AMBIGUOUS",
      message:
        '"notes.md" names 2 documents on CORE-1; use a slug: notes-md (notes.md), notes-md-2 (notes.md)',
      status: 400,
    },
  ],
  [
    "a deleted document",
    [namedRow("notes.md", "Notes", { deleted_at: "2026-12-01T00:00:00Z", markdown: undefined })],
    {
      code: "ARTIFACT_DELETED",
      message: "Notes was deleted.",
      status: 410,
    },
  ],
])("a name that gives %s is refused, and nothing more is read", async (_given, rows, refusal) => {
  const stub = answerNamed(rows);
  const api = createApiClient(stub.fetch);

  await expect(api.ownerArtifactText({ issue: "CORE-1" }, "notes.md")).rejects.toMatchObject(
    refusal
  );
  await expect(api.getIssueArtifact("CORE-1", "notes.md")).rejects.toMatchObject(refusal);
  expect(stub.requests).toHaveLength(2);
});

test("a project's document is the row at its name among the documents that no issue holds", async () => {
  const stub = stubFetch(({ path }) =>
    Response.json({
      items: path.includes("slug=design-notes") ? [namedRow("design-notes", "Design notes")] : [],
      limit: 50,
      offset: 0,
      total: 1,
    })
  );
  const api = createApiClient(stub.fetch);

  expect(await api.getProjectArtifact("CORE", "design-notes")).toMatchObject({
    name: "Design notes",
    slug: "design-notes",
  });
  await expect(api.getProjectArtifact("CORE", "plan")).rejects.toMatchObject({
    code: "ARTIFACT_NOT_FOUND",
    message: "No document plan on CORE.",
    status: 404,
  });
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/projects/CORE/artifacts?issue=none&include_deleted=true&slug=design-notes",
    "/api/v2/projects/CORE/artifacts?issue=none&include_deleted=true&slug=plan",
  ]);
});

test("API client encodes list filters and artifact version query parameters", async () => {
  const stub = stubFetch(({ path }) =>
    Response.json(path.startsWith("/api/v2/issues?") ? issueListAnswer([], path) : {})
  );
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
  await api.getIssueEvents("CORE-1", { after: 3, limit: 20 });
  await api.getIssueEvents("CORE-1", { before: 40, order: "desc" });
  await api.getIssueEvents("CORE-1", { ids: "42,10" });
  await api.listComments("CORE-1", "spec");

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/issues?pinned=true&open=true&project=CORE&status=in+progress&parent=CORE-1&updated_from=2026-09-10T12%3A00%3A00Z&label=frontend&label=docs&sort=created&limit=250",
    "/api/v1/issues/CORE-1/events?after=3&limit=20",
    "/api/v1/issues/CORE-1/events?before=40&order=desc",
    "/api/v1/issues/CORE-1/events?ids=42%2C10",
    "/api/v1/issues/CORE-1/comments?artifact=spec",
  ]);
});

test("every search goes to /api/v2/search-results, whatever narrows it", async () => {
  const stub = stubFetch(() => Response.json({ items: [], took_ms: 1 }));
  const api = createApiClient(stub.fetch);

  await api.search("astrolabe");
  await api.search("astrolabe", { project: ["LEGION"], limit: 5, offset: 10 });
  await api.search("astrolabe", { status: "in_progress" });
  await api.search("astrolabe", { number_project: "INFRA", keywords_only: true });
  await api.search("astrolabe", { author: "sami@example.com", from: "2026-11-01T00:00:00Z" });
  await api.search("astrolabe", { kind: ["issue", "document"] });

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/search-results?q=astrolabe",
    "/api/v2/search-results?q=astrolabe&project=LEGION&limit=5&offset=10",
    "/api/v2/search-results?q=astrolabe&status=in_progress",
    "/api/v2/search-results?q=astrolabe&number_project=INFRA&keywords_only=true",
    "/api/v2/search-results?q=astrolabe&author=sami%40example.com&from=2026-11-01T00%3A00%3A00Z",
    "/api/v2/search-results?q=astrolabe&kind=issue&kind=document",
  ]);
});

test("a related-item check posts its title under no key and outside every write", async () => {
  const stub = stubFetch(() => Response.json({ outcome: "none", related: [] }));
  const api = createApiClient(stub.fetch);

  expect(await api.relatedItems("CORE", "Broadcast send order")).toEqual({
    outcome: "none",
    related: [],
  });

  expect(
    stub.requests.map(({ body, init, path }) => {
      const headers = new Headers(init?.headers);
      return {
        body: JSON.parse(String(body)),
        contentType: headers.get("Content-Type"),
        key: headers.get("Idempotency-Key"),
        login: headers.get("Dispatch-Login"),
        method: init?.method,
        path,
      };
    })
  ).toEqual([
    {
      body: { title: "Broadcast send order" },
      contentType: "application/json",
      key: null,
      login: null,
      method: "POST",
      path: "/api/v2/projects/CORE/related-searches",
    },
  ]);
});

test("a related-item check ends on its caller's abort, and at a read's deadline without one", async () => {
  await onFakeClock(async () => {
    const stub = heldFetch();
    const api = createApiClient(stub.fetch);
    const caller = new AbortController();

    const superseded = outcome(
      api.relatedItems("CORE", "Broadcast send", { signal: caller.signal })
    );
    const reason = new Error("the title changed");
    caller.abort(reason);
    expect(await superseded).toBe(reason);
    expect(stub.requests[0]?.init?.signal?.aborted).toBe(true);

    const unanswered = outcome(api.relatedItems("CORE", "Broadcast send order"));
    await settle();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    expect(stub.requests[1]?.init?.signal?.aborted).toBe(false);
    jest.advanceTimersByTime(1);
    expect(await unanswered).toBeInstanceOf(RequestTimeoutError);
  });
});
test("the issues that links name are one list read, and an issue it leaves out is in no answer", async () => {
  const row = {
    key: "CORE-1",
    primary_artifact_id: "spec-1",
    status: "done" as const,
    title: "Core one",
  };
  const stub = stubFetch(() =>
    Response.json({ items: [{ ...row, labels: [], rank: "a" }], next: null, total: 1 })
  );

  const answer = await createApiClient(stub.fetch).getLinkedIssues(["CORE-1", "CORE-404"]);

  expect([...answer]).toEqual([["CORE-1", row]]);
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/issues?key=CORE-1&key=CORE-404&limit=2",
  ]);
});

const linkedRow = (slug: string, name: string, more: object = {}) => ({
  id: `document-${slug}`,
  kind: "doc",
  latest_version: 3,
  name,
  primary: false,
  slug,
  ...more,
});

test.each<[string, object[], string | undefined]>([
  ["the document at that slug", [linkedRow("notes-md", "Renamed.md")], "document-notes-md"],
  ["the only one of that file name", [linkedRow("old", "notes-md")], "document-old"],
  [
    "the one at that slug before one of that file name",
    [linkedRow("old", "notes-md"), linkedRow("notes-md", "Renamed.md")],
    "document-notes-md",
  ],
  [
    "none of two that share the file name",
    [linkedRow("a", "notes-md"), linkedRow("b", "notes-md")],
    undefined,
  ],
  [
    "none at a retired document's slug",
    [linkedRow("notes-md", "notes.md", { retired: true })],
    undefined,
  ],
  [
    "the only standing one of that file name",
    [linkedRow("a", "notes-md", { retired: true }), linkedRow("b", "notes-md")],
    "document-b",
  ],
  ["none of an issue that has none there", [], undefined],
])("a link's document is %s", async (_case, items, found) => {
  const stub = stubFetch(() =>
    Response.json({ items, limit: 200, offset: 0, total: items.length })
  );

  const document = await createApiClient(stub.fetch).getLinkedDocument("CORE-1", "notes-md");

  expect(document?.id).toBe(found);
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/issues/CORE-1/artifacts?slug=notes-md&limit=200&offset=0",
  ]);
});

test("a link's document is found past the first page of those that share its file name", async () => {
  const rows = [
    ...Array.from({ length: 200 }, (_, index) =>
      linkedRow(`old-${index}`, "notes-md", { retired: true })
    ),
    linkedRow("notes-md", "Renamed.md"),
  ];
  const stub = stubFetch(({ path }) => {
    const offset = Number(new URLSearchParams(path.split("?")[1]).get("offset"));
    return Response.json({
      items: rows.slice(offset, offset + 200),
      limit: 200,
      offset,
      total: rows.length,
    });
  });

  const document = await createApiClient(stub.fetch).getLinkedDocument("CORE-1", "notes-md");

  expect(document).toEqual(linkedRow("notes-md", "Renamed.md") as never);
});

test("API client reaches project artifact and owner-scoped document endpoints", async () => {
  const stub = stubFetch((request) =>
    request.path.startsWith("/api/v1/artifacts/artifact-1/asks?")
      ? Response.json([])
      : Response.json(request.path.endsWith("?include=blocks") ? { blocks: [] } : {})
  );
  const api = createApiClient(stub.fetch);

  await api.listProjectArtifacts("CORE", { issue: "none", limit: 200, offset: 0 });
  await api.listProjectArtifacts("CORE", { issue: "none", limit: 200, offset: 200 });
  await api.listProjectArtifacts("CORE", {
    issue: "none",
    include_deleted: true,
    limit: 200,
    offset: 0,
  });
  await api.uploadArtifact(
    { project: "CORE" },
    { content: "# Design notes\n", name: "Design notes" },
    keyed("upload-1")
  );
  await api.getProjectDocumentSummary("CORE", "design notes.md");
  await api.listArtifactAsks("artifact-1", "open");
  await api.createArtifactAsk("artifact-1", { question: "Ship?" }, keyed("write-1"));
  await api.listArtifactComments("artifact-1");
  await api.createArtifactComment("artifact-1", { body: "Looks good" }, keyed("write-2"));
  await api.getArtifactBlocks("artifact-1");
  await api.getIssueReferences("CORE-1");

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v2/projects/CORE/artifacts?issue=none&limit=200&offset=0"],
    ["GET", "/api/v2/projects/CORE/artifacts?issue=none&limit=200&offset=200"],
    ["GET", "/api/v2/projects/CORE/artifacts?issue=none&include_deleted=true&limit=200&offset=0"],
    ["POST", "/api/v1/projects/CORE/artifacts"],
    ["GET", "/api/v1/projects/CORE/artifacts/design%20notes.md/summary"],
    ["GET", "/api/v1/artifacts/artifact-1/asks?state=open"],
    ["POST", "/api/v1/artifacts/artifact-1/asks"],
    ["GET", "/api/v1/artifacts/artifact-1/comments"],
    ["POST", "/api/v1/artifacts/artifact-1/comments"],
    ["GET", "/api/v2/artifacts/artifact-1?include=blocks"],
    ["GET", "/api/v1/issues/CORE-1/references?versions=latest"],
  ]);
  expect(JSON.parse(stub.requests[3]?.body as string)).toEqual({
    content: "# Design notes\n",
    name: "Design notes",
  });
});

test("API client reads an owner's deleted documents and deletes a document", async () => {
  const stub = stubFetch(() => Response.json({}));
  const api = createApiClient(stub.fetch);

  await api.listArtifacts("CORE-1");
  await api.listArtifacts("CORE-1", { include_deleted: true });
  await api.deleteArtifact("artifact-1", keyed("delete-1"));

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v1/issues/CORE-1/artifacts"],
    ["GET", "/api/v1/issues/CORE-1/artifacts?include_deleted=true"],
    ["DELETE", "/api/v2/artifacts/artifact-1"],
  ]);
  expect(new Headers(stub.requests[2]?.init?.headers).get("Idempotency-Key")).toBe("delete-1");
});

test("API client corrects a document's title with one keyed write", async () => {
  const stub = stubFetch(() => Response.json({ id: "artifact-1", name: "Launch notes" }));
  const api = createApiClient(stub.fetch);

  await api.renameArtifact("artifact-1", { name: "Launch notes" }, keyed("rename-1"));

  expect(stub.requests.map(({ init, path }) => [init?.method, path])).toEqual([
    ["PATCH", "/api/v2/artifacts/artifact-1"],
  ]);
  expect(JSON.parse(stub.requests[0]?.body as string)).toEqual({ name: "Launch notes" });
  expect(new Headers(stub.requests[0]?.init?.headers).get("Idempotency-Key")).toBe("rename-1");
});

test("API client reads a document's text and its blocks in one request", async () => {
  const block = {
    from: 0,
    id: "b1",
    references: { asks: 0, comments: 0 },
    to: 6,
    token: "sha256:heading",
    type: "heading",
  };
  const text = { markdown: "# Note\n", token: "sha256:note", unsettled: true };
  const stub = stubFetch(() =>
    Response.json({ blocks: [block], id: "artifact-1", latest_version: 3, ...text })
  );
  const api = createApiClient(stub.fetch);

  const read = await api.getArtifactTextWithBlocks("artifact-1");

  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/artifacts/artifact-1?include=text&include=blocks",
  ]);
  expect(read).toMatchObject({ blocks: [block], ...text, version: null });
});

test("API client fails a read of the text or the blocks of an artifact that holds neither", async () => {
  const stub = stubFetch(() => Response.json({ id: "artifact-1", kind: "image", unsettled: null }));
  const api = createApiClient(stub.fetch);

  await expect(api.getArtifactTextWithBlocks("artifact-1")).rejects.toThrow(
    "the document answered no text"
  );
  await expect(api.getArtifactBlocks("artifact-1")).rejects.toThrow(
    "the document answered no blocks"
  );
});

test("API client fails a read of blocks when one lacks its id, token or references", async () => {
  const whole = { id: "b1", references: { asks: 0, comments: 0 }, token: "sha256:heading" };
  for (const missing of ["id", "token", "references"] as const) {
    const block = { from: 0, to: 6, type: "heading", ...whole, [missing]: undefined };
    const stub = stubFetch(() => Response.json({ blocks: [block], id: "artifact-1" }));

    await expect(
      createApiClient(stub.fetch).getArtifactBlocks("artifact-1"),
      `a block without its ${missing}`
    ).rejects.toThrow("the document answered a block without its id, token or references");
  }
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

test("API client reads the broadcasts' page as its rows, and one broadcast by its id", async () => {
  const sent = {
    author: { id: "alice", kind: "user" },
    body: "The build is green.",
    created_at: "2026-09-10T00:00:00Z",
    delivery: "steer",
    id: "broadcast-1",
  };
  const listed: BroadcastSummary = { ...sent, recipients: 2, replies: 1 };
  const opened: BroadcastRead = { ...sent, recipients: [] };
  const stub = stubFetch(({ path }) =>
    Response.json(
      path === "/api/v2/broadcasts" ? { items: [listed], total: 1, limit: 50, offset: 0 } : opened
    )
  );
  const api = createApiClient(stub.fetch);

  expect(await api.listBroadcasts()).toEqual([listed]);
  expect(await api.getBroadcast("broadcast-1")).toEqual(opened);
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v2/broadcasts",
    "/api/v2/broadcasts/broadcast-1",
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
  expect(queryRetryDelay(0, await answered(503, "DATABASE_BUSY"))).toBe(QUERY_RETRY_DELAY_MS);
  expect(queryRetryDelay(0, await answered(500, "INTERNAL"))).toBe(QUERY_RETRY_DELAY_MS);
  expect(queryRetryDelay(0, new TypeError("network error"))).toBe(QUERY_RETRY_DELAY_MS);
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
    const searchTimeoutMessage =
      "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound";
    const searchTimeout = createApiClient(
      stubFetch(() =>
        Response.json(
          {
            code: "SEARCH_TIMEOUT",
            detail: searchTimeoutMessage,
            error: searchTimeoutMessage,
            status: 503,
            title: "Service Unavailable",
            type: "about:blank",
          },
          { headers: { "Content-Type": "application/problem+json" }, status: 503 }
        )
      ).fetch
    );

    const [
      unauthorizedError,
      featureOffError,
      documentSchemaError,
      serverErrorResult,
      referencesTimeoutError,
      searchTimeoutError,
    ] = await Promise.all([
      unauthorized.whoAmI().catch((error: unknown) => error),
      featureOff.getCredentialGrants().catch((error: unknown) => error),
      documentSchema.getArtifactText("artifact-1").catch((error: unknown) => error),
      serverError.whoAmI().catch((error: unknown) => error),
      referencesTimeout.getIssueReferences("CORE-1").catch((error: unknown) => error),
      searchTimeout.search("astrolabe").catch((error: unknown) => error),
    ]);

    expect(isRetryableQueryError(unauthorizedError)).toBe(false);
    expect(isCredentialFeatureOff(featureOffError)).toBe(true);
    expect(isRetryableQueryError(featureOffError)).toBe(false);
    expect(isRetryableQueryError(documentSchemaError)).toBe(false);
    expect(isRetryableQueryError(serverErrorResult)).toBe(true);
    expect(isReferencesTimeout(referencesTimeoutError)).toBe(true);
    expect(isRetryableQueryError(referencesTimeoutError)).toBe(false);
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

test("isRetryableQueryError does not retry a 410", async () => {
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
  expect(isRetryableQueryError(other)).toBe(false);
});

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
    if (request.path.startsWith("/api/v2/issues?")) {
      return Response.json(issueListAnswer([], request.path));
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
    if (request.path.startsWith("/api/v2/artifacts/artifact-1?")) {
      return Response.json({ selected_version: { number: 3 } });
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
  await api.createDirectPost(
    "planner-session",
    { body: "Ready?", delivery: "btw" },
    keyed("send-1")
  );
  await api.listAgentComments("planner-session");
  await api.listArtifacts("CORE-1");
  await api.listAgents();
  await api.listAgentStates(["planner-session", "reviewer-session"], ["implementer"]);
  await api.listAgentPods(["planner-session", "reviewer-session"]);
  await api.getKnownSessions(["planner-session", "reviewer-session"]);
  await api.interruptAgent("planner-session", { turn_id: "turn-1" }, keyed("post-stop"));
  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      file: new File(["spec"], "spec.md", { type: "text/markdown" }),
      name: "spec.md",
    },
    keyed("upload-1")
  );
  await api.getArtifact("artifact-1");
  await api.getArtifactWithVersions("artifact-1");
  await api.getArtifactText("artifact-1");
  await api.getArtifactVersion("artifact-1", 3);
  await api.getArtifactVersionBytes("artifact-1", 3);
  await api.createArtifactVersion("artifact-1", { summary: "Save" }, keyed("write-9"));
  await api.listArtifactReviews("artifact-1");
  await api.createArtifactReview(
    "artifact-1",
    { state: "approved", version: 3 },
    keyed("write-10")
  );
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

  expect(stub.requests.map(({ init, path }) => [init?.method ?? "GET", path])).toEqual([
    ["GET", "/api/v1/projects"],
    ["GET", "/api/v2/issues?limit=0&sort=created"],
    ["GET", "/api/v2/issues?sort=created&limit=250"],
    ["GET", "/api/v2/search-results?q=astrolabe"],
    ["POST", "/api/v2/issues"],
    ["GET", "/api/v1/issues/CORE-1"],
    ["GET", "/api/v1/inbox"],
    ["GET", "/api/v1/projects/CORE/asks/waiting-count"],
    ["GET", "/api/v2/me/asks/by-session"],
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
    ["POST", "/api/v2/agents/planner-session/comments"],
    ["GET", "/api/v2/agents/planner-session/comments"],
    ["GET", "/api/v1/issues/CORE-1/artifacts"],
    ["GET", "/api/v1/agents"],
    ["GET", "/api/v2/agents/states?id=planner-session&id=reviewer-session&role=implementer"],
    ["GET", "/api/v2/agents/pods?id=planner-session&id=reviewer-session"],
    ["GET", "/api/v2/known-sessions?id=planner-session&id=reviewer-session"],
    ["POST", "/api/v2/agents/planner-session/interrupts"],
    ["POST", "/api/v1/issues/CORE-1/artifacts"],
    ["GET", "/api/v2/artifacts/artifact-1"],
    ["GET", "/api/v1/artifacts/artifact-1"],
    ["GET", "/api/v1/artifacts/artifact-1/text"],
    ["GET", "/api/v2/artifacts/artifact-1?include=text&version=3"],
    ["GET", "/api/v2/artifacts/artifact-1/versions/3"],
    ["POST", "/api/v2/artifacts/artifact-1/versions"],
    ["GET", "/api/v1/artifacts/artifact-1/reviews"],
    ["POST", "/api/v1/artifacts/artifact-1/versions/3/reviews"],
    ["GET", "/api/v1/me/state"],
    ["PUT", "/api/v1/me/issues/CORE-1/state"],
    ["GET", "/api/v1/me/agents/state"],
    ["PUT", "/api/v1/me/agents/planner-session/state"],
    ["GET", "/auth/whoami"],
    ["POST", "/auth/logout"],
    ["GET", "/api/github/rest/repos/acme/dispatch"],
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
    "/api/v2/agents/states?id=planner-session&id=gone-session&role=implementer",
    "/api/v2/agents/states?id=gone-session",
  ]);
});

test("listAgentStates against a Dispatch with no states route answers the same rows from the full list, and asks the states route no more", async () => {
  const listed = [
    {
      capabilities: ["btw"],
      dir: "/work/review",
      from_record: true,
      host: "box-r",
      last_activity: "2026-12-01T00:00:00Z",
      last_seen: 1_700_000_000_900,
      machine_id: "listener-r",
      machine_label: "example-devpods",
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
    if (path.startsWith("/api/v2/agents/states")) {
      return Response.json(
        {
          code: "NO_ROUTE",
          error: "no route for GET /api/v2/agents/states",
          hint: "GET /api/v2 lists every route",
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
      from_record: true,
      host: "box-r",
      last_seen: 1_700_000_000_900,
      machine_id: "listener-r",
      machine_label: "example-devpods",
      roles: ["legion-reviewer"],
      session_id: "reviewer-session",
      state: "unresponsive",
      title: "Reviewer",
    },
  ]);
  const states = "/api/v2/agents/states?id=planner-session&id=gone-session&role=legion-reviewer";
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

test("the read of several records against a Dispatch with no such route reads each record at its own route, and asks it no more", async () => {
  const reads = ["/api/v1/issues/CORE-1", "/api/v1/asks/ask-1/thread"];
  const stub = stubFetch(({ path }) => {
    if (path.startsWith("/api/v2/reference-reads")) {
      return Response.json(
        {
          code: "NOT_FOUND",
          error: "no route for GET /api/v2/reference-reads",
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
  const several = stub.requests.filter(({ path }) => path.startsWith("/api/v2/reference-reads"));
  expect(several.length).toBeGreaterThan(0);
  expect(stub.requests.slice(several.length).map(({ path }) => path)).toEqual(reads);

  expect((await api.getReferenceReads([reads[0] as string])).items).toEqual([
    { body: { key: "CORE-1", title: "Ship it" }, read: reads[0] as string, status: 200 },
  ]);
  expect(stub.requests.slice(several.length + 2).map(({ path }) => path)).toEqual([reads[0]]);
});

test("the reads of each record alone run a few at a time, and answer in the order asked", async () => {
  const reads = Array.from({ length: 40 }, (_, index) => `/api/v1/issues/CORE-${index + 1}`);
  let open = 0;
  let most = 0;
  const fetcher = async (input: RequestInfo | URL): Promise<Response> => {
    const path = new URL(String(input), "http://dispatch.test").pathname;
    if (path.startsWith("/api/v2/reference-reads")) {
      return Response.json(
        { code: "NOT_FOUND", error: "no route for GET /api/v2/reference-reads" },
        { status: 404 }
      );
    }
    open += 1;
    most = Math.max(most, open);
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

test("the reads of each record alone stay a few at a time across reads of several made at once", async () => {
  const named = (from: number) =>
    Array.from({ length: 20 }, (_, index) => `/api/v1/issues/CORE-${from + index}`);
  let open = 0;
  let most = 0;
  const fetcher = async (input: RequestInfo | URL): Promise<Response> => {
    const path = new URL(String(input), "http://dispatch.test").pathname;
    if (path.startsWith("/api/v2/reference-reads")) {
      return Response.json(
        { code: "NOT_FOUND", error: "no route for GET /api/v2/reference-reads" },
        { status: 404 }
      );
    }
    open += 1;
    most = Math.max(most, open);
    await Promise.resolve();
    await Promise.resolve();
    open -= 1;
    return Response.json({ key: path.split("/").at(-1) });
  };
  const api = createApiClient(fetcher as typeof fetch, undefined, async () => {});
  await api.getReferenceReads([]);
  most = 0;

  const batches = [named(1), named(21), named(41)];
  const answers = await Promise.all(batches.map((reads) => api.getReferenceReads(reads)));

  expect(answers.map((answer) => answer.items?.map((item) => item.read))).toEqual(batches);
  expect(most).toBeGreaterThan(1);
  expect(most).toBeLessThanOrEqual(6);
});

test("a states read refused for another reason rejects with that refusal, reads no full list, and the next read asks the states route", async () => {
  let refuse = true;
  const stub = stubFetch(({ path }) => {
    if (!path.startsWith("/api/v2/agents/states")) {
      return Response.json({ code: "UNEXPECTED", error: path }, { status: 500 });
    }
    if (refuse) {
      return Response.json(
        {
          code: "ENVOY_REFILLING",
          detail: "the agent list is refilling",
          error: "the agent list is refilling",
          status: 503,
          title: "Service Unavailable",
          type: "about:blank",
        },
        { headers: { "Content-Type": "application/problem+json" }, status: 503 }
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
    "/api/v2/agents/states?id=planner-session",
    "/api/v2/agents/states?id=planner-session",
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
  await api.send(askSnoozeRequest("ask-1", "2027-06-01T09:00:00.000Z"), keyed("patch-1"));
  await api.send(askSnoozeRequest("ask-1", null), keyed("patch-2"));

  const [
    smallIssueState,
    agentState,
    revokedToken,
    createdToken,
    oversizedIssueState,
    snooze,
    unsnooze,
  ] = stub.requests;
  expect(smallIssueState?.init?.keepalive).toBe(true);
  expect(agentState?.init?.keepalive).toBe(true);
  expect(revokedToken?.init?.keepalive).toBe(true);
  expect(createdToken?.init?.keepalive).toBeUndefined();
  expect(createdToken?.init?.method).toBe("POST");
  expect(new TextEncoder().encode(String(oversizedIssueState?.body)).byteLength).toBeGreaterThan(
    64 * 1024
  );
  expect(oversizedIssueState?.init?.keepalive).toBeUndefined();
  expect(snooze?.init).toMatchObject({ keepalive: true, method: "PATCH" });
  expect(unsnooze?.init).toMatchObject({ keepalive: true, method: "PATCH" });
});

test("API client sends each DELETE to v2 under its key, and one to v1 without one", async () => {
  const stub = stubFetch(() => new Response(null, { status: 202 }));
  const api = createApiClient(stub.fetch);

  await api.unsubscribeIssueSession("CORE-1", "planner/1", keyed("press-1"));
  await api.unsubscribeArtifactSession("artifact-1", "planner/1", keyed("press-2"));
  await api.removeAskFollower("ask-1", "planner/1", keyed("press-3"));
  await api.disconnectGitHubAccount(keyed("press-4"));
  await api.revokeAgentToken("token-1", keyed("press-5"));
  await api.releaseIssueClaim("CORE-1", keyed("press-6"));

  expect(
    stub.requests.map(({ init, path }) => ({
      keepalive: init?.keepalive,
      key: new Headers(init?.headers).get("Idempotency-Key"),
      method: init?.method,
      path,
    }))
  ).toEqual([
    {
      keepalive: true,
      key: "press-1",
      method: "DELETE",
      path: "/api/v2/issues/CORE-1/subscribers/planner%2F1",
    },
    {
      keepalive: true,
      key: "press-2",
      method: "DELETE",
      path: "/api/v2/artifacts/artifact-1/subscribers/planner%2F1",
    },
    {
      keepalive: true,
      key: "press-3",
      method: "DELETE",
      path: "/api/v2/asks/ask-1/followers/planner%2F1",
    },
    { keepalive: true, key: "press-4", method: "DELETE", path: "/api/v2/me/github-account" },
    {
      keepalive: true,
      key: "press-5",
      method: "DELETE",
      path: "/api/v2/tokens/token-1",
    },
    { keepalive: true, key: null, method: "DELETE", path: "/api/v1/issues/CORE-1/claim" },
  ]);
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

test("a read with trees false sends no tree header, and every other read sends one", async () => {
  const stub = stubFetch(() => Response.json({ key: "CORE-1", title: "Review the spec" }));
  const api = createApiClient(stub.fetch);
  await api.get("/api/v1/issues/{key}", { key: "CORE-1" });
  await api.get("/api/v1/issues/{key}", { key: "CORE-1" }, undefined, { trees: false });

  const trees = stub.requests.map((request) =>
    new Headers(request.init?.headers).get("Dispatch-Trees")
  );
  expect(trees).toEqual(["1", null]);
});
