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
import type { PathsOf } from "../api/paths";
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
import { apiV2Document, GITHUB_PROXY_ROUTE, successStatus } from "./contract";
import { artifact, uploadedArtifact } from "./fake-answers/artifacts";
import { whoami } from "./fake-answers/auth";
import { pullRequest } from "./fake-answers/github";
import { createdIssue, issue, patchedIssue } from "./fake-answers/issues";
import { onFakeClock, settle } from "./fake-clock";
import {
  failTransport,
  forgetServedAnswers,
  type Method,
  type ReceivedRequest,
  received,
  serve,
  serveBody,
  serveDynamic,
  serveError,
  serveGitHub,
  serveHeld,
  serveHeldBody,
  serveHeldGitHub,
  serveReplay,
  serveStream,
} from "./fake-server";
import { emptyPage } from "./network";
import {
  at,
  CENSUS_ORIGIN,
  type CensusEntry,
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

/** `body` as JSON text cut into `count` pieces for streamed-body tests. */
function inPieces(body: unknown, count: number): string[] {
  const text = JSON.stringify(body);
  const step = Math.max(1, Math.floor(text.length / count));
  const pieces: string[] = [];
  for (let index = 0; index < count - 1; index += 1) {
    pieces.push(text.slice(index * step, (index + 1) * step));
  }
  pieces.push(text.slice((count - 1) * step));
  return pieces;
}

/** Rebuilds the request URL (path and query) from what the fake server recorded. */
function urlOf(request: Pick<ReceivedRequest, "path" | "query">): URL {
  const url = new URL(request.path, CENSUS_ORIGIN);
  for (const [key, value] of Object.entries(request.query)) {
    if (Array.isArray(value)) {
      for (const item of value) url.searchParams.append(key, item);
    } else {
      url.searchParams.set(key, value);
    }
  }
  return url;
}

type SchemaNode = Record<string, unknown>;

function resolveSchemaRef(node: unknown): SchemaNode | undefined {
  if (node === null || typeof node !== "object") return undefined;
  const record = node as SchemaNode;
  if (typeof record.$ref === "string" && record.$ref.startsWith("#/")) {
    let current: unknown = apiV2Document;
    for (const part of record.$ref.slice(2).split("/")) {
      current = (current as SchemaNode | undefined)?.[
        part.replaceAll("~1", "/").replaceAll("~0", "~")
      ];
    }
    return resolveSchemaRef(current);
  }
  return record;
}

const KEY_FIELDS: Record<string, true> = {
  actor: true,
  asserted: true,
  at: true,
  block_id: true,
  created_at: true,
  credential_id: true,
  direction: true,
  field: true,
  grant_id: true,
  id: true,
  issue: true,
  key: true,
  kind: true,
  last_seen: true,
  login: true,
  node: true,
  record_id: true,
  ref: true,
  repo: true,
  session_id: true,
  signin_id: true,
  source_seq: true,
  task: true,
  thread_id: true,
  value: true,
};

/** Synthesizes a contract-valid JSON value from a schema node of `dispatch-openapi-v2.json`,
 *  numbering key fields with `n` (`row-<n>` / `n`) so whole-list census rows have distinct keys. */
function synthSchema(rawNode: unknown, n: number, depth = 0): unknown {
  const node = resolveSchemaRef(rawNode);
  if (node === undefined || depth > 12) return null;
  const enumValues = node.enum as unknown[] | undefined;
  if (enumValues !== undefined && enumValues.length > 0) return enumValues[0];
  if ("const" in node) return node.const;
  const oneOf = node.oneOf as unknown[] | undefined;
  if (oneOf !== undefined && oneOf.length > 0) return synthSchema(oneOf[0], n, depth + 1);
  const anyOf = node.anyOf as unknown[] | undefined;
  if (anyOf !== undefined && anyOf.length > 0) {
    const nonNull = anyOf.find((branch) => resolveSchemaRef(branch)?.type !== "null");
    return synthSchema(nonNull ?? anyOf[0], n, depth + 1);
  }
  const allOf = node.allOf as unknown[] | undefined;
  if (allOf !== undefined) {
    const merged: SchemaNode = {};
    for (const branch of allOf) {
      const piece = synthSchema(branch, n, depth + 1);
      if (piece !== null && typeof piece === "object") Object.assign(merged, piece);
    }
    return merged;
  }
  const rawType = node.type;
  const type = Array.isArray(rawType)
    ? (rawType.find((entry) => entry !== "null") ?? rawType[0])
    : rawType;
  if (type === "null") return null;
  if (type === "boolean") return true;
  if (type === "integer" || type === "number") return n;
  if (type === "string") {
    if (node.format === "date-time") return `2026-10-01T00:00:${String(n % 60).padStart(2, "0")}Z`;
    if (node.format === "date") return `2026-10-${String((n % 28) + 1).padStart(2, "0")}`;
    if (node.format === "uuid") return `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
    return `row-${n}`;
  }
  if (type === "array") return [];
  if (type === "object" || node.properties !== undefined) {
    const out: SchemaNode = {};
    const properties = (node.properties ?? {}) as Record<string, unknown>;
    const required = new Set((node.required ?? []) as string[]);
    for (const [name, schema] of Object.entries(properties)) {
      if (required.has(name) || Object.hasOwn(KEY_FIELDS, name)) {
        out[name] = synthSchema(schema, n, depth + 1);
      }
    }
    return out;
  }
  return {};
}

/** Synthesizes a contract-valid success body for `(method, route)` from `dispatch-openapi-v2.json`,
 *  or `undefined` when the success status declares no JSON body (204). */
function schemaAnswer<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P,
  overrides?: Record<string, unknown>
): unknown {
  const operation = apiV2Document.paths[route]?.[method];
  const status = successStatus(method, route) ?? 200;
  const schema = operation?.responses?.[String(status)]?.content?.["application/json"]?.schema;
  if (schema === undefined) return undefined;
  const base = synthSchema(schema, 1);
  if (base !== null && typeof base === "object") {
    const record = base as SchemaNode;
    const pageDefaults =
      Array.isArray(record.items) && typeof record.total === "number" ? emptyPage : {};
    return { ...record, ...pageDefaults, ...overrides };
  }
  return base;
}

/** Synthesizes one contract-valid item for a list route's `items` array, numbered `n`. */
function schemaListItem(route: string, n: number, overrides?: Record<string, unknown>): unknown {
  const operation = apiV2Document.paths[route]?.get;
  const schema = resolveSchemaRef(
    operation?.responses?.["200"]?.content?.["application/json"]?.schema
  );
  const itemsSchema = resolveSchemaRef((schema?.properties as SchemaNode | undefined)?.items);
  const item = synthSchema(itemsSchema?.items, n);
  if (overrides !== undefined && item !== null && typeof item === "object") {
    return { ...(item as SchemaNode), ...overrides };
  }
  return item;
}

const HTTP_METHODS: readonly Method[] = ["get", "post", "put", "patch", "delete"];

/** Serves a contract-valid default answer on every `/api/v2` operation in `dispatch-openapi-v2.json`
 *  plus `/auth/whoami`, `/auth/logout`, and a transport fault on `/api/github/rest/{path}` (which
 *  the whole-client censuses call with `"owner/repo"`), so a census can call every client method. */
function serveAllClientRoutes(): void {
  for (const [route, ops] of Object.entries(apiV2Document.paths)) {
    for (const method of HTTP_METHODS) {
      const operation = ops?.[method];
      if (operation === undefined) continue;
      const status = successStatus(method, route) ?? 200;
      const content = operation.responses?.[String(status)]?.content;
      if (content !== undefined && content["application/json"] === undefined) {
        const mediaType = Object.keys(content)[0];
        if (mediaType !== undefined) {
          serveBody(method, route as PathsOf<typeof method>, {
            body: "",
            contentType: mediaType,
            status,
          });
          continue;
        }
      }
      serve(
        method,
        route as PathsOf<typeof method>,
        schemaAnswer(method, route as PathsOf<typeof method>) as never
      );
    }
  }
  serve("get", "/auth/whoami", whoami());
  serve("post", "/auth/logout", { ok: true });
  failTransport("get", GITHUB_PROXY_ROUTE, "failed fetch");
}

// A read Dispatch never answers would leave its page loading for good: every GET gives up at the
// deadline as a timeout, which the shared retry policy asks again, as it does a dropped connection.
test("a GET past the deadline fails with RequestTimeoutError", async () => {
  await onFakeClock(async () => {
    const held = serveHeld("get", "/api/v2/issues/{key}");
    const api = createApiClient();
    let settled = false;

    const read = outcome(api.getIssueSummary("CORE-1")).finally(() => {
      settled = true;
    });
    await held.arrived();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    await settle();
    expect(settled).toBe(false);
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
    const answer = issue({ title: "Slow line" });
    const [first, second, third] = inPieces(answer, 3);
    const stream = serveStream("get", "/api/v2/issues/{key}");
    const api = createApiClient();
    let settled = false;

    const read = outcome(api.getIssue("CORE-1")).finally(() => {
      settled = true;
    });
    await settle();
    jest.advanceTimersByTime(29_000);
    stream.head();
    stream.write(first ?? "");
    await settle();
    jest.advanceTimersByTime(10_000);
    stream.write(second ?? "");
    await settle();
    jest.advanceTimersByTime(10_000);
    await settle();
    expect(settled).toBe(false);
    stream.write(third ?? "");
    stream.end();

    expect(await read).toEqual(answer);
  });
});

// W13. The deadline is on Dispatch's silence, not on the download: a body that keeps arriving is
// read however long it takes, so a slow line is never cut off and asked for again from the start.
test("a GET whose body streams a chunk every 10 s for a minute is read in full", async () => {
  await onFakeClock(async () => {
    const answer = issue({ title: "Slow line" });
    const pieces = inPieces(answer, 6);
    const stream = serveStream("get", "/api/v2/issues/{key}");
    const api = createApiClient();
    let settled = false;

    const read = outcome(api.getIssue("CORE-1")).finally(() => {
      settled = true;
    });
    await settle();
    stream.head();
    await settle();
    for (const piece of pieces) {
      jest.advanceTimersByTime(10_000);
      await settle();
      expect(settled).toBe(false);
      stream.write(piece);
      await settle();
    }
    stream.end();

    expect(await read).toEqual(answer);
  });
});

// W13. And the silence between pieces is bounded as the wait for the headers is: a body that
// stops arriving is given up as a timeout, which the shared retry policy asks again, rather than
// holding one of the browser's few connections to Dispatch for good.
test("a GET whose body stalls past the deadline fails with RequestTimeoutError", async () => {
  await onFakeClock(async () => {
    const stream = serveStream("get", "/api/v2/issues/{key}");
    const api = createApiClient();
    let settled = false;

    const read = outcome(api.getIssue("CORE-1")).finally(() => {
      settled = true;
    });
    await settle();
    stream.head();
    stream.write('{"key":');
    await settle();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    await settle();
    expect(settled).toBe(false);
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
    const stream = serveStream("get", "/api/v2/issues/{key}", { status: 500 });
    const api = createApiClient();
    let settled = false;

    const read = outcome(api.getIssue("CORE-1")).finally(() => {
      settled = true;
    });
    await settle();
    stream.head();
    stream.write('{"error":');
    await settle();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1);
    await settle();
    expect(settled).toBe(false);
    jest.advanceTimersByTime(1);

    const error = await read;
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 500 });
  });
});

// A write is not abandoned at the read deadline: a comment that mentions agents can take the
// server longer, and its answer is still the write's outcome.
test("a POST carries no deadline", async () => {
  await onFakeClock(async () => {
    const held = serveHeld("post", "/api/v2/issues");
    const api = createApiClient();
    const answer = createdIssue({ key: "CORE-1", title: "Slow to create" });
    let settled = false;

    const created = api
      .createIssue({ project: "CORE", title: "Slow to create" }, keyed("write-1"))
      .finally(() => {
        settled = true;
      });
    await held.arrived();
    jest.advanceTimersByTime(10 * 60_000);
    await settle();
    expect(settled).toBe(false);
    held.release(answer);

    expect(await created).toEqual(answer);
  });
});

// One attempt of a keyed send to a session is a write its caller bounds itself, and repeats.
test("a write given a deadline is held to it", async () => {
  await onFakeClock(async () => {
    const held = serveHeld("post", "/api/v2/agents/{session_id}/messages");
    const api = createApiClient();

    const sent = outcome(
      api.createAgentMessage(
        "planner-session",
        { body: "Ready?", delivery: "btw" },
        { ...keyed("send-1"), deadlineMs: 15_000 }
      )
    );
    await held.arrived();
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
    const stream = serveStream("post", "/api/v2/broadcasts");
    const api = createApiClient();

    const sent = outcome(
      api.createBroadcast(
        { body: "Ready?", delivery: "btw", session_ids: ["planner"] },
        { ...keyed("send-1"), deadlineMs: 15_000 }
      )
    );
    await settle();
    stream.head();
    stream.write('{"id":');
    await settle();
    jest.advanceTimersByTime(15_000);

    expect(await sent).toBeInstanceOf(RequestTimeoutError);
  });
});

/** An upload transport that drives upload progress events MSW cannot emit mid-upload, then hands
 *  the request to `fetch` once `finish` is called so Dispatch's answer still comes from the fake
 *  server; aborts as the browser's transport does once `init.signal` aborts. */
function pacedUpload(): {
  finish: () => void;
  progress: () => void;
  upload: UploadImplementation;
  uploads: number;
} {
  const held = {
    finish: () => {},
    progress: () => {},
    upload: ((path, init, progress) => {
      held.uploads += 1;
      const { promise, reject, resolve } = Promise.withResolvers<void>();
      held.finish = resolve;
      held.progress = progress;
      init.signal?.addEventListener("abort", () => reject(init.signal?.reason), { once: true });
      return promise.then(() => fetch(path, init));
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
    serve(
      "post",
      "/api/v2/issues/{key}/artifacts",
      uploadedArtifact({ artifact: artifact({ id: "a" }) })
    );
    const transport = pacedUpload();
    const api = createApiClient(undefined, transport.upload);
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
    transport.finish();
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
    expect(received({ method: "post", route: "/api/v2/issues/{key}/artifacts" })).toHaveLength(1);
  });
});

// W28. Errors are classified by kind: a connection that failed is a `NetworkError`, a 2xx whose
// body is not JSON is an `UnreadableAnswerError` (both tried again under the key), and a replayed
// 2xx reading ANSWER_NOT_KEPT is a landing with no answer. A 2xx that only happens to say
// ANSWER_NOT_KEPT without being a replay is the resource itself.
test("a write's failures are classified by kind", async () => {
  const api = createApiClient();

  failTransport("post", "/api/v2/issues", "failed fetch", { once: true });
  expect(
    await outcome(api.createIssue({ project: "CORE", title: "x" }, keyed("k")))
  ).toBeInstanceOf(NetworkError);

  failTransport(
    "post",
    "/api/v2/issues",
    { status: 200, text: "<html>502</html>" },
    { once: true }
  );
  expect(
    await outcome(api.createIssue({ project: "CORE", title: "x" }, keyed("k")))
  ).toBeInstanceOf(UnreadableAnswerError);

  const notKept = { code: "ANSWER_NOT_KEPT", error: "answer too large" };
  serveReplay("post", "/api/v2/issues", 201, notKept, { once: true });
  const landed = await outcome(api.createIssue({ project: "CORE", title: "x" }, keyed("k")));
  expect(landed).toBeInstanceOf(AnswerNotKeptError);
  expect(landed).toMatchObject({ code: "ANSWER_NOT_KEPT", status: 201 });

  failTransport("post", "/api/v2/issues", { json: notKept, status: 201 }, { once: true });
  expect(await api.createIssue({ project: "CORE", title: "x" }, keyed("k"))).toEqual(
    notKept as never
  );

  serveError(
    "post",
    "/api/v2/issues",
    409,
    { code: "KEY_IN_FLIGHT", error: "running" },
    { headers: { "Retry-After": "2" }, once: true }
  );
  expect(await outcome(api.createIssue({ project: "CORE", title: "x" }, keyed("k")))).toMatchObject(
    {
      code: "KEY_IN_FLIGHT",
      retryAfterMs: 2_000,
    }
  );
});

// W28. An answer whose body stops part way down says nothing of what Dispatch did, as a
// connection that never answered says nothing: it is a `NetworkError`, which the write waits out
// and asks again under its own key. Refused instead, its Retry would mint a new key and Dispatch
// would make the person's write a second time.
test("a 2xx whose body read fails is a NetworkError, retried under its key", async () => {
  const api = createApiClient();
  // A browser errors the body of a response whose connection dropped under it.
  failTransport(
    "post",
    "/api/v2/issues",
    { bodyError: new TypeError("network error"), status: 201 },
    { once: true }
  );
  expect(
    await outcome(api.createIssue({ project: "CORE", title: "x" }, keyed("k")))
  ).toBeInstanceOf(NetworkError);

  // And the write's policy admits it: `retryAfter` gives a `NetworkError` a wait rather than
  // `undefined`, so the write waits its first backoff and asks again under the same key.
  await onFakeClock(async () => {
    const before = received({ method: "post", route: "/api/v2/issues" }).length;
    failTransport(
      "post",
      "/api/v2/issues",
      { bodyError: new TypeError("network error"), status: 201 },
      { once: true }
    );
    serve("post", "/api/v2/issues", createdIssue({ key: "CORE-1" }), { once: true });

    const firstFailed = Promise.withResolvers<void>();
    const made = writeUnderKey(
      (bounds) => api.createIssue({ project: "CORE", title: "x" }, bounds),
      "k",
      { carried: null, failed: () => firstFailed.resolve() }
    );
    await firstFailed.promise;
    await settle();
    expect(received({ method: "post", route: "/api/v2/issues" }).length - before).toBe(1);
    jest.advanceTimersByTime(FIRST_BACKOFF_MS);
    expect(await made).toMatchObject({ key: "CORE-1" });
    expect(received({ method: "post", route: "/api/v2/issues" }).length - before).toBe(2);
  });
});

// W26. Every write names the person who pressed it (`Dispatch-Login`), so Dispatch refuses it
// under anyone else's session; a write with no login says nothing.
test("a write carries the login of the person who pressed it", async () => {
  serve("patch", "/api/v2/issues/{key}", patchedIssue());
  serve("patch", "/api/v2/me/marks/{kind}/{id}", markOf("issue", "CORE-1", { pinned: true }));
  const api = createApiClient();
  await api.patchIssue("CORE-1", { status: "done" }, { key: "k", login: "alice" });
  await api.putIssueState("CORE-1", { pinned: true }, { key: "p", login: "alice" });
  await api.patchIssue("CORE-1", { status: "done" }, { key: "k" });
  expect(received().map(({ headers }): string | null => headers["dispatch-login"] ?? null)).toEqual(
    ["alice", "alice", null]
  );
});

// Chromium and WebKit hand a fetched 204 an empty, non-null `body` stream, and refuse to build a
// new 204 Response around one, as the Fetch standard says (Bun builds it, so the test enforces
// the rule). A keyed write's answer is watched for silence (`deadlineMs`), so an answered DELETE
// with no content - an agent token revoked - is still a landing with nothing, never an error of
// the page's own. MSW's `cloneResponse`/`wrapResponse` cannot pass a 204 Response with a non-null
// `body` stream (it locks the stream on clone and rebuilds `new FetchResponse(stream, response)`),
// so this row uses a minimal transport for that browser quirk alone and gives no Dispatch answer.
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
  const empty204BodyTransport: FetchImplementation = async () => {
    const response = new BunResponse(null, { status: 204 });
    const empty = new ReadableStream({ start: (controller) => controller.close() });
    Object.defineProperty(response, "body", { value: empty });
    return response;
  };
  const answered = createApiClient(empty204BodyTransport);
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
    const first = serveHeldGitHub("repos/acme/dispatch/pulls/7");
    const second = serveHeldGitHub("repos/acme/dispatch/pulls/8");
    const api = createApiClient();
    const caller = new AbortController();

    const left = outcome(api.githubRest("repos/acme/dispatch/pulls/7", { signal: caller.signal }));
    await first.arrived();
    const reason = new Error("the reader left");
    caller.abort(reason);
    expect(await left).toBe(reason);

    const kept = outcome(
      api.githubRest("repos/acme/dispatch/pulls/8", { signal: new AbortController().signal })
    );
    await second.arrived();
    jest.advanceTimersByTime(REQUEST_DEADLINE_MS);
    expect(await kept).toBeInstanceOf(RequestTimeoutError);
  });
});

// A version's bytes can be a large file on a slow line: its download is the one GET with no
// deadline.
test("a version download carries no deadline", async () => {
  await onFakeClock(async () => {
    const held = serveHeldBody("get", "/api/v2/artifacts/{id}/versions/{number}");
    const api = createApiClient();
    let settled = false;

    const download = api.getArtifactVersion("artifact-1", 3).finally(() => {
      settled = true;
    });
    await held.arrived();
    jest.advanceTimersByTime(10 * 60_000);
    await settle();
    expect(settled).toBe(false);
    held.release({
      body: new Uint8Array([137, 80, 78, 71]),
      contentType: "image/png",
    });

    expect(await download).toMatchObject({ mime: "image/png", version: 3 });
  });
});

test("API client does not invoke its default fetch as a client method", async () => {
  const user = whoami({ login: "alice" });
  serve("get", "/auth/whoami", user);
  const api = createApiClient();
  expect(await api.whoAmI()).toEqual(user);
  expect(received({ method: "get", route: "/auth/whoami" })).toHaveLength(1);
});

test("API client uploads inline artifact content as JSON and files as multipart", async () => {
  serve("post", "/api/v2/issues/{key}/artifacts", uploadedArtifact());
  const api = createApiClient();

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

  const [inline, multipart] = received({ method: "post", route: "/api/v2/issues/{key}/artifacts" });
  expect(inline?.path).toBe("/api/v2/issues/CORE-1/artifacts");
  expect(inline?.method).toBe("POST");
  expect(inline?.body).toEqual({
    content: "# Spec\n",
    name: "spec.md",
  });
  expect(multipart?.headers["content-type"]).toMatch(/^multipart\/form-data/u);
  expect(multipart?.body).toEqual({
    file: { name: "spec.md", size: 4, type: "text/markdown" },
    name: "spec.md",
  });
});

test("API client sends the documented method and JSON body for mutations", async () => {
  serve("post", "/api/v2/projects", schemaAnswer("post", "/api/v2/projects") as never);
  serve("patch", "/api/v2/issues/{key}", patchedIssue());
  serve("put", "/api/v2/asks/{id}/state", schemaAnswer("put", "/api/v2/asks/{id}/state") as never);
  const api = createApiClient();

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

  const requests = received();
  expect(requests.map(({ method, path }) => [method, path])).toEqual([
    ["POST", "/api/v2/projects"],
    ["PATCH", "/api/v2/issues/CORE-1"],
    ["PUT", "/api/v2/asks/ask-1/state"],
  ]);
  expect(requests[0]?.body).toEqual({
    actor: { id: "session-1", kind: "session" },
    key: "CORE",
    name: "Core",
  });
  expect(requests[1]?.body).toEqual({ status: "done" });
  // An answer is the ask's state moving to `answered`, carrying what was picked and written.
  expect(requests[2]?.body).toEqual({
    expected_edited_at: "2026-09-12T12:00:00Z",
    selected: ["Ship"],
    state: "answered",
    text: "Approved",
  });
});

test("API client sends comment edits to their endpoint, and the reopen as the comment's state", async () => {
  serve("patch", "/api/v2/comments/{id}", schemaAnswer("patch", "/api/v2/comments/{id}") as never);
  serve(
    "put",
    "/api/v2/comments/{id}/state",
    schemaAnswer("put", "/api/v2/comments/{id}/state") as never
  );
  const api = createApiClient();

  await api.editComment("comment-1", { body: "Revised comment" }, keyed("write-1"));
  await api.reopenComment("comment-1", keyed("write-2"));

  const requests = received();
  expect(requests.map(({ method, path }) => [method, path])).toEqual([
    ["PATCH", "/api/v2/comments/comment-1"],
    ["PUT", "/api/v2/comments/comment-1/state"],
  ]);
  expect(requests[0]?.body).toEqual({ body: "Revised comment" });
  // A reopen is the comment's state moving back to `open`; the person is the caller's own
  // credential, so the body names nothing else.
  expect(requests[1]?.body).toEqual({ state: "open" });
});

test("API client sends project default repository requests to their route", async () => {
  serve(
    "patch",
    "/api/v2/projects/{key}",
    schemaAnswer("patch", "/api/v2/projects/{key}", {
      default_repository: "owner/repo",
      key: "CORE",
    }) as never
  );
  const settingsApi = createApiClient();

  await settingsApi.putProjectDefaultRepository("CORE", "owner/repo", keyed("put-1"));
  await settingsApi.putProjectDefaultRepository("CORE", null, keyed("put-2"));

  const requests = received();
  expect(requests.map(({ method, path }) => [method, path])).toEqual([
    ["PATCH", "/api/v2/projects/CORE"],
    ["PATCH", "/api/v2/projects/CORE"],
  ]);
  // A set names the repository, and a clear sends null rather than leaving the member out.
  expect(requests[0]?.body).toEqual({
    default_repository: "owner/repo",
  });
  expect(requests[1]?.body).toEqual({ default_repository: null });
});

test("API client sends architecture source requests to their routes", async () => {
  // `/api/v2` lists sources one project at a time, so every project's list is the projects'
  // list read first, then each project's own.
  serve("get", "/api/v2/projects", {
    ...emptyPage,
    items: [schemaListItem("/api/v2/projects", 1, { key: "CORE", name: "Core" }) as never],
    total: 1,
  });
  serve("get", "/api/v2/projects/{key}/architecture-sources", emptyPage);
  serve(
    "put",
    "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
    schemaAnswer("put", "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}") as never
  );
  serve("post", "/api/v2/projects/{key}/architecture-syncs", emptyPage);
  serve("delete", "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}", undefined);
  const settingsApi = createApiClient();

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

  const requests = received();
  expect(requests.map(({ method, path }) => [method, path])).toEqual([
    ["GET", "/api/v2/projects"],
    ["GET", "/api/v2/projects/CORE/architecture-sources"],
    ["GET", "/api/v2/projects/CORE/architecture-sources"],
    ["PUT", "/api/v2/projects/CORE/architecture-sources/legion/arch"],
    ["POST", "/api/v2/projects/CORE/architecture-syncs"],
    ["DELETE", "/api/v2/projects/CORE/architecture-sources/acme/infra"],
  ]);
  // The repository is the address; the body carries only the branch.
  expect(requests[3]?.body).toEqual({ branch: "main" });
  // A sync names the one repository it imports.
  expect(requests[4]?.body).toEqual({ repos: ["legion/arch"] });
});

test("API client sends project default assignee requests to their routes", async () => {
  serve(
    "patch",
    "/api/v2/projects/{key}",
    schemaAnswer("patch", "/api/v2/projects/{key}") as never
  );
  const settingsApi = createApiClient();

  await settingsApi.listProjectDefaultAssignees();
  await settingsApi.putProjectDefaultAssignee("CORE", "alice@example.com", keyed("put-1"));

  const requests = received();
  expect(requests.map(({ method, path, query }) => [method, path, query])).toEqual([
    ["GET", "/api/v2/projects", { include: "default_assignee" }],
    ["PATCH", "/api/v2/projects/CORE", {}],
  ]);
  // The write always names a person: no body of this route clears a default.
  expect(requests[1]?.body).toEqual({
    default_assignee: "alice@example.com",
  });
});

test("API client sends inline artifacts as JSON", async () => {
  serve("post", "/api/v2/issues/{key}/artifacts", uploadedArtifact());
  const api = createApiClient();

  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      content: "# Draft",
      name: "spec.md",
      summary: "Initial",
    },
    keyed("upload-1")
  );

  const [request] = received();
  expect(received().map(({ method, path }) => [method, path])).toEqual([
    ["POST", "/api/v2/issues/CORE-1/artifacts"],
  ]);
  // Every request the page makes carries `Dispatch-Trees: 1`, which is how the server is asked
  // for the reading it made of each stored text in its answer (`api/display_trees.go`).
  expect(request?.headers).toMatchObject({
    "content-type": "application/json",
    "dispatch-trees": "1",
    "idempotency-key": "upload-1",
  });
  expect(request?.body).toEqual({
    content: "# Draft",
    name: "spec.md",
    summary: "Initial",
  });
});

test("API client reads the text routes under Dispatch-Asks and no other route", async () => {
  // A document's list row at the slug, which the list reads of the owner's documents answer; the
  // document's own read answers the same members.
  const doc = artifact({
    kind: "doc",
    markdown: "",
    name: "Doc",
    slug: "spec",
    token: "t",
    version: 1,
  });
  serve("get", "/api/v2/artifacts/{id}", doc);
  serve("get", "/api/v2/issues/{key}/artifacts", { ...emptyPage, items: [doc], total: 1 });
  serve("get", "/api/v2/projects/{key}/artifacts", {
    ...emptyPage,
    items: [{ ...doc, issue_key: null, slug: "guide-md" }],
    total: 1,
  });
  const api = createApiClient();

  await api.getArtifactText("artifact-1");
  await api.ownerArtifactText({ issue: "CORE-1" }, "spec");
  await api.ownerArtifactText({ project: "CORE" }, "guide-md");
  await api.getArtifact("artifact-1");

  // The page reads each ask's state and answer from a text route's `asks`, so its reads of those
  // routes send `Dispatch-Asks: 1` and are served markdown with none of an ask block's
  // server-owned attributes (`contracts.DispatchAsksHeader`, generated from
  // `DISPATCH_ASKS_HEADER`); no other read sends it.
  expect(
    received().map(({ headers, path, query }) => ({
      asks: headers["dispatch-asks"] as string | undefined,
      path,
      query,
      trees: headers["dispatch-trees"],
    }))
  ).toEqual([
    { asks: "1", path: "/api/v2/artifacts/artifact-1", query: { include: "text" }, trees: "1" },
    {
      asks: "1",
      path: "/api/v2/issues/CORE-1/artifacts",
      query: { include: "text", slug: "spec" },
      trees: "1",
    },
    {
      asks: "1",
      path: "/api/v2/projects/CORE/artifacts",
      query: { include: "text", issue: "none", slug: "guide-md" },
      trees: "1",
    },
    { asks: undefined, path: "/api/v2/artifacts/artifact-1", query: {}, trees: "1" },
  ]);
});

// A document with no version yet answers its text and token with no `version` (which the client
// reads as `null`; `include=text` gives each document's row its text), so it is the base an upload
// of the same name replaces and no `NOT_DOCUMENT`; a file or a picture carries no text.
test("an owner's document with no version yet reads as a document, and a file does not", async () => {
  serve("get", "/api/v2/issues/{key}/artifacts", {
    ...emptyPage,
    items: [
      artifact({
        kind: "doc",
        latest_version: 0,
        latest_version_at: null,
        latest_version_size: 0,
        markdown: "# New",
        name: "new.md",
        slug: "new",
        token: "t-1",
        version_count: 0,
      }),
    ],
    total: 1,
  });
  serve("get", "/api/v2/projects/{key}/artifacts", {
    ...emptyPage,
    items: [artifact({ issue_key: null, kind: "file", name: "chart.png", slug: "chart-png" })],
    total: 1,
  });
  const api = createApiClient();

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
  serve("get", "/api/v2/issues", emptyPage);
  serve("get", "/api/v2/issues/{key}/events", emptyPage);
  serve("get", "/api/v2/issues/{key}/comments", emptyPage);
  const api = createApiClient();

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

  expect(received().map(({ path, query }) => [path, query])).toEqual([
    [
      "/api/v2/issues",
      {
        label: ["frontend", "docs"],
        open: "true",
        parent: "CORE-1",
        pinned: "true",
        project: "CORE",
        status: "in progress",
        updated_from: "2026-09-10T12:00:00Z",
      },
    ],
    ["/api/v2/issues/CORE-1/events", { after: "3", limit: "20" }],
    ["/api/v2/issues/CORE-1/events", { before: "40", sort: "-seq" }],
    ["/api/v2/issues/CORE-1/events", { ids: ["42", "10"] }],
    ["/api/v2/issues/CORE-1/comments", { artifact: "spec" }],
  ]);
});

// `/api/v2` searches on one route, whatever the search narrows by: each filter is a query key of
// its own, `project` repeated for each project and `from` bounding the rows' update.
test("API client searches with the documented query parameters", async () => {
  serve("get", "/api/v2/search-results", schemaAnswer("get", "/api/v2/search-results") as never);
  const api = createApiClient();

  await api.search("astrolabe");
  await api.search("astrolabe", { project: ["LEGION", "CORE"], limit: 5, offset: 10 });
  await api.search("astrolabe", { status: "in_progress" });
  await api.search("astrolabe", { number_project: "INFRA", keywords_only: true });
  await api.search("astrolabe", { author: "sami@example.com", from: "2026-11-01T00:00:00Z" });

  expect(received().map(({ path, query }) => [path, query])).toEqual([
    ["/api/v2/search-results", { q: "astrolabe" }],
    [
      "/api/v2/search-results",
      { limit: "5", offset: "10", project: ["LEGION", "CORE"], q: "astrolabe" },
    ],
    ["/api/v2/search-results", { q: "astrolabe", status: "in_progress" }],
    ["/api/v2/search-results", { keywords_only: "true", number_project: "INFRA", q: "astrolabe" }],
    [
      "/api/v2/search-results",
      { author: "sami@example.com", from: "2026-11-01T00:00:00Z", q: "astrolabe" },
    ],
  ]);
});

test("API client reaches project artifact and owner-scoped document endpoints", async () => {
  serve("get", "/api/v2/projects/{key}/artifacts", ({ query }) =>
    // A slug read is the project's list narrowed to the one document the slug names.
    query.slug !== undefined
      ? { ...emptyPage, items: [artifact({ id: "artifact-1", issue_key: null })], total: 1 }
      : emptyPage
  );
  serve(
    "post",
    "/api/v2/projects/{key}/artifacts",
    uploadedArtifact({ artifact: artifact({ issue_key: null }) })
  );
  serve("get", "/api/v2/issues/{key}", issue());
  serve("get", "/api/v2/artifacts/{id}/asks", emptyPage);
  serve(
    "post",
    "/api/v2/artifacts/{id}/asks",
    schemaAnswer("post", "/api/v2/artifacts/{id}/asks") as never
  );
  serve("get", "/api/v2/artifacts/{id}/comments", emptyPage);
  serve(
    "post",
    "/api/v2/artifacts/{id}/comments",
    schemaAnswer("post", "/api/v2/artifacts/{id}/comments") as never
  );
  serve("get", "/api/v2/artifacts/{id}", artifact({ blocks: [] }));
  serve(
    "get",
    "/api/v2/issues/{key}/references",
    schemaAnswer("get", "/api/v2/issues/{key}/references") as never
  );
  const api = createApiClient();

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

  const requests = received();
  expect(requests.map(({ method, path, query }) => [method, path, query])).toEqual([
    ["GET", "/api/v2/projects/CORE/artifacts", {}],
    ["GET", "/api/v2/projects/CORE/artifacts", { issue: "none" }],
    ["POST", "/api/v2/projects/CORE/artifacts", {}],
    ["GET", "/api/v2/projects/CORE/artifacts", { issue: "none", slug: "design-notes" }],
    ["GET", "/api/v2/issues/CORE-1", {}],
    ["GET", "/api/v2/artifacts/artifact-1/asks", { state: "open" }],
    ["POST", "/api/v2/artifacts/artifact-1/asks", {}],
    ["GET", "/api/v2/artifacts/artifact-1/comments", {}],
    ["POST", "/api/v2/artifacts/artifact-1/comments", {}],
    ["GET", "/api/v2/artifacts/artifact-1", { include: "blocks" }],
    ["GET", "/api/v2/issues/CORE-1/references", {}],
  ]);
  expect(requests[2]?.body).toEqual({
    content: "# Design notes\n",
    name: "Design notes",
  });
});

test("a slug that names no document of a project is refused as the document's own read refuses it", async () => {
  serve("get", "/api/v2/projects/{key}/artifacts", emptyPage);
  const api = createApiClient();

  await expect(api.getProjectArtifact("CORE", "gone")).rejects.toMatchObject({
    code: "ARTIFACT_NOT_FOUND",
    status: 404,
  });
});

test("API client reaches an agent conversation's artifacts under the agent's session", async () => {
  const shot = artifact({
    id: "artifact-9",
    issue_key: null,
    kind: "file",
    name: "shot.png",
    project: "",
    session_id: "ses/1",
    slug: "shot-png",
  });
  serve("post", "/api/v2/agents/{session_id}/artifacts", uploadedArtifact({ artifact: shot }));
  serve("get", "/api/v2/agents/{session_id}/artifacts", {
    ...emptyPage,
    items: [shot],
    total: 1,
  });
  const api = createApiClient();

  await api.uploadArtifact(
    { session: "ses/1" },
    { file: new File(["png"], "shot.png", { type: "image/png" }), name: "shot.png" },
    keyed("upload-1")
  );
  expect(await api.getAgentArtifact("ses/1", "shot-png")).toEqual(shot);

  expect(received().map(({ method, path, query }) => [method, path, query])).toEqual([
    ["POST", "/api/v2/agents/ses%2F1/artifacts", {}],
    ["GET", "/api/v2/agents/ses%2F1/artifacts", { slug: "shot-png" }],
  ]);
});

test("API client exposes response status and server error code on failure", async () => {
  serveError("patch", "/api/v2/issues/{key}", 409, {
    code: "ISSUE_CLOSED",
    error: "Issue is closed",
  });
  const api = createApiClient();

  await expect(
    api.patchIssue("CORE-1", { title: "Reopen" }, keyed("write-1"))
  ).rejects.toMatchObject({
    code: "ISSUE_CLOSED",
    message: "Issue is closed",
    status: 409,
  });
});

test("isUnauthorized distinguishes a 401 from a transient 5xx failure", async () => {
  const api = createApiClient();
  serveError(
    "get",
    "/auth/whoami",
    401,
    { code: "NO_IDENTITY", error: "no identity" },
    { once: true }
  );
  serveError(
    "get",
    "/auth/whoami",
    503,
    { code: "SIGNIN_UNAVAILABLE", error: "unavailable" },
    { once: true }
  );

  const unauthorizedError = await outcome(api.whoAmI());
  const serverErrorResult = await outcome(api.whoAmI());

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
  const api = createApiClient();
  const answered = async (status: number, code: string, retryAfter?: string) => {
    serveError(
      "get",
      "/auth/whoami",
      status,
      { code, error: "not now" },
      {
        ...(retryAfter === undefined ? {} : { headers: { "Retry-After": retryAfter } }),
        once: true,
      }
    );
    return outcome(api.whoAmI());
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
    const api = createApiClient();
    serveError(
      "get",
      "/auth/whoami",
      401,
      { code: "NO_IDENTITY", error: "no identity" },
      { once: true }
    );
    serveError(
      "get",
      "/auth/whoami",
      503,
      { code: "SIGNIN_UNAVAILABLE", error: "unavailable" },
      { once: true }
    );
    serveError("get", "/api/v2/credential-grants", 404, {
      code: "FEATURE_OFF",
      error: "not configured",
    });
    serveError("get", "/api/v2/artifacts/{id}", 409, {
      code: "DOC_SCHEMA",
      error:
        "document is outside the Proof schema. A replacement from markdown discards every part of the document's current content that the markdown leaves out. A person decides whether to replace the document",
    });
    serveError("get", "/api/v2/deploy-runs/{id}", 404, {
      code: "DELIVERY_NOT_CONFIGURED",
      error: "delivery is not configured",
    });
    serveError("get", "/api/v2/issues/{key}/references", 503, {
      code: "REFERENCES_TIMEOUT",
      error: "the issue's reference closure ran past its 2s bound",
    });
    serveError("get", "/api/v2/search-results", 503, {
      code: "SEARCH_TIMEOUT",
      error:
        "the search statement ran past its 15s bound, so nothing was found; try again later or narrow the query",
    });

    const unauthorizedError = await outcome(api.whoAmI());
    const serverErrorResult = await outcome(api.whoAmI());
    const [
      featureOffError,
      documentSchemaError,
      deliveryUnsetError,
      referencesTimeoutError,
      searchTimeoutError,
    ] = await Promise.all([
      outcome(api.getCredentialGrants()),
      outcome(api.getArtifactText("artifact-1")),
      // The run route answers 404 DELIVERY_NOT_CONFIGURED while no settings row exists.
      outcome(api.getDeliveryRun(7)),
      outcome(api.getIssueReferences("CORE-1")),
      outcome(api.search("astrolabe")),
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
  const api = createApiClient();
  const refusal = async (headers: Record<string, string>) => {
    serveError(
      "get",
      "/auth/whoami",
      503,
      { code: "OVERLOADED", error: "busy" },
      { headers, once: true }
    );
    return outcome(api.whoAmI());
  };

  const seconds = await refusal({ "Retry-After": "2" });
  const date = await refusal({ "Retry-After": "Wed, 21 Oct 2026 07:28:00 GMT" });
  const junk = await refusal({ "Retry-After": "-1" });
  const none = await refusal({});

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
    serveError("get", "/api/v2/artifacts/{id}", 409, {
      code: "DOC_NEWER_CONTENT",
      error:
        "this Dispatch process's build cannot read an element of this document. Try again in one minute.",
    });
    const newer = createApiClient();
    const newerError = await outcome(newer.getArtifactText("artifact-1"));

    expect(isDocumentNewerContent(newerError)).toBe(true);
    expect(isDocumentSchemaError(newerError)).toBe(false);
    expect(isRetryableQueryError(newerError)).toBe(true);
  }
);

test(
  "the production retry policy issues one credential request when the broker is unconfigured, " +
    "not three (every query shares this policy from main.tsx)",
  async () => {
    serveError("get", "/api/v2/credential-grants", 404, {
      code: "FEATURE_OFF",
      error: "not configured",
    });
    const client = createApiClient();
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
      expect(received({ route: "/api/v2/credential-grants" })).toHaveLength(1);
    } finally {
      queryClient.clear();
    }
  }
);

test("API client reaches every remaining documented endpoint", async () => {
  serveAllClientRoutes();
  serve("get", "/api/v2/artifacts/{id}", artifact({ markdown: "", token: "t", version: 1 }));
  serveBody("get", "/api/v2/artifacts/{id}/versions/{number}", {
    body: "# Notes\n",
    contentType: "text/markdown",
  });
  serveGitHub("repos/acme/dispatch/pulls/8", pullRequest());
  const api = createApiClient();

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
  await api.githubRest("repos/acme/dispatch/pulls/8");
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

  const requests = received();
  expect(
    requests.map(({ method, path, query }) => {
      const url = urlOf({ path, query });
      return [method, `${url.pathname}${url.search}`];
    })
  ).toEqual([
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
    ["GET", "/api/github/rest/repos/acme/dispatch/pulls/8"],
    ["GET", "/api/v2/settings/delivery"],
    ["PUT", "/api/v2/settings/delivery"],
  ]);
  // Each state route carries the state it moves to: a resolve, an accept and a reject of a
  // comment are one route apart only by their body.
  expect(
    requests
      .filter(({ path }) => path === "/api/v2/comments/comment-1/state")
      .map(({ body }) => body)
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
  serve("get", "/api/v2/issues/{key}/handoffs", { ...emptyPage, items: [summary], total: 1 });
  serve("get", "/api/v2/handoffs/{id}", handoff);
  const api = createApiClient();

  expect(await api.listHandoffs("CORE-1")).toEqual([summary]);
  expect(await api.getHandoff("handoff/1")).toEqual(handoff);
  expect(received().map(({ method, path }) => [method, path])).toEqual([
    ["GET", "/api/v2/issues/CORE-1/handoffs"],
    ["GET", "/api/v2/handoffs/handoff%2F1"],
  ]);
});

// Every write in `/api/v2` carries its `Idempotency-Key`, so `keepalive` is set only when the
// page is going (`pagehide` until `pageshow`) and the write has no body or a JSON body under
// `maxKeepaliveBodyBytes`. `setup.ts` resets `pageGoing` after each row (`resetPageGoing`), and
// the row itself fires `pageshow` so it leaves no state behind either way. Bun 1.4.4's `Request`
// does not implement `keepalive`, so MSW's `FetchInterceptor` drops `init.keepalive`; this row
// observes `init?.keepalive` on a pass-through wrapper around `fetch`, giving no Dispatch answer
// of its own so every response still comes from and is checked by the fake server.
test("API client keeps only small writes alive while the page is going", async () => {
  serve(
    "put",
    "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
    schemaAnswer("put", "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}") as never
  );
  serve("delete", "/api/v2/me/agent-tokens/{id}", undefined);
  serve(
    "post",
    "/api/v2/me/agent-tokens",
    schemaAnswer("post", "/api/v2/me/agent-tokens") as never
  );
  const keepalives: (boolean | undefined)[] = [];
  const keepaliveObserver: FetchImplementation = (input, init) => {
    keepalives.push(init?.keepalive);
    return fetch(input, init);
  };
  const api = createApiClient(keepaliveObserver);
  const oversizedBranch = "b".repeat(65 * 1024);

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
    await api.putArchitectureSource(
      "CORE",
      "legion/arch",
      { branch: oversizedBranch },
      keyed("put-3")
    );
  } finally {
    window.dispatchEvent(new Event("pageshow"));
  }

  // Page back (`pageshow`): no write carries `keepalive` again.
  await api.putArchitectureSource("CORE", "legion/arch", { branch: "main" }, keyed("put-4"));
  await api.revokeAgentToken("token-1", keyed("delete-3"));
  await api.createAgentToken({ name: "planner" }, keyed("post-3"));

  const [idlePut, idleDelete, idlePost, goingPut, goingDelete, goingPost, oversizedPut] =
    received();

  expect(idlePut?.method).toBe("PUT");
  expect(idleDelete?.method).toBe("DELETE");
  expect(idlePost?.method).toBe("POST");
  expect(keepalives.slice(0, 3)).toEqual([undefined, undefined, undefined]);

  expect(goingPut?.method).toBe("PUT");
  expect(goingDelete?.method).toBe("DELETE");
  expect(goingDelete?.body).toBeUndefined();
  expect(goingPost?.method).toBe("POST");
  expect(keepalives.slice(3, 6)).toEqual([true, true, true]);

  expect(oversizedPut?.method).toBe("PUT");
  expect(new TextEncoder().encode(JSON.stringify(oversizedPut?.body)).byteLength).toBeGreaterThan(
    64 * 1024
  );
  expect(keepalives[6]).toBeUndefined();

  expect(keepalives.slice(7, 10)).toEqual([undefined, undefined, undefined]);
});

// W38. Every write the page makes is one write of the store, which hands it the bounds of its
// press - the key it is kept under, and the login that pressed it (`Dispatch-Login`) - so a client
// method called bare, as the Conversation's read mark once was, does not type-check.
test("a write without its press's bounds does not type-check", () => {
  const api = createApiClient();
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
  serveAllClientRoutes();
  const api = createApiClient();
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
    const before = received().length;
    // A read the census's answer does not fit throws; only the requests it made are judged.
    await calledWith(api, name, anything);
    const made = received().slice(before);
    if (made.length === 0) silent.push(name);
    const writes = made
      .filter(({ method }) => method !== "GET")
      .map(({ headers, idempotencyKey, method, path }) => ({
        key: idempotencyKey ?? null,
        login: headers["dispatch-login"] ?? null,
        method,
        path,
      }));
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
      "`/issues/{key}/decisions`: the sections of decisions.md in document order; a write to the " +
      "document moves, adds or removes a section. The route takes no `as_of`",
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

/** The instant the census's fake server names in `Dispatch-As-Of` on each answer at the present of
 *  a route that takes `as_of`. */
const CENSUS_INSTANT = "2026-12-01T05:00:00.123456Z";

function firstQueryValue(value: string | string[] | undefined): string | null {
  if (value === undefined) return null;
  return Array.isArray(value) ? (value[0] ?? null) : value;
}

/** Serves `route` on the fake server as `script` says, with contract-valid items synthesized from
 *  `dispatch-openapi-v2.json` and checked on every response. */
function serveScriptedRoute(route: ReadRoute, script: PageScript): void {
  const passes = new Map<string, number>();
  serveDynamic("get", route.route as PathsOf<"get">, ({ path, query }) => {
    const params = query as Readonly<Record<string, string | string[] | undefined>>;
    const offset = Number(firstQueryValue(params.offset) ?? "0");
    const after = firstQueryValue(params.after);
    const cut = firstQueryValue(params.as_of);
    if (offset === 0 && after === null) {
      passes.set(path, (passes.get(path) ?? 0) + 1);
    }
    const page = script({ after, asOf: cut, offset, pass: passes.get(path) ?? 1 });
    if (page.refusal !== undefined) {
      const body =
        page.refusedKey === undefined
          ? { code: page.refusal, error: "the route does not answer this as_of" }
          : {
              code: page.refusal,
              declared: ["after", "as_of", "limit", "offset"],
              error: `this route does not declare the query key "${page.refusedKey}"; it declares after, as_of, limit, offset`,
              key: page.refusedKey,
            };
      return { body: body as never, status: 400 };
    }
    const headers: Record<string, string> = {};
    if (route.asOf) {
      const named = page.named === undefined ? (cut ?? CENSUS_INSTANT) : page.named;
      if (named !== null) headers["Dispatch-As-Of"] = named;
      if (page.absent !== undefined && page.absent.length > 0) {
        headers["Dispatch-As-Of-Absent"] = page.absent.join(",");
      }
    }
    const items = page.rows.map((row) =>
      typeof row === "number"
        ? schemaListItem(route.route, row)
        : schemaListItem(route.route, 1, row as Record<string, unknown>)
    );
    const body = schemaAnswer("get", route.route as PathsOf<"get">, {
      items,
      limit: page.limit,
      offset,
      total: page.total,
    });
    return {
      body: body as never,
      ...(Object.keys(headers).length > 0 ? { headers } : {}),
      status: 200,
    };
  });
}

/** Serves every client route on the fake server, with each GET of a list route in `routes`
 *  answered as `script` says (`serveScriptedRoute`). */
function serveScriptedDispatch(routes: readonly ReadRoute[], script: PageScript): void {
  serveAllClientRoutes();
  for (const route of routes) {
    if (route.list) serveScriptedRoute(route, script);
  }
}

/**
 * Every read of a list route reads the whole list, over every method the client has
 * (`clientMethods`), each called with the stand-in argument as the keyed-write census calls it.
 * The census's Dispatch answers each GET of a list route of the `/api/v2` document with a page of
 * one row, `limit` 1, and a `total` of `WHOLE_LIST_TOTAL`: no `offset`, or `offset` 0, gets the
 * first row, `offset` 1 the second, and a later one none.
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
  serveScriptedDispatch(routes, STEADY);
  const api = createApiClient();
  const anything = standIn([]);
  const problems: string[] = [];
  let readers = 0;
  for (const name of clientMethods(api)) {
    const before = received().length;
    const settled = await calledWith(api, name, anything);
    const reads = received()
      .slice(before)
      .filter(({ method }) => method === "GET")
      .map(urlOf);
    if (reads.length > 0) readers += 1;
    problems.push(
      ...everyRowProblems(name, reads, routes, settled, Object.hasOwn(PAGED_BY_ITS_VIEW, name))
    );
  }
  // The census went through the client's reads, not a handful.
  expect(readers).toBeGreaterThan(60);
  expect(problems).toEqual([]);
});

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
  targetRoute: ReadRoute,
  instant: { read: InstantRead; route: ReadRoute } | undefined
): Promise<string[]> {
  const api = createApiClient();
  const problems: string[] = [];
  for (const [script, run] of censusScripts(instant, "/items/*/question")) {
    forgetServedAnswers();
    serveScriptedRoute(targetRoute, run);
    const settled = await calledWith(api, name, standIn([]));
    const sent = received({ method: "get" })
      .map(urlOf)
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
 * that does. The census's Dispatch (`serveScriptedRoute`) answers each page of a route that takes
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
  const api = createApiClient();
  const problems: string[] = [];
  const read = new Set<string>();
  const methods = clientMethods(api);
  const discovered: { lists: URL[]; name: string }[] = [];
  serveScriptedDispatch(routes, STEADY);
  for (const name of methods) {
    if (Object.hasOwn(PAGED_BY_ITS_VIEW, name) || Object.hasOwn(COMPOSED_OF_WHOLE_LISTS, name)) {
      continue;
    }
    const before = received().length;
    await calledWith(api, name, standIn([]));
    const lists = received()
      .slice(before)
      .filter(({ method }) => method === "GET")
      .map(urlOf)
      .filter(({ pathname }) => routeOf(routes, pathname)?.list === true);
    if (lists.length > 0) discovered.push({ lists, name });
  }
  for (const { lists, name } of discovered) {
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
    if (entry.how !== "after" && route !== undefined) {
      problems.push(
        ...(await censusReadProblems(
          name,
          entry.how,
          routes,
          route,
          instant !== undefined ? { read: instant, route } : undefined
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

const AGENTS_ROUTE = routeOf(v2ReadRoutes(), "/api/v2/agents");

/** What a read of the agents list sent and kept under `script`: each request, and the session ids
 *  it answered or what it threw. */
async function readAgents(script: PageScript) {
  forgetServedAnswers();
  if (AGENTS_ROUTE === undefined) throw new Error("/api/v2/agents missing from OpenAPI document");
  serveScriptedRoute(AGENTS_ROUTE, script);
  let sessions: string[] | undefined;
  let error: unknown;
  try {
    sessions = (await createApiClient().listAgents()).map(({ session_id }) => session_id);
  } catch (thrown) {
    error = thrown;
  }
  return {
    error,
    sent: received({ route: "/api/v2/agents" }).map((request) => sentOf(urlOf(request))),
    sessions,
  };
}

/**
 * The agents list is read by position: a log on the session id, so each page after the first
 * sends `after` with the last session id the read holds and `offset` 0, and the read ends on a page
 * that comes back short. Sessions that join or leave move no later page, so the read holds no count
 * against `total` (a total that changes from page to page is no reason to read again) and reads
 * nothing again.
 */
test("the agents list is read by the last session id it holds, to a short page", async () => {
  // A page of one session, full, then another, then none: the total counts what the position
  // selects, so it falls as the read goes on.
  const byOne = await readAgents(({ after }) =>
    after === null
      ? { limit: 1, rows: [1], total: 2 }
      : after === "row-1"
        ? { limit: 1, rows: [2], total: 1 }
        : { limit: 1, rows: [], total: 0 }
  );
  expect(byOne.error).toBeUndefined();
  expect(byOne.sent).toEqual([
    FIRST,
    "offset=0 as_of=- after=row-1",
    "offset=0 as_of=- after=row-2",
  ]);
  expect(byOne.sessions).toEqual(["row-2", "row-1"]);

  // A page that holds fewer rows than its limit is the last, whatever the total says.
  const short = await readAgents(({ after }) =>
    after === null ? { limit: 2, rows: [1, 2], total: 9 } : { limit: 2, rows: [3], total: 9 }
  );
  expect(short.error).toBeUndefined();
  expect(short.sent).toEqual([FIRST, "offset=0 as_of=- after=row-2"]);
  expect(short.sessions).toEqual(["row-3", "row-2", "row-1"]);
});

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
  const read = await readAgents(({ after }) =>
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
  expect(read.error).toBeUndefined();
  expect(read.sessions).toEqual(["c", "a", "b"]);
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

test("API client exposes the mark Dispatch holds with a stale mark's write", async () => {
  const staleMark = markOf("issue", "CORE-1", {
    last_read_seq: 0,
    pinned: false,
    pinned_items: ["event:1"],
    seq: 2,
  });
  serveError("patch", "/api/v2/me/marks/{kind}/{id}", 409, {
    code: "STATE_STALE",
    error: "the mark was updated by another write",
    state: staleMark,
  });
  const api = createApiClient();

  const error = await outcome(
    api.putIssueState("CORE-1", { pinned_items: ["event:1"], seq: 1 }, keyed("put-1"))
  );

  expect(error).toMatchObject({ code: "STATE_STALE", state: staleMark, status: 409 });
});
