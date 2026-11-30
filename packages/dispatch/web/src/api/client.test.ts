import { expect, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE, type Sleep, sleep } from "@legion/contracts";

import { keptRequest, requestFrom } from "../features/writes/write-storage";
import { ApiError, createApiClient, type FetchImplementation, isNoRoute } from "./client";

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

test("the decisions read follows the Decisions tree view's cursor", async () => {
  const stub = scriptedFetch([
    () => Response.json({ nodes: [], tuples: [], cursor: "page-2" }),
    () => Response.json({ nodes: [], tuples: [], cursor: null }),
  ]);
  const api = createApiClient(stub.fetch);

  expect((await api.getIssueDecisions("CORE-1")).entries).toEqual([]);
  expect(stub.requests.map(({ path }) => path)).toEqual([
    "/api/v1/issues/CORE-1/tree?view=decisions",
    "/api/v1/issues/CORE-1/tree?view=decisions&cursor=page-2",
  ]);
});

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

/** The request header a change write of Graph names its write by, as Dispatch reads it
 *  (`WRITE_KEY_HEADER`). */
const WRITE_KEY = "Dispatch-Write-Key";

/** The key the write store minted for a write when the person acted, as `Writes.run` hands it to
 *  `send` on each attempt of the write. */
const KEY_OF_WRITE = "0193f0a2-7c4e-7b1d-8a2f-5e6d7c8b9a01";

/** The route of one node's move and of its delete. */
const NODE_PATH = "/api/v1/issues/CORE-1/nodes/CORE-1%2Fspec%23s1";

/** The header `name` of the request `at` of `requests`, what a scripted fetch was sent, as it went
 *  out; null where it went with none. */
function headerAt(
  requests: readonly { readonly init: RequestInit | undefined }[],
  at: number,
  name: string
): string | null {
  return new Headers(requests[at]?.init?.headers).get(name);
}

// A change write of Graph marks the events it causes: a PATCH that marks events sends the write's
// key under Dispatch-Write-Key, the very key it goes under as its Idempotency-Key.
test("a marked PATCH sends the write's key under Dispatch-Write-Key", async () => {
  const stub = scriptedFetch([
    () => Response.json({ after: null, parent: "CORE-1", placement_seq: 2 }),
  ]);
  const api = createApiClient(stub.fetch);
  await api.send(
    {
      body: { after: null, parent: "CORE-1" },
      marksEvents: true,
      method: "PATCH",
      path: NODE_PATH,
    },
    { key: KEY_OF_WRITE }
  );
  expect(headerAt(stub.requests, 0, WRITE_KEY), "the PATCH named no write").toBe(KEY_OF_WRITE);
  expect(headerAt(stub.requests, 0, "Idempotency-Key")).toBe(KEY_OF_WRITE);
});

// A DELETE goes under no Idempotency-Key, and one that marks events names its write all the same.
test("a marked DELETE sends the write's key under Dispatch-Write-Key", async () => {
  const stub = scriptedFetch([() => Response.json({ count: 2 })]);
  const api = createApiClient(stub.fetch);
  await api.send(
    { marksEvents: true, method: "DELETE", path: `${NODE_PATH}?expected_count=2` },
    { key: KEY_OF_WRITE }
  );
  expect(headerAt(stub.requests, 0, WRITE_KEY), "the DELETE named no write").toBe(KEY_OF_WRITE);
  expect(headerAt(stub.requests, 0, "Idempotency-Key"), "the DELETE took a key").toBeNull();
});

// A write of any method that marks no events, as every write of today's page is, sends no
// Dispatch-Write-Key; the same request marked sends one.
test("an unmarked write sends no Dispatch-Write-Key", async () => {
  const methods = ["DELETE", "PATCH", "POST", "PUT"] as const;
  const stub = scriptedFetch([...methods, "PATCH"].map(() => () => Response.json({})));
  const api = createApiClient(stub.fetch);
  for (const method of methods) await api.send({ method, path: NODE_PATH }, { key: KEY_OF_WRITE });
  await api.send({ marksEvents: true, method: "PATCH", path: NODE_PATH }, { key: KEY_OF_WRITE });
  for (const [at, method] of methods.entries()) {
    expect(headerAt(stub.requests, at, WRITE_KEY), `the unmarked ${method}`).toBeNull();
  }
  expect(headerAt(stub.requests, methods.length, WRITE_KEY), "the marked one").toBe(KEY_OF_WRITE);
});

// A write kept for a reload keeps no mark (`write-storage.ts`' `keptRequest`): the request a reload
// makes again from it sends no Dispatch-Write-Key, though the write as it was made sent one, and
// its precondition goes with it as before.
test("a kept request drops the mark", async () => {
  const request = {
    body: { after: null, parent: "CORE-1" },
    headers: { "If-Match": '"7"' },
    marksEvents: true,
    method: "PATCH",
    path: NODE_PATH,
  } as const;
  const kept = keptRequest(request);
  expect(kept, "the kept request holds more than the request's own parts").toEqual({
    body: request.body,
    headers: request.headers,
    method: "PATCH",
    path: NODE_PATH,
  });
  const again = requestFrom(JSON.parse(JSON.stringify(kept)));
  if (again === undefined) throw new Error("the kept request was not made again");
  const stub = scriptedFetch([() => Response.json({}), () => Response.json({})]);
  const api = createApiClient(stub.fetch);
  await api.send(request, { key: KEY_OF_WRITE });
  await api.send(again, { key: KEY_OF_WRITE });
  expect(headerAt(stub.requests, 0, WRITE_KEY), "the write as it was made").toBe(KEY_OF_WRITE);
  expect(headerAt(stub.requests, 1, WRITE_KEY), "the write a reload made again").toBeNull();
  expect(headerAt(stub.requests, 1, "If-Match"), "the kept precondition").toBe('"7"');
});
