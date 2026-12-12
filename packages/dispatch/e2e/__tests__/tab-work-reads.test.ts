import { expect, jest, spyOn, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { turn as nextTurn } from "@legion/test-fixtures/fake-clock";

import * as api from "../api";
import { withinDeadline } from "../tab-work/bounds";
import {
  answerDigest,
  answersDiffer,
  compareRoute,
  doubleRead,
  LOG_POSITION_FIELDS,
  leftOutLines,
  operationNamed,
  parseReadKey,
  pathOf,
  readAnswer,
  readKey,
  requestKind,
  routeOf,
  type TabAnswer,
  VOLATILE_FIELDS,
} from "../tab-work/reads";

// The reads of the tab-work measure, without a browser: what a shown read's key is, which
// request is which kind, and the compare that says whether a window's event changed a read. The
// answers of `fixtures/tab-work/answers/` are the real server's (`e2e/tools/capture-live.ts`); each
// file's name says how the compare must judge its two answers.

const ORIGIN = "http://127.0.0.1:4100";
const answersDir = new URL("./fixtures/tab-work/answers/", import.meta.url);

interface CapturedPair {
  readonly read: string;
  readonly between: string;
  readonly first: TabAnswer;
  readonly second: TabAnswer;
}

function capturedPair(name: string): CapturedPair {
  return JSON.parse(readFileSync(new URL(name, answersDir), "utf8")) as CapturedPair;
}

test("a shown read's key is its method, its path and its query sorted by name and then value", () => {
  const key = readKey(
    "get",
    new URL(`${ORIGIN}/api/v1/issues?status=open&project=SHAPE&label=b&label=a`)
  );
  expect(key).toBe("GET /api/v1/issues?label=a&label=b&project=SHAPE&status=open");
  expect(readKey("GET", new URL(`${ORIGIN}/api/v1/issues?project=SHAPE&status=open`))).toBe(
    readKey("GET", new URL(`${ORIGIN}/api/v1/issues?status=open&project=SHAPE`))
  );
  expect(readKey("GET", new URL(`${ORIGIN}/auth/whoami`))).toBe("GET /auth/whoami");
  const parsed = parseReadKey("GET /api/v1/issues/SHAPE-1/comments?limit=50");
  expect(parsed.method).toBe("GET");
  expect(parsed.url.searchParams.get("limit")).toBe("50");
  expect(parsed.route).toBe("/api/v1/issues/{key}/comments");
});

test("a request is a Dispatch route, a sign-in route, a GitHub read, a socket, the app or elsewhere", () => {
  const kind = (path: string) => requestKind(new URL(path, ORIGIN), ORIGIN);
  expect(kind("/api/v1/issues/SHAPE-1")).toBe("dispatch");
  expect(kind("/api/v2/asks?state=open")).toBe("dispatch");
  expect(kind("/auth/whoami")).toBe("auth");
  expect(kind("/api/github/rest/repos/acme/widgets/pulls/1")).toBe("github");
  expect(kind("/ws/live")).toBe("socket");
  expect(kind("/assets/index-abc.js")).toBe("page");
  expect(requestKind(new URL("https://fonts.example/a.woff2"), ORIGIN)).toBe("elsewhere");
});

test("a route is named by the committed OpenAPI entries' template and operation id, a literal over a parameter", () => {
  expect(routeOf("GET", "/api/v1/issues/SHAPE-1")?.operation.operationId).toBe(
    "getApiV1IssuesByKey"
  );
  expect(routeOf("GET", "/api/v1/issues/SHAPE-1")?.pathValues).toEqual({ key: "SHAPE-1" });
  expect(routeOf("GET", "/api/v2/issues/SHAPE-1/comments")?.operation.template).toBe(
    "/api/v2/issues/{key}/comments"
  );
  // `/api/v1/asks/open` is a literal route beside `/api/v1/asks/{id}`, as Go's ServeMux serves it.
  const literal = routeOf("GET", "/api/v1/asks/open");
  expect(literal?.operation.template).toBe("/api/v1/asks/open");
  expect(routeOf("GET", "/api/v1/asks/a1b2")?.operation.template).toBe("/api/v1/asks/{id}");
  expect(routeOf("GET", "/api/v1/no/such/route")).toBeUndefined();
  expect(compareRoute("GET", "/auth/whoami")).toBe("/auth/whoami");
  expect(pathOf("getApiV1IssuesByKeyComments", { key: "SHAPE-1" }, { limit: "50" })).toBe(
    "/api/v1/issues/SHAPE-1/comments?limit=50"
  );
  expect(() => pathOf("getApiV1IssuesByKey", {}, {})).toThrow("needs {key}");
  expect(() => pathOf("getApiV1IssuesByKey", { key: "A" }, { nope: "1" })).toThrow("nope");
  expect(() => operationNamed("getNoSuchOperation")).toThrow("getNoSuchOperation");
});

test("two answers that differ only in a volatile field compare equal, and in any other field unequal", () => {
  const route = "/api/v1/issues/{key}";
  const first: TabAnswer = { body: { as_of: "2026-12-04T08:00:00Z", title: "A" }, status: 200 };
  const later: TabAnswer = { body: { as_of: "2026-12-04T08:00:09Z", title: "A" }, status: 200 };
  const retitled: TabAnswer = { body: { as_of: "2026-12-04T08:00:09Z", title: "B" }, status: 200 };
  expect(VOLATILE_FIELDS.map((rule) => rule.field)).toContain("as_of");
  expect(answersDiffer(route, first, later)).toBe(false);
  expect(answersDiffer(route, first, retitled)).toBe(true);
  // A nested volatile field is left out wherever it stands; a status is compared.
  const nested = (asOf: string): TabAnswer => ({ body: [{ as_of: asOf, id: "x" }], status: 200 });
  expect(answersDiffer(route, nested("1"), nested("2"))).toBe(false);
  expect(answersDiffer(route, first, { ...first, status: 404 })).toBe(true);
});

test("two /auth/whoami answers that differ in event_head compare equal, and in the login unequal", () => {
  expect(LOG_POSITION_FIELDS).toEqual([
    expect.objectContaining({ field: "event_head", route: "/auth/whoami" }),
  ]);
  const moved = capturedPair("whoami-across-a-comment.equal.json");
  expect(moved.first.body).not.toEqual(moved.second.body);
  expect(answersDiffer("/auth/whoami", moved.first, moved.second)).toBe(false);
  const logins = capturedPair("whoami-two-logins.unequal.json");
  expect(answersDiffer("/auth/whoami", logins.first, logins.second)).toBe(true);
  // `event_head` is a log position of `/auth/whoami` alone: in another read it compares.
  expect(answersDiffer("/api/v1/other", moved.first, moved.second)).toBe(true);
});

test("a read first requested in a window is a new read; a shown read is changed or unchanged", () => {
  const shown = new Set(["GET /api/v1/issues/SHAPE-1"]);
  expect(readAnswer("GET /api/v1/issues/SHAPE-2", shown, undefined)).toBe("new");
  const same = { afterDigest: "d1", beforeDigest: "d1", key: "GET /api/v1/issues/SHAPE-1" };
  expect(readAnswer("GET /api/v1/issues/SHAPE-1", shown, same)).toBe("unchanged");
  expect(readAnswer("GET /api/v1/issues/SHAPE-1", shown, { ...same, afterDigest: "d2" })).toBe(
    "changed"
  );
  expect(() => readAnswer("GET /api/v1/issues/SHAPE-1", shown, undefined)).toThrow(
    "not read across"
  );
});

test("each captured answer pair compares as its file name says", () => {
  const names = readdirSync(answersDir).filter((name) => name.endsWith(".json"));
  expect(names.length).toBeGreaterThan(0);
  expect(names.some((name) => name.endsWith(".unequal.json"))).toBe(true);
  const misjudged: string[] = [];
  for (const name of names) {
    const pair = capturedPair(name);
    const { method, url } = parseReadKey(pair.read);
    const route = compareRoute(method, url.pathname);
    const differs = answersDiffer(route, pair.first, pair.second);
    if (differs !== name.endsWith(".unequal.json")) misjudged.push(`${name} (${pair.between})`);
  }
  expect(misjudged).toEqual([]);
});

test("the double read after the load passes a listed volatile field and is UNKNOWN on any other", () => {
  const twice = capturedPair("issue-twice.equal.json");
  const verdict = doubleRead(
    "GET /api/v1/issues/SHAPE-1",
    "/api/v1/issues/{key}",
    twice.first,
    twice.second
  );
  expect(verdict.unlisted).toEqual([]);
  const stamped = (asOf: string, title: string): TabAnswer => ({
    body: { as_of: asOf, title },
    status: 200,
  });
  const listed = doubleRead("GET /x", "/x", stamped("1", "A"), stamped("2", "A"));
  expect(listed).toEqual({ key: "GET /x", unlisted: [] });
  const unlisted = doubleRead("GET /x", "/x", stamped("1", "A"), stamped("1", "B"));
  expect(unlisted.unlisted).toEqual(["title"]);
  // `event_head` is listed for `/auth/whoami` only.
  const head = (at: string): TabAnswer => ({
    body: { event_head: at, login: "alice" },
    status: 200,
  });
  expect(doubleRead("GET /auth/whoami", "/auth/whoami", head("8"), head("9")).unlisted).toEqual([]);
  expect(doubleRead("GET /x", "/x", head("8"), head("9")).unlisted).toEqual(["event_head"]);
});

test("an answer is kept as the digest of its normalized form, whatever its keys' order", () => {
  const a: TabAnswer = { body: { a: 1, b: [1, 2], as_of: "x" }, status: 200 };
  const b: TabAnswer = { body: { as_of: "y", b: [1, 2], a: 1 }, status: 200 };
  expect(answerDigest("/r", a)).toBe(answerDigest("/r", b));
  expect(answerDigest("/r", a)).toMatch(/^[0-9a-f]{64}$/u);
});

test("the measure prints both lists of left-out fields, each field with its reason", () => {
  const lines = leftOutLines();
  expect(lines).toContainEqual(expect.stringMatching(/^volatile as_of: .+/u));
  expect(lines).toContainEqual(
    expect.stringMatching(/^log position event_head of \/auth\/whoami: .+/u)
  );
});

test("the tab's read has an absolute deadline through headers and a body that keeps arriving, with no second HTTP request", async () => {
  jest.useFakeTimers();
  const controllers: ReadableStreamDefaultController<Uint8Array>[] = [];
  const signals: AbortSignal[] = [];
  const calls: string[] = [];
  const reads: Promise<TabAnswer>[] = [];
  let complete = false;
  function respond(input: string | URL | Request, init?: RequestInit): Promise<Response> {
    const url = new URL(input instanceof Request ? input.url : String(input));
    calls.push(url.pathname);
    if (url.pathname === "/auth/_dev/signin") {
      expect(init?.signal).toBeUndefined();
      return Promise.resolve(
        new Response(null, {
          headers: { "Set-Cookie": "dsession=2.reader.1.expiry.mac" },
          status: 302,
        })
      );
    }
    const signal = init?.signal;
    if (signal === undefined || signal === null) throw new Error("the target read has no signal");
    signals.push(signal);
    if (complete) return Promise.resolve(Response.json({ refused: true }, { status: 403 }));
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        controllers.push(controller);
        signal.addEventListener("abort", () => controller.error(signal.reason), { once: true });
      },
    });
    return Promise.resolve(new Response(body));
  }
  respond.preconnect = () => {};
  const fetch = spyOn(globalThis, "fetch").mockImplementation(respond);
  try {
    const bounded = withinDeadline(20, (signal) => {
      const read = api.readAsTheTab("/api/v1/asks/endless", "deadline-body-reader", {}, signal);
      // Observe the rejection before the deadline fires.
      void read.catch(() => undefined);
      reads.push(read);
      return read;
    });
    await nextTurn();
    expect(controllers).toHaveLength(1);
    const body = controllers[0];
    if (body === undefined) throw new Error("the target read never asked for its original body");
    const encoder = new TextEncoder();
    jest.advanceTimersByTime(9);
    body.enqueue(encoder.encode('{"ask":'));
    await nextTurn();
    jest.advanceTimersByTime(9);
    body.enqueue(encoder.encode(" "));
    await nextTurn();
    // Headers and chunks did not restart the timer: the original 20 ms deadline still ends it.
    jest.advanceTimersByTime(2);
    expect(await bounded).toEqual({ settled: false });
    expect(signals.map((signal) => signal.aborted)).toEqual([true]);
    const read = reads[0];
    if (read === undefined) throw new Error("no tab read was started");
    await expect(read).rejects.toThrow("no answer in 0.02 s");
    expect(calls).toEqual(["/auth/_dev/signin", "/api/v1/asks/endless"]);
    // A timely refusal still carries its status and complete body, rather than throwing.
    complete = true;
    expect(
      await withinDeadline(20, (signal) =>
        api.readAsTheTab("/api/v1/asks/endless", "deadline-body-reader", {}, signal)
      )
    ).toEqual({ settled: true, value: { body: { refused: true }, status: 403 } });
    expect(calls).toEqual(["/auth/_dev/signin", "/api/v1/asks/endless", "/api/v1/asks/endless"]);
  } finally {
    fetch.mockRestore();
    api.forgetSessions();
    jest.useRealTimers();
  }
});

test("a read's deadline includes its shared authentication wait without cancelling another reader's session mint", async () => {
  jest.useFakeTimers();
  const authentication = Promise.withResolvers<Response>();
  const calls: string[] = [];
  const signals: AbortSignal[] = [];
  function respond(input: string | URL | Request, init?: RequestInit): Promise<Response> {
    const url = new URL(input instanceof Request ? input.url : String(input));
    calls.push(url.pathname);
    if (url.pathname === "/auth/_dev/signin") {
      expect(init?.signal).toBeUndefined();
      return authentication.promise;
    }
    const signal = init?.signal;
    if (signal === undefined || signal === null) throw new Error("the target read has no signal");
    signals.push(signal);
    if (url.pathname === "/api/v1/asks/no-headers") {
      const headers = Promise.withResolvers<Response>();
      signal.addEventListener("abort", () => headers.reject(signal.reason), { once: true });
      return headers.promise;
    }
    return Promise.resolve(Response.json({ ask: { issue_key: "SHAPE-1" } }));
  }
  respond.preconnect = () => {};
  const fetch = spyOn(globalThis, "fetch").mockImplementation(respond);
  try {
    const first = withinDeadline(20, (signal) =>
      api.readAsTheTab("/api/v1/asks/expired", "deadline-auth-reader", {}, signal)
    );
    const second = withinDeadline(40, (signal) =>
      api.readAsTheTab("/api/v1/asks/kept", "deadline-auth-reader", {}, signal)
    );
    await nextTurn();
    jest.advanceTimersByTime(20);
    expect(await first).toEqual({ settled: false });
    expect(calls).toEqual(["/auth/_dev/signin"]);
    // The second read still owns the same pending cookie promise. The first read's cancellation
    // neither aborts it nor evicts it and starts another sign-in.
    authentication.resolve(
      new Response(null, {
        headers: { "Set-Cookie": "dsession=2.reader.1.expiry.mac" },
        status: 302,
      })
    );
    expect(await second).toEqual({
      settled: true,
      value: { body: { ask: { issue_key: "SHAPE-1" } }, status: 200 },
    });
    expect(calls).toEqual(["/auth/_dev/signin", "/api/v1/asks/kept"]);
    expect(signals.map((signal) => signal.aborted)).toEqual([false]);
    // Headers that never arrive are bounded as well, under a fresh deadline.
    const noHeaders = withinDeadline(20, (signal) =>
      api.readAsTheTab("/api/v1/asks/no-headers", "deadline-auth-reader", {}, signal)
    );
    await nextTurn();
    jest.advanceTimersByTime(20);
    expect(await noHeaders).toEqual({ settled: false });
    expect(signals.map((signal) => signal.aborted)).toEqual([false, true]);
  } finally {
    fetch.mockRestore();
    api.forgetSessions();
    jest.useRealTimers();
  }
});

test("a write's request timeout includes the shared authentication wait without cancelling another request's session mint", async () => {
  jest.useFakeTimers();
  const authentication = Promise.withResolvers<Response>();
  const calls: string[] = [];
  const signals: AbortSignal[] = [];
  function respond(input: string | URL | Request, init?: RequestInit): Promise<Response> {
    const url = new URL(input instanceof Request ? input.url : String(input));
    calls.push(url.pathname);
    if (url.pathname === "/auth/_dev/signin") {
      expect(init?.signal).toBeUndefined();
      return authentication.promise;
    }
    const signal = init?.signal;
    if (signal === undefined || signal === null) throw new Error("the target read has no signal");
    signals.push(signal);
    return Promise.resolve(Response.json({ ask: { issue_key: "SHAPE-1" } }));
  }
  respond.preconnect = () => {};
  const fetch = spyOn(globalThis, "fetch").mockImplementation(respond);
  try {
    const first = api.withRequestTimeout(20, () =>
      api.createComment(
        "SHAPE-1",
        { body: "an expired write" },
        { login: "request-timeout-auth-reader" }
      )
    );
    // Observe the rejection before the deadline fires.
    void first.catch(() => undefined);
    const second = api.withRequestTimeout(40, () =>
      api.readAsTheTab("/api/v1/asks/kept", "request-timeout-auth-reader", {})
    );
    await nextTurn();
    jest.advanceTimersByTime(20);
    await expect(first).rejects.toThrow(
      "POST /api/v1/issues/SHAPE-1/comments: no answer in 0.02 s"
    );
    expect(calls).toEqual(["/auth/_dev/signin"]);
    authentication.resolve(
      new Response(null, {
        headers: { "Set-Cookie": "dsession=2.reader.1.expiry.mac" },
        status: 302,
      })
    );
    expect(await second).toEqual({ body: { ask: { issue_key: "SHAPE-1" } }, status: 200 });
    expect(calls).toEqual(["/auth/_dev/signin", "/api/v1/asks/kept"]);
    expect(calls).not.toContain("/api/v1/issues/SHAPE-1/comments");
    expect(signals.map((signal) => signal.aborted)).toEqual([false]);
  } finally {
    fetch.mockRestore();
    api.forgetSessions();
    jest.useRealTimers();
  }
});
