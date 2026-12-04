import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";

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

test("a route is named by the committed documents' template and operation id, a literal over a parameter", () => {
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

test("the double read after the load proves a listed volatile field and is UNKNOWN on any other", () => {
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
  const proven = doubleRead("GET /x", "/x", stamped("1", "A"), stamped("2", "A"));
  expect(proven).toEqual({ key: "GET /x", provenVolatile: ["as_of"], unlisted: [] });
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
