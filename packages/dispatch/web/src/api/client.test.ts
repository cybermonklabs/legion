import { expect, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE, type Sleep, sleep } from "@legion/contracts";

import { uploadedArtifact } from "../__tests__/fake-answers/artifacts";
import { answeredAsk } from "../__tests__/fake-answers/asks";
import { whoami } from "../__tests__/fake-answers/auth";
import { commentsPage, createdIssue } from "../__tests__/fake-answers/issues";
import { received, serve, serveError, serveRouterRefusal } from "../__tests__/fake-server";
import { runningPage } from "../__tests__/running-page";
import { ApiError, createApiClient, isNoRoute } from "./client";
import { ListChangedError, READS_AGAIN } from "./whole-list";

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

// While a release rolls out, two builds of Dispatch answer the page, and the older one answers a
// route only the newer build serves with a 404 that says no route serves it. No handler ran, so
// the page sends the request again, and the next attempt may reach the newer process. `/api/v2`
// says it with its own code (`NO_ROUTE`); a release before `/api/v2` says it of every path it
// does not serve - an `/api/v2` path among them - as `NOT_FOUND` "no route for …".
test("a no-route answer is sent again, and the next answer resolves the request", async () => {
  serveRouterRefusal("get", "/auth/whoami", "NOT_FOUND", {
    error: "no route for GET /auth/whoami",
    once: true,
  });
  serve("get", "/auth/whoami", whoami());
  const wait = recordedSleep();
  const api = createApiClient(undefined, undefined, wait.sleep);

  expect(await api.whoAmI()).toEqual({ event_head: "0", kind: "user", login: "alice" });
  expect(received().map((request) => request.path)).toEqual(["/auth/whoami", "/auth/whoami"]);
  // One wait of a second, jittered by a quarter either way.
  expect(wait.waits).toHaveLength(1);
  expect(wait.waits[0]).toBeGreaterThanOrEqual(750);
  expect(wait.waits[0]).toBeLessThanOrEqual(1_250);
});

test("four no-route answers throw the message that a release is in progress", async () => {
  serveRouterRefusal("get", "/auth/whoami", "NOT_FOUND", {
    error: "no route for GET /auth/whoami",
  });
  const wait = recordedSleep();
  const api = createApiClient(undefined, undefined, wait.sleep);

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
  expect(received()).toHaveLength(4);
  // Waits of 1 s, 2 s and 4 s, each jittered by a quarter either way.
  expect(wait.waits).toHaveLength(3);
  for (const [index, base] of [1_000, 2_000, 4_000].entries()) {
    expect(wait.waits[index]).toBeGreaterThanOrEqual(base * 0.75);
    expect(wait.waits[index]).toBeLessThanOrEqual(base * 1.25);
  }
});

test("a POST answered with no route is sent again with the same body", async () => {
  serveRouterRefusal("post", "/api/v2/issues", "NO_ROUTE", { once: true });
  serve("post", "/api/v2/issues", createdIssue());
  const api = createApiClient(undefined, undefined, recordedSleep().sleep);

  await api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
  const requests = received();
  expect(requests).toHaveLength(2);
  const [first, second] = requests;
  expect(second?.path).toBe("/api/v2/issues");
  expect(second?.method).toBe("POST");
  // The same intent, so the same key: no handler ran under the first attempt's no-route answer.
  expect(second?.headers).toEqual(first?.headers ?? {});
  expect(second?.headers).toMatchObject({
    "content-type": "application/json",
    "idempotency-key": "write-1",
  });
  expect(second?.body).toEqual({
    project: "CORE",
    title: "Ship the widgets",
  });
  expect(second?.body).toEqual(first?.body);
});

// Mid-roll, the older build answers the page's `/api/v2` path as it answers every path it serves
// no route for. Read as a refusal, every page would fail for as long as the roll lasts; it is the
// same no-route answer, so it is sent again, as `NO_ROUTE` is.
test("an /api/v2 path a release before /api/v2 answers with no route is sent again", async () => {
  serveRouterRefusal("put", "/api/v2/asks/ask-1/state", "NOT_FOUND", {
    error: "no route for PUT /api/v2/asks/ask-1/state",
    once: true,
  });
  serve("put", "/api/v2/asks/{id}/state", answeredAsk({ id: "ask-1", state: "answered" }));
  const api = createApiClient(undefined, undefined, recordedSleep().sleep);

  expect(
    await api.answerAsk(
      "ask-1",
      { expected_edited_at: null, selected: ["Ship"] },
      { key: "answer-1" }
    )
  ).toMatchObject({ id: "ask-1", state: "answered" });
  expect(received().map(({ method, path }) => [method, path])).toEqual([
    ["PUT", "/api/v2/asks/ask-1/state"],
    ["PUT", "/api/v2/asks/ask-1/state"],
  ]);
  expect(
    isNoRoute(new ApiError(404, { code: "NO_ROUTE", error: "no route for GET /api/v2/x" }))
  ).toBe(true);
  expect(
    isNoRoute(new ApiError(404, { code: "NOT_FOUND", error: "no route for GET /api/v2/x" }))
  ).toBe(true);
});

test("a 404 for an object Dispatch does not hold is not sent again", async () => {
  const cases = [
    {
      code: "ISSUE_NOT_FOUND",
      error: "issue CORE-1 not found",
      serve: () =>
        serveError(
          "get",
          "/api/v2/issues/{key}",
          404,
          { code: "ISSUE_NOT_FOUND", error: "issue CORE-1 not found" },
          { once: true }
        ),
    },
    // A release before `/api/v2` says it of every object with the one code, in its own words.
    {
      code: "NOT_FOUND",
      error: "issue not found",
      serve: () =>
        serveRouterRefusal("get", "/api/v2/issues/CORE-1", "NOT_FOUND", {
          error: "issue not found",
          once: true,
        }),
    },
  ] as const;
  for (const refusal of cases) {
    const before = received().length;
    refusal.serve();
    const wait = recordedSleep();
    const api = createApiClient(undefined, undefined, wait.sleep);

    await expect(api.getIssue("CORE-1")).rejects.toMatchObject({
      code: refusal.code,
      message: refusal.error,
      status: 404,
    });
    expect(received().slice(before)).toHaveLength(1);
    expect(wait.waits).toEqual([]);
  }
});

test("a request aborted during a no-route wait rejects at once with the abort and is not sent again", async () => {
  serveRouterRefusal("get", "/api/github/rest/user", "NOT_FOUND", {
    error: "no route for GET /api/github/rest/user",
    once: true,
  });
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
  const api = createApiClient(undefined, undefined, wait);

  await expect(api.githubRest("user", { signal: controller.signal })).rejects.toBe(reason);
  expect(received()).toHaveLength(1);
});

const commentTemplate = commentsPage().items?.[0];

/** Serves an issue's comments route holding `held` comments, paged at its default of 50 as `/api/v2`
 *  pages a list: each page is the rows from the request's `offset`, beside a `total` of `counted`
 *  - the rows held, unless a test has the count and the rows disagree, as they do when rows go
 *  while the list is read. */
function servePagedComments(held: number, counted = held): void {
  if (commentTemplate === undefined) throw new Error("commentsPage holds no template comment");
  serve("get", "/api/v2/issues/{key}/comments", ({ query }) => {
    const offset = Number(query.offset ?? 0);
    const items = Array.from({ length: Math.max(0, Math.min(50, held - offset)) }, (_, at) => ({
      ...commentTemplate,
      id: `comment-${offset + at}`,
    }));
    return commentsPage({ items, limit: 50, offset, total: counted });
  });
}

/** Each comments page request the fake server received, as `<path>` with its query if any. */
function askedCommentPages(): string[] {
  return received({ method: "get", route: "/api/v2/issues/{key}/comments" }).map(
    ({ path, query }) => {
      const params = new URLSearchParams();
      for (const [name, value] of Object.entries(query)) {
        for (const item of Array.isArray(value) ? value : [value]) params.append(name, item);
      }
      const search = params.toString();
      return search === "" ? path : `${path}?${search}`;
    }
  );
}

// Decision 15: a list the page reads whole is read at the route's own default limit - no `limit`
// asked for, so 50 comments a page - each page starting where the rows read so far end.
test("a whole list is read a page of the route's default at a time, every row in order", async () => {
  servePagedComments(120);
  const api = createApiClient();

  const comments = await api.listComments("CORE-1");

  expect(askedCommentPages()).toEqual([
    "/api/v2/issues/CORE-1/comments",
    "/api/v2/issues/CORE-1/comments?offset=50",
    "/api/v2/issues/CORE-1/comments?offset=100",
  ]);
  expect(comments.map(({ id }) => id)).toEqual(
    Array.from({ length: 120 }, (_, at) => `comment-${at}`)
  );
});

// A list whose rows fill its last page exactly holds every row once the total is read: one more
// request would only fetch an empty page.
test("a whole list stops once it holds the route's total", async () => {
  servePagedComments(100);
  const api = createApiClient();

  expect(await api.listComments("CORE-1")).toHaveLength(100);
  expect(askedCommentPages()).toEqual([
    "/api/v2/issues/CORE-1/comments",
    "/api/v2/issues/CORE-1/comments?offset=50",
  ]);
});

// Rows can go while a list is read, so the total the first page counted may never be reached: the
// rows kept then differ in number from the total, which starts the read again from its first page,
// and after the third read again the read rejects with the error a page draws as its read error
// (`ListChangedError`), rather than hand back a list that may be missing rows.
test("a whole list that never holds its total is read again three times, then rejects", async () => {
  servePagedComments(80, 200);
  const api = createApiClient();

  await expect(api.listComments("CORE-1")).rejects.toBeInstanceOf(ListChangedError);
  expect(askedCommentPages()).toEqual(
    Array.from({ length: 1 + READS_AGAIN }, () => [
      "/api/v2/issues/CORE-1/comments",
      "/api/v2/issues/CORE-1/comments?offset=50",
    ]).flat()
  );
});

// Every request the page makes names its build, so Dispatch's request log tells the requests of
// a tab of one build from another's: a read, a write, a write answered with no route and sent
// again, and an upload, which goes through the upload transport rather than fetch.
test("every request names the page's entry chunk in Dispatch-Web-Build", async () => {
  const script = runningPage("/assets/index-current.js");
  serve("get", "/auth/whoami", whoami());
  serveRouterRefusal("post", "/api/v2/issues", "NO_ROUTE", { once: true });
  serve("post", "/api/v2/issues", createdIssue());
  serve("post", "/api/v2/issues/{key}/artifacts", uploadedArtifact());
  const api = createApiClient(undefined, undefined, recordedSleep().sleep);
  try {
    await api.whoAmI();
    await api.createIssue({ project: "CORE", title: "Ship the widgets" }, { key: "write-1" });
    await api.uploadArtifact(
      { issue: "CORE-1" },
      { file: new File(["# Notes\n"], "notes.md", { type: "text/markdown" }), name: "notes.md" },
      { key: "upload-1" }
    );
    expect(
      received().map(({ headers, method, path }) => ({
        build: headers["dispatch-web-build"],
        method,
        path,
      }))
    ).toEqual([
      { build: "/assets/index-current.js", method: "GET", path: "/auth/whoami" },
      { build: "/assets/index-current.js", method: "POST", path: "/api/v2/issues" },
      { build: "/assets/index-current.js", method: "POST", path: "/api/v2/issues" },
      {
        build: "/assets/index-current.js",
        method: "POST",
        path: "/api/v2/issues/CORE-1/artifacts",
      },
    ]);
  } finally {
    script.remove();
  }
});

// A page that names no entry chunk and has no build id - bun's test runner defines none - names no
// build, rather than an empty one.
test("a page with no build names none", async () => {
  serve("get", "/auth/whoami", whoami());
  await createApiClient().whoAmI();
  expect(received({ route: "/auth/whoami" })[0]?.headers["dispatch-web-build"]).toBeUndefined();
});
