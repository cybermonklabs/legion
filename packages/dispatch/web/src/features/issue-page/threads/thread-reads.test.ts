import { expect, test } from "bun:test";
import { hashKey, QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { answerRequests } from "../../../__tests__/network";
import type { ThreadKind, ThreadState } from "../../refs/page-routes";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import messagesInBody from "./fixtures/messages-in.json";
import {
  askThreadsQuery,
  commentThreadsQuery,
  messageThreadsQuery,
  pageNarrowing,
  type RoutePlan,
  type RouteReads,
  routePagesQuery,
  routePlans,
} from "./thread-reads";

/**
 * The list's reads under its view (dispatch://INFRA-6935, content SF-2 to SF-9 and the server's
 * S1 to S7): which routes each Kind and State of Filter reads, with which of their own parameters
 * (`routePlans`); what the search and the sort add to every page (`pageNarrowing`); and that a
 * page with no narrowing is read and kept under the key it had before the view had any.
 */

const KEY = "ACME-1";

/** The routes `kind` and `state` read, All's and Agents'. */
function plansOf(
  kind: readonly ThreadKind[],
  state: readonly ThreadState[] = [],
  agents = false
): readonly RoutePlan[] {
  return routePlans({ kind, state }, agents);
}

test("with no kind and no state All reads the three routes with no narrowing of their own", () => {
  expect(plansOf([])).toEqual([
    { onText: undefined, route: "comments" },
    { route: "messages", target: undefined },
    { kinds: undefined, route: "asks" },
  ]);
});

test("each kind alone reads its route alone, narrowed to that kind", () => {
  const cases: readonly (readonly [ThreadKind, RoutePlan])[] = [
    ["question", { kinds: ["question"], route: "asks" }],
    ["approval", { kinds: ["approval"], route: "asks" }],
    ["decision", { kinds: ["decision"], route: "asks" }],
    ["comment", { onText: "false", route: "comments" }],
    ["text", { onText: "true", route: "comments" }],
    ["message", { route: "messages", target: "agent" }],
    ["note", { route: "messages", target: "none" }],
  ];
  for (const [kind, plan] of cases) {
    expect(plansOf([kind]), kind).toEqual([plan]);
  }
});

test("every kind of a route picked reads that route with no narrowing of its own", () => {
  expect(plansOf(["comment", "text"])).toEqual([{ onText: undefined, route: "comments" }]);
  expect(plansOf(["note", "message"])).toEqual([{ route: "messages", target: undefined }]);
  expect(plansOf(["decision", "question", "approval"])).toEqual([
    { kinds: undefined, route: "asks" },
  ]);
});

test("kinds of two or three routes read each of them in All's order, each narrowed to its own", () => {
  expect(plansOf(["question", "text"])).toEqual([
    { onText: "true", route: "comments" },
    { kinds: ["question"], route: "asks" },
  ]);
  expect(plansOf(["note", "decision", "approval", "comment"])).toEqual([
    { onText: "false", route: "comments" },
    { route: "messages", target: "none" },
    { kinds: ["approval", "decision"], route: "asks" },
  ]);
});

test("a state reads the asks route alone, once for each state picked, in the field's order", () => {
  expect(plansOf([], ["open"])).toEqual([{ kinds: undefined, route: "asks", state: "open" }]);
  expect(plansOf([], ["answered"])).toEqual([
    { kinds: undefined, route: "asks", state: "answered" },
  ]);
  // Closed without an answer is the route's `resolved` (S5).
  expect(plansOf([], ["closed"])).toEqual([{ kinds: undefined, route: "asks", state: "resolved" }]);
  expect(plansOf([], ["closed", "open"])).toEqual([
    { kinds: undefined, route: "asks", state: "open" },
    { kinds: undefined, route: "asks", state: "resolved" },
  ]);
});

test("a state with kinds reads the asks of those kinds, and none where no kind picked is an ask's", () => {
  expect(plansOf(["decision", "comment"], ["open"])).toEqual([
    { kinds: ["decision"], route: "asks", state: "open" },
  ]);
  expect(plansOf(["note", "text"], ["answered"])).toEqual([]);
});

test("Agents reads the message route alone, which a kind narrows and a state leaves with no row", () => {
  expect(plansOf([], [], true)).toEqual([{ route: "messages", target: undefined }]);
  expect(plansOf(["note"], [], true)).toEqual([{ route: "messages", target: "none" }]);
  expect(plansOf(["message", "question"], [], true)).toEqual([
    { route: "messages", target: "agent" },
  ]);
  expect(plansOf(["question", "comment"], [], true)).toEqual([]);
  expect(plansOf([], ["open"], true)).toEqual([]);
});

test("the search and the sort narrow a page only where they differ from the routes' own", () => {
  expect(pageNarrowing("", "activity", "newest")).toEqual({});
  expect(pageNarrowing("two words ", "activity", "newest")).toEqual({ q: "two words " });
  expect(pageNarrowing("", "started", "newest")).toEqual({ order: "started" });
  expect(pageNarrowing("", "activity", "oldest")).toEqual({ dir: "asc" });
  expect(pageNarrowing("ship", "started", "oldest")).toEqual({
    dir: "asc",
    order: "started",
    q: "ship",
  });
});

test("a page with no narrowing is kept under the key it had before the list had a view", () => {
  const all: RouteReads = { narrowing: {}, person: "in" };
  const keyOf = (plan: RoutePlan, reads: RouteReads) =>
    hashKey(routePagesQuery(KEY, plan, reads).queryKey);
  const [comments, messages, asks] = plansOf([]);
  if (comments === undefined || messages === undefined || asks === undefined) {
    throw new Error("All reads fewer than three routes.");
  }
  expect(keyOf(comments, all)).toBe(hashKey(["comments", KEY, "threads", { person: "in" }]));
  expect(keyOf(messages, all)).toBe(hashKey(["issue-messages", KEY, "threads", { person: "in" }]));
  expect(keyOf(asks, all)).toBe(hashKey(["asks", KEY, "threads", {}]));
  const mine: RouteReads = { author: "alice", narrowing: {}, person: "in" };
  expect(keyOf(comments, mine)).toBe(
    hashKey(["comments", KEY, "threads", { author: "alice", person: "in" }])
  );
  const agents: RouteReads = { narrowing: {}, person: "none" };
  expect(keyOf(messages, agents)).toBe(
    hashKey(["issue-messages", KEY, "threads", { person: "none" }])
  );
  // A narrowing stands beside it, so a page read under one is never taken for one read without.
  expect(
    keyOf(comments, { ...all, narrowing: pageNarrowing("ship", "activity", "newest") })
  ).not.toBe(keyOf(comments, all));
});

/** The queries each route's page reads sent, by the route, in the order the server received
 *  them. */
function heardReads(): Map<string, URLSearchParams[]> {
  const heard = new Map<string, URLSearchParams[]>();
  const answer = (route: string, body: unknown) =>
    http.get(`/api/v1/issues/:key/${route}`, ({ request }) => {
      heard.set(route, [...(heard.get(route) ?? []), new URL(request.url).searchParams]);
      return Response.json(body);
    });
  answerRequests(
    answer("comments", commentsInBody),
    answer("messages", messagesInBody),
    answer("asks", asksThreadBody)
  );
  return heard;
}

test("a page with no narrowing reads each route as before: the newest activity first, 20 threads, and no search", async () => {
  const heard = heardReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const plan of plansOf([])) {
    await client.fetchInfiniteQuery(routePagesQuery(KEY, plan, { narrowing: {}, person: "in" }));
  }
  for (const route of ["comments", "messages", "asks"]) {
    expect(heard.get(route)?.length, `${route} read other than once`).toBe(1);
    const query = heard.get(route)?.[0];
    expect(query?.get("order"), route).toBe("activity");
    expect(query?.get("limit"), route).toBe("20");
    // Each page answers its threads in their rows' form (S9): no thread's every reply.
    expect(query?.getAll("replies"), route).toEqual(["row"]);
    for (const name of ["q", "dir", "author", "on_text", "target", "kind", "state"]) {
      expect(query?.has(name), `${route} sends ${name}`).toBe(false);
    }
  }
  expect(heard.get("comments")?.[0]?.get("person")).toBe("in");
  expect(heard.get("messages")?.[0]?.get("person")).toBe("in");
  expect(heard.get("asks")?.[0]?.get("thread")).toBe("1");
});

test("a narrowed page sends the search, the sort, With's pick and its route's own filter", async () => {
  const heard = heardReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads: RouteReads = {
    author: "bob",
    narrowing: pageNarrowing("two words", "started", "oldest"),
    person: "in",
  };
  for (const plan of [
    ...plansOf(["text", "note", "question", "decision"]),
    ...plansOf(["approval"], ["closed", "open"]),
  ]) {
    await client.fetchInfiniteQuery(routePagesQuery(KEY, plan, reads));
  }
  for (const [route, query] of [...heard].flatMap(([route, queries]) =>
    queries.map((one) => [route, one] as const)
  )) {
    expect(query.get("q"), route).toBe("two words");
    expect(query.get("order"), route).toBe("started");
    expect(query.get("dir"), route).toBe("asc");
    expect(query.get("author"), route).toBe("bob");
    expect(query.getAll("replies"), route).toEqual(["row"]);
  }
  expect(heard.get("comments")?.map((query) => query.get("on_text"))).toEqual(["true"]);
  expect(heard.get("messages")?.map((query) => query.get("target"))).toEqual(["none"]);
  expect(heard.get("asks")?.map((query) => [query.getAll("kind"), query.get("state")])).toEqual([
    [["question", "decision"], null],
    [["approval"], "open"],
    [["approval"], "resolved"],
  ]);
});

test("the pages a writer of a row reads are read in their rows' form too (S9)", async () => {
  const heard = heardReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await client.fetchInfiniteQuery(commentThreadsQuery(KEY, "alice"));
  await client.fetchInfiniteQuery(messageThreadsQuery(KEY, "none"));
  await client.fetchInfiniteQuery(askThreadsQuery(KEY));
  expect(
    ["comments", "messages", "asks"].map((route) =>
      heard.get(route)?.map((query) => query.getAll("replies"))
    )
  ).toEqual([[["row"]], [["row"]], [["row"]]]);
});
